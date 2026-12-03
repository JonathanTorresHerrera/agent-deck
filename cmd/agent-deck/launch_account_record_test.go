package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01. The deck daemon's environment carried
// CLAUDE_CONFIG_DIR for the Aida2 seat; an override launch named no account,
// so the row was written with account "" while Claude ran (and wrote its
// transcript) under Aida2. Every later reader — the rotator, the TUI, the
// switch preflight — resolved the blank for itself and landed on claude-2.
//
// launchAccountFixture reproduces that host: global [claude].config_dir is
// claude-2, both seats are configured, and a fake tmux on PATH means nothing
// is ever spawned (the persisted row is what is under test).
func launchAccountFixture(t *testing.T) (home, aida2 string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	aida2 = filepath.Join(home, "accounts", "Aida2")
	claude2 := filepath.Join(home, "accounts", "claude-2")
	configDir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("[claude]\nconfig_dir = %q\n\n[profiles.Aida2.claude]\nconfig_dir = %q\n\n[profiles.claude-2.claude]\nconfig_dir = %q\n", claude2, aida2, claude2)
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	// has-session fails (no session is alive) until a test marks the launched
	// sessions alive with markLaunchedSessionsAlive.
	fakeTmux := fmt.Sprintf("#!/bin/sh\ncase \" $* \" in\n  *' has-session '*) [ -f %q ] && exit 0; exit 1 ;;\nesac\nexit 0\n",
		filepath.Join(home, ".fake-tmux-alive"))
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	// Belt and braces: a claude that does nothing, ahead of any real one.
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return home, aida2
}

// markLaunchedSessionsAlive makes the fixture's tmux answer has-session for
// every session, as a real tmux does after a launch that got as far as Start().
func markLaunchedSessionsAlive(t *testing.T, home string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, ".fake-tmux-alive"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func launchedSessions(t *testing.T) []*session.Instance {
	t.Helper()
	storage, err := session.NewStorageWithProfile("ch_support_test")
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer func() { _ = storage.Close() }()
	sessions, err := storage.Load()
	if err != nil {
		t.Fatalf("load sessions: %v", err)
	}
	return sessions
}

func launchJSON(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("launch JSON: %v\n%s", err, stdout)
	}
	return out
}

func TestLaunchStampsTheResolvedAccountWhenNoneIsNamed(t *testing.T) {
	home, aida2 := launchAccountFixture(t)
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runAgentDeckEnv(t, home, "", []string{"CLAUDE_CONFIG_DIR=" + aida2},
		"launch", project, "-t", "account stamp", "-c", "claude", "--no-parent", "--no-wait", "--json")
	if code != 0 {
		t.Fatalf("launch exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	out := launchJSON(t, stdout)
	if out["account"] != "Aida2" || out["account_source"] != "resolved:env" {
		t.Fatalf("launch JSON account=%v account_source=%v, want Aida2 via resolved:env", out["account"], out["account_source"])
	}
	sessions := launchedSessions(t)
	if len(sessions) != 1 || sessions[0].Account != "Aida2" {
		t.Fatalf("persisted rows %d, account %q; want one row stamped Aida2", len(sessions), firstAccount(sessions))
	}
}

func TestAddStampsTheResolvedAccountWhenNoneIsNamed(t *testing.T) {
	home, aida2 := launchAccountFixture(t)
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runAgentDeckEnv(t, home, "", []string{"CLAUDE_CONFIG_DIR=" + aida2},
		"add", project, "-t", "account stamp add", "-c", "claude", "--no-parent", "--json")
	if code != 0 {
		t.Fatalf("add exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if out := launchJSON(t, stdout); out["account"] != "Aida2" {
		t.Fatalf("add JSON account=%v, want Aida2", out["account"])
	}
	sessions := launchedSessions(t)
	if len(sessions) != 1 || sessions[0].Account != "Aida2" {
		t.Fatalf("persisted rows %d, account %q; want one row stamped Aida2", len(sessions), firstAccount(sessions))
	}
}

// A retry after a timed-out launch must return the session the first call
// created — with its account — instead of creating a twin.
func TestLaunchIdempotencyKeyReturnsTheOneSessionWithItsAccount(t *testing.T) {
	home, aida2 := launchAccountFixture(t)
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"CLAUDE_CONFIG_DIR=" + aida2}
	args := []string{"launch", project, "-t", "idempotent launch", "-c", "claude", "--no-parent", "--no-wait", "--json", "--idempotency-key", "wo-test-launch-1"}

	firstOut, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
	if code != 0 {
		t.Fatalf("first launch exit %d\nstdout: %s\nstderr: %s", code, firstOut, stderr)
	}
	first := launchJSON(t, firstOut)
	if first["replayed"] == true {
		t.Fatalf("first launch reported a replay: %v", first)
	}
	markLaunchedSessionsAlive(t, home)

	secondOut, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
	if code != 0 {
		t.Fatalf("retry exit %d\nstdout: %s\nstderr: %s", code, secondOut, stderr)
	}
	second := launchJSON(t, secondOut)
	if second["id"] != first["id"] || second["replayed"] != true || second["account"] != "Aida2" || second["idempotency_key"] != "wo-test-launch-1" {
		t.Fatalf("retry = %v; want the first session %v replayed with account Aida2", second, first["id"])
	}
	sessions := launchedSessions(t)
	if len(sessions) != 1 || sessions[0].LaunchIdempotencyKey != "wo-test-launch-1" || sessions[0].Account != "Aida2" {
		t.Fatalf("rows %d (key %q, account %q); want exactly one keyed Aida2 row", len(sessions), firstKey(sessions), firstAccount(sessions))
	}

	// The same key for a different launch is a caller error, never a second row.
	other := filepath.Join(home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	otherOut, otherErr, code := runAgentDeckEnv(t, home, "", env,
		"launch", other, "-t", "idempotent launch", "-c", "claude", "--no-parent", "--no-wait", "--json", "--idempotency-key", "wo-test-launch-1")
	if code == 0 || !strings.Contains(otherOut+otherErr, "idempotency key") {
		t.Fatalf("reused key for another path: exit %d\nstdout: %s\nstderr: %s", code, otherOut, otherErr)
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Fatalf("rows after a refused reuse = %d, want 1", n)
	}
}

// Review finding: the replay compared the retry against MUTABLE row fields.
// A row whose path moved after creation (the transcript record following the
// session into a worktree, a multi-repo rewrite, a branch prefix) answered the
// identical retry with "use a new key" — the advice that creates the twin.
// The retry is matched against what the first call ASKED for.
func TestLaunchIdempotencyKeyReplaysAfterTheRecordMoved(t *testing.T) {
	home, aida2 := launchAccountFixture(t)
	project := filepath.Join(home, "proj")
	moved := filepath.Join(home, "proj-wt-feature")
	for _, d := range []string{project, moved} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"CLAUDE_CONFIG_DIR=" + aida2}
	args := []string{"launch", project, "-t", "moved launch", "-c", "claude", "--no-parent", "--no-wait", "--json", "--idempotency-key", "wo-moved-1"}
	firstOut, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
	if code != 0 {
		t.Fatalf("first launch exit %d\nstdout: %s\nstderr: %s", code, firstOut, stderr)
	}
	first := launchJSON(t, firstOut)

	storage, err := session.NewStorageWithProfile("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := storage.Load()
	if err != nil || len(rows) != 1 {
		t.Fatalf("load: %v (%d rows)", err, len(rows))
	}
	rows[0].ProjectPath = moved
	if err := storage.SaveWithGroups(rows, nil); err != nil {
		t.Fatal(err)
	}
	_ = storage.Close()
	markLaunchedSessionsAlive(t, home)

	secondOut, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
	if code != 0 {
		t.Fatalf("retry after the record moved: exit %d\nstdout: %s\nstderr: %s", code, secondOut, stderr)
	}
	second := launchJSON(t, secondOut)
	if second["id"] != first["id"] || second["replayed"] != true {
		t.Fatalf("retry = %v; want the first session %v replayed", second, first["id"])
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Fatalf("rows = %d, want 1 (no twin)", n)
	}
}

// Review finding (MCP #61, Major 1): the keyed row is inserted before Start().
// A launch that dies in between (Start() fails, or the caller's 60 s timeout
// kills it) leaves a row with no tmux session. Answering its retry with that
// row as a success would have the caller type its brief into nothing; before
// the key existed the retry got an honest "already exists" error.
func TestLaunchIdempotencyKeyRefusesASessionThatIsNotRunning(t *testing.T) {
	home, aida2 := launchAccountFixture(t)
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"CLAUDE_CONFIG_DIR=" + aida2}
	args := []string{"launch", project, "-t", "never started", "-c", "claude", "--no-parent", "--no-wait", "--json", "--idempotency-key", "wo-dead-1"}
	firstOut, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
	if code != 0 {
		t.Fatalf("first launch exit %d\nstdout: %s\nstderr: %s", code, firstOut, stderr)
	}
	id, _ := launchJSON(t, firstOut)["id"].(string)

	// The fixture's tmux has no session for it: the launch did not survive.
	retryOut, retryErr, code := runAgentDeckEnv(t, home, "", env, args...)
	if code == 0 {
		t.Fatalf("the retry for a session with no tmux session was answered as a success:\n%s", retryOut)
	}
	msg := retryOut + retryErr
	for _, want := range []string{"idempotency key wo-dead-1", id, "not running", "agent-deck session start " + id} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal must contain %q:\n%s", want, msg)
		}
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Fatalf("rows = %d, want 1 (no twin)", n)
	}
}

// CodeRabbit on #31 (Major): the request fingerprint left out the initial
// message, the startup query and --resume-session, so a keyed retry asking for
// a different message replayed the first session as a success and the new
// message was never sent. Those now refuse like any other changed request.
// --account and --model stay out on purpose: agent-deck-mcp's retry asks Jev
// again and can get another seat or model; refusing it would push the caller
// to a new key, which is the twin this key exists to prevent. The replay
// reports the account the row really runs under.
func TestLaunchIdempotencyKeyComparesTheRequestButNotTheSeat(t *testing.T) {
	home, aida2 := launchAccountFixture(t)
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"CLAUDE_CONFIG_DIR=" + aida2}
	keyed := func(extra ...string) []string {
		return append([]string{"launch", project, "-t", "keyed message", "-c", "claude", "--no-parent", "--no-wait", "--json", "--idempotency-key", "wo-msg-1"}, extra...)
	}
	firstOut, stderr, code := runAgentDeckEnv(t, home, "", env, keyed("--startup-query", "review the diff")...)
	if code != 0 {
		t.Fatalf("first launch exit %d\nstdout: %s\nstderr: %s", code, firstOut, stderr)
	}
	first := launchJSON(t, firstOut)
	markLaunchedSessionsAlive(t, home)

	changedOut, changedErr, code := runAgentDeckEnv(t, home, "", env, keyed("--startup-query", "delete generated files")...)
	if code == 0 || !strings.Contains(changedOut+changedErr, "idempotency key wo-msg-1") {
		t.Fatalf("a retry asking for another startup query was not refused: exit %d\nstdout: %s\nstderr: %s", code, changedOut, changedErr)
	}

	seatOut, seatErr, code := runAgentDeckEnv(t, home, "", env, keyed("--startup-query", "review the diff", "--account", "claude-2")...)
	if code != 0 {
		t.Fatalf("a retry that only names another seat must replay: exit %d\nstdout: %s\nstderr: %s", code, seatOut, seatErr)
	}
	again := launchJSON(t, seatOut)
	if again["id"] != first["id"] || again["replayed"] != true || again["account"] != "Aida2" {
		t.Fatalf("retry = %v; want the first session %v replayed with the account it runs under (Aida2)", again, first["id"])
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Fatalf("rows = %d, want 1 (no twin)", n)
	}
}

func TestLaunchIdempotencyKeyIsValidated(t *testing.T) {
	home, _ := launchAccountFixture(t)
	stdout, stderr, code := runAgentDeckEnv(t, home, "", nil,
		"launch", home, "-c", "shell", "--no-parent", "--no-wait", "--json", "--idempotency-key", "bad key with spaces")
	if code == 0 || !strings.Contains(stdout+stderr, "idempotency key") {
		t.Fatalf("invalid key accepted: exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if n := len(launchedSessions(t)); n != 0 {
		t.Fatalf("rows after an invalid key = %d, want 0", n)
	}
}

// savedKeyedLaunch saves the row that a keyed launch with a message leaves
// behind, with its session alive, and returns the arguments of its retry.
func savedKeyedLaunch(t *testing.T) (home string, inst *session.Instance, retry []string) {
	t.Helper()
	home, _ = launchAccountFixture(t)
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	inst = session.NewInstanceWithTool("refused launch", project, "claude")
	inst.Status = session.StatusRunning
	inst.LaunchIdempotencyKey = "refused-launch-1"
	inst.ClaudeSessionID = "91fd7978-1a2b-3c4d-5e6f-7a8b9c0d1e2f"
	storage, err := session.NewStorageWithProfile("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storage.Close() }()
	if err := storage.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	markLaunchedSessionsAlive(t, home)
	return home, inst, []string{"launch", project, "-t", "refused launch", "-c", "claude", "--no-parent", "--no-wait",
		"-m", "run the tests", "--idempotency-key", "refused-launch-1"}
}

// recordMessageNotSent writes what a launch that Claude's folder-trust prompt
// refused records in its row. It writes the stored key and value directly:
// rows saved by one version are read by the next.
func recordMessageNotSent(t *testing.T, id string) {
	t.Helper()
	storage, err := session.NewStorageWithProfile("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storage.Close() }()
	if err := storage.GetDB().WriteToolDataExtra(id, "launch_message_status", json.RawMessage(`"not_sent"`)); err != nil {
		t.Fatal(err)
	}
}

// A launch that Claude's folder-trust prompt refused keeps its session, says
// "started, message not sent" and exits 1. agent-deck-mcp retries launches with
// the same key, and that retry reported the launch as done, so the caller took
// the message as delivered. It must fail as the launch did, still naming the
// session, and must not point to a new key: that launches a twin.
func TestLaunchIdempotencyKeyReplayOfARefusedLaunchFails(t *testing.T) {
	home, inst, retry := savedKeyedLaunch(t)
	recordMessageNotSent(t, inst.ID)

	stdout, stderr, code := runAgentDeckEnv(t, home, "", nil, append(retry, "--json")...)
	if code != 1 {
		t.Fatalf("retry exit %d, want 1 like the refused launch\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	got := launchJSON(t, stdout)
	if got["success"] != false || got["replayed"] != true || got["code"] != ErrCodeDeliveryFailed ||
		got["started"] != true || got["message_sent"] != false {
		t.Errorf("retry = %v; want a failed replay with code %s, started true and message_sent false", got, ErrCodeDeliveryFailed)
	}
	if got["session_id"] != inst.ID || got["claude_session_id"] != inst.ClaudeSessionID {
		t.Errorf("retry names session %v (Claude session %v), want %s (%s)", got["session_id"], got["claude_session_id"], inst.ID, inst.ClaudeSessionID)
	}
	text, _ := got["error"].(string)
	for _, want := range []string{"started, message not sent", "folder-trust prompt"} {
		if !strings.Contains(text, want) {
			t.Errorf("error %q does not say %q", text, want)
		}
	}
	if strings.Contains(text, "key") {
		t.Errorf("error %q mentions the key, which could lead to a second launch", text)
	}

	_, stderr, code = runAgentDeckEnv(t, home, "", nil, retry...)
	if code != 1 || !strings.Contains(stderr, "started, message not sent") {
		t.Errorf("text retry: exit %d, stderr %q; want 1 and \"started, message not sent\"", code, stderr)
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Errorf("rows = %d, want 1 (no twin)", n)
	}
}

// Keyed launches made before that record existed have none, and neither does
// a launch whose message was sent. Their retries still replay as a success.
func TestLaunchIdempotencyKeyReplayWithoutARecordStillSucceeds(t *testing.T) {
	home, inst, retry := savedKeyedLaunch(t)
	stdout, stderr, code := runAgentDeckEnv(t, home, "", nil, append(retry, "--json")...)
	if code != 0 {
		t.Fatalf("retry exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if got := launchJSON(t, stdout); got["success"] != true || got["replayed"] != true || got["session_id"] != inst.ID {
		t.Errorf("retry = %v, want a successful replay of %s", got, inst.ID)
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Errorf("rows = %d, want 1 (no twin)", n)
	}
}

// keyedStopGateEnv names the folder that TestKeyedLaunchStopHelperProcess
// signals and waits on. keyedStopArgsEnv carries its launch arguments, joined
// by \x1f.
const (
	keyedStopGateEnv = "AGENT_DECK_KEYED_STOP_GATE"
	keyedStopArgsEnv = "AGENT_DECK_KEYED_STOP_ARGS"
)

// A launch whose message was stopped still waits for Claude's session ID and
// saves its session again before it exits, and agent-deck-mcp can retry in
// that time. The retry must fail as the launch will, not replay it as done.
func TestLaunchIdempotencyKeyRetryBeforeARefusedLaunchEnds(t *testing.T) {
	home, _ := launchAccountFixture(t)
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"launch", project, "-t", "refused early", "-c", "claude", "--no-parent",
		"-m", "run the tests", "--json", "--idempotency-key", "refused-early-1"}

	gate := t.TempDir()
	stopped, release := filepath.Join(gate, "stopped"), filepath.Join(gate, "release")
	// A file, not a buffer: it can be read while the launch still runs.
	firstOut, err := os.Create(filepath.Join(gate, "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = firstOut.Close() }()
	output := func() string {
		out, _ := os.ReadFile(firstOut.Name())
		return string(out)
	}
	first := exec.Command(os.Args[0], "-test.run=^TestKeyedLaunchStopHelperProcess$")
	first.Env = append(agentDeckTestEnv(home, nil),
		// TestMain keeps this HOME and XDG instead of making new ones.
		"AGENT_DECK_TASK6_HELPER_PROCESS=1",
		keyedStopGateEnv+"="+gate,
		keyedStopArgsEnv+"="+strings.Join(args[1:], "\x1f"))
	first.Stdout, first.Stderr = firstOut, firstOut
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = first.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0o600)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			_ = first.Process.Kill()
			<-exited
		}
	})

	deadline := time.After(60 * time.Second)
	for {
		if _, err := os.Stat(stopped); err == nil {
			break
		}
		select {
		case <-exited:
			t.Fatalf("the first launch ended before its message was stopped:\n%s", output())
		case <-deadline:
			t.Fatalf("the first launch never stopped its message:\n%s", output())
		case <-time.After(20 * time.Millisecond):
		}
	}

	markLaunchedSessionsAlive(t, home)
	stdout, stderr, code := runAgentDeckEnv(t, home, "", nil, args...)
	if code != 1 {
		t.Fatalf("a retry while the refused launch finishes: exit %d, want 1\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if got := launchJSON(t, stdout); got["success"] != false || got["replayed"] != true ||
		got["code"] != ErrCodeDeliveryFailed || got["message_sent"] != false {
		t.Errorf("retry = %v; want a failed replay with code %s and message_sent false", got, ErrCodeDeliveryFailed)
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(30 * time.Second):
		t.Fatalf("the first launch did not end:\n%s", output())
	}
	if code := first.ProcessState.ExitCode(); code != 1 {
		t.Errorf("the first launch: exit %d, want 1 (started, message not sent):\n%s", code, output())
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Errorf("rows = %d, want 1 (no twin)", n)
	}
}

// TestKeyedLaunchStopHelperProcess is the first launch of
// TestLaunchIdempotencyKeyRetryBeforeARefusedLaunchEnds, in its own process
// because a refused launch ends with os.Exit. Its message is stopped the way
// Claude's folder-trust prompt stops it, and it waits there until the test
// has retried.
func TestKeyedLaunchStopHelperProcess(t *testing.T) {
	gate := os.Getenv(keyedStopGateEnv)
	if gate == "" {
		return
	}
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	launchStartWithMessage = func(inst *session.Instance, _ string) error {
		if err := inst.Start(); err != nil {
			return err
		}
		return tmux.ErrClaudeTrustPrompt
	}
	afterLaunchMessageStopped = func() {
		if err := os.WriteFile(filepath.Join(gate, "stopped"), nil, 0o600); err != nil {
			return
		}
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(gate, "release")); err == nil {
				return
			}
		}
	}
	handleLaunch("ch_support_test", strings.Split(os.Getenv(keyedStopArgsEnv), "\x1f"))
}

func firstAccount(sessions []*session.Instance) string {
	if len(sessions) == 0 {
		return ""
	}
	return sessions[0].Account
}

func firstKey(sessions []*session.Instance) string {
	if len(sessions) == 0 {
		return ""
	}
	return sessions[0].LaunchIdempotencyKey
}
