package ui

import (
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
)

func TestFailedSwitchReportReviewAndDispatch(t *testing.T) {
	h := NewHome()
	for _, name := range []string{"First", "Second"} {
		inst := session.NewInstanceWithTool(name, t.TempDir(), "claude")
		h.instanceByID[inst.ID] = inst
		p := switchIndicatorFixture(inst.ID, name, "private-account")
		p.Status, p.FailedStep, p.AttemptID = "failed", "copying", "attempt-"+name
		p.Reason = "size mismatch after copy: private-data"
		p.LatestLogEntry = "private-log"
		h.presentHarnessSwitchProgress(p)
	}
	h.openSwitchDetails()
	preview := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}}
	h.handleConfirmDialogKey(preview)
	first := h.confirmDialog.switchReport
	if first == nil || len(h.askAidaPending) != 0 {
		t.Fatal("expected preview only")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyTab})
	second := h.confirmDialog.switchReport
	if second == nil || second.instance == first.instance {
		t.Fatal("failed to select another receipt")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	if !h.switchDetailsOpen || len(h.switchProgressOps) != 2 || len(h.askAidaPending) != 0 {
		t.Fatal("cancel lost failures or sent a report")
	}
	h.handleConfirmDialogKey(preview)
	reviewed := h.confirmDialog.switchReport
	old := askAidaScriptPath
	t.Cleanup(func() { askAidaScriptPath = old })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	askAidaScriptPath = func() string { return exe }
	_, cmd := h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
	pending := h.askAidaPending[reviewed.instance]
	// Inspect the queued request without ever running the sender.
	if cmd == nil || pending == nil || pending.req.DeckID != reviewed.instance || pending.req.Note != reviewed.note || len(h.switchProgressOps) != 2 {
		t.Fatal("wrong report dispatch")
	}
	for _, want := range []string{reviewed.operation, reviewed.attempt, "copying", "copy size mismatch", "Jev"} {
		if !strings.Contains(pending.req.Note, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(pending.req.Note, "private") || strings.Contains(pending.req.Note, "/fixture") {
		t.Fatal("raw diagnostics in report")
	}
}

func TestFailedSwitchReportRejectsChangedOrPending(t *testing.T) {
	h := NewHome()
	inst := session.NewInstanceWithTool("Demo", t.TempDir(), "claude")
	h.instanceByID[inst.ID] = inst
	p := switchIndicatorFixture(inst.ID, inst.Title, "target")
	h.presentHarnessSwitchProgress(p)
	if len(h.switchReports()) > 0 {
		t.Fatal("running receipt reportable")
	}
	p.Status = "failed"
	p.Sequence++
	h.presentHarnessSwitchProgress(p)
	h.openSwitchDetails()
	h.previewSwitchReport()
	h.switchProgressOps[p.OperationID].AttemptID = "new-attempt"
	if h.switchReportKey("enter") != nil || len(h.askAidaPending) > 0 {
		t.Fatal("sent stale receipt")
	}
	h.previewSwitchReport()
	h.askAidaPending = map[string]*askAidaPendingEntry{inst.ID: {}}
	if h.switchReportKey("enter") != nil || h.askAidaInFlight[inst.ID] {
		t.Fatal("replayed unrelated request")
	}
}
