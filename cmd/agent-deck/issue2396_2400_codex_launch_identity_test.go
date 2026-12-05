package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issues #2396 and #2400 (reproduced live with codex-cli 0.147): `launch`
// never persisted the Codex identity (PostStartSync skips Codex and the async
// detection dies with the launch process), so the registry row had no
// codex_session_id until a follow-up send hydrated it. `session show` derived
// the identity from the live pane, which hid the gap: first-turn output fell
// back to unbound pane text (#2396), and archiving killed the only evidence,
// losing codex_session_id and transcript_path for good (#2400).

const codexFirstTurnThread = "01a0e047-dedd-7981-805a-ef829ec6f478"

// startCodexFirstTurnPane starts a pane whose fake Codex holds the thread's
// writer lock and rollout open, like a real Codex after its launch turn, and
// persists the instance the way launch left it: without a Codex identity.
func startCodexFirstTurnPane(t *testing.T, profile string) *session.Instance {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "codex")
	t.Setenv("CODEX_HOME", home)
	project := filepath.Join(root, "project")
	rollout := filepath.Join(home, "sessions", "2026", "09", "27", "rollout-2026-09-27T00-33-21-"+codexFirstTurnThread+".jsonl")
	for _, dir := range []string{project, filepath.Join(home, "thread-writer-locks"), filepath.Dir(rollout), filepath.Join(root, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	records := `{"timestamp":"2026-09-27T00:33:21Z","type":"session_meta","payload":{"session_id":"` + codexFirstTurnThread + `","id":"` + codexFirstTurnThread + `","cwd":"` + project + `","thread_source":"user"}}` + "\n" +
		`{"timestamp":"2026-09-27T00:33:22Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-launch"}}` + "\n" +
		`{"timestamp":"2026-09-27T00:33:30Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-launch","last_agent_message":"FIRST-TURN"}}` + "\n"
	if err := os.WriteFile(rollout, []byte(records), 0o600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(home, "thread-writer-locks", codexFirstTurnThread+".lock")
	fakeCodex := filepath.Join(root, "bin", "codex")
	pidFile := filepath.Join(root, "fixture.pid")
	command := codexFixtureCommand(t, fakeCodex, lock, pidFile, rollout)

	inst := session.NewInstanceWithTool("codex-first-turn", project, "codex")
	inst.Status = session.StatusWaiting
	tmuxSess := inst.GetTmuxSession()
	if tmuxSess == nil {
		t.Fatal("missing tmux session")
	}
	if err := tmuxSess.Start(command); err != nil {
		t.Fatalf("start fake codex pane: %v", err)
	}
	t.Cleanup(func() { _ = tmuxSess.Kill() })
	deadline := time.Now().Add(10 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	diagnostics := codexFirstTurnDiagnostics{PID: "not_observed", Executable: "not_observed", Descriptors: "not_observed"}
	diagnosticsTaken := false
	liveThread := ""
	for {
		if time.Now().After(deadline) {
			t.Fatalf("pane process never held the thread open (live_empty=%t diagnostics=%+v)", liveThread == "", diagnostics)
		}
		liveThread = inst.LiveCodexThreadID()
		if liveThread == codexFirstTurnThread {
			break
		}
		// These observations explain a refusal; they never authorize a thread.
		// Every subprocess uses the existing remaining wait budget, and timeout
		// reporting itself performs no further ownership or process scan.
		// Take only one diagnostic snapshot, not two extra processes per poll.
		if !diagnosticsTaken {
			diagnostics = inspectCodexFirstTurnFixture(ctx, pidFile, fakeCodex, lock, rollout)
			diagnosticsTaken = true
		}
		time.Sleep(100 * time.Millisecond)
	}
	assertCodexFixtureProcess(t, pidFile, fakeCodex, lock)

	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	if err := storage.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	if got := persistedCodexIdentity(t, storage, inst.ID); got != "" {
		t.Fatalf("precondition: persisted identity = %q, want none", got)
	}
	return inst
}

// Only finite classes and booleans can reach the timeout message. PID values,
// paths, command output and arbitrary operating-system errors stay private.
type codexFirstTurnDiagnostics struct {
	PID         string
	Executable  string
	Descriptors string
	LockHeld    bool
	RolloutHeld bool
}

type codexFirstTurnProbeOutput struct {
	data     []byte
	overflow bool
}

func (out *codexFirstTurnProbeOutput) Write(p []byte) (int, error) {
	const limit = 16 * 1024
	n := len(p)
	remaining := limit - len(out.data)
	if n > remaining {
		out.overflow = true
		p = p[:remaining]
	}
	out.data = append(out.data, p...)
	return n, nil
}

func codexFirstTurnProbe(ctx context.Context, name string, args ...string) ([]byte, string) {
	if ctx.Err() != nil {
		return nil, "budget_expired"
	}
	var out codexFirstTurnProbeOutput
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	// Cancel only this owned command. Do not add a second wait budget for a
	// descendant retaining an output pipe after cancellation or command exit.
	cmd.WaitDelay = time.Nanosecond
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, "budget_expired"
	}
	if out.overflow {
		return nil, "output_limit"
	}
	if err != nil {
		return nil, "command_failed"
	}
	return out.data, "observed"
}

func inspectCodexFirstTurnFixture(ctx context.Context, pidFile, executable, lock, rollout string) codexFirstTurnDiagnostics {
	d := codexFirstTurnDiagnostics{PID: "unreadable", Executable: "not_observed", Descriptors: "not_observed"}
	if ctx.Err() != nil {
		d.PID = "budget_expired"
		return d
	}
	f, err := os.Open(pidFile)
	if err != nil {
		return d
	}
	raw, err := io.ReadAll(io.LimitReader(f, 65))
	_ = f.Close()
	if err != nil || len(raw) > 64 {
		d.PID = "invalid_record"
		return d
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		d.PID = "invalid_record"
		return d
	}
	d.PID = "valid"
	sameFile := func(actual, expected string) bool {
		a, aErr := os.Stat(actual)
		b, bErr := os.Stat(expected)
		return aErr == nil && bErr == nil && os.SameFile(a, b)
	}
	if runtime.GOOS == "linux" {
		proc := filepath.Join("/proc", strconv.Itoa(pid))
		d.Executable = "mismatch_or_unreadable"
		if sameFile(filepath.Join(proc, "exe"), executable) {
			d.Executable = "matched"
		}
		d.Descriptors = "observed"
		d.LockHeld = sameFile(filepath.Join(proc, "fd", "9"), lock)
		d.RolloutHeld = sameFile(filepath.Join(proc, "fd", "8"), rollout)
		return d
	}
	comm, state := codexFirstTurnProbe(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "comm=")
	d.Executable = state
	if state == "observed" {
		d.Executable = "mismatch"
		got := strings.TrimSpace(string(comm))
		if got == executable || got == filepath.Base(executable) {
			d.Executable = "matched"
		}
	}
	// Restrict observation to the recorded fixture PID and its two known FDs.
	paths, state := codexFirstTurnProbe(ctx, "lsof", "-n", "-P", "-a", "-p", strconv.Itoa(pid), "-d", "8,9", "-F0n")
	d.Descriptors = state
	if state != "observed" {
		return d
	}
	pidMatched, fd := false, ""
	for _, field := range strings.Split(string(paths), "\x00") {
		field = strings.TrimPrefix(field, "\n")
		if field == "" {
			continue
		}
		switch field[0] {
		case 'p':
			pidMatched = field[1:] == strconv.Itoa(pid)
			fd = ""
		case 'f':
			fd = field[1:]
		case 'n':
			if pidMatched && fd == "9" {
				d.LockHeld = sameFile(field[1:], lock)
			}
			if pidMatched && fd == "8" {
				d.RolloutHeld = sameFile(field[1:], rollout)
			}
		}
	}
	return d
}

func reloadedCodexIdentity(t *testing.T, profile, id string) string {
	t.Helper()
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	return persistedCodexIdentity(t, storage, id)
}

func TestIssue2400_ArchiveKeepsLiveCodexIdentity(t *testing.T) {
	const profile = "codex_archive_2400"
	inst := startCodexFirstTurnPane(t, profile)

	captureStdout(t, func() { handleSessionArchive(profile, []string{inst.ID, "--json"}) })

	if inst.GetTmuxSession().Exists() {
		t.Fatal("archive did not stop the session")
	}
	if got := reloadedCodexIdentity(t, profile, inst.ID); got != codexFirstTurnThread {
		t.Fatalf("persisted identity after archive = %q, want %q", got, codexFirstTurnThread)
	}
}

func TestIssue2396_FirstTurnOutputIsBoundToItsConversation(t *testing.T) {
	const profile = "codex_first_turn_2396"
	inst := startCodexFirstTurnPane(t, profile)

	raw := captureStdout(t, func() { handleSessionOutput(profile, []string{inst.ID, "--json"}) })
	var got map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &got); err != nil {
		t.Fatalf("decode output %q: %v", raw, err)
	}
	if got["content"] != "FIRST-TURN" || got["conversation_id"] != codexFirstTurnThread ||
		got["codex_turn_generation"] != codexFirstTurnThread+":turn-launch" || got["timestamp"] == "" {
		t.Fatalf("first-turn output is not bound to its conversation: %v", got)
	}
	if persisted := reloadedCodexIdentity(t, profile, inst.ID); persisted != codexFirstTurnThread {
		t.Fatalf("persisted identity after output = %q, want %q", persisted, codexFirstTurnThread)
	}
}
