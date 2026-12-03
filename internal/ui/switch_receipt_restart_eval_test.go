//go:build eval_smoke

package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/charmbracelet/x/ansi"
)

// What the user sees after Ctrl+T: the restored session row and no switch box,
// although that session's last switch left a failed receipt behind. A switch
// started after the restart still draws its box.
func TestEval_SwitchNoticeIsNotReplayedAfterRestart(t *testing.T) {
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
	if strings.Contains(frame, "Account switch") {
		t.Fatalf("after a restart the frame announces a switch that ended before it.\nFrame:\n%s", frame)
	}

	writeSwitchReceipt(t, inst, "after-restart", "running")
	h.pollHarnessSwitchProgress()
	frame = ansi.Strip(h.View())
	if !strings.Contains(frame, "Account switch in progress") {
		t.Fatalf("a switch started after the restart draws no box.\nFrame:\n%s", frame)
	}
}
