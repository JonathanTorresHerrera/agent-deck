package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
)

// The account check after a spawn with the real probe: a real tmux pane, its
// real process tree and /proc, and nothing replaced. The stand-in claude is a
// wrapper that sets CLAUDE_CONFIG_DIR to the personal account's dir, as a
// wrapper between agent-deck and Claude can, and then runs a copy of the shell
// binary named claude. The process the probe finds is that copy: its argv[0]
// is claude, as Claude's own is, and it got the dir the wrapper set. The copy
// shows Claude's input box and logs every key it is sent.

// realProbeFixture installs that stand-in for an unstarted session on the work
// account (processAccountSpawnFixture). It returns the session, both dirs, the
// copy and its key log.
func realProbeFixture(t *testing.T) (inst *Instance, work, personal, claudeBin, keyLog string) {
	t.Helper()
	if !procFSReadable() {
		t.Skip("the probe reads /proc")
	}
	shell, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Skipf("no shell binary to copy: %v", err)
	}
	inst, work, personal = processAccountSpawnFixture(t, "")
	data, err := os.ReadFile(shell)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	claudeBin = filepath.Join(dir, "claude")
	if err := os.WriteFile(claudeBin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(claudeBin, "-c", "exit 0").Run(); err != nil {
		t.Skipf("cannot run a binary from %s: %v", dir, err)
	}
	var lines string
	lines, keyLog = inputBoxKeyLog(t, dir)
	screen := filepath.Join(dir, "screen.sh")
	if err := os.WriteFile(screen, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	// In place of the fixture's empty stand-in in ~/.local/bin.
	wrapper := "#!/bin/sh\nexport CLAUDE_CONFIG_DIR=" + shellQuoteForTest(personal) +
		"\nexec " + shellQuoteForTest(claudeBin) + " " + shellQuoteForTest(screen) + "\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".local", "bin", "claude"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	return inst, work, personal, claudeBin, keyLog
}

// requireRealProbeMismatch checks the verdict kept on the session: a definite
// mismatch, found in the copy, on the dir the wrapper set.
func requireRealProbeMismatch(t *testing.T, inst *Instance, personal, claudeBin string) {
	t.Helper()
	v := inst.ProcessAccount()
	if v == nil || !v.Mismatch() || v.EffectiveConfigDir != personal || v.EffectiveSource != ProcessAccountEffectiveFromEnv {
		t.Fatalf("ProcessAccount() = %+v; want a mismatch on %s, from the process's environment", v, personal)
	}
	want, err := filepath.EvalSymlinks(claudeBin)
	if err != nil {
		t.Fatal(err)
	}
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", v.PID)); err != nil || exe != want {
		t.Fatalf("the verdict names process %d, which runs %q (%v); want the copy %s", v.PID, exe, err, want)
	}
}

// After Start the real probe finds the copy in the new pane and reads the dir
// the wrapper set: the mismatch is kept on the session, Start itself succeeds,
// and the process keeps running.
func TestProcessAccountRealProbe_StartKeepsTheMismatch(t *testing.T) {
	inst, work, personal, claudeBin, _ := realProbeFixture(t)

	if err := inst.Start(); err != nil {
		t.Fatalf("Start = %v; a mismatch must not fail the start itself", err)
	}
	requireRealProbeMismatch(t, inst, personal, claudeBin)
	requireProcessAccountMismatch(t, inst.ProcessAccountMismatch(), inst, work, personal)
	requireStableLivePane(t, inst, time.Second)
}

// StartWithMessage types nothing into a session the real probe finds on
// another account, and returns the mismatch. The pane is one agent-deck types
// into: the control at the end, sent the way the message would have been,
// gets there.
func TestProcessAccountRealProbe_StartWithMessageTypesNothing(t *testing.T) {
	const marker = "pm-real-probe-message-5c1d"
	inst, work, personal, claudeBin, keyLog := realProbeFixture(t)

	err := inst.StartWithMessage(marker)

	if typed := readKeyLog(t, keyLog); strings.Contains(typed, marker) {
		t.Errorf("the message was typed into the session: %q", typed)
	}
	requireProcessAccountMismatch(t, err, inst, work, personal)
	requireRealProbeMismatch(t, inst, personal, claudeBin)
	requireStableLivePane(t, inst, time.Second)

	pane := inst.GetTmuxSession()
	if err := send.WaitForAgentReady(pane, inst.Tool, 20*time.Second, send.PromptGates{ClaudeComposer: true}); err != nil {
		t.Fatalf("the stand-in never looked ready for a message (%v), so nothing above shows a message held back", err)
	}
	if err := pane.SendKeysAndEnter("control"); err != nil {
		t.Fatalf("SendKeysAndEnter: %v", err)
	}
	assertKeysArrive(t, func() string { data, _ := os.ReadFile(keyLog); return string(data) }, "control\r")
}
