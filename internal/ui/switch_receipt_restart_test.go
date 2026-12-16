package ui

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
)

// A switch receipt (runtime/harness-switch-progress/) outlives its switch and
// is never cleared, while the TUI remembers which receipts it has shown only
// in memory. A restarted TUI (Ctrl+T, or a fresh start) therefore announced
// the last receipt of almost every session the user focused or restarted:
// "Account switch failed", "pending verification" or "in progress" for a
// switch that had ended before the restart. These tests restart the TUI the
// way a restart does: a new Home, built after the receipt was written.

// isolateSwitchReceipts points HOME and the XDG dirs at a fresh temp dir, so
// the receipts and the switch-attempt log are this test's own.
func isolateSwitchReceipts(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "xdg-data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	return home
}

func newSwitchedSession(title string) *session.Instance {
	inst := session.NewInstanceWithTool(title, "/tmp/"+title, "claude")
	inst.Account = "claude-b"
	return inst
}

// writeSwitchReceipt records a receipt the way MCP and CLI switches do.
func writeSwitchReceipt(t *testing.T, inst *session.Instance, operationID, status string) {
	t.Helper()
	step := map[string]string{"running": "stopping", "pending": "verifying", "failed": "waiting_for_idle", "success": "verifying"}[status]
	if _, err := session.RecordHarnessSwitchProgress(inst, operationID, inst.Account, step, status, "fixture receipt"); err != nil {
		t.Fatalf("record %s receipt: %v", status, err)
	}
}

// waitPastReceipt returns once the wall clock is past the session's receipt as
// stored on disk, so a TUI built next starts after the receipt was written, as
// it does for every receipt left behind before a restart.
func waitPastReceipt(t *testing.T, inst *session.Instance) {
	t.Helper()
	p, err := session.ReadHarnessSwitchProgress(inst.ID)
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !time.Now().Round(0).After(p.UpdatedAt) {
		if time.Now().After(deadline) {
			t.Fatalf("clock never passed the receipt time %s", p.UpdatedAt)
		}
		time.Sleep(time.Millisecond)
	}
}

// newHomeFocusedOn starts a TUI showing sessions, with the cursor on focus.
func newHomeFocusedOn(t *testing.T, sessions []*session.Instance, focus *session.Instance) *Home {
	t.Helper()
	h := NewHome()
	h.width, h.height, h.initialLoading = 120, 40, false
	h.instancesMu.Lock()
	h.instances = sessions
	h.instanceByID = make(map[string]*session.Instance, len(sessions))
	for _, inst := range sessions {
		h.instanceByID[inst.ID] = inst
	}
	h.instancesMu.Unlock()
	h.groupTree = session.NewGroupTree(sessions)
	h.rebuildFlatItems()
	for i, item := range h.flatItems {
		if item.Type == session.ItemTypeSession && item.Session != nil && item.Session.ID == focus.ID {
			h.cursor = i
		}
	}
	if got := h.getSelectedSession(); got == nil || got.ID != focus.ID {
		t.Fatalf("cursor is not on %q", focus.Title)
	}
	return h
}

func readReceiptFile(t *testing.T, inst *session.Instance) []byte {
	t.Helper()
	p, err := session.ReadHarnessSwitchProgress(inst.ID)
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	data, err := os.ReadFile(p.ProgressPath)
	if err != nil {
		t.Fatalf("read receipt file: %v", err)
	}
	return data
}

func assertNoSwitchStarted(t *testing.T, home string, inst *session.Instance, receipt []byte) {
	t.Helper()
	if after := readReceiptFile(t, inst); !bytes.Equal(receipt, after) {
		t.Fatalf("focusing %q after a restart rewrote its switch receipt", inst.Title)
	}
	if _, err := os.Stat(filepath.Join(home, ".agent-deck", "switch-attempts.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("focusing %q after a restart recorded a switch attempt (stat: %v)", inst.Title, err)
	}
}

func TestSwitchReceiptFromBeforeRestartIsNotAnnouncedOnFocus(t *testing.T) {
	for _, status := range []string{"success", "failed", "pending", "running"} {
		t.Run(status, func(t *testing.T) {
			home := isolateSwitchReceipts(t)
			inst := newSwitchedSession("deck-a")
			writeSwitchReceipt(t, inst, "before-restart", status)
			receipt := readReceiptFile(t, inst)
			waitPastReceipt(t, inst)

			h := newHomeFocusedOn(t, []*session.Instance{inst}, inst)
			// A running receipt used to reopen its box on every tick.
			for tick := 1; tick <= 3; tick++ {
				h.pollHarnessSwitchProgress()
				if h.confirmDialog.IsVisible() || h.switchStripHeight() != 0 {
					t.Fatalf("tick %d after a restart: focusing the session announced %q for a %s switch that ended before the TUI started:\n%s",
						tick, h.confirmDialog.noticeTitle, status, h.confirmDialog.noticeBody)
				}
			}
			assertNoSwitchStarted(t, home, inst, receipt)
		})
	}
}

// Enter or R on a stopped session after a deck restart restarts it, which
// puts it in resumingSessions; that is a session restart, not a switch.
func TestSwitchReceiptFromBeforeRestartIsNotAnnouncedWhenTheSessionRestarts(t *testing.T) {
	home := isolateSwitchReceipts(t)
	restarted := newSwitchedSession("deck-a")
	selected := newSwitchedSession("deck-b")
	writeSwitchReceipt(t, restarted, "before-restart", "failed")
	receipt := readReceiptFile(t, restarted)
	waitPastReceipt(t, restarted)

	h := newHomeFocusedOn(t, []*session.Instance{restarted, selected}, selected)
	h.resumingSessions[restarted.ID] = time.Now()
	h.pollHarnessSwitchProgress()
	if h.confirmDialog.IsVisible() || h.switchStripHeight() != 0 {
		t.Fatalf("restarting a session after a deck restart announced %q for its earlier switch:\n%s",
			h.confirmDialog.noticeTitle, h.confirmDialog.noticeBody)
	}
	assertNoSwitchStarted(t, home, restarted, receipt)
}

// The restarting session's old receipt was read first and ended the poll, so
// the selected session's switch in progress went unannounced.
func TestOldReceiptOfARestartingSessionDoesNotHideASwitchInProgress(t *testing.T) {
	isolateSwitchReceipts(t)
	restarted := newSwitchedSession("deck-a")
	switching := newSwitchedSession("deck-b")
	writeSwitchReceipt(t, restarted, "before-restart", "success")
	waitPastReceipt(t, restarted)

	h := newHomeFocusedOn(t, []*session.Instance{restarted, switching}, switching)
	h.resumingSessions[restarted.ID] = time.Now()
	writeSwitchReceipt(t, switching, "after-restart", "running")
	h.pollHarnessSwitchProgress()
	if h.confirmDialog.IsVisible() || switchPresentationFor(t, h, switching.ID).Status != "running" {
		t.Fatal("switch in progress should be visible without a dialog")
	}
}

// The user's scenario: a switch finishes and is shown, then Ctrl+T restores
// the cursor to the same session in a new process.
func TestFinishedSwitchIsNotAnnouncedAgainAfterARestart(t *testing.T) {
	home := isolateSwitchReceipts(t)
	inst := newSwitchedSession("deck-a")
	h := newHomeFocusedOn(t, []*session.Instance{inst}, inst)
	for _, status := range []string{"running", "success"} {
		writeSwitchReceipt(t, inst, "switch-op", status)
		h.pollHarnessSwitchProgress()
	}
	if h.confirmDialog.IsVisible() || switchPresentationFor(t, h, inst.ID).Status != "success" {
		t.Fatal("precondition: finished switch should be visible without a dialog")
	}
	receipt := readReceiptFile(t, inst)
	waitPastReceipt(t, inst)

	h = newHomeFocusedOn(t, []*session.Instance{inst}, inst)
	for tick := 1; tick <= 3; tick++ {
		h.pollHarnessSwitchProgress()
		if h.confirmDialog.IsVisible() || h.switchStripHeight() != 0 {
			t.Fatalf("tick %d after Ctrl+T: the finished switch was announced again as %q", tick, h.confirmDialog.noticeTitle)
		}
	}
	assertNoSwitchStarted(t, home, inst, receipt)
}

// A switch requested after the restart, here by MCP on the focused session,
// still shows every step, and once seen and closed it stays closed.
func TestSwitchAfterARestartIsStillAnnounced(t *testing.T) {
	isolateSwitchReceipts(t)
	inst := newSwitchedSession("deck-a")
	writeSwitchReceipt(t, inst, "before-restart", "failed")
	waitPastReceipt(t, inst)

	h := newHomeFocusedOn(t, []*session.Instance{inst}, inst)
	h.pollHarnessSwitchProgress()
	if h.switchStripHeight() != 0 {
		t.Fatal("historical failure appeared before the new switch")
	}
	for _, step := range []struct{ status string }{
		{"running"},
		{"pending"},
		{"success"},
	} {
		writeSwitchReceipt(t, inst, "after-restart", step.status)
		h.pollHarnessSwitchProgress()
		if h.confirmDialog.IsVisible() || switchPresentationFor(t, h, inst.ID).Status != step.status {
			t.Fatalf("%s switch step was not shown in the indicator", step.status)
		}
	}
	h.openSwitchDetails()
	if !h.confirmDialog.IsVisible() {
		t.Fatal("details did not open on request")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	h.pollHarnessSwitchProgress()
	if h.confirmDialog.IsVisible() {
		t.Fatal("a finished switch reopened after it was closed")
	}
}

// A switch this TUI started is followed through resumingSessions even when
// the cursor is on another session.
func TestSwitchOfARestartingSessionIsAnnouncedWhileAnotherIsSelected(t *testing.T) {
	isolateSwitchReceipts(t)
	switching := newSwitchedSession("deck-a")
	selected := newSwitchedSession("deck-b")
	h := newHomeFocusedOn(t, []*session.Instance{switching, selected}, selected)
	h.resumingSessions[switching.ID] = time.Now()
	writeSwitchReceipt(t, switching, "tui-op", "running")
	h.pollHarnessSwitchProgress()
	if h.confirmDialog.IsVisible() || switchPresentationFor(t, h, switching.ID).Status != "running" {
		t.Fatal("switch started from this TUI should show a non-blocking indicator")
	}
}

// TestSwitchReceiptProgress_RemoteSessionsNotApplicable records why the
// receipt poll has no remote (SSH) case. Switch receipts are files on this
// host, keyed by local instance IDs: getSelectedSession returns nil for a
// remote row, and a remote session's switch runs on its own host and writes
// its receipt there. Mirrors TestDialogWidth_RemoteSessionsNotApplicable's
// documented-skip convention.
func TestSwitchReceiptProgress_RemoteSessionsNotApplicable(t *testing.T) {
	t.Skip("not applicable: the switch receipt poll reads only local receipts, and getSelectedSession returns nil for remote rows")
}
