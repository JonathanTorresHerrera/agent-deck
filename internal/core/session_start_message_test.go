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
// confirmed, or its new Claude process runs on another account than it was
// launched with. session.start then keeps the session and says what stopped
// the message, with the delivery and reason code that `session send` reports.
func TestFailMessage_SaysWhatStoppedTheMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		cause            error
		delivery, reason string
	}{
		"trust prompt, nothing typed": {fmt.Errorf("send: %w", tmux.ErrClaudeTrustPrompt), "dialog_blocked", send.CodexDialogTrust},
		"trust prompt, maybe typed":   {fmt.Errorf("send: %w", tmux.ErrClaudeTrustPromptAfterText), "send_failed", send.CodexDialogTrust},
		"pane unconfirmed":            {fmt.Errorf("%w: no live first pane", tmux.ErrAgentPaneUnconfirmed), "composer_blocked", send.AgentPaneUnconfirmed},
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
	for name, err := range map[string]error{"another error": errors.New("tmux failed"), "no error": nil} {
		if MessageStopped(err) {
			t.Errorf("%s: MessageStopped = true: a failed start would keep its session", name)
		}
	}
}
