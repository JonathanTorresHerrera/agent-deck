package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

const (
	codexIdlePane = "• Done.\n\n› \x1b[2mAsk Codex to do anything\x1b[0m\n\n  gpt-5.5 high · ~/scratch\n"
	codexBusyPane = "• Running the synthetic task.\n\n• Working (12s • esc to interrupt)\n\n› \x1b[2mAsk Codex to do anything\x1b[0m\n\n  gpt-5.5 high · ~/scratch\n"

	codexTrustPane = "Folder access\n/tmp/scratch\n\nTrust this folder? Codex can read, edit, and run files here.\n\n" +
		"› 1. Trust and continue\n  2. Back to Agent Command Center\n\n  enter continue · esc back\n"
)

// fakeCodexPane is a Codex pane whose screen follows what happens to it. It
// shows first, one screen per look, then its input box with the text typed so
// far, until a dialog opens.
type fakeCodexPane struct {
	first   []string
	idle    string
	dialog  string
	typed   string
	enters  int // Enters that reached the pane
	swallow int // Enters that Codex drops
	onText  func(*fakeCodexPane)
	onEnter func(*fakeCodexPane)
}

func (p *fakeCodexPane) CapturePaneFresh() (string, error) {
	switch {
	case len(p.first) > 0:
		screen := p.first[0]
		p.first = p.first[1:]
		return screen, nil
	case p.dialog != "":
		return p.dialog, nil
	case p.typed == "" || p.enters > p.swallow:
		return p.idle, nil
	}
	return "• Done.\n\n› " + strings.ReplaceAll(p.typed, "\n", "\n  ") + "\n\n  gpt-5.5 high · ~/scratch\n", nil
}

func (p *fakeCodexPane) GetStatus() (string, error) { return "waiting", nil }

func (p *fakeCodexPane) SendEnter() error {
	p.enters++
	if p.onEnter != nil {
		p.onEnter(p)
	}
	return nil
}

func (p *fakeCodexPane) SendKeysAndEnter(text string) error {
	return p.SendKeysAndEnterChecked(text, p.CapturePaneFresh, func(string, error) (bool, error) { return true, nil })
}

func (p *fakeCodexPane) SendKeysAndEnterChecked(text string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.typed += text
	if p.onText != nil {
		p.onText(p)
	}
	if ok, err := check(capture()); !ok {
		return err
	}
	return p.SendEnter()
}

func deliverToFakeCodex(p *fakeCodexPane, text string) error {
	if p.idle == "" {
		p.idle = codexIdlePane
	}
	return deliverToCodexPane(p, text, testConductorGuardOpts(), 6, 0)
}

func requireDialogError(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "Codex dialog") {
		t.Errorf("err = %v, want one that names the Codex dialog", err)
	}
}

// Watcher events, health alerts and the conductor's clear and heartbeat are
// typed into a conductor from the TUI. A dialog of Codex must not get the text,
// or an Enter.
func TestDeliverToCodexPane_TypesNothingIntoADialog(t *testing.T) {
	for name, first := range map[string][]string{"already open": nil, "opens on an empty screen": {"", "", "", ""}} {
		t.Run(name, func(t *testing.T) {
			p := &fakeCodexPane{first: first, dialog: codexTrustPane}
			requireDialogError(t, deliverToFakeCodex(p, "[slack] u: hi"))
			if p.typed != "" || p.enters != 0 {
				t.Errorf("typed %q and pressed Enter %d times into the dialog", p.typed, p.enters)
			}
		})
	}
}

func TestDeliverToCodexPane_WithholdsEnterFromADialogThatOpensAfterTheText(t *testing.T) {
	p := &fakeCodexPane{onText: func(p *fakeCodexPane) { p.dialog = codexTrustPane }}
	requireDialogError(t, deliverToFakeCodex(p, "[slack] u: hi"))
	if p.enters != 0 {
		t.Errorf("pressed Enter %d times: it accepts the dialog's default", p.enters)
	}
}

// Delivery presses Enter again while it can't tell that Codex took the text. A
// dialog can open before one of those too. This one marks its row with ">",
// which delivery doesn't take for an input box, so it would press blindly.
func TestDeliverToCodexPane_NoRetryEnterIntoADialog(t *testing.T) {
	p := &fakeCodexPane{onEnter: func(p *fakeCodexPane) {
		p.dialog = strings.Replace(codexTrustPane, "›", ">", 1)
	}}
	requireDialogError(t, deliverToFakeCodex(p, "[slack] u: hi"))
	if p.enters != 1 {
		t.Errorf("pressed Enter %d times, want only the one before the dialog opened", p.enters)
	}
}

// A startup dialog that is open after the Enter means Codex never got the text,
// even though its selected option looks like a cleared input box.
func TestDeliverToCodexPane_ReportsADialogThatOpensAfterEnter(t *testing.T) {
	p := &fakeCodexPane{onEnter: func(p *fakeCodexPane) { p.dialog = codexTrustPane }}
	requireDialogError(t, deliverToFakeCodex(p, "[slack] u: hi"))
	if p.enters != 1 {
		t.Errorf("pressed Enter %d times, want only the one before the dialog opened", p.enters)
	}
}

func TestDeliverToCodexPane_StillDelivers(t *testing.T) {
	for name, tc := range map[string]struct {
		pane   *fakeCodexPane
		text   string
		enters int
	}{
		"idle":              {&fakeCodexPane{}, "[slack] u: hi", 1},
		"during a turn":     {&fakeCodexPane{idle: codexBusyPane}, "[slack] u: hi", 1},
		"looks like a menu": {&fakeCodexPane{}, "1. fix the parser\n2. run the linter\n3. push", 1},
		"dropped Enter":     {&fakeCodexPane{swallow: 1}, "[slack] u: hi", 2},
	} {
		t.Run(name, func(t *testing.T) {
			if err := deliverToFakeCodex(tc.pane, tc.text); err != nil {
				t.Errorf("err = %v", err)
			}
			if tc.pane.typed != tc.text || tc.pane.enters != tc.enters {
				t.Errorf("typed %q with %d Enters, want %q with %d", tc.pane.typed, tc.pane.enters, tc.text, tc.enters)
			}
		})
	}
}
