package main

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Only an error that stopped the message, with nothing wrong with the session,
// leaves a started session to keep: Claude's folder-trust prompt, or a Claude
// pane that can't be confirmed. If the text may have been typed, the result
// must not say that a retry is safe. The journal names what stopped it.
func TestSplitTrustPromptStop(t *testing.T) {
	other := errors.New("tmux failed")
	for name, tc := range map[string]struct {
		err              error
		stopped          bool
		delivery, reason string
	}{
		"nothing typed":       {fmt.Errorf("send: %w", tmux.ErrClaudeTrustPrompt), true, deliveryDialogBlocked, reasonTrustPrompt},
		"maybe typed":         {fmt.Errorf("send: %w", tmux.ErrClaudeTrustPromptAfterText), true, deliverySendFailed, reasonTrustPrompt},
		"pane unconfirmed":    {fmt.Errorf("%w: no live first pane", tmux.ErrAgentPaneUnconfirmed), true, deliveryComposerBlocked, reasonAgentPaneUnconfirmed},
		"pane unread":         {fmt.Errorf("send: %w", tmux.ErrClaudeScreenUnreadAfterText), true, deliverySendFailed, reasonAgentPaneUnconfirmed},
		"pane gone":           {fmt.Errorf("send: %w: %w", tmux.ErrClaudeScreenUnread, tmux.ErrCaptureGone), false, "", ""},
		"pane gone, typed":    {fmt.Errorf("send: %w: %w", tmux.ErrClaudeScreenUnreadAfterText, tmux.ErrCaptureGone), false, "", ""},
		"another error":       {other, false, "", ""},
		"the message is sent": {nil, false, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var logged []string
			journal := sendJournalWriter
			sendJournalWriter = func(_, sessionID string, detail map[string]any) {
				logged = append(logged, fmt.Sprint(sessionID, " ", detail["delivery"], " ", detail["stopped_by"]))
			}
			t.Cleanup(func() { sendJournalWriter = journal })
			journalTrustPromptStop("_test", "deck-session", tc.err)

			messageErr, startErr := splitTrustPromptStop(tc.err)
			if tc.stopped {
				if messageErr != tc.err || startErr != nil {
					t.Fatalf("message error %v, start error %v; want only a message error", messageErr, startErr)
				}
				if res := trustPromptResult(messageErr); res.delivery != tc.delivery || res.reasonCode != tc.reason {
					t.Errorf("result = %q / %q, want %q / %q", res.delivery, res.reasonCode, tc.delivery, tc.reason)
				}
				data := messageNotSentJSON(map[string]interface{}{}, messageErr)
				if data["delivery"] != tc.delivery || data["reason_code"] != tc.reason || data["submitted"] != false ||
					data["confirmation"] != "failed" || data["started"] != true || data["message_sent"] != false {
					t.Errorf("message-not-sent JSON = %v", data)
				}
				// The reason code is also the journal's stopped_by.
				if want := []string{"deck-session " + tc.delivery + " " + tc.reason}; !reflect.DeepEqual(logged, want) {
					t.Errorf("logged %q, want %q", logged, want)
				}
				return
			}
			if messageErr != nil || startErr != tc.err {
				t.Errorf("message error %v, start error %v; want only the start error %v", messageErr, startErr, tc.err)
			}
			if len(logged) != 0 {
				t.Errorf("logged %q for an error that stopped no message", logged)
			}
		})
	}
}

// launch --no-wait sends its own message, and nothing else in launch checks
// that the new process is still alive. A pane refusal on a pane that is gone is
// then a failed start, rolled back; on a live pane it only stopped the message.
// A trust prompt keeps the session as before.
func TestSplitLaunchSendStop(t *testing.T) {
	refusal := fmt.Errorf("%w: the pane is dead", tmux.ErrAgentPaneUnconfirmed)
	prompt := fmt.Errorf("send: %w", tmux.ErrClaudeTrustPromptAfterText)
	codexStop := &send.CodexStop{Delivery: deliveryNotReady, ReasonCode: reasonReadinessTimeout, Err: errors.New("no input box")}
	for name, tc := range map[string]struct {
		err      error
		paneGone bool
		stopped  bool
	}{
		"pane refusal, pane gone": {refusal, true, false},
		"pane refusal, pane live": {refusal, false, true},
		"trust prompt, pane gone": {prompt, true, true},
		"Codex stop, pane gone":   {codexStop, true, false},
		"Codex stop, pane live":   {codexStop, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			messageErr, startErr := splitLaunchSendStop(tc.err, tc.paneGone)
			if tc.stopped && (messageErr != tc.err || startErr != nil) {
				t.Errorf("message error %v, start error %v; want only a message error", messageErr, startErr)
			}
			if !tc.stopped && (messageErr != nil || startErr != tc.err) {
				t.Errorf("message error %v, start error %v; want only a start error", messageErr, startErr)
			}
		})
	}
}

// A prompt that comes up after the text is only visible on the screen. It must
// turn even a send that reported nothing wrong into an error.
func TestTrustPromptStopNow(t *testing.T) {
	prompt := trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n")
	other := errors.New("no evidence of delivery")
	gone := fmt.Errorf("failed to capture pane: %w", tmux.ErrCaptureGone)
	for name, tc := range map[string]struct {
		screen     string
		err        error
		want       []error
		captureErr error
	}{
		"prompt, no error":       {prompt, nil, []error{tmux.ErrClaudeTrustPromptAfterText}, nil},
		"prompt, another error":  {prompt, other, []error{tmux.ErrClaudeTrustPromptAfterText}, nil},
		"prompt, already named":  {prompt, tmux.ErrClaudeTrustPrompt, []error{tmux.ErrClaudeTrustPrompt}, nil},
		"no prompt, no error":    {claudeComposer(""), nil, nil, nil},
		"no prompt, other error": {claudeComposer(""), other, []error{other}, nil},

		// Claude has ended: the start failed. A screen that can't be read says
		// nothing.
		"pane gone, no error":      {want: []error{tmux.ErrCaptureGone}, captureErr: gone},
		"pane gone, another error": {err: other, want: []error{other}, captureErr: gone},
		"unreadable, no error":     {captureErr: errors.New("failed to capture pane: busy")},
	} {
		t.Run(name, func(t *testing.T) {
			err := trustPromptStopNow(&mockSendRetryTarget{panes: []string{tc.screen}, paneErrs: []error{tc.captureErr}}, tc.err)
			if len(tc.want) == 0 && err != nil {
				t.Errorf("err = %v, want none", err)
			}
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Errorf("err = %v, want %v", err, want)
				}
			}
			if tc.err == other && !strings.Contains(err.Error(), other.Error()) {
				t.Errorf("err = %v lost the original error", err)
			}
		})
	}
}

// "continue" is typed after the restart, so if it is refused, the restart still
// worked. Both the text and the JSON must say so, and only then.
func TestRestartOutcome_SaysContinueWasNotDelivered(t *testing.T) {
	for name, refused := range map[string]bool{"refused": true, "delivered": false} {
		t.Run(name, func(t *testing.T) {
			outcome := restartOutcome{Restarted: true, Recorded: true}
			want := map[string]interface{}{"restarted": true, "tmux_name_recorded": true}
			if refused {
				outcome.ContinueErr = tmux.ErrClaudeTrustPrompt
				want["continue_sent"] = false
				want["continue_error"] = tmux.ErrClaudeTrustPrompt.Error()
			}
			var warning bytes.Buffer
			outcome.warnContinue(&warning)
			if got := strings.Contains(warning.String(), "folder-trust prompt"); got != refused {
				t.Errorf("warning = %q, want one that names the prompt: %v", warning.String(), refused)
			}
			payload := map[string]interface{}{}
			outcome.addTo(payload)
			if !reflect.DeepEqual(payload, want) {
				t.Errorf("JSON = %v, want %v", payload, want)
			}
		})
	}
}

// A refused "session context --verify" is logged under the agent-deck session,
// not under the harness's own session ID.
func TestContextVerify_LogsARefusal(t *testing.T) {
	ready := &promptAfterLooks{}
	if _, err := awaitContextVerifySendable(ready, "claude", 5*time.Second); err != nil {
		t.Fatalf("a ready session was refused: %v", err)
	}
	for name, look := range map[string]int{"before the command": 1, "at the command": ready.looks + 1} {
		t.Run(name, func(t *testing.T) {
			var logged []string
			journal := sendJournalWriter
			sendJournalWriter = func(_, sessionID string, detail map[string]any) {
				logged = append(logged, fmt.Sprint(sessionID, " ", detail["delivery"], " ", detail["stopped_by"]))
			}
			t.Cleanup(func() { sendJournalWriter = journal })

			view := parityTestView()
			view.Report.SessionID = "harness-session"
			pane := &promptAfterLooks{promptAt: look}
			code := runContextVerify(NewCLIOutput(false, true), view, pane,
				contextVerifyOptions{SessionID: "deck-session", Yes: true, ReadyWait: 5 * time.Second, Timeout: time.Second}, false)
			if code != contextExitError || pane.sentEnter != "" {
				t.Errorf("exit code = %d, sent %q; want %d and nothing sent", code, pane.sentEnter, contextExitError)
			}
			if want := []string{"deck-session dialog_blocked trust_prompt"}; !reflect.DeepEqual(logged, want) {
				t.Errorf("logged %q, want %q", logged, want)
			}
		})
	}
}

// unconfirmedContextPane is a ready Claude whose pane can't be confirmed as the
// session's Claude pane.
type unconfirmedContextPane struct{ fakeContextLiveSession }

func (*unconfirmedContextPane) PinForSend() (*tmux.PinnedPane, error) {
	return nil, fmt.Errorf("%w: no live first pane", tmux.ErrAgentPaneUnconfirmed)
}

// "session context --verify" refuses when the Claude pane can't be confirmed,
// before it reads the pane or types anything, and logs the refusal under the
// agent-deck session.
func TestContextVerify_LogsAPaneRefusal(t *testing.T) {
	var logged []string
	journal := sendJournalWriter
	sendJournalWriter = func(_, sessionID string, detail map[string]any) {
		logged = append(logged, fmt.Sprint(sessionID, " ", detail["delivery"], " ", detail["stopped_by"]))
	}
	t.Cleanup(func() { sendJournalWriter = journal })

	view := parityTestView()
	view.Report.SessionID = "harness-session"
	pane := &unconfirmedContextPane{fakeContextLiveSession{pane: claudeComposer(""), status: "waiting"}}
	code := runContextVerify(NewCLIOutput(false, true), view, pane,
		contextVerifyOptions{SessionID: "deck-session", Yes: true, ReadyWait: 5 * time.Second, Timeout: time.Second}, false)
	if code != contextExitError || pane.sentEnter != "" || pane.chunked != "" || pane.ctrlC != 0 {
		t.Errorf("exit code = %d, keys %+v; want %d and nothing sent", code, pane.fakeContextLiveSession, contextExitError)
	}
	if want := []string{"deck-session composer_blocked agent_pane_unconfirmed"}; !reflect.DeepEqual(logged, want) {
		t.Errorf("logged %q, want %q", logged, want)
	}
}
