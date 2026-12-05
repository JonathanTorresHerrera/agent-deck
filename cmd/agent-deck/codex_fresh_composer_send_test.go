package main

import (
	"context"
	"fmt"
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

// A fresh Codex composer (0.155+) owns its thread before any rollout exists:
// the only trace is the thread writer lock the live process holds open. The
// send guard must accept that thread with an empty prior generation, and the
// first rollout turn must then produce the exact accepted-turn receipt.
func TestCodexAcceptanceGuardAcceptsFreshComposerThread(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "codex")
	t.Setenv("CODEX_HOME", home)
	project := filepath.Join(root, "project")
	for _, dir := range []string{project, filepath.Join(home, "thread-writer-locks"), filepath.Join(root, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	const thread = "01a0cc56-3416-7531-9a25-c53c0d193753"
	lock := filepath.Join(home, "thread-writer-locks", thread+".lock")
	fakeCodex := filepath.Join(root, "bin", "codex")
	pidFile := filepath.Join(root, "fixture.pid")
	command := codexFixtureCommand(t, fakeCodex, lock, pidFile, "")

	inst := session.NewInstanceWithTool("fresh-codex-composer", project, "codex")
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
	for inst.LiveCodexThreadID() != thread {
		if time.Now().After(deadline) {
			t.Fatalf("pane process never held the writer lock (live thread %q)", inst.LiveCodexThreadID())
		}
		time.Sleep(100 * time.Millisecond)
	}
	assertCodexFixtureProcess(t, pidFile, fakeCodex, lock)

	storage, err := session.NewStorageWithProfile("fresh_codex_composer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	if err := storage.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}

	if err := hydrateLegacyCodexIdentity(inst, []*session.Instance{inst}, storage); err != nil {
		t.Fatalf("fresh composer identity: %v", err)
	}
	guard, err := acquireCodexAcceptanceGuard(inst, time.Second)
	if err != nil {
		t.Fatalf("fresh composer guard: %v", err)
	}
	defer guard.Release()
	if inst.CodexSessionID != thread || !guard.fence.available || guard.fence.priorTurnGeneration != "" {
		t.Fatalf("unexpected fresh guard: id=%q fence=%#v", inst.CodexSessionID, guard.fence)
	}
	if persisted := persistedCodexIdentity(t, storage, inst.ID); persisted != thread {
		t.Fatalf("persisted identity = %q, want %q", persisted, thread)
	}
	if err := validateCodexAcceptanceFence(inst, guard.fence); err != nil {
		t.Fatalf("fence before the first turn: %v", err)
	}

	// Codex writes the rollout when the submitted turn starts.
	writeLegacyCodexRollout(t, home, thread, "23")
	receipt := waitForAcceptedCodexTurn(inst, deliverySubmitted, time.Now(), guard.fence)
	if receipt == nil || receipt.TurnGeneration != thread+":turn-existing" {
		t.Fatalf("first turn receipt = %#v", receipt)
	}
}

// Codex 0.155's pane gives the send loop no reliable busy edge, so without a
// transcript signal every send ends "delivered, confirmation unknown" and a
// structured --json --wait send can never carry an accepted-turn receipt. A
// new turn in the exact rollout past the acceptance fence is the submission.
func TestCodexTurnAdvancedPastFence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	const thread = "01a0cc41-3ddb-7170-98bc-27b021e69141"
	path := filepath.Join(home, "sessions", "2026", "09", "23", "rollout-2026-09-23T05-13-42-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	first := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"01a0cc41-a48e-7cd2-be47-03ad5253712d"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"01a0cc41-a48e-7cd2-be47-03ad5253712d","last_agent_message":"pong"}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	inst := &session.Instance{ID: "turn-advance", Tool: "codex", CodexSessionID: thread}
	fence := captureCodexAcceptanceFence(inst)
	if !fence.available {
		t.Fatal("fence unavailable")
	}
	if codexTurnAdvancedPastFence(inst, fence) {
		t.Fatal("the fence's own turn is not a new submission")
	}
	if codexTurnAdvancedPastFence(inst, codexAcceptanceFence{}) {
		t.Fatal("an unavailable fence proves nothing")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.WriteString(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"01a0cc45-7448-7191-b5f9-582a363e8392"}}` + "\n")
	if cerr := f.Close(); werr != nil || cerr != nil {
		t.Fatalf("append turn: %v %v", werr, cerr)
	}
	if !codexTurnAdvancedPastFence(inst, fence) {
		t.Fatal("a new rollout turn past the fence must confirm submission")
	}
}

// The Codex arrival loop must take the rollout's turn advance as submission,
// like the Claude loop does with its transcript. Same frames as the #1793
// "delivered, confirmation unknown" case, plus a turn that starts.
func TestCodexArrivalLoopTakesTurnAdvanceAsSubmission(t *testing.T) {
	msg := "Reply with exactly: json-pong3"
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting"},
		panes:    []string{"› \n", "› " + msg + "\n› \n"},
	}
	calls := 0
	delivery, err := sendWithRetryTarget(mock, msg, true, sendRetryOptions{
		maxRetries: 4, checkDelay: 0, tool: "codex",
		turnAdvanced: func() bool { calls++; return calls >= 2 },
	})
	if err != nil || delivery != deliverySubmitted {
		t.Fatalf("delivery = %q, %v; want %q once the rollout turn advanced", delivery, err, deliverySubmitted)
	}
}

// Prepared before TestMain isolates HOME/XDG. The immutable native bytes are
// copied into each test's owned bin/codex, retaining its real executable identity.
var codexFixtureBinary []byte

func TestPrebuiltCLIRunsWithoutNativeFixtureToolchain(t *testing.T) {
	const childKey = "AGENTDECK_NATIVE_FIXTURE_CONTROL"
	if mode := os.Getenv(childKey); mode != "" {
		if mode == "required" {
			root := t.TempDir()
			codexFixtureCommand(t, filepath.Join(root, "codex"), filepath.Join(root, "lock"), filepath.Join(root, "pid"), "")
			t.Fatal("missing native fixture was admitted")
		}
		if mode != "unrelated" {
			t.Fatal("invalid controlled child mode")
		}
		fmt.Println("prebuilt CLI unrelated case reached")
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"unrelated", "required"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, self, "-test.run=^TestPrebuiltCLIRunsWithoutNativeFixtureToolchain$", "-test.v")
			child.WaitDelay = time.Second
			child.Env = append(os.Environ(), childKey+"="+mode, "PATH="+t.TempDir(), "AGENTDECK_TEST_CLI_BIN="+channelsCLIBinary(t))
			output, runErr := child.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatal("controlled child exceeded its deadline")
			}
			if mode == "unrelated" {
				if runErr != nil || !strings.Contains(string(output), "prebuilt CLI unrelated case reached") {
					t.Fatalf("unrelated prebuilt CLI test was blocked by native fixture preparation: %v\n%s", runErr, output)
				}
			} else if runErr == nil || !strings.Contains(string(output), "native Codex fixture was not prepared") {
				t.Fatalf("native ownership test did not refuse its missing fixture: %v\n%s", runErr, output)
			}
		})
	}
}

func prepareCodexFixtureBinary() (err error) {
	dir, err := os.MkdirTemp("", "agent-deck-codex-fixture-*")
	if err != nil {
		return fmt.Errorf("create native fixture directory: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(dir); cleanupErr != nil && err == nil {
			err = fmt.Errorf("remove native fixture directory: %w", cleanupErr)
		}
	}()
	path := filepath.Join(dir, "codex")
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", path, "./testdata/codex-owner")
	build.WaitDelay = 5 * time.Second
	if out, buildErr := build.CombinedOutput(); buildErr != nil {
		return fmt.Errorf("build native fixture: %w\n%s", buildErr, out)
	}
	codexFixtureBinary, err = os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read native fixture: %w", err)
	}
	if len(codexFixtureBinary) == 0 {
		return fmt.Errorf("native fixture executable is empty")
	}
	return nil
}

// codexFixtureCommand uses a purpose-built native executable under the owned
// Codex basename. System utilities may dispatch by argv[0] and cannot safely
// be renamed. This helper neither launches Codex nor grants shell ownership.
func codexFixtureCommand(t *testing.T, executable, lock, pidFile, rollout string) string {
	t.Helper()
	if len(codexFixtureBinary) == 0 {
		t.Fatal("native Codex fixture was not prepared before HOME isolation")
	}
	if err := os.WriteFile(executable, codexFixtureBinary, 0o700); err != nil {
		t.Fatal(err)
	}
	// Open the same owned descriptors before publishing the PID. exec keeps
	// that PID and the descriptors, so readiness must observe the real binary.
	script := `exec 9>>"$1" || exit 1
if [ -n "$4" ]; then exec 8<"$4" || exit 1; fi
printf '%s\n' "$$" > "$2" || exit 1
exec "$3" 300`
	args := []string{"/bin/sh", "-c", script, "codex-fixture", lock, pidFile, executable, rollout}
	for i, arg := range args {
		args[i] = "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
	}
	return "exec " + strings.Join(args, " ")
}

// assertCodexFixtureProcess binds the recorded PID to the executable identity
// used by the production classifier. The existing live-thread assertion proves
// descriptor admission on both Linux and macOS; /proc adds exact FD9 custody.
func assertCodexFixtureProcess(t *testing.T, pidFile, wantArgv0, lock string) {
	t.Helper()
	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read synthetic process witness: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid synthetic process witness: %v", err)
	}
	if runtime.GOOS != "linux" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		comm, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
		got := strings.TrimSpace(string(comm))
		if err != nil || (got != wantArgv0 && got != filepath.Base(wantArgv0)) {
			t.Fatalf("synthetic process executable identity mismatch: readError=%t matches=%t", err != nil, got == wantArgv0 || got == filepath.Base(wantArgv0))
		}
		return
	}
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	rawArgv, err := os.ReadFile(filepath.Join(proc, "cmdline"))
	if err != nil {
		t.Fatalf("read synthetic process argv: %v", err)
	}
	argv := strings.Split(strings.TrimRight(string(rawArgv), "\x00"), "\x00")
	if len(argv) == 0 || argv[0] != wantArgv0 {
		t.Fatalf("synthetic process argv[0] = %q, want %q", argv[0], wantArgv0)
	}
	actual, actualErr := os.Stat(filepath.Join(proc, "exe"))
	wanted, wantedErr := os.Stat(wantArgv0)
	if actualErr != nil || wantedErr != nil || !os.SameFile(actual, wanted) {
		t.Fatal("synthetic process must execute the expected native file, not only spoof argv[0]")
	}
	held, heldErr := os.Stat(filepath.Join(proc, "fd", "9"))
	wantedLock, lockErr := os.Stat(lock)
	if heldErr != nil || lockErr != nil || !os.SameFile(held, wantedLock) {
		t.Fatalf("synthetic process must hold its own writer lock: fdError=%v lockError=%v", heldErr, lockErr)
	}
}

// Retain the old script model as a negative: a shell holding a Codex writer lock
// does not become a Codex owner because its filename or arguments mention Codex.
func TestCodexShellNamedFixtureDoesNotOwnWriterLock(t *testing.T) {
	for _, name := range []string{"ordinary", "space and ' quote"} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), name)
			home := filepath.Join(root, "codex")
			t.Setenv("CODEX_HOME", home)
			project := filepath.Join(root, "project")
			for _, dir := range []string{project, filepath.Join(home, "thread-writer-locks"), filepath.Join(root, "bin"), filepath.Join(root, "native")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			const thread = "01a0cc56-3416-7531-9a25-c53c0d193753"
			const ownedThread = "01a0cc56-3416-7531-9a25-c53c0d193754"
			lock := filepath.Join(home, "thread-writer-locks", thread+".lock")
			ownedLock := filepath.Join(home, "thread-writer-locks", ownedThread+".lock")
			pidFile := filepath.Join(root, "fixture.pid")
			ownedPIDFile := filepath.Join(root, "owner.pid")
			fakeCodex := filepath.Join(root, "bin", "codex")
			ownedCodex := filepath.Join(root, "native", "codex")
			if len(codexFixtureBinary) == 0 {
				t.Fatal("native Codex fixture was not prepared")
			}
			if err := os.WriteFile(ownedCodex, codexFixtureBinary, 0o700); err != nil {
				t.Fatal(err)
			}
			// The shell and one known native owner remain in the same pane's
			// process tree. A builtin wait introduces no short-lived children.
			script := `#!/bin/sh
exec 9>>"$1" || exit 1
"$3" 300 9>>"$4" &
owner_pid=$!
printf '%s\n' "$owner_pid" > "$5" || exit 1
printf '%s\n' "$$" > "$2" || exit 1
wait "$owner_pid"
`
			if err := os.WriteFile(fakeCodex, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			inst := session.NewInstanceWithTool("shell-is-not-codex", project, "codex")
			inst.Status = session.StatusWaiting
			tmuxSess := inst.GetTmuxSession()
			if tmuxSess == nil {
				t.Fatal("missing tmux session")
			}
			args := []string{fakeCodex, lock, pidFile, ownedCodex, ownedLock, ownedPIDFile}
			for i, arg := range args {
				args[i] = "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
			}
			if err := tmuxSess.Start(strings.Join(args, " ")); err != nil {
				t.Fatalf("start non-Codex shell pane: %v", err)
			}
			t.Cleanup(func() { _ = tmuxSess.Kill() })
			witnessReady := func(path string) bool {
				raw, err := os.ReadFile(path)
				if err != nil {
					return false
				}
				pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
				return err == nil && pid > 1
			}
			deadline := time.Now().Add(10 * time.Second)
			for !witnessReady(pidFile) || !witnessReady(ownedPIDFile) || inst.LiveCodexThreadID() != ownedThread {
				if time.Now().After(deadline) {
					t.Fatal("mixed process witnesses or complete native-owner scan did not become ready")
				}
				time.Sleep(100 * time.Millisecond)
			}
			assertCodexFixtureProcess(t, pidFile, "/bin/sh", lock)
			assertCodexFixtureProcess(t, ownedPIDFile, ownedCodex, ownedLock)
			if got := inst.LiveCodexThreadID(); got != ownedThread {
				t.Fatalf("complete scan must reject the shell lock and retain only the native owner's lock: got %q, want %q", got, ownedThread)
			}
		})
	}
}
