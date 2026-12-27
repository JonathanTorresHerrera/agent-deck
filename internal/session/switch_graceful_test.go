package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type scriptedSwitchPane struct {
	frames     []string
	reads      int
	typed      []string
	exitKeys   int
	keys       []string
	forgot     bool
	captureErr error
	gone       bool // what ProbeExists answers, with probeErr
	probeErr   error
	probes     int
	pid        func() (int, error)           // what PanePID answers; 42 if nil
	age        func() (time.Duration, error) // what PaneProcessAge answers; an hour if nil
}

// Frames of a scriptedSwitchPane that are no screen: the tmux session is gone,
// it is still there with a pane whose process has ended, or its screen can't be
// read this time.
const (
	paneGoneFrame   = "<gone>"
	paneDeadFrame   = "<dead>"
	paneUnreadFrame = "<unread>"
)

func (p *scriptedSwitchPane) frame(i int) string {
	if len(p.frames) == 0 {
		return ""
	}
	return p.frames[max(0, min(i, len(p.frames)-1))]
}

func (p *scriptedSwitchPane) ProbePaneDead() (bool, error) {
	switch p.frame(p.reads) {
	case paneGoneFrame:
		return false, errors.New("can't find pane")
	case paneDeadFrame:
		return true, nil
	}
	return false, p.captureErr
}

func (p *scriptedSwitchPane) ProbeExists() (bool, error) {
	p.probes++
	return !p.gone && p.frame(p.reads-1) != paneGoneFrame, p.probeErr
}

func (p *scriptedSwitchPane) CapturePaneFresh() (string, error) {
	if p.captureErr != nil {
		return "", p.captureErr
	}
	frame := p.frame(p.reads)
	p.reads++
	switch frame {
	case paneGoneFrame:
		return "", errors.New("can't find pane")
	case paneUnreadFrame:
		return "", errors.New("busy")
	case paneDeadFrame:
		return claudeSwitchFrame("") + "Pane is dead (status 1)\n", nil
	}
	return frame, nil
}
func (p *scriptedSwitchPane) PanePID() (int, error) {
	if p.pid != nil {
		return p.pid()
	}
	return 42, nil
}
func (p *scriptedSwitchPane) PaneProcessAge() (time.Duration, error) {
	if p.age != nil {
		return p.age()
	}
	return time.Hour, nil
}
func (p *scriptedSwitchPane) SendClaudeExitKeys() error {
	p.exitKeys++
	return nil
}
func (p *scriptedSwitchPane) SendNamedKey(key string) error {
	p.keys = append(p.keys, key)
	return nil
}
func (p *scriptedSwitchPane) TypeCommandChecked(s string, check func(string) error, _ ...func(string) bool) error {
	if err := check(claudeSwitchFrame(s)); err != nil {
		return err
	}
	p.typed = append(p.typed, s)
	return nil
}
func (p *scriptedSwitchPane) ForgetCachedExistence() { p.forgot = true }

func claudeSwitchFrame(draft string) string {
	border := strings.Repeat("─", 40)
	return "prior output\n" + border + "\n❯ " + draft + "\n" + border + "\n"
}

func TestSwitchExitAliveTreatsZombieAsExited(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires /proc process state")
	}
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", cmd.Process.Pid))
		if err == nil && strings.Contains(string(status), "State:\tZ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child %d never became a zombie: %v", cmd.Process.Pid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if switchExitAlive(cmd.Process.Pid) {
		t.Fatal("zombie source must count as exited")
	}
}

func TestGracefulSwitchExitWaitsForIdleAndAgentExit(t *testing.T) {
	oldNow, oldSleep, oldAlive := switchExitNow, switchExitSleep, switchExitAlive
	defer func() { switchExitNow, switchExitSleep, switchExitAlive = oldNow, oldSleep, oldAlive }()
	now := time.Unix(100, 0)
	switchExitNow = func() time.Time { return now }
	switchExitSleep = func(d time.Duration) { now = now.Add(d) }
	probes := 0
	switchExitAlive = func(int) bool { probes++; return probes < 3 }
	pane := &scriptedSwitchPane{frames: []string{claudeSwitchFrame("unsent draft"), claudeSwitchFrame("")}}
	if err := gracefulSwitchExit(pane, "claude", nil); err != nil {
		t.Fatal(err)
	}
	if pane.reads != 5 || pane.exitKeys != 1 || len(pane.typed) != 0 || !pane.forgot {
		t.Fatalf("wrong switch exit sequence: %+v", pane)
	}
}

func claudeBackgroundExitFrame(selected int) string {
	lines := []string{
		"Background work is running",
		"The following will stop when you exit:",
		"scheduled task · Runs once in 1m",
		"1. Exit and stop tasks",
		"2. Move to background and exit",
		"3. Stay",
		"Enter to confirm · Esc to cancel",
	}
	lines[2+selected] = "> " + lines[2+selected]
	return strings.Join(lines, "\n")
}

func TestGracefulSwitchExitPreservesClaudeBackgroundTask(t *testing.T) {
	oldNow, oldSleep, oldAlive := switchExitNow, switchExitSleep, switchExitAlive
	defer func() { switchExitNow, switchExitSleep, switchExitAlive = oldNow, oldSleep, oldAlive }()
	now := time.Unix(100, 0)
	switchExitNow = func() time.Time { return now }
	switchExitSleep = func(d time.Duration) { now = now.Add(d) }
	probes := 0
	switchExitAlive = func(int) bool { probes++; return probes < 2 }

	for _, tc := range []struct {
		name   string
		frames []string
		keys   []string
		exits  int
	}{
		{"dialog already open", []string{claudeBackgroundExitFrame(1), claudeBackgroundExitFrame(1), claudeBackgroundExitFrame(2)}, []string{"Down", "Enter"}, 0},
		{"dialog after exit keys", []string{claudeSwitchFrame(""), claudeSwitchFrame(""), claudeBackgroundExitFrame(1), claudeBackgroundExitFrame(1), claudeBackgroundExitFrame(2)}, []string{"Down", "Enter"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probes = 0
			pane := &scriptedSwitchPane{frames: tc.frames}
			if err := gracefulSwitchExit(pane, "claude", nil); err != nil {
				t.Fatal(err)
			}
			if !pane.forgot || pane.exitKeys != tc.exits || strings.Join(pane.keys, ",") != strings.Join(tc.keys, ",") {
				t.Fatalf("wrong background exit sequence: %+v", pane)
			}
		})
	}
}

func TestGracefulSwitchExitRefusesUnknownDialog(t *testing.T) {
	oldNow, oldSleep := switchExitNow, switchExitSleep
	defer func() { switchExitNow, switchExitSleep = oldNow, oldSleep }()
	now := time.Unix(100, 0)
	switchExitNow = func() time.Time { return now }
	switchExitSleep = func(d time.Duration) { now = now.Add(d) }
	pane := &scriptedSwitchPane{frames: []string{"Approve this operation?\n> 1. Yes\n  2. No\nEnter to confirm"}}
	if err := gracefulSwitchExit(pane, "claude", nil); err == nil || !strings.Contains(err.Error(), "did not become idle") {
		t.Fatalf("unknown dialog must block switch: %v", err)
	}
	if pane.exitKeys != 0 || len(pane.keys) != 0 || len(pane.typed) != 0 {
		t.Fatalf("unknown dialog was touched: %+v", pane)
	}
}

func TestGracefulSwitchExitRechecksClaudeComposerBeforeExitKeys(t *testing.T) {
	oldNow, oldSleep := switchExitNow, switchExitSleep
	defer func() { switchExitNow, switchExitSleep = oldNow, oldSleep }()
	now := time.Unix(100, 0)
	switchExitNow = func() time.Time { return now }
	switchExitSleep = func(d time.Duration) { now = now.Add(d) }
	pane := &scriptedSwitchPane{frames: []string{claudeSwitchFrame(""), claudeSwitchFrame("operator draft")}}
	if err := gracefulSwitchExit(pane, "claude", nil); err == nil || !strings.Contains(err.Error(), "composer changed before exit keys") {
		t.Fatalf("wanted changed-composer refusal, got %v", err)
	}
	if pane.exitKeys != 0 || len(pane.typed) != 0 || pane.forgot {
		t.Fatalf("operator draft was touched: %+v", pane)
	}
}

func TestGracefulSwitchExitRefusesUnsafeComposer(t *testing.T) {
	oldNow, oldSleep := switchExitNow, switchExitSleep
	defer func() { switchExitNow, switchExitSleep = oldNow, oldSleep }()
	now := time.Unix(100, 0)
	switchExitNow = func() time.Time { return now }
	switchExitSleep = func(d time.Duration) { now = now.Add(d) }
	pane := &scriptedSwitchPane{frames: []string{claudeSwitchFrame("operator draft")}}
	if err := gracefulSwitchExit(pane, "claude", nil); err == nil || !strings.Contains(err.Error(), "did not become idle") {
		t.Fatalf("wanted idle refusal, got %v", err)
	}
	if len(pane.typed) != 0 || pane.forgot {
		t.Fatal("unsafe composer was mutated")
	}
	pane = &scriptedSwitchPane{captureErr: errors.New("pane unavailable")}
	if err := gracefulSwitchExit(pane, "claude", nil); err == nil || len(pane.typed) != 0 {
		t.Fatalf("unreadable pane must refuse before typing: %v", err)
	}
}

func TestSwitchComposerReadyRejectsBusyCodex(t *testing.T) {
	frame := "• Working (6s • esc to interrupt)\n› Ask Codex to do anything\n  model footer\n"
	if ready, _ := switchComposerReady(frame, "codex"); ready {
		t.Fatal("busy Codex composer read as idle")
	}
	frame = "› Ask Codex to do anything\n  model footer\n"
	if ready, reason := switchComposerReady(frame, "codex"); !ready {
		t.Fatalf("idle Codex composer refused: %s", reason)
	}
	frame = "› operator draft\n  model footer\n"
	if ready, reason := switchComposerReady(frame, "codex"); ready || reason != "Codex composer holds a draft" {
		t.Fatalf("Codex operator draft was not protected: ready=%v reason=%q", ready, reason)
	}
}

func TestSwitchComposerDraftMatchesOnlyInjectedCommand(t *testing.T) {
	if got := switchComposerDraft(claudeSwitchFrame("/exit"), "claude"); got != "/exit" {
		t.Fatalf("injected Claude draft = %q", got)
	}
	if got := switchComposerDraft(claudeSwitchFrame("/exit operator"), "claude"); got == "/exit" {
		t.Fatal("operator-edited Claude draft matched injected command")
	}
}

func TestGracefulSwitchRefusesExitToShellBeforeTyping(t *testing.T) {
	inst := NewInstanceWithTool("switch-shell", t.TempDir(), "claude")
	enabled := true
	inst.ExitToShell = &enabled
	if err := gracefulSwitchStop(inst); err == nil || !strings.Contains(err.Error(), "exit_to_shell=false") {
		t.Fatalf("exit_to_shell must refuse before touching a pane: %v", err)
	}
}

func TestSwitchStopFailurePersistsJournalWithoutStartingAnUnconfirmedSource(t *testing.T) {
	oldStart := nativeSwitchStart
	defer func() { nativeSwitchStart = oldStart }()
	starts := 0
	nativeSwitchStart = func(*Instance) error { starts++; return nil }
	inst := &Instance{ID: "source", Tool: "claude", Account: "before", Command: "claude"}
	path := filepath.Join(t.TempDir(), "stop.json")
	for _, tc := range []struct {
		name              string
		terminated        bool
		teardownConfirmed bool
		wantStarts        int
	}{
		{"source still alive", false, false, 0},
		{"source exited but teardown uncertain", true, false, 0},
		{"source fully stopped", true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &switchJournal{Version: switchJournalVersion, State: switchStaged, Source: identityForInstance(inst)}
			cause := switchStopFailure(errors.New("stop failed"), true, tc.terminated)
			cause.(*switchStopError).TeardownConfirmed = tc.teardownConfirmed
			if _, err := switchFailedOnStop(path, j, inst, true, cause); err == nil {
				t.Fatal("stop failure was ignored")
			}
			stored, err := loadSwitchJournal(path)
			if err != nil || stored == nil || stored.State != switchFailed {
				t.Fatalf("stop failure was not journaled: %+v, %v", stored, err)
			}
			if starts != tc.wantStarts {
				t.Fatalf("source start calls = %d, want %d", starts, tc.wantStarts)
			}
		})
	}
}

func TestSwitchComposerReadyRefusesHookReviewOverAnEmptyComposer(t *testing.T) {
	frame := "› Ask Codex to do anything\n\nHooks need review: 1 hook is new or changed\n  1. Review hooks\n  2. Continue without hooks\nPress enter to continue"
	if ready, _ := switchComposerReady(frame, "codex"); ready {
		t.Fatal("hook-review overlay was treated as a ready resumed account")
	}
}
