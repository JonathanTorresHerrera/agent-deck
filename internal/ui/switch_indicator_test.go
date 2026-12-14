package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/clipboard"
	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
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
	if strip := ansi.Strip(h.renderSwitchStrip()); !strings.Contains(strip, "2 active") {
		t.Fatalf("concurrent strip = %q", strip)
	} else {
		t.Logf("concurrent: %s", strip)
	}
	a.Status, a.Steps[0].Status, a.FailedStep, a.Reason = "failed", "failed", a.Steps[0].ID, "fixture failure"
	a.Sequence++
	a.UpdatedAt = time.Now()
	h.presentHarnessSwitchProgress(a)
	if strip := ansi.Strip(h.renderSwitchStrip()); !strings.Contains(strip, "1 failed") {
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
	if got := h.mouseYToItemIndex(h.getListContentStartY()); got != 0 {
		t.Fatalf("first list row maps to item %d, want 0", got)
	}
	h.openSwitchDetails()
	t.Logf("AFTER requested details:\n%s", ansi.Strip(h.View()))
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	t.Logf("AFTER details closed:\n%s", strings.Join(strings.Split(ansi.Strip(h.View()), "\n")[:4], "\n"))
	if h.confirmDialog.IsVisible() {
		t.Fatal("details did not close")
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
