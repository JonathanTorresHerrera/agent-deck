//go:build eval_smoke

package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/charmbracelet/x/ansi"
)

// A historical receipt does not draw a strip after Ctrl+T. A new switch does.
func TestEval_SwitchIndicatorIsNotReplayedAfterRestart(t *testing.T) {
	isolateSwitchReceipts(t)
	inst := newSwitchedSession("deck-a")
	writeSwitchReceipt(t, inst, "before-restart", "failed")
	waitPastReceipt(t, inst)

	h := newHomeFocusedOn(t, []*session.Instance{inst}, inst)
	for tick := 0; tick < 3; tick++ {
		h.pollHarnessSwitchProgress()
	}
	frame := ansi.Strip(h.View())
	if !strings.Contains(frame, "deck-a") {
		t.Fatalf("frame does not show the restored session row.\nFrame:\n%s", frame)
	}
	if h.switchStripHeight() != 0 || strings.Contains(frame, "Alt+O details") {
		t.Fatalf("after a restart the frame announces a switch that ended before it.\nFrame:\n%s", frame)
	}

	writeSwitchReceipt(t, inst, "after-restart", "running")
	h.pollHarnessSwitchProgress()
	frame = ansi.Strip(h.View())
	if !strings.Contains(frame, "deck-a → claude-b") || h.confirmDialog.IsVisible() {
		t.Fatalf("a new switch did not draw a non-blocking strip.\nFrame:\n%s", frame)
	}
}
