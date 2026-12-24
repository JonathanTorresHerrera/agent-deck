package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// letErrorClear makes the error on screen old enough for the next tick to clear.
func letErrorClear(home *Home) {
	home.errTime = time.Now().Add(-6 * time.Second)
}

// A heartbeat is sent by the status worker, which must not set the TUI's error
// itself. Ticks show each failure once, oldest first, however often it repeats.
func TestHeartbeatFailures_AreShownByTicks(t *testing.T) {
	home := clockFilterHome(session.TimeFilterAll, nil, nil)
	home.err = nil
	log := debugLog(t)
	for _, title := range []string{"conductor-ops", "conductor-docs", "conductor-ops"} {
		sent := 0
		home.sendClearAndHeartbeat(title, func(string) error { sent++; return tmux.ErrClaudeTrustPrompt }, 0)
		if sent != 1 {
			t.Errorf("%s: %d sends were tried after the first one failed", title, sent-1)
		}
	}
	if home.err != nil {
		t.Fatalf("the worker set the TUI's error: %v", home.err)
	}

	clockFilterTick(home, time.Now())
	requireShown(t, home, log, "conductor-ops", "folder-trust prompt")
	letErrorClear(home)
	clockFilterTick(home, time.Now())
	requireShown(t, home, log, "conductor-docs", "folder-trust prompt")
	letErrorClear(home)
	clockFilterTick(home, time.Now())
	if home.err != nil {
		t.Errorf("a repeated failure was shown again: %v", home.err)
	}

	// Once shown, the same failure counts as new.
	home.sendClearAndHeartbeat("conductor-ops", func(string) error { return tmux.ErrClaudeTrustPrompt }, 0)
	clockFilterTick(home, time.Now())
	requireShown(t, home, log, "conductor-ops")
}

// A failed send is logged at once, but it must not replace an error that is
// already on screen. It waits until that clears. Then each failure gets its
// turn, so none is lost.
func TestFailedSends_WaitForTheErrorOnScreen(t *testing.T) {
	_, inst := armHomeWithRunningClaudeSession(t, "claude") // has no pane, so sends to it fail
	home := clockFilterHome(session.TimeFilterAll, nil, nil)
	log := debugLog(t)
	earlier := errors.New("an earlier error")

	home.setError(earlier)
	finishSend(t, home, deliverInBackground(inst.GetTmuxSession(), inst.Tool, "hi", "the first send", "first_send_failed"))
	if home.err != earlier {
		t.Errorf("a background failure replaced the error on screen: %v", home.err)
	}
	home.setError(earlier)
	home.sendClearAndHeartbeat("conductor-ops", func(string) error { return tmux.ErrClaudeTrustPrompt }, 0)
	clockFilterTick(home, time.Now())
	if home.err != earlier {
		t.Errorf("a tick replaced the error on screen: %v", home.err)
	}
	for _, event := range []string{"first_send_failed", "conductor_clear_heartbeat_refused"} {
		if !strings.Contains(log(), event) {
			t.Errorf("a failure that has to wait was not logged: the log has no %s", event)
		}
	}

	for _, want := range []string{"the first send", "conductor-ops"} {
		letErrorClear(home)
		clockFilterTick(home, time.Now())
		if home.err == nil || !strings.Contains(home.err.Error(), want) {
			t.Fatalf("the failure of %s never appeared: the TUI shows %v", want, home.err)
		}
	}
	letErrorClear(home)
	clockFilterTick(home, time.Now())
	if home.err != nil {
		t.Errorf("the TUI still shows an error: %v", home.err)
	}
}
