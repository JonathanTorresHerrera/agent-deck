package ui

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/clipboard"
	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func switchIndicatorFixture(id, title, target string) *session.HarnessSwitchProgress {
	steps := []string{"Preflight", "Waiting for idle", "Copying the conversation", "Stopping", "Resolving session ID", "Installing the conversation", "Switching account", "Repairing the record", "Resuming", "Verifying"}
	p := &session.HarnessSwitchProgress{InstanceID: id, OperationID: "op-" + id, Title: title, TargetAccount: target, Status: "running", Sequence: 1, UpdatedAt: time.Now(),
		LogPath: "/fixture/switch.jsonl", JournalPath: "/fixture/journal.json", ProgressPath: "/fixture/progress.json", LatestLogEntry: `{"step":"preflight"}`}
	for _, name := range steps {
		p.Steps = append(p.Steps, session.HarnessSwitchStep{ID: name, Name: name, Status: "pending"})
	}
	return p
}

func TestSwitchIndicatorStagesAndDetails(t *testing.T) {
	h := &Home{width: 120, confirmDialog: NewConfirmDialog()}
	p := switchIndicatorFixture("one", "Demo session", "target-account")
	for n := range p.Steps {
		if n > 0 {
			p.Steps[n-1].Status = "completed"
		}
		p.Steps[n].Status = "running"
		p.Sequence++
		p.UpdatedAt = time.Now()
		h.presentHarnessSwitchProgress(p)
		strip := ansi.Strip(h.renderSwitchStrip())
		t.Logf("stage %02d: %s", n+1, strip)
		if !strings.Contains(strip, p.Steps[n].Name) || !strings.Contains(strip, "Demo session") || !strings.Contains(strip, "target-account") {
			t.Fatalf("stage %d strip = %q", n, strip)
		}
		if h.confirmDialog.IsVisible() {
			t.Fatalf("stage %d stole focus", n)
		}
	}
	h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}, Alt: true})
	if !h.confirmDialog.IsVisible() || !h.switchDetailsOpen {
		t.Fatal("Alt+O did not open details")
	}
	for _, want := range []string{"1. Preflight", "10. Verifying", "op-one", "/fixture/journal.json", "/fixture/switch.jsonl", "/fixture/progress.json", `{"step":"preflight"}`} {
		if !strings.Contains(h.confirmDialog.noticeBody, want) {
			t.Errorf("details missing %q", want)
		}
	}
	t.Logf("details: %s", h.confirmDialog.noticeBody)
	wantCopy := h.confirmDialog.noticeBody
	var copied string
	h.paneClipboard = func(text string, _ bool) (*clipboard.CopyResult, error) {
		copied = text
		return &clipboard.CopyResult{LineCount: 18}, nil
	}
	_, copyCmd := h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if copyCmd == nil {
		t.Fatal("details copy action is unavailable")
	}
	copyCmd()
	if copied != wantCopy {
		t.Fatal("details copy lost full diagnostic text")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	if h.confirmDialog.IsVisible() || h.switchDetailsOpen {
		t.Fatal("details did not close")
	}
	p.Sequence++
	p.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(p)
	if h.confirmDialog.IsVisible() {
		t.Fatal("progress reopened dismissed details")
	}
	p.Status = "success"
	p.Steps[len(p.Steps)-1].Status = "completed"
	p.Sequence++
	p.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(p)
	if strip := ansi.Strip(h.renderSwitchStrip()); !strings.Contains(strip, "✓") {
		t.Fatalf("success strip = %q", strip)
	} else {
		t.Logf("success: %s", strip)
	}
	h.expireSwitchSuccesses(p.UpdatedAt.Add(switchSuccessVisibility + time.Millisecond))
	if h.renderSwitchStrip() != "" {
		t.Fatal("success strip did not auto-hide")
	}
	if h.switchStripHeight() != 0 || h.contentChromeTop() != 2 {
		t.Fatal("success strip left a blank row in the layout")
	}
}

func TestSwitchIndicatorFailureAcknowledgementAndConcurrency(t *testing.T) {
	h := &Home{width: 120, confirmDialog: NewConfirmDialog()}
	a := switchIndicatorFixture("one", "First session", "account-a")
	b := switchIndicatorFixture("two", "Second session", "account-b")
	a.Steps[0].Status = "running"
	b.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(a)
	h.presentHarnessSwitchProgress(b)
	if strip := ansi.Strip(h.renderSwitchStrip()); !strings.Contains(strip, "2 running · 0 complete · 0 pending · 0 failed") || !strings.Contains(strip, "Second session → account-b") {
		t.Fatalf("concurrent strip = %q", strip)
	} else {
		t.Logf("concurrent: %s", strip)
	}
	a.Status, a.Steps[0].Status, a.FailedStep, a.Reason = "failed", "failed", a.Steps[0].ID, "fixture failure"
	a.Sequence++
	a.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(a)
	if strip := ansi.Strip(h.renderSwitchStrip()); !strings.Contains(strip, "1 running · 0 complete · 0 pending · 1 failed") {
		t.Fatalf("failure strip = %q", strip)
	} else {
		t.Logf("failure: %s", strip)
	}
	h.openSwitchDetails()
	for _, want := range []string{"First session", "Second session", "fixture failure", "op-one", "op-two"} {
		if !strings.Contains(h.confirmDialog.noticeBody, want) {
			t.Errorf("concurrent details missing %q", want)
		}
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	if h.renderSwitchStrip() == "" {
		t.Fatal("other running switch disappeared")
	}
	a.Sequence++
	a.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(a)
	if _, exists := h.switchProgressOps[a.OperationID]; exists {
		t.Fatal("acknowledged failure reappeared")
	}
	if h.confirmDialog.IsVisible() {
		t.Fatal("failure reopened dismissed details")
	}
}

// Captures the real Home frame using a synthetic receipt. This exercises the
// strip's placement above the session list without launching a Deck instance.
func TestSwitchIndicatorTerminalCapture(t *testing.T) {
	isolateSwitchReceipts(t)
	inst := newSwitchedSession("Demo session")
	h := newHomeFocusedOn(t, []*session.Instance{inst}, inst)
	p := switchIndicatorFixture(inst.ID, inst.Title, "target-account")
	p.OperationID = "op-demo"
	p.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(p)
	frame := ansi.Strip(h.View())
	lines := strings.Split(frame, "\n")
	t.Logf("AFTER running frame:\n%s", strings.Join(lines[:8], "\n"))
	if !strings.Contains(lines[2], "Demo session → target-account") {
		t.Fatalf("strip is not below filters: %q", lines[2])
	}
	sessionRow := -1
	for y, line := range lines {
		if strings.Contains(line, "Demo session @claude-b") {
			sessionRow = y
			break
		}
	}
	if sessionRow < 0 {
		t.Fatal("rendered session row was not found")
	}
	h.cursor, h.lastClickIndex = 0, -1
	h.handleMouse(tea.MouseMsg{X: 5, Y: sessionRow, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if selected := h.getSelectedSession(); selected == nil || selected.ID != inst.ID {
		t.Fatalf("click on rendered row %d selected %#v", sessionRow, selected)
	}
	h.openSwitchDetails()
	t.Logf("AFTER requested details:\n%s", ansi.Strip(h.View()))
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	t.Logf("AFTER details closed:\n%s", strings.Join(strings.Split(ansi.Strip(h.View()), "\n")[:4], "\n"))
	if h.confirmDialog.IsVisible() {
		t.Fatal("details did not close")
	}
}

func TestSwitchIndicatorSupersededOperation(t *testing.T) {
	h := &Home{width: 120, confirmDialog: NewConfirmDialog()}
	first := switchIndicatorFixture("one", "First", "target")
	first.Steps[0].Status = "running"
	other := switchIndicatorFixture("two", "Other", "target")
	other.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(first)
	h.presentHarnessSwitchProgress(other)
	next := switchIndicatorFixture("one", "First", "new-target")
	next.OperationID = "op-one-next"
	next.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(next)
	if h.switchProgressOps[first.OperationID] != nil || h.switchProgressOps[next.OperationID] == nil || h.switchProgressOps[other.OperationID] == nil {
		t.Fatalf("superseded operation was not reconciled: %#v", h.switchProgressOps)
	}
	other.Status = "failed"
	other.Steps[0].Status = "failed"
	other.Sequence++
	other.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(other)
	later := switchIndicatorFixture("two", "Other", "another-target")
	later.OperationID = "op-two-next"
	later.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(later)
	if h.switchProgressOps[other.OperationID] == nil || h.switchProgressOps[later.OperationID] == nil {
		t.Fatal("new operation erased an unacknowledged failure")
	}
}

func TestSwitchIndicatorAcknowledgesOnlyOneAttempt(t *testing.T) {
	h := &Home{width: 120, confirmDialog: NewConfirmDialog()}
	p := switchIndicatorFixture("one", "First", "target")
	p.Status, p.AttemptID, p.Steps[0].Status = "failed", "attempt-one", "failed"
	h.presentHarnessSwitchProgress(p)
	h.openSwitchDetails()
	h.closeSwitchDetails()
	h.confirmDialog.Hide()
	p.Sequence++
	p.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(p)
	if h.switchProgressOps[p.OperationID] != nil {
		t.Fatal("acknowledged attempt reappeared")
	}
	p.AttemptID = "attempt-two"
	p.Sequence++
	p.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(p)
	if h.switchProgressOps[p.OperationID] == nil {
		t.Fatal("a new failed attempt with the same operation ID was hidden")
	}
}

func TestSwitchIndicatorPendingReceiptsLeaveStripButRemainInDetails(t *testing.T) {
	h := &Home{width: 160, confirmDialog: NewConfirmDialog()}
	base := time.Now()
	for i := 0; i < 12; i++ {
		p := switchIndicatorFixture(fmt.Sprintf("session-%d", i), fmt.Sprintf("Session %d", i), "target")
		p.Status, p.UpdatedAt = "pending", base
		p.Steps[9].ID, p.Steps[9].Status = "verifying", "running"
		h.presentHarnessSwitchProgress(p)
	}
	if strip := ansi.Strip(h.renderSwitchStrip()); !strings.Contains(strip, "0 running · 0 complete · 12 pending · 0 failed") {
		t.Fatalf("pending receipts were counted as active: %q", strip)
	}
	h.expireSwitchSuccesses(base.Add(switchPendingVisibility + time.Millisecond))
	if h.switchStripHeight() != 0 || h.renderSwitchStrip() != "" {
		t.Fatal("old pending receipts kept the strip visible")
	}
	h.openSwitchDetails()
	if !h.switchDetailsOpen || strings.Count(h.confirmDialog.noticeBody, "Verification has not been confirmed") != 0 || strings.Count(h.confirmDialog.noticeBody, "readiness was not confirmed") != 12 || strings.Contains(h.confirmDialog.noticeBody, "Verifying [running]") {
		t.Fatal("hidden pending receipts were unavailable or still described as running")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	p := switchIndicatorFixture("session-0", "Session 0", "target")
	p.UpdatedAt = base.Add(switchPendingVisibility + time.Second)
	p.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(p)
	if strip := ansi.Strip(h.renderSwitchStrip()); !strings.Contains(strip, "Session 0") || !strings.Contains(strip, "Preflight") {
		t.Fatalf("new progress remained hidden: %q", strip)
	}
}

func TestSwitchIndicatorCountsCompletedSeparately(t *testing.T) {
	h := &Home{width: 160, confirmDialog: NewConfirmDialog()}
	running := switchIndicatorFixture("running", "Running", "target")
	running.Steps[0].Status = "running"
	complete := switchIndicatorFixture("complete", "Complete", "target")
	complete.Status, complete.Steps[9].Status = "success", "completed"
	h.presentHarnessSwitchProgress(running)
	h.presentHarnessSwitchProgress(complete)
	if strip := ansi.Strip(h.renderSwitchStrip()); !strings.Contains(strip, "1 running · 1 complete · 0 pending · 0 failed") {
		t.Fatalf("completed switch count = %q", strip)
	}
}

func TestSwitchDetailsUseTerminalWidthAndScroll(t *testing.T) {
	c := NewConfirmDialog()
	c.SetSize(160, 32)
	fullText := "TOP MARKER\n" + strings.Repeat("long receipt entry with a path /fixture/runtime/switch/progress.json\n", 80) + "BOTTOM MARKER"
	c.ShowSwitchNotice("Account switch details", fullText)
	first := ansi.Strip(c.View())
	if lipgloss.Width(first) > 160 || lipgloss.Height(first) > 33 || !strings.Contains(first, "TOP MARKER") || strings.Contains(first, "BOTTOM MARKER") {
		t.Fatalf("details did not fit the terminal or clip the body: width=%d height=%d", lipgloss.Width(first), lipgloss.Height(first))
	}
	if width := lipgloss.Width(first); width < 130 {
		t.Fatalf("details failed to use available width: %d", width)
	}
	h := &Home{confirmDialog: c, switchDetailsOpen: true}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEnd})
	last := ansi.Strip(c.View())
	if !strings.Contains(last, "BOTTOM MARKER") || !strings.Contains(last, "Lines ") || !strings.Contains(last, "c copy") || strings.Contains(last, "TOP MARKER") {
		t.Fatal("scrolling did not reveal the end with actions visible")
	}
	c.ScrollSwitchNotice("home")
	if !strings.Contains(ansi.Strip(c.View()), "TOP MARKER") || c.noticeBody != fullText {
		t.Fatal("scrolling changed or lost the full receipt")
	}
	c.noticeBody = "TOP MARKER\n" + strings.Repeat(strings.Repeat("x", 72)+"\n", 30)
	c.SetSize(80, 24)
	if narrow := ansi.Strip(c.View()); lipgloss.Width(narrow) > 80 || lipgloss.Height(narrow) > 24 || !strings.Contains(narrow, "TOP MARKER") {
		t.Fatalf("narrow details overflowed: width=%d height=%d", lipgloss.Width(narrow), lipgloss.Height(narrow))
	}
	t.Logf("wide details first page:\n%s", first)
}

func TestSwitchIndicatorLegacyAcknowledgementWaitsForNewRun(t *testing.T) {
	h := &Home{width: 120, confirmDialog: NewConfirmDialog()}
	p := switchIndicatorFixture("one", "First", "target")
	p.Status, p.Steps[0].Status = "failed", "failed"
	h.presentHarnessSwitchProgress(p)
	h.openSwitchDetails()
	h.closeSwitchDetails()
	h.confirmDialog.Hide()
	acknowledgedAt := p.UpdatedAt
	p.Sequence++
	p.UpdatedAt = acknowledgedAt.Add(time.Second)
	h.presentHarnessSwitchProgress(p)
	if h.switchProgressOps[p.OperationID] != nil {
		t.Fatal("acknowledged legacy failure reappeared after a receipt update")
	}
	p.Status, p.Steps[0].Status = "running", "running"
	p.Sequence++
	h.presentHarnessSwitchProgress(p)
	p.Status, p.Steps[0].Status = "failed", "failed"
	p.Sequence++
	h.presentHarnessSwitchProgress(p)
	if h.switchProgressOps[p.OperationID] == nil {
		t.Fatal("failure from a new legacy run was hidden")
	}
}

func TestSwitchIndicatorSelectsConcurrentRecoveries(t *testing.T) {
	h := NewHome()
	h.width = 120
	first := session.NewInstanceWithTool("First", t.TempDir(), "claude")
	second := session.NewInstanceWithTool("Second", t.TempDir(), "claude")
	h.instanceByID[first.ID], h.instanceByID[second.ID] = first, second
	for _, inst := range []*session.Instance{first, second} {
		p := switchIndicatorFixture(inst.ID, inst.Title, "target")
		p.Status, p.Steps[0].Status = "failed", "failed"
		h.presentHarnessSwitchProgress(p)
		h.switchRecovery[p.OperationID] = switchRecoveryRequest{sessionID: inst.ID, harness: "claude", account: "target", reason: "divergent destination"}
	}
	h.openSwitchDetails()
	if got := strings.Count(h.confirmDialog.noticeBody, "Action:"); got != 2 {
		t.Fatalf("details show %d recovery actions, want 2", got)
	}
	firstChoice := h.selectedSwitchRecoveryID()
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyTab})
	secondChoice := h.selectedSwitchRecoveryID()
	if secondChoice == firstChoice {
		t.Fatal("Tab did not select the other recovery")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if h.confirmDialog.GetConfirmType() != ConfirmArchiveDestinationSwitch || h.confirmDialog.GetTargetID() != h.switchRecovery[secondChoice].sessionID {
		t.Fatal("archive confirmation did not target the selected failed operation")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	if len(h.switchRecovery) != 2 || h.switchRecoveryConfirmID != "" {
		t.Fatal("cancelling archive confirmation discarded a recovery request")
	}
}

func TestSwitchIndicatorFailedSwitchOffersConfirmedRetry(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("Source", t.TempDir(), "claude")
	source.Account = "old-account"
	h.instanceByID[source.ID] = source
	p := switchIndicatorFixture(source.ID, source.Title, "new-account")
	p.Status, p.Steps[0].Status = "failed", "failed"
	h.presentHarnessSwitchProgress(p)
	h.openSwitchDetails()
	if !strings.Contains(h.confirmDialog.noticeBody, "press r to retry this account switch") || !h.confirmDialog.noticeActions {
		t.Fatal("failed switch did not explain its retry action")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if h.confirmDialog.GetConfirmType() != ConfirmSwitchAccount || h.confirmDialog.TargetAccount() != "new-account" || h.switchRecoveryConfirmID != p.OperationID {
		t.Fatal("retry did not open confirmation for the failed target")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	if h.switchRecoveryConfirmID != "" || h.switchProgressOps[p.OperationID] == nil {
		t.Fatal("cancelling retry lost the failure or retained its confirmation")
	}
}

func TestSwitchIndicatorDoesNotRetrySupersededFailure(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("Source", t.TempDir(), "claude")
	source.Account = "old-account"
	h.instanceByID[source.ID] = source
	failed := switchIndicatorFixture(source.ID, source.Title, "new-account")
	failed.Status, failed.Steps[0].Status = "failed", "failed"
	h.presentHarnessSwitchProgress(failed)
	newer := switchIndicatorFixture(source.ID, source.Title, "another-account")
	newer.OperationID = "another-operation"
	newer.UpdatedAt = failed.UpdatedAt.Add(time.Second)
	newer.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(newer)
	h.openSwitchDetails()
	if strings.Contains(h.confirmDialog.noticeBody, "press r to retry") || h.confirmDialog.noticeActions || h.openSwitchRecovery() != nil || h.confirmDialog.GetConfirmType() != ConfirmNotice {
		t.Fatal("superseded failure offered a retry while another switch was active")
	}
	newer.Status = "success"
	newer.Sequence++
	h.presentHarnessSwitchProgress(newer)
	h.expireSwitchSuccesses(newer.UpdatedAt.Add(switchSuccessVisibility))
	if h.selectedSwitchRecoveryID() != "" {
		t.Fatal("expired success revived stale retry")
	}
}

func TestSwitchRetryToDefaultKeepsPolledFailure(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("Source", t.TempDir(), "claude")
	source.Account = "named"
	h.instanceByID[source.ID] = source
	p := switchIndicatorFixture(source.ID, source.Title, "")
	p.Status, p.AttemptID = "failed", "first"
	h.presentHarnessSwitchProgress(p)
	h.openSwitchDetails()
	h.openSwitchRecovery()
	if h.confirmDialog.GetConfirmType() != ConfirmSwitchAccount || h.confirmDialog.TargetAccount() != "" {
		t.Fatal("missing default account retry")
	}
	p.AttemptID = "second"
	h.presentHarnessSwitchProgress(p)
	h.finishSwitchRecovery(p.OperationID, p)
	h.presentHarnessSwitchProgress(p)
	if got := h.switchProgressOps[p.OperationID]; got == nil || got.AttemptID != "second" {
		t.Fatal("retry completion erased the new failure")
	}
}

func TestSwitchIndicatorRetryCompletionRetiresRecovery(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("Source", t.TempDir(), "claude")
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	p := switchIndicatorFixture(source.ID, source.Title, "target")
	p.Status, p.Steps[0].Status = "failed", "failed"
	h.presentHarnessSwitchProgress(p)
	h.switchRecovery[p.OperationID] = switchRecoveryRequest{sessionID: source.ID, harness: "claude", account: "target", reason: "divergent destination"}
	h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account, sourceProject: source.ProjectPath,
		sourceTitle: source.Title, sourceGroup: source.GroupPath, sourceCommand: source.Command,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "claude", account: "target", recoveryOperationID: p.OperationID,
		pending: true, summary: "verification pending",
	})
	if _, ok := h.switchRecovery[p.OperationID]; ok || h.switchProgressOps[p.OperationID] != nil {
		t.Fatal("settled retry retained the old recovery request or failure")
	}
}

func TestSwitchIndicatorKeepsSelectedRowVisibleWhenStripAppears(t *testing.T) {
	isolateSwitchReceipts(t)
	sessions := make([]*session.Instance, 20)
	for i := range sessions {
		sessions[i] = newSwitchedSession("Session " + string(rune('A'+i)))
	}
	h := newHomeFocusedOn(t, sessions, sessions[len(sessions)-1])
	h.height = 12
	h.syncViewport()
	before := h.viewOffset
	p := switchIndicatorFixture(sessions[len(sessions)-1].ID, "Last session", "target")
	p.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(p)
	if h.viewOffset <= before {
		t.Fatalf("strip reduced the list height without moving the viewport: before=%d after=%d", before, h.viewOffset)
	}
}

func TestSwitchIndicatorPollDecodesOnlyChangedReceipt(t *testing.T) {
	isolateSwitchReceipts(t)
	inst := newSwitchedSession("Demo session")
	h := newHomeFocusedOn(t, []*session.Instance{inst}, inst)
	writeSwitchReceipt(t, inst, "fixture-op", "running")
	h.pollHarnessSwitchProgress()
	first := h.switchProgressOps["fixture-op"]
	if first == nil {
		t.Fatal("current receipt was not discovered")
	}
	h.pollHarnessSwitchProgress()
	if h.switchProgressOps["fixture-op"] != first {
		t.Fatal("unchanged receipt was decoded again")
	}
	time.Sleep(time.Millisecond)
	writeSwitchReceipt(t, inst, "fixture-op", "success")
	h.pollHarnessSwitchProgress()
	if next := h.switchProgressOps["fixture-op"]; next == nil || next == first || next.Status != "success" {
		t.Fatalf("changed receipt was not decoded: %#v", next)
	}
}

func TestSwitchIndicatorKeepsReceiptTextOnOneLine(t *testing.T) {
	h := &Home{width: 120, confirmDialog: NewConfirmDialog()}
	p := switchIndicatorFixture("one", "Demo\n\x1b[31msession", "target\naccount")
	p.Steps[0].Name = "Preflight\nagain"
	p.Steps[0].Status = "running"
	h.presentHarnessSwitchProgress(p)
	line := ansi.Strip(h.renderSwitchStrip())
	if strings.Contains(line, "\n") || !strings.Contains(line, "Demo session → target account") || !strings.Contains(line, "Preflight again") {
		t.Fatalf("strip did not sanitize receipt text: %q", line)
	}
	h.width = 50
	p.Status = "failed"
	p.Steps[0].Status = "failed"
	p.Sequence++
	p.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(p)
	line = ansi.Strip(h.renderSwitchStrip())
	t.Logf("narrow failure: %s", line)
	if !strings.Contains(line, "✕") || !strings.Contains(line, "Alt+O details") {
		t.Fatalf("narrow failure lost its state or details hint: %q", line)
	}
}

func BenchmarkSwitchProgressPollUnchanged(b *testing.B) {
	b.Setenv("HOME", b.TempDir())
	b.Setenv("XDG_DATA_HOME", b.TempDir())
	b.Setenv("XDG_CONFIG_HOME", b.TempDir())
	inst := session.NewInstanceWithTool("Benchmark session", b.TempDir(), "claude")
	if _, err := session.RecordHarnessSwitchProgress(inst, "benchmark-op", "target", "preflight", "running", "benchmark"); err != nil {
		b.Fatal(err)
	}
	h := &Home{confirmDialog: NewConfirmDialog(), resumingSessions: map[string]time.Time{inst.ID: time.Now()}, switchProgressSince: time.Now().Add(-time.Minute)}
	h.pollHarnessSwitchProgress()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.pollHarnessSwitchProgress()
	}
}

func TestSwitchIndicatorClaudeOwnership(t *testing.T) {
	const frame = "This session belongs to another account\nStarted as   another account\nLogged in as   example-user\n> Exit Claude Code\n  Change login\n  Copy to example-user and continue\nEnter to confirm · Esc to exit"
	h := &Home{width: 160, confirmDialog: NewConfirmDialog(), instanceByID: map[string]*session.Instance{"sid": {Tool: "claude", Account: "old"}}}
	p := switchIndicatorFixture("sid", "Task", "target")
	p.Status = "pending"
	h.presentHarnessSwitchProgress(p)
	h.expireSwitchSuccesses(p.UpdatedAt.Add(time.Minute))
	h.observeSwitchPreview("other", frame)
	if h.switchStripHeight() != 0 {
		t.Fatal("unrelated preview revived receipt")
	}
	h.observeSwitchPreview("sid", frame)
	if h.switchDetailsOpen || !strings.Contains(h.renderSwitchStrip(), "Claude needs account choice") {
		t.Fatal("expected non-modal guidance")
	}
	h.openSwitchDetails()
	if !strings.Contains(h.confirmDialog.noticeBody, "Change login") || strings.Contains(h.confirmDialog.noticeBody, "example-user") {
		t.Fatal("expected guidance without identity")
	}
	h.closeSwitchDetails()
	h.confirmDialog.Hide()
	h.observeSwitchPreview("sid", frame)
	if h.switchStripHeight() != 0 {
		t.Fatal("dismissal did not stick")
	}
	p.Status = "failed"
	p.Sequence++
	h.presentHarnessSwitchProgress(p)
	h.observeSwitchPreview("sid", frame)
	if h.canRetrySwitch(p) {
		t.Fatal("offered retry during ownership decision")
	}
	h.observeSwitchPreview("sid", "normal prompt")
	if !h.canRetrySwitch(p) || strings.Contains(h.renderSwitchStrip(), "Claude needs account choice") {
		t.Fatal("menu observation survived new preview")
	}
}

// Claude's second question, and the dialog that is back after "Go Back", are
// still the person's to answer. The notice stays until neither is there.
func TestSwitchIndicatorClaudeOwnership_SecondQuestion(t *testing.T) {
	read := func(file string) string {
		screen, err := os.ReadFile("../tmux/testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		return string(screen)
	}
	first, second := read("claude_account_dialog.txt"), read("claude_account_copy_question.txt")
	h := &Home{width: 160, confirmDialog: NewConfirmDialog(), instanceByID: map[string]*session.Instance{"sid": {Tool: "claude", Account: "old"}}}
	p := switchIndicatorFixture("sid", "Task", "target")
	p.Status = "failed"
	h.presentHarnessSwitchProgress(p)
	for i, screen := range []string{first, second, first, second} {
		h.observeSwitchPreview("sid", screen)
		if !strings.Contains(h.renderSwitchStrip(), "Claude needs account choice") {
			t.Errorf("screen %d: the notice is gone while a person has to answer", i+1)
		}
		if h.canRetrySwitch(p) {
			t.Errorf("screen %d: offered a retry while a person has to answer", i+1)
		}
		if details := h.switchDetailsText(); !strings.Contains(details, "Go Back") || strings.Contains(details, "someone@example.com") {
			t.Errorf("screen %d: the details are %q, want the second question explained without a login", i+1, details)
		}
	}
	h.observeSwitchPreview("sid", "  Copied to someone@example.com. The original stays with the account that started it.\n\n────\n❯ \n────\n")
	if strings.Contains(h.renderSwitchStrip(), "Claude needs account choice") {
		t.Error("the notice stayed after the conversation was copied")
	}
}

func TestSwitchListClickSelectsRenderedSession(t *testing.T) {
	isolateSwitchReceipts(t)
	a, b, c := newSwitchedSession("Running task"), newSwitchedSession("Failed task"), newSwitchedSession("Review task")
	h := newHomeFocusedOn(t, []*session.Instance{a, b, c}, a)
	for i, inst := range []*session.Instance{a, b, c} {
		p := switchIndicatorFixture(inst.ID, inst.Title, "destination")
		p.Status = []string{"running", "failed", "pending"}[i]
		if i == 0 {
			p.Steps[0].Status = "running"
		}
		if i == 1 {
			p.FailedStep = "installing"
		}
		h.presentHarnessSwitchProgress(p)
		if i == 2 {
			h.switchOwnership = map[string]bool{p.OperationID: true}
		}
	}
	click := func(y int) {
		h.handleMouse(tea.MouseMsg{X: 4, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	}
	click(switchStripY)
	lines := strings.Split(ansi.Strip(h.renderSwitchStrip()), "\n")
	if len(lines) != 4 || h.switchStripHeight() != 4 {
		t.Fatalf("bad list geometry: %q", lines)
	}
	for i, words := range [][]string{{"Action required", c.Title}, {"Failed", b.Title, "installing"}, {"In progress", a.Title, "Preflight"}} {
		for _, word := range words {
			if !strings.Contains(lines[i+1], word) {
				t.Fatalf("missing %q in %q", word, lines[i+1])
			}
		}
	}
	if h.getSelectedSession() != a || h.switchDetailsOpen {
		t.Fatal("opening list took focus")
	}
	click(switchStripY + 2)
	if h.getSelectedSession() != b || h.switchListExpanded || h.switchDetailsOpen {
		t.Fatal("click did not select failed session")
	}
}

func TestSwitchListScrollAndResize(t *testing.T) {
	h := &Home{width: 80, height: 16, confirmDialog: NewConfirmDialog()}
	for i := 0; i < 12; i++ {
		h.presentHarnessSwitchProgress(switchIndicatorFixture(fmt.Sprint(i), "Long task name", "destination"))
	}
	h.toggleSwitchList()
	for i := 0; i < 20; i++ {
		h.scrollSwitchList(tea.MouseMsg{Y: 3, Button: tea.MouseButtonWheelDown})
	}
	for _, height := range []int{16, 32, 12} {
		h.height = height
		lines := strings.Split(h.renderSwitchStrip(), "\n")
		if len(lines) != h.switchStripHeight() || len(lines) > height/4+1 {
			t.Fatalf("list overflow at %d: %q", height, lines)
		}
		for _, line := range lines {
			if cellWidth(line) > h.width {
				t.Fatalf("wide list row %q", line)
			}
		}
	}
}
