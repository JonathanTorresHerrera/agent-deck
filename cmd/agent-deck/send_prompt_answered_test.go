package main

import (
	"errors"
	"fmt"
	"strings"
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

// Claude shows its folder-trust prompt when it starts, before it takes any
// input, so a status read of "active" before the prompt is no turn of this
// message. It can be the pinned status's hold after earlier work, which holds
// the prompt's own frame active for two polls too, or a pane title that still
// shows an earlier spinner. The prompt stops the message whichever look finds
// it, the last one included.
func TestSendRetries_ThePromptOutranksAnEarlierActiveRead(t *testing.T) {
	prompt := trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n")
	cases := []struct {
		name     string
		statuses []string
		panes    []string
		checks   int
	}{
		{"the prompt read active", []string{"active", "active"}, []string{claudeComposer(""), prompt}, 6},
		{"the prompt read waiting", []string{"active", "waiting"}, []string{claudeComposer(""), prompt}, 6},
		// Two looks in the loop, then the last look finds the prompt.
		{"the prompt on the last look", []string{"active", "waiting"}, []string{claudeComposer(""), claudeComposer(""), prompt}, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: c.statuses, panes: c.panes}
			delivery, err := sendWithRetryTarget(mock, "run the tests", false,
				sendRetryOptions{maxRetries: c.checks, verifyDelivery: true, tool: "claude"})
			if !errors.Is(err, tmux.ErrClaudeTrustPromptAfterText) || delivery != deliverySendFailed {
				t.Fatalf("delivery=%q err=%v, want %q and the error for a prompt that came up after the text", delivery, err, deliverySendFailed)
			}
			if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
				t.Errorf("pressed Enter %d time(s); no key may reach the prompt", got)
			}
		})
	}
}

// bodyAboveEmptyInputBox is the message in the conversation above an empty
// input box: what a pane shows once the agent took the message.
func bodyAboveEmptyInputBox(message string) string {
	div := strings.Repeat("─", 40)
	return "some prior output\n> " + message + "\n" + div + "\n❯ \n" + div + "\n  auto mode on\n"
}

// The hook edge is this message's turn: Claude's own hook writes it when it
// takes a prompt. It ends the check on the look that sees it, even a look that
// finds the prompt (Claude took the message, then started again). The turn's
// record in the transcript is read before each look, so it comes first too.
func TestSendRetries_TheHookEdgeOutranksThePrompt(t *testing.T) {
	const msg = "please re-run the integration suite against staging"
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting"},
		// The look before the send, the message taken, then the prompt.
		panes: []string{
			claudeComposer(""),
			bodyAboveEmptyInputBox(msg),
			trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n"),
		},
	}
	opts := sendRetryOptions{maxRetries: 6, verifyDelivery: true, tool: "claude"}
	// The hook reads idle before the send and busy from the look that finds
	// the prompt.
	opts.targetBusyByHook = func() (bool, bool) { return mock.paneIdx.Load() >= 3, true }
	delivery, err := sendWithRetryTarget(mock, msg, false, opts)
	if err != nil || delivery != deliverySubmitted {
		t.Fatalf("delivery=%q err=%v, want %q", delivery, err, deliverySubmitted)
	}
}
