package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The account check after a spawn with the real probe: a real tmux pane, its
// real process tree and /proc, and nothing replaced. The stand-in claude is a
// wrapper that sets CLAUDE_CONFIG_DIR to the personal account's dir, as a
// wrapper between agent-deck and Claude can, and then runs a copy of the shell
// binary named claude. The process the probe finds is that copy: its argv[0]
// is claude, as Claude's own is, and it got the dir the wrapper set. The copy
// shows Claude's input box and logs every key it is sent.

// copyShellAsClaude copies the shell binary to dir/claude and returns its path.
// It skips the test where there is no shell to copy or dir runs no binary.
func copyShellAsClaude(t *testing.T, dir string) string {
	t.Helper()
	shell, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Skipf("no shell binary to copy: %v", err)
	}
	data, err := os.ReadFile(shell)
	if err != nil {
		t.Fatal(err)
	}
	claudeBin := filepath.Join(dir, "claude")
	if err := os.WriteFile(claudeBin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(claudeBin, "-c", "exit 0").Run(); err != nil {
		t.Skipf("cannot run a binary from %s: %v", dir, err)
	}
	return claudeBin
}

// realProbeFixture installs that stand-in for an unstarted session on the work
// account (processAccountSpawnFixture). It returns the session, both dirs, the
// copy and its key log.
func realProbeFixture(t *testing.T) (inst *Instance, work, personal, claudeBin, keyLog string) {
	t.Helper()
	if !procFSReadable() {
		t.Skip("the probe reads /proc")
	}
	inst, work, personal = processAccountSpawnFixture(t, "")
	dir := t.TempDir()
	claudeBin = copyShellAsClaude(t, dir)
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

	if typed := readKeyLog(t, inst, keyLog); strings.Contains(typed, marker) {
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

// The probe reads the session's Claude pane alone: the first pane of its first
// window, the pane agent-deck types into. A Claude that a person starts in
// another window of the session, here on another account, is not the
// session's, even where it is nearer the top of the session's process tree.
func TestProcessAccountRealProbe_ReadsOnlyTheSessionsClaudePane(t *testing.T) {
	if !procFSReadable() {
		t.Skip("the probe reads /proc")
	}
	claudeBin := copyShellAsClaude(t, t.TempDir())
	// The session's own Claude runs one level down in its pane, on the dir
	// agent-deck launched it with.
	inst, work, personal := processAccountSpawnFixture(t, "#!/bin/sh\n"+shellQuoteForTest(claudeBin)+" -c 'sleep 60; :'\nexit 0\n")
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	if v := inst.ProcessAccount(); v == nil || !v.Known || !v.Match || v.EffectiveConfigDir != work {
		t.Fatalf("ProcessAccount() = %+v; want a match on %s", v, work)
	}

	// Another Claude, on personal, is a second window's own process.
	out, err := tmux.Exec(inst.TmuxSocketName, "new-window", "-d", "-P", "-F", "#{pane_pid}", "-t", inst.GetTmuxSession().Name+":",
		"env", "CLAUDE_CONFIG_DIR="+personal, claudeBin, "-c", "sleep 60; :").Output()
	if err != nil {
		t.Fatalf("tmux new-window: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("tmux new-window printed %q: %v", out, err)
	}
	want, err := filepath.EvalSymlinks(claudeBin)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		if exe == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the second window's process %d runs %q, not the copy", pid, exe)
		}
	}

	if v := ProbeProcessAccount(inst, processAccountSpawnWait); !v.Known || !v.Match || v.EffectiveConfigDir != work {
		t.Fatalf("ProbeProcessAccount() = %+v; want the session's own Claude, a match on %s, not the one on %s", v, work, personal)
	}
}
