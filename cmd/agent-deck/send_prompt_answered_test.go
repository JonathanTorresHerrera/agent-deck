package main

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Claude's folder-trust prompt can come up after a send typed its text, and a
// person can answer it while the send is still looking. Their answer brings up
// an empty input box, which reads as the message taken. The prompt stopped the
// message all the same, so whichever look finds it, the send must say so.

// promptAnsweredDuringSend is what such a send sees after its earlier looks:
// its text in the input box, the prompt, then an empty input box.
func promptAnsweredDuringSend(message string, earlierLooks int) []string {
	panes := make([]string, 0, earlierLooks+3)
	for i := 0; i < earlierLooks; i++ {
		panes = append(panes, claudeComposer(""))
	}
	return append(panes,
		claudeComposer(message),
		trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n"),
		claudeComposer(""))
}

func TestSendRetries_PromptAnsweredDuringTheSendStillStopsIt(t *testing.T) {
	const msg = "please re-run the integration suite against staging"
	for _, noWait := range []bool{false, true} {
		t.Run(fmt.Sprintf("noWait=%v", noWait), func(t *testing.T) {
			// The composer guard looks once before the text is typed, and
			// --no-wait looks for the input box before that.
			earlier := 1
			if noWait {
				earlier = 2
			}
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: promptAnsweredDuringSend(msg, earlier)}
			res, err := executeSend(mock, "claude", msg, noWait,
				testGuardTuning(sendRetryOptions{maxRetries: 6, verifyDelivery: true}))
			if !errors.Is(err, tmux.ErrClaudeTrustPromptAfterText) {
				t.Fatalf("delivery=%q err=%v, want the error for a prompt that came up after the text", res.delivery, err)
			}
			if res.delivery != deliverySendFailed || res.reasonCode != reasonTrustPrompt {
				t.Errorf("delivery=%q reason_code=%q, want %q and %q", res.delivery, res.reasonCode, deliverySendFailed, reasonTrustPrompt)
			}
			// The Enter for the text in the input box, and none after the prompt.
			if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 1 {
				t.Errorf("pressed Enter %d time(s), want once, before the prompt came up", got)
			}
		})
	}
}

// A --no-wait launch sends its message the same way before its own check
// looks, and that check would take the empty input box for the message taken.
func TestLaunchMessage_PromptAnsweredDuringTheSendStillStopsIt(t *testing.T) {
	const msg = "explain this code"
	// The launch looks once before typing, for a paste marker.
	mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: promptAnsweredDuringSend(msg, 1)}
	err := sendLaunchMessage(mock, "claude", msg)
	if !errors.Is(err, tmux.ErrClaudeTrustPromptAfterText) {
		t.Fatalf("err = %v, want the error for a prompt that came up after the text", err)
	}
	messageErr, startErr := splitLaunchSendStop(err, false)
	if messageErr != err || startErr != nil {
		t.Fatalf("message error %v, start error %v; want only a message error", messageErr, startErr)
	}
	if res := trustPromptResult(messageErr); res.delivery != deliverySendFailed || res.reasonCode != reasonTrustPrompt {
		t.Errorf("result = %q / %q, want %q / %q", res.delivery, res.reasonCode, deliverySendFailed, reasonTrustPrompt)
	}
}

// A turn that started is the message taken. A prompt seen after that is the
// turn's business, as in the verdict at the end of the send's looks.
func TestSendRetries_AStartedTurnOutranksALaterPrompt(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"active", "waiting"},
		panes: []string{
			claudeComposer(""),
			trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n"),
			claudeComposer(""),
		},
	}
	delivery, err := sendWithRetryTarget(mock, "run the tests", false,
		sendRetryOptions{maxRetries: 6, verifyDelivery: true, tool: "claude"})
	if err != nil || delivery != deliverySubmitted {
		t.Fatalf("delivery=%q err=%v, want %q", delivery, err, deliverySubmitted)
	}
}
