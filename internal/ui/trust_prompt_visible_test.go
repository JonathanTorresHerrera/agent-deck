package ui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/watcher"
)

// A send that is refused or fails must be shown in the TUI and written to the
// debug log.

// debugLog turns the debug log on for a test and reads it on each call.
func debugLog(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	logging.Init(logging.Config{LogDir: dir, Level: "debug"})
	t.Cleanup(logging.Shutdown)
	return func() string {
		out, err := os.ReadFile(filepath.Join(dir, "debug.log"))
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
}

// requireShown checks that the TUI shows an error that contains each text, and
// that the debug log has it too.
func requireShown(t *testing.T, home *Home, log func() string, texts ...string) {
	t.Helper()
	if home.err == nil {
		t.Fatal("the TUI shows nothing")
	}
	for _, text := range texts {
		if !strings.Contains(home.err.Error(), text) {
			t.Errorf("the TUI shows %q, which does not say %q", home.err, text)
		}
		if !strings.Contains(log(), text) {
			t.Errorf("the debug log does not say %q:\n%s", text, log())
		}
	}
}

// finishSend runs a background send that an update started, and hands its
// result back to the update loop.
func finishSend(t *testing.T, home *Home, send tea.Cmd) {
	t.Helper()
	if send == nil {
		t.Fatal("the send reports no result, so nothing can show that it failed")
	}
	home.updateInner(send())
}

func TestQuickApprove_ShowsARefusal(t *testing.T) {
	home, inst := armHomeWithRunningClaudeSession(t, "claude")
	home.err = nil
	log := debugLog(t)
	home.quickApproveSink = func(*session.Instance, int) error { return tmux.ErrClaudeTrustPrompt }
	home.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	requireShown(t, home, log, "folder-trust prompt", inst.Title)
}

// The session in these tests has no pane, so every send to it is refused.
const unreadablePaneRefusal = "composer is occupied or unreadable"

func TestInlinePrompt_ShowsARefusal(t *testing.T) {
	home, inst := armHomeWithRunningClaudeSession(t, "claude")
	home.err = nil
	log := debugLog(t)
	_, send := home.updateInner(promptSubmitMsg{instanceID: inst.ID, text: "run the tests"})
	finishSend(t, home, send)
	requireShown(t, home, log, unreadablePaneRefusal, inst.Title)
}

func TestWatcherEvent_ShowsARefusal(t *testing.T) {
	home, inst := armHomeWithRunningClaudeSession(t, "claude")
	home.err = nil
	inst.Title = session.ConductorSessionTitle("ops")
	log := debugLog(t)
	_, send := home.updateInner(watcherEventMsg{event: watcher.Event{Source: "slack", Sender: "u", Body: "hi", RoutedTo: "ops"}})
	finishSend(t, home, send)
	requireShown(t, home, log, unreadablePaneRefusal, inst.Title)
}

func TestHealthAlert_ShowsARefusal(t *testing.T) {
	home, inst := armHomeWithRunningClaudeSession(t, "claude")
	home.err = nil
	inst.Title = session.ConductorSessionTitle("ops")
	db, err := statedb.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	previous := statedb.GetGlobal()
	statedb.SetGlobal(db)
	t.Cleanup(func() {
		statedb.SetGlobal(previous)
		_ = db.Close()
	})
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveWatcher(&statedb.WatcherRow{ID: "w1", Name: "inbox", Type: "slack", Status: "running", Conductor: "ops", CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	log := debugLog(t)
	_, send := home.updateInner(watcherHealthMsg{state: watcher.HealthState{WatcherName: "inbox", Status: watcher.HealthStatusError, Message: "down"}})
	finishSend(t, home, send)
	requireShown(t, home, log, unreadablePaneRefusal, inst.Title)
}

// Conductor delivery is not told which tool runs in the pane. A false refusal
// is cheap, and a key that answers the prompt is not, so at the prompt it holds
// back whatever the tool is.
func TestDeliverToConductorPane_HoldsBackWithoutKnowingTheTool(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			before := &fakeConductorPane{captures: []string{claudeTrustPane(marker)}}
			if err := deliverToConductorPaneGuarded(before, "[slack] u: hi", testConductorGuardOpts(), 5, 0); err == nil {
				t.Error("a message was delivered at the trust prompt")
			}
			after := &fakeConductorPane{captures: []string{claudeTrustPane(marker)}}
			if err := deliverToConductorPaneTuned(after, "[slack] u: hi", 5, 0); err == nil {
				t.Error("a message was confirmed at the trust prompt")
			}
			if before.sendKeysCalls+before.enterCalls+after.enterCalls != 0 {
				t.Errorf("keys reached the trust prompt: before %+v, after %+v", before, after)
			}
		})
	}
}

// unpinnableConductorPane is a pane whose Claude pane can't be confirmed.
type unpinnableConductorPane struct{ *fakeConductorPane }

func (unpinnableConductorPane) PinForSend() (*tmux.PinnedPane, error) {
	return nil, fmt.Errorf("%w: no live first pane", tmux.ErrAgentPaneUnconfirmed)
}

// When the session's Claude pane can't be confirmed, delivery reads nothing
// and types nothing, and the TUI shows why.
func TestDeliverToConductorPane_ShowsAnUnconfirmedPane(t *testing.T) {
	home := NewHome()
	log := debugLog(t)
	pane := &fakeConductorPane{captures: []string{"> "}}
	deliver := func(body string) error {
		return deliverToConductorPaneGuarded(unpinnableConductorPane{pane}, body, testConductorGuardOpts(), 5, 0)
	}
	err := deliver("[slack] u: hi")
	if !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
		t.Fatalf("delivery returned %v, want an error that wraps ErrAgentPaneUnconfirmed", err)
	}
	if pane.sendKeysCalls+pane.enterCalls+pane.ctrlCCalls+pane.chunkedCalls != 0 {
		t.Errorf("keys were sent to an unconfirmed pane: %+v", pane)
	}
	if pane.captureCalls != 0 {
		t.Errorf("an unconfirmed pane was read %d times", pane.captureCalls)
	}
	home.sendClearAndHeartbeat("conductor-ops", deliver, 0)
	home.showFailedSend()
	requireShown(t, home, log, "can't confirm the session's Claude pane")
	if !strings.Contains(home.err.Error(), "conductor-ops") {
		t.Errorf("the TUI shows %q, which does not say which session", home.err)
	}
	if pane.sendKeysCalls+pane.enterCalls != 0 {
		t.Errorf("the heartbeat sent keys to an unconfirmed pane: %+v", pane)
	}
}

// waitingConductorPane always reports "waiting", so that delivery keeps
// retrying Enter.
type waitingConductorPane struct{ *tmux.Session }

func (waitingConductorPane) GetStatus() (string, error) { return "waiting", nil }

// The active window can change during a delivery. Its Enter retries must still
// go to the pane that got its text. Each pane here logs every byte it is sent.
// After 14 bytes, the first one opens a second window, which becomes the active
// one. Neither shows an input box, so delivery retries Enter.
func TestDeliverToConductorPane_RetriesStayOnTheirPane(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "pane.sh")
	if err := os.WriteFile(script, []byte(`cd "$1" && clear && echo working && stty raw -echo && : > "keys-$2"
if [ "$2" = first ]; then
  dd bs=1 count=14 >> keys-first 2>/dev/null
  tmux new-window "sh '$1/pane.sh' '$1' second"
fi
exec cat >> "keys-$2"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	readKeys := func(name string) string {
		deadline := time.Now().Add(10 * time.Second)
		for {
			keys, err := os.ReadFile(filepath.Join(dir, name))
			if err == nil {
				return string(keys)
			}
			if time.Now().After(deadline) {
				t.Fatalf("the pane never started logging keys: %v", err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	sess := session.NewInstanceWithTool("pane-pin", dir, "claude").GetTmuxSession()
	sess.SetClaudeTrustGuard(true)
	if err := sess.Start("sh " + script + " " + dir + " first"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = sess.Kill() })
	readKeys("keys-first")

	_ = deliverToConductorPaneGuarded(waitingConductorPane{sess}, "[slack] u: hi", testConductorGuardOpts(), 6, 150*time.Millisecond)

	time.Sleep(300 * time.Millisecond)
	if second := readKeys("keys-second"); second != "" {
		t.Errorf("the window that was opened during the delivery was sent %q", second)
	}
	// The second Enter is a retry. Without one, this shows nothing about where
	// retries go.
	if first := readKeys("keys-first"); !strings.HasPrefix(first, "[slack] u: hi\r\r") {
		t.Errorf("the pane the delivery started on was sent %q, want the text, Enter and a retry", first)
	}
}
