package ui

import (
	"errors"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// claudeTrustPane is Claude's full-screen folder-trust prompt as tmux captures
// it, with "No, exit" selected by marker and blank rows below.
func claudeTrustPane(marker string) string {
	return " Accessing workspace:\n\n /work/project\n\n" +
		" Quick safety check: Is this a project you created or one you trust?\n\n" +
		" " + marker + " No, exit\n   Yes, I trust this folder\n\n" +
		" Enter to confirm · Esc to cancel\n\n\n\n"
}

// The inline prompt, watcher dispatch, health alerts and the conductor's clear
// and heartbeat all deliver through this function.
func TestDeliverToConductorPane_RefusesAtClaudeTrustPrompt(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			p := &fakeConductorPane{captures: []string{claudeTrustPane(marker)}}
			err := deliverToConductorPaneGuarded(p, "[slack] u: hi", testConductorGuardOpts(), 5, 0)
			if err == nil || !strings.Contains(err.Error(), "folder-trust prompt") {
				t.Errorf("err = %v, want a refusal that names the folder-trust prompt", err)
			}
			if p.sendKeysCalls+p.enterCalls+p.ctrlCCalls+p.chunkedCalls != 0 {
				t.Errorf("keys reached the trust prompt: %+v", p)
			}
		})
	}
}

// The prompt can come up after the text was typed. No retry Enter may answer
// it, the "❯ No, exit" row is not a cleared composer, and the error says that
// the prompt stopped the message, not that it timed out.
func TestDeliverToConductorPane_NoEnterOnceTrustPromptIsUp(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			p := &fakeConductorPane{captures: []string{claudeTrustPane(marker)}}
			err := deliverToConductorPaneTuned(p, "[slack] u: hi", 5, 0)
			if err == nil {
				t.Error("reported a message as submitted while the trust prompt was up")
			}
			if !errors.Is(err, tmux.ErrClaudeTrustPromptAfterText) {
				t.Errorf("err = %v, want the error for a prompt that came up after the text", err)
			}
			if p.enterCalls != 0 {
				t.Errorf("pressed Enter %d time(s) at the trust prompt", p.enterCalls)
			}
		})
	}
}

// Claude shows its folder-trust prompt when it starts, before it takes any
// input, so an "active" status beside it is no delivery: a pane title can still
// show an earlier spinner. The screen is looked at first.
func TestDeliverToConductorPane_ThePromptOutranksAnActiveStatus(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			p := &fakeConductorPane{statuses: []string{"active"}, captures: []string{claudeTrustPane(marker)}}
			err := deliverToConductorPaneTuned(p, "[slack] u: hi", 5, 0)
			if !errors.Is(err, tmux.ErrClaudeTrustPromptAfterText) {
				t.Fatalf("err = %v, want the error for a prompt that came up after the text", err)
			}
			if p.enterCalls != 0 {
				t.Errorf("pressed Enter %d time(s) at the trust prompt", p.enterCalls)
			}
		})
	}
}

// A screen that can't be read leaves the status to decide, as before.
func TestDeliverToConductorPane_ActiveStatusDecidesWhenTheScreenCantBeRead(t *testing.T) {
	p := &fakeConductorPane{statuses: []string{"active"}, captureErr: errors.New("capture failed")}
	if err := deliverToConductorPaneTuned(p, "[slack] u: hi", 5, 0); err != nil {
		t.Fatalf("an active status with an unreadable screen failed the delivery: %v", err)
	}
}

func TestDeliverToConductorPane_QuotedTrustPromptStillDelivers(t *testing.T) {
	p := &fakeConductorPane{captures: []string{claudeTrustPane("❯") + emptyComposer()}}
	if err := deliverToConductorPaneGuarded(p, "[slack] u: hi", testConductorGuardOpts(), 5, 0); err != nil {
		t.Fatalf("a quoted prompt above an empty input box blocked the message: %v", err)
	}
	if p.sendKeysCalls != 1 {
		t.Fatalf("SendKeysAndEnter calls = %d, want 1", p.sendKeysCalls)
	}
}

// TestTrustPromptSend_RemoteSessionsNotApplicable documents, per the
// internal/ui RemoteSession guideline, why the trust-prompt guard has no
// RemoteSession case in the TUI. Every TUI path it changes sends to a local
// session's tmux pane. Quick approve and the inline prompt act only on
// ItemTypeSession and ItemTypeWindow rows, which carry a *session.Instance.
// The conductor's heartbeat and clear, watcher events and health alerts go
// through deliverInBackground and deliverToConductorPaneGuarded to the local
// conductor session's pane. A row under remotes/<name> is an
// ItemTypeRemoteSession, which carries only a *session.RemoteSessionInfo and
// has no pane here to type into, so none of these paths can reach it. An
// SSH-backed session is a local Instance whose pane runs ssh, and the guard
// covers it like any local session (cmd/agent-deck/trust_prompt_ssh_test.go).
// Mirrors TestQuickApprove_RemoteSession_NotHandled.
func TestTrustPromptSend_RemoteSessionsNotApplicable(t *testing.T) {
	t.Skip("RemoteSession N/A: quick approve, the inline prompt, conductor heartbeats and clears, " +
		"watcher events and health alerts only send to local session rows and their tmux panes; " +
		"a remote row (ItemTypeRemoteSession) has no pane here to type into")
}
