package session

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// mustPin pins a send and fails the test if the pane can't be confirmed.
func mustPin(t *testing.T, s *tmux.Session) *tmux.PinnedPane {
	t.Helper()
	pane, err := s.PinForSend()
	if err != nil {
		t.Fatalf("PinForSend: %v", err)
	}
	return pane
}

// splitKeyLogPane splits the session's first window with a pane that shows
// screen and logs every byte it is sent, and makes that pane the active one.
func splitKeyLogPane(t *testing.T, sessionName, screen string) func() string {
	t.Helper()
	dir, command := keyLogDir(t, screen)
	if out, err := exec.Command("tmux", "split-window", "-t", sessionName+":^", command).CombinedOutput(); err != nil {
		t.Fatalf("tmux split-window: %v\n%s", err, out)
	}
	return keyLog(t, dir)
}

// tmuxPrintsNothingFor makes every tmux call with arg succeed from here on
// without printing anything, as if tmux had nothing to report.
func tmuxPrintsNothingFor(t *testing.T, arg string) {
	t.Helper()
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = '" + arg + "' ] && exit 0; done\nexec " + realTmux + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// claudeWorkingText is Claude in the middle of a turn: its spinner line above
// the input box.
func claudeWorkingText() string {
	return "✳ Meandering… (28s · ↓ 1.5k tokens)\n\n" + claudeInputBoxText()
}

// Once a send is pinned, everything it reads and types stays on its pane. The
// other window here shows the trust prompt, so a send that moved to it would
// also be refused.
func TestPinForSend_KeepsTheWholeSendOnItsPane(t *testing.T) {
	sendAnyway := func(string, error) (bool, error) { return true, nil }
	for name, tc := range map[string]struct {
		vim  bool
		send func(*tmux.PinnedPane) error
		want string
	}{
		"SendKeysAndEnter": {false, func(p *tmux.PinnedPane) error { return p.SendKeysAndEnter("text") }, "text\r"},
		"SendKeysAndEnterChecked": {false, func(p *tmux.PinnedPane) error {
			return p.SendKeysAndEnterChecked("text", p.CapturePaneFresh, sendAnyway)
		}, "text\r"},
		"SendKeysChunked":       {false, func(p *tmux.PinnedPane) error { return p.SendKeysChunked("text") }, "text"},
		"SendEnter":             {false, (*tmux.PinnedPane).SendEnter, "\r"},
		"SendEnter in vim mode": {true, (*tmux.PinnedPane).SendEnter, "\x1bi\r"},
	} {
		t.Run(name, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, "claude", claudeInputBoxText())
			inst.tmuxSession.VimMode = tc.vim
			calls := logTmuxCalls(t, "")
			pane := mustPin(t, inst.tmuxSession)
			other := openKeyLogWindow(t, inst.tmuxSession.Name, trustPromptText(">"))

			if screen, err := pane.CapturePaneFresh(); err != nil || !strings.Contains(screen, "status line") {
				t.Errorf("CapturePaneFresh read another pane (err %v):\n%s", err, screen)
			}
			if screen, err := pane.CaptureHistoryLines(50); err != nil || !strings.Contains(screen, "status line") {
				t.Errorf("CaptureHistoryLines read another pane (err %v):\n%s", err, screen)
			}
			if err := tc.send(pane); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			time.Sleep(300 * time.Millisecond)
			if got := other(); got != "" {
				t.Errorf("the other window was sent %q", got)
			}
			if got := keys(); got != tc.want {
				t.Errorf("its own pane was sent %q, want %q", got, tc.want)
			}
			if got := strings.Count(calls(), "#{pane_id}"); got != 1 {
				t.Errorf("asked tmux for the pane %d times, want once:\n%s", got, calls())
			}
		})
	}
}

// Claude's pane is the first pane of the session's first window. A send goes
// there whatever is active when it starts, so a window or pane that a person
// opened beside it gets nothing.
func TestPinForSend_PinsClaudesPane(t *testing.T) {
	for name, open := range map[string]func(*testing.T, string, string) func() string{
		"another window active": openKeyLogWindow,
		"first window split":    splitKeyLogPane,
	} {
		t.Run(name, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, "claude", claudeInputBoxText())
			other := open(t, inst.tmuxSession.Name, claudeInputBoxText())
			if err := mustPin(t, inst.tmuxSession).SendKeysAndEnter("pinned"); err != nil {
				t.Fatalf("PinnedPane.SendKeysAndEnter: %v", err)
			}
			if err := inst.tmuxSession.SendKeysAndEnter("session"); err != nil {
				t.Fatalf("Session.SendKeysAndEnter: %v", err)
			}
			assertKeysArrive(t, keys, "pinned\rsession\r")
			time.Sleep(300 * time.Millisecond)
			if got := other(); got != "" {
				t.Errorf("the pane opened beside Claude's was sent %q", got)
			}
		})
	}
}

// If tmux can't confirm Claude's pane, nothing is sent, whether the send was
// pinned first or made on the session.
func TestPinForSend_RefusesWhenThePaneIsUnknown(t *testing.T) {
	for name, breakTmux := range map[string]func(*testing.T){
		"tmux can't list the panes": func(t *testing.T) { logTmuxCalls(t, "list-panes") },
		"tmux names no pane":        func(t *testing.T) { tmuxPrintsNothingFor(t, "list-panes") },
	} {
		t.Run(name, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, "claude", claudeInputBoxText())
			breakTmux(t)
			if pane, err := inst.tmuxSession.PinForSend(); pane != nil || !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
				t.Errorf("PinForSend = %v, %v; want no pane and ErrAgentPaneUnconfirmed", pane, err)
			}
			for send, do := range map[string]func(string) error{
				"SendKeysAndEnter": inst.tmuxSession.SendKeysAndEnter,
				"SendKeysChunked":  inst.tmuxSession.SendKeysChunked,
			} {
				if err := do("run the tests"); !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
					t.Errorf("%s = %v, want ErrAgentPaneUnconfirmed", send, err)
				}
			}
			time.Sleep(300 * time.Millisecond)
			if got := keys(); got != "" {
				t.Errorf("the pane was sent %q", got)
			}
		})
	}
}

// A pane whose process has exited, kept by tmux under remain-on-exit, is no
// longer Claude: nothing is sent to it.
func TestPinForSend_RefusesWhenClaudesPaneIsDead(t *testing.T) {
	inst, _ := startKeyLogPane(t, "claude", claudeInputBoxText())
	window := inst.tmuxSession.Name + ":^"
	for _, args := range [][]string{
		{"set-window-option", "-t", window, "remain-on-exit", "on"},
		{"respawn-pane", "-k", "-t", window, "true"},
	} {
		if out, err := exec.Command("tmux", args...).CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, err := exec.Command("tmux", "display-message", "-p", "-t", window, "#{pane_dead}").Output()
		if err == nil && strings.TrimSpace(string(out)) == "1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pane never died: %q, %v", out, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	calls := logTmuxCalls(t, "")
	if pane, err := inst.tmuxSession.PinForSend(); pane != nil || !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
		t.Errorf("PinForSend = %v, %v; want no pane and ErrAgentPaneUnconfirmed", pane, err)
	}
	if err := inst.tmuxSession.SendKeysAndEnter("run the tests"); !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
		t.Errorf("SendKeysAndEnter = %v, want ErrAgentPaneUnconfirmed", err)
	}
	if strings.Contains(calls(), "send-keys") {
		t.Errorf("keys were sent to the dead pane:\n%s", calls())
	}
}

// Enter would answer the trust prompt, and so would the Escape that comes
// first in vim mode: a pinned send's Enter presses neither.
func TestPinForSend_EnterAtTheTrustPromptPressesNoKey(t *testing.T) {
	for name, vim := range map[string]bool{"plain": false, "vim mode": true} {
		t.Run(name, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, "claude", trustPromptText(">"))
			inst.tmuxSession.VimMode = vim
			assertRefusedAtTrustPrompt(t, keys, mustPin(t, inst.tmuxSession).SendEnter)
		})
	}
}

// A pinned send judges the status of its own pane: here Claude is working
// while the active window sits at an empty input box. Its captures don't stand
// in for the session's own either.
func TestPinForSend_StatusComesFromItsOwnPane(t *testing.T) {
	inst, _ := startKeyLogPane(t, "claude", claudeWorkingText())
	pane := mustPin(t, inst.tmuxSession)
	openKeyLogWindow(t, inst.tmuxSession.Name, claudeInputBoxText())
	if status, err := pane.GetStatus(); err != nil || status != "active" {
		t.Errorf("the send's status = %q (err %v), want active: it judged another pane", status, err)
	}
	if _, err := pane.CapturePaneFresh(); err != nil {
		t.Fatalf("CapturePaneFresh: %v", err)
	}
	if screen, err := inst.tmuxSession.CapturePane(); err != nil || strings.Contains(screen, "Meandering") {
		t.Errorf("the session's capture showed the send's pane, not its active one (err %v):\n%s", err, screen)
	}
}

// Claude shows a spinner in its pane's title while it works. The Session's
// status reads that title first, and so does a pinned send's: a screen that
// shows only the input box is still a turn in progress.
func TestPinForSend_StatusReadsItsPanesTitle(t *testing.T) {
	inst, _ := startKeyLogPane(t, "claude", "\x1b]2;⠋ Working\x07"+claudeInputBoxText())
	pane := mustPin(t, inst.tmuxSession)
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := pane.GetStatus()
		if err == nil && status == "active" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %q (err %v), want active from the spinner in the pane's title", status, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// menuBelowAwaitedAgentText is a turn waiting for background agents while one
// of them asks a question: an open menu at the bottom of the screen.
func menuBelowAwaitedAgentText() string {
	return "✻ Waiting for 2 background agents to finish\n\n" +
		"╭──────────────────────────────────────╮\n" +
		"│ Bash command                         │\n" +
		"│   npm test                           │\n" +
		"│ Do you want to proceed?              │\n" +
		"│ ❯ 1. Yes                             │\n" +
		"│   2. No                              │\n" +
		"╰──────────────────────────────────────╯\n"
}

// A pinned send's status judges its first screen with no history yet, so
// nothing it checks may rely on state that only an earlier look would have
// set up.
func TestPinForSend_StatusOfAMenuBelowAnAwaitedAgent(t *testing.T) {
	inst, _ := startKeyLogPane(t, "claude", menuBelowAwaitedAgentText())
	pane := mustPin(t, inst.tmuxSession)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("PinnedPane.GetStatus panicked: %v", r)
		}
	}()
	if status, err := pane.GetStatus(); err != nil {
		t.Fatalf("GetStatus = %q, %v", status, err)
	}
}

// screenOnRequest shows "screen", then each screen a test writes to "next" in
// place of the one before. It makes the empty key log that
// startKeyLogPaneRunning waits for.
const screenOnRequest = `cd "$1" && clear && cat screen && : > keys
while :; do
  if [ -f next ]; then mv next screen && clear && cat screen; fi
  sleep 0.05
done`

// redraw shows screen in a pane that runs screenOnRequest, under a first line
// that numbers it, with title as the pane's title if it is set. It returns once
// tmux shows both.
func redraw(t *testing.T, inst *Instance, n int, title, screen string) {
	t.Helper()
	marker := fmt.Sprintf("screen #%d:", n)
	body := marker + "\n" + screen
	if title != "" {
		body = "\x1b]2;" + title + "\x07" + body
	}
	next := filepath.Join(inst.ProjectPath, "next")
	if err := os.WriteFile(next+".tmp", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next+".tmp", next); err != nil {
		t.Fatal(err)
	}
	pane := inst.tmuxSession.Name + ":^"
	deadline := time.Now().Add(5 * time.Second)
	for {
		shown, _ := exec.Command("tmux", "capture-pane", "-p", "-t", pane).Output()
		got, _ := exec.Command("tmux", "display-message", "-p", "-t", pane, "#{pane_title}").Output()
		if strings.Contains(string(shown), marker) && (title == "" || strings.TrimSpace(string(got)) == title) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pane never showed %s with title %q (title %q):\n%s", marker, title, got, shown)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A send waits for Claude's turn to end by reading its pane's status until it
// is no longer "active". Between two tool calls Claude's spinner can be gone
// for a poll, and with the pane's title not showing the turn, the screen is
// all there is. The Session's status keeps such a gap active with what it
// remembers from earlier calls: the spinner's grace, then a hold on the
// prompt. A pinned status must too, so the wait goes on through the gap, and
// still ends once the screen has settled.
func TestPinForSend_StatusKeepsAGapBetweenToolsActive(t *testing.T) {
	inst, _ := startKeyLogPaneRunning(t, "claude", "", screenOnRequest)
	pane := mustPin(t, inst.tmuxSession)
	poll := func(n int, screen string) string {
		t.Helper()
		redraw(t, inst, n, "", screen)
		status, err := pane.GetStatus()
		if err != nil {
			t.Fatalf("GetStatus: %v", err)
		}
		return status
	}
	for n, step := range []struct{ what, screen string }{
		{"working", claudeWorkingText()},
		{"a gap between two tools", claudeInputBoxText()},
		{"working again", claudeWorkingText()},
	} {
		if status := poll(n+1, step.screen); status != "active" {
			t.Fatalf("%s: status = %q, want active: the wait would end here", step.what, status)
		}
	}
	// The turn is over and the screen stays as it is: the wait has to end.
	deadline := time.Now().Add(20 * time.Second)
	for n := 4; ; n++ {
		status := poll(n, claudeInputBoxText())
		if status == "waiting" || status == "idle" {
			return
		}
		if status != "active" {
			t.Fatalf("status of a settled input box = %q, want waiting or idle", status)
		}
		if time.Now().After(deadline) {
			t.Fatal("status still active 20s after the turn ended: the wait would never end")
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// The pane's title shows Claude working even when its screen doesn't, and a
// pinned status reads it first, as the Session's does. A screen without a
// spinner right after it is a gap in that turn, not its end.
func TestPinForSend_StatusKeepsAGapAfterTheTitleShowedWork(t *testing.T) {
	inst, _ := startKeyLogPaneRunning(t, "claude", "", screenOnRequest)
	pane := mustPin(t, inst.tmuxSession)
	redraw(t, inst, 1, "⠋ Working", claudeInputBoxText())
	if status, err := pane.GetStatus(); err != nil || status != "active" {
		t.Fatalf("status = %q (err %v), want active from the spinner in the title", status, err)
	}
	redraw(t, inst, 2, "✳ Claude Code", claudeInputBoxText())
	if status, err := pane.GetStatus(); err != nil || status != "active" {
		t.Errorf("status = %q (err %v), want active: the wait would end in the turn the title showed", status, err)
	}
}

// The longest line a send can deliver depends on its pane's terminal mode, so
// that must not be read from another pane either.
func TestPinForSend_ReadsItsOwnPanesLineLimit(t *testing.T) {
	inst, _ := startKeyLogPane(t, "claude", claudeInputBoxText()) // raw mode: no limit
	pane := mustPin(t, inst.tmuxSession)
	if out, err := exec.Command("tmux", "new-window", "-t", inst.tmuxSession.Name+":", "sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("tmux new-window: %v\n%s", err, out)
	}
	if limit, ok := inst.tmuxSession.PaneLineCapacity(); !ok || limit == math.MaxInt {
		t.Fatalf("the active window's line limit = %d (known: %v), want a real one", limit, ok)
	}
	if limit, ok := pane.PaneLineCapacity(); !ok || limit != math.MaxInt {
		t.Errorf("the send's line limit = %d (known: %v), want none: it was read from another window", limit, ok)
	}
}

// A send that is already pinned stays on its pane, whatever is active by then.
func TestPinForSend_PinningAgainChangesNothing(t *testing.T) {
	inst, _ := startKeyLogPane(t, "claude", claudeInputBoxText())
	calls := logTmuxCalls(t, "")
	pane := mustPin(t, inst.tmuxSession)
	if again, err := pane.PinForSend(); err != nil || again != pane || strings.Count(calls(), "#{pane_id}") != 1 {
		t.Errorf("pinning again looked up the pane again (err %v):\n%s", err, calls())
	}
}

// Other tools stay as they were: no extra tmux call, and the active window is
// looked up at every step.
func TestPinForSend_LeavesOtherToolsAlone(t *testing.T) {
	inst, keys := startKeyLogPane(t, "shell", claudeInputBoxText())
	calls := logTmuxCalls(t, "")
	pane := mustPin(t, inst.tmuxSession)
	other := openKeyLogWindow(t, inst.tmuxSession.Name, claudeInputBoxText())

	if err := pane.SendKeysAndEnter("run the tests"); err != nil {
		t.Fatalf("SendKeysAndEnter: %v", err)
	}
	assertKeysArrive(t, other, "run the tests\r")
	if got := keys(); got != "" {
		t.Errorf("the first pane was sent %q", got)
	}
	if got := strings.Count(calls(), "#{pane_id}"); got != 0 {
		t.Errorf("asked tmux for the pane %d times, want none:\n%s", got, calls())
	}
}

// A Codex send reads and types in the pane that was active when it began, even
// if a person opens another window before it is done.
func TestPinActivePane_KeepsTheWholeSendOnOnePane(t *testing.T) {
	inst, keys := startKeyLogPane(t, "codex", "codex pane")
	pane, err := inst.tmuxSession.PinActivePane()
	if err != nil {
		t.Fatalf("PinActivePane: %v", err)
	}
	other := openKeyLogWindow(t, inst.tmuxSession.Name, "other pane")

	var checked string
	err = pane.SendKeysAndEnterChecked("text", pane.CapturePaneFresh, func(screen string, captureErr error) (bool, error) {
		checked = screen
		return true, captureErr
	})
	if err != nil {
		t.Fatalf("SendKeysAndEnterChecked: %v", err)
	}
	if !strings.Contains(checked, "codex pane") || strings.Contains(checked, "other pane") {
		t.Errorf("the check before Enter read another pane:\n%s", checked)
	}
	if _, err := pane.GetStatus(); err != nil {
		t.Errorf("GetStatus: %v", err)
	}
	if again, err := pane.PinActivePane(); err != nil || again != pane {
		t.Errorf("a pinned send was pinned again (err %v)", err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := other(); got != "" {
		t.Errorf("the other window was sent %q", got)
	}
	if got := keys(); got != "text\r" {
		t.Errorf("its own pane was sent %q, want %q", got, "text\r")
	}
}

func TestPinActivePane_RefusesWhenTmuxNamesNoPane(t *testing.T) {
	inst, _ := startKeyLogPane(t, "codex", "codex pane")
	tmuxPrintsNothingFor(t, "#{pane_id}")
	if pane, err := inst.tmuxSession.PinActivePane(); err == nil {
		t.Fatalf("pinned to %+v with no pane named", pane)
	}
}
