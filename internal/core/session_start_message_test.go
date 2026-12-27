package core

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A message can be stopped with nothing wrong with its session: Claude's
// folder-trust prompt stopped it, the session's Claude pane couldn't be
// confirmed, a look at its Codex pane stopped it, or its new Claude process runs
// on another account than it was launched with. session.start then keeps the
// session and says what stopped the message, with the delivery and reason code
// that `session send` reports.
func TestFailMessage_SaysWhatStoppedTheMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		cause            error
		delivery, reason string
	}{
		"trust prompt, nothing typed": {fmt.Errorf("send: %w", tmux.ErrClaudeTrustPrompt), "dialog_blocked", send.CodexDialogTrust},
		"trust prompt, maybe typed":   {fmt.Errorf("send: %w", tmux.ErrClaudeTrustPromptAfterText), "send_failed", send.CodexDialogTrust},
		"menu, nothing typed":         {fmt.Errorf("send: %w", tmux.ErrClaudeMenu), "dialog_blocked", send.ClaudeMenu},
		"menu, maybe typed":           {fmt.Errorf("send: %w", tmux.ErrClaudeMenuAfterText), "send_failed", send.ClaudeMenu},
		"pane unconfirmed":            {fmt.Errorf("%w: no live first pane", tmux.ErrAgentPaneUnconfirmed), "composer_blocked", send.AgentPaneUnconfirmed},
		"pane unread, maybe typed":    {fmt.Errorf("send: %w", tmux.ErrClaudeScreenUnreadAfterText), "send_failed", send.AgentPaneUnconfirmed},
		"Codex dialog, nothing typed": {fmt.Errorf("start: %w", &send.CodexStop{Delivery: "dialog_blocked", ReasonCode: send.CodexDialogUpdatePrompt, Err: errors.New("a dialog is open")}), "dialog_blocked", send.CodexDialogUpdatePrompt},
		"Codex dialog, maybe typed":   {fmt.Errorf("start: %w", &send.CodexStop{Delivery: "send_failed", ReasonCode: send.CodexDialogTrust, Err: errors.New("a dialog opened")}), "send_failed", send.CodexDialogTrust},
		"process on another account":  {&session.ProcessAccountMismatchError{SessionID: "s-1"}, "composer_blocked", send.ProcessAccountMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			if !MessageStopped(tc.cause) {
				t.Fatalf("MessageStopped(%v) = false: the start would be reported as failed", tc.cause)
			}
			if delivery, reason := MessageStopDelivery(tc.cause); delivery != tc.delivery || reason != tc.reason {
				t.Errorf("MessageStopDelivery = %q / %q, want %q / %q", delivery, reason, tc.delivery, tc.reason)
			}
			err := failMessage(context.Background(), "_test", SessionStartOut{ID: "s-1", Title: "work", Tmux: "agentdeck_work"}, tc.cause)
			var ce *Error
			if !errors.As(err, &ce) || ce.Code != CodeMessageNotSent || !errors.Is(err, tc.cause) {
				t.Fatalf("err = %v, want %s wrapping the cause", err, CodeMessageNotSent)
			}
			want := MessageNotSent{ID: "s-1", Title: "work", Tmux: "agentdeck_work", Started: true, Delivery: tc.delivery, ReasonCode: tc.reason}
			if data, ok := ce.Data.(*MessageNotSent); !ok || *data != want {
				t.Errorf("data = %+v, want %+v", ce.Data, want)
			}
		})
	}
	for name, err := range map[string]error{
		"another error":                      errors.New("tmux failed"),
		"no error":                           nil,
		"Claude pane is gone, nothing typed": fmt.Errorf("send: %w: %w", tmux.ErrClaudeScreenUnread, tmux.ErrCaptureGone),
		"Claude pane is gone, maybe typed":   fmt.Errorf("send: %w: %w", tmux.ErrClaudeScreenUnreadAfterText, tmux.ErrCaptureGone),
		"Codex pane is gone":                 &send.CodexStop{Delivery: "composer_blocked", ReasonCode: send.PaneUnreadable, Err: fmt.Errorf("capture: %w", tmux.ErrCaptureGone)},
	} {
		if MessageStopped(err) {
			t.Errorf("%s: MessageStopped = true: a failed start would keep its session", name)
		}
	}
}
