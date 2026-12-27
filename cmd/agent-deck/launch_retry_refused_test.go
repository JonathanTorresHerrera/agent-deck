package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The launch check retries a message that Claude has not taken, once (see
// verifyPromptConsumedAfterLaunchAttributed). The retry is a send like any
// other, so Claude's folder-trust prompt or an unconfirmed Claude pane can
// refuse it. A refused retry submitted nothing: the launch must report the
// message as stopped, whatever the pane shows afterwards.

// paneThreeLineMarkerComposer is a composer holding threeLineMessage behind
// Claude's paste marker, not submitted.
const paneThreeLineMarkerComposer = "welcome to claude\n" +
	"─────────────────────────\n" +
	"❯ [Pasted text #1 +2 lines]\n" +
	"─────────────────────────\n"

// refusedRetryPane shows before until the check's retry, and after from then
// on. A person can answer the trust prompt in between, so after can read as a
// delivery although the retry submitted nothing.
type refusedRetryPane struct {
	*mockSendRetryTarget
	before, after string
	// okSends is how many SendKeysAndEnter calls go through before the retry.
	// A launch's own send comes first.
	okSends int32
	// enterRetry: the retry is a bare Enter, so SendEnter returns retryErr.
	// Otherwise every Enter goes through.
	enterRetry bool
	retryErr   error

	sends, enters, looksAfter atomic.Int32
	retried                   atomic.Bool
}

func (p *refusedRetryPane) SendKeysAndEnter(string) error {
	if p.sends.Add(1) <= p.okSends || p.enterRetry {
		return nil
	}
	p.retried.Store(true)
	return p.retryErr
}

func (p *refusedRetryPane) SendEnter() error {
	p.enters.Add(1)
	if !p.enterRetry {
		return nil
	}
	p.retried.Store(true)
	return p.retryErr
}

func (p *refusedRetryPane) CapturePaneFresh() (string, error) {
	if p.retried.Load() {
		p.looksAfter.Add(1)
		return p.after, nil
	}
	return p.before, nil
}

// A retry that Claude's folder-trust prompt refused says so, as the check does
// when it sees the prompt itself. The launch's own send may have typed the
// text, so the error is the one for a prompt after the text.
func TestLaunchRetryRefused_ByTheTrustPrompt(t *testing.T) {
	const msg = "explain this code"
	for name, tc := range map[string]struct {
		message, before, after string
		enterRetry             bool
		refusal                error
	}{
		"retype, refused before the text": {msg, paneUnsent(msg), paneConsumed, false, tmux.ErrClaudeTrustPrompt},
		"retype, refused before Enter":    {msg, paneUnsent(msg), paneConsumed, false, tmux.ErrClaudeTrustPromptAfterText},
		"bare Enter, refused":             {threeLineMessage, paneThreeLineMarkerComposer, paneFullMarker, true, tmux.ErrClaudeTrustPrompt},
	} {
		t.Run(name, func(t *testing.T) {
			pane := &refusedRetryPane{
				mockSendRetryTarget: &mockSendRetryTarget{},
				before:              tc.before,
				after:               tc.after,
				enterRetry:          tc.enterRetry,
				retryErr:            tc.refusal,
			}
			var warn bytes.Buffer
			err := verifyPromptConsumedAfterLaunchAttributed(pane, tc.message, true, 20*time.Millisecond, time.Millisecond, &warn)
			if !errors.Is(err, tmux.ErrClaudeTrustPromptAfterText) {
				t.Errorf("err = %v, want the error for a prompt that came up after the text", err)
			}
			if sent := pane.sends.Load() + pane.enters.Load(); !pane.retried.Load() || sent != 1 {
				t.Errorf("retried %v with %d send(s), want one refused retry", pane.retried.Load(), sent)
			}
			if got := warn.String(); !strings.Contains(got, "folder-trust prompt") || strings.Count(got, "\n") != 1 {
				t.Errorf("warning %q, want one line that names the folder-trust prompt", got)
			}
		})
	}
}

// A retry refused because the session's Claude pane can't be confirmed typed
// nothing. The check returns that refusal, so the launch reports the message
// as stopped (core.MessageStopped), not as a warning.
func TestLaunchRetryRefused_ByAnUnconfirmedPane(t *testing.T) {
	const msg = "explain this code"
	refusal := fmt.Errorf("%w: pane %%1 of deck-test:^ has exited", tmux.ErrAgentPaneUnconfirmed)
	pane := &refusedRetryPane{
		mockSendRetryTarget: &mockSendRetryTarget{},
		before:              paneUnsent(msg),
		after:               paneUnsent(msg),
		retryErr:            refusal,
	}
	var warn bytes.Buffer
	err := verifyPromptConsumedAfterLaunchAttributed(pane, msg, true, 20*time.Millisecond, time.Millisecond, &warn)
	if !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) || !core.MessageStopped(err) {
		t.Errorf("err = %v, want the pane refusal, which stopped the message", err)
	}
	if !pane.retried.Load() || pane.sends.Load() != 1 {
		t.Errorf("retried %v with %d send(s), want one refused retry", pane.retried.Load(), pane.sends.Load())
	}
}

// Any other error from the retry is left as it was: the check looks at the
// pane again and goes by what it shows. That includes a retry refused because the
// screen couldn't be read, before or after its text. The launch must not say that
// the message was not sent then: it was typed once, and someone would send it
// twice.
func TestLaunchRetryRefused_OtherErrorsAreLeftToThePoll(t *testing.T) {
	const msg = "explain this code"
	boom, unread := errors.New("tmux: boom"), fmt.Errorf("%w: busy", tmux.ErrClaudeScreenUnread)
	typed := tmux.ErrClaudeScreenUnreadAfterText
	for name, tc := range map[string]struct {
		refusal        error
		after, warning string
		bareEnter      bool // the message is behind Claude's paste marker, so the retry is one Enter
	}{
		"taken after all":                       {refusal: boom, after: paneConsumed},
		"still unsent":                          {refusal: boom, after: paneUnsent(msg), warning: "may not have been consumed"},
		"screen unread, but taken":              {refusal: unread, after: paneConsumed},
		"screen unread, still unsent":           {refusal: unread, after: paneUnsent(msg), warning: "may not have been consumed"},
		"unread before Enter, but taken":        {refusal: typed, after: paneConsumed},
		"unread before Enter, still unsent":     {refusal: typed, after: paneUnsent(msg), warning: "may not have been consumed"},
		"unread before a bare Enter, but taken": {refusal: typed, after: paneFullMarker, bareEnter: true},
		"unread before a bare Enter, not taken": {refusal: typed, after: paneThreeLineMarkerComposer, bareEnter: true, warning: "may not have been consumed"},
	} {
		t.Run(name, func(t *testing.T) {
			message, before := msg, paneUnsent(msg)
			if tc.bareEnter {
				message, before = threeLineMessage, paneThreeLineMarkerComposer
			}
			pane := &refusedRetryPane{
				mockSendRetryTarget: &mockSendRetryTarget{},
				before:              before,
				after:               tc.after,
				enterRetry:          tc.bareEnter,
				retryErr:            tc.refusal,
			}
			var warn bytes.Buffer
			if err := verifyPromptConsumedAfterLaunchAttributed(pane, message, true, 20*time.Millisecond, time.Millisecond, &warn); err != nil {
				t.Errorf("err = %v, want none", err)
			}
			if !pane.retried.Load() {
				t.Error("the message was not retried")
			}
			if pane.looksAfter.Load() == 0 {
				t.Error("the check did not look at the pane after the failed retry")
			}
			if got := warn.String(); (tc.warning == "") != (got == "") || !strings.Contains(got, tc.warning) {
				t.Errorf("warning %q, want %q", got, tc.warning)
			}
		})
	}
}

// A retry that finds Claude's pane gone is no stopped message: Claude has ended,
// so the launch failed. The check doesn't look at the pane again, and doesn't
// warn about a welcome screen that isn't there.
func TestLaunchRetryRefused_ByAPaneThatIsGone(t *testing.T) {
	const msg = "explain this code"
	unread, typed := fmt.Errorf("%w: can't find pane: %%1: %w", tmux.ErrClaudeScreenUnread, tmux.ErrCaptureGone),
		fmt.Errorf("%w: %w", tmux.ErrClaudeScreenUnreadAfterText, tmux.ErrCaptureGone)
	for name, tc := range map[string]struct {
		message, before string
		bareEnter       bool
		refusal         error
	}{
		"before the text":     {msg, paneUnsent(msg), false, unread},
		"before its Enter":    {msg, paneUnsent(msg), false, typed},
		"before a bare Enter": {threeLineMessage, paneThreeLineMarkerComposer, true, typed},
	} {
		t.Run(name, func(t *testing.T) {
			pane := &refusedRetryPane{
				mockSendRetryTarget: &mockSendRetryTarget{},
				before:              tc.before,
				enterRetry:          tc.bareEnter,
				retryErr:            tc.refusal,
			}
			var warn bytes.Buffer
			err := verifyPromptConsumedAfterLaunchAttributed(pane, tc.message, true, 20*time.Millisecond, time.Millisecond, &warn)
			if !errors.Is(err, tmux.ErrCaptureGone) {
				t.Fatalf("err = %v, want the pane that is gone", err)
			}
			if sent := pane.sends.Load() + pane.enters.Load(); !pane.retried.Load() || sent != 1 {
				t.Errorf("retried %v with %d send(s), want one refused retry", pane.retried.Load(), sent)
			}
			if looks := pane.looksAfter.Load(); looks != 0 || warn.Len() != 0 {
				t.Errorf("%d look(s) after the retry and warning %q, want neither", looks, warn.String())
			}
			assertFailedStart(t, err)
		})
	}
}

// assertFailedStart checks that a launch whose Claude pane is gone fails with
// err, and doesn't report a session that started without its message.
func assertFailedStart(t *testing.T, err error) {
	t.Helper()
	if messageErr, startErr := splitLaunchSendStop(err, true); messageErr != nil || startErr != err {
		t.Errorf("message error %v, start error %v; want only a start error", messageErr, startErr)
	}
}

// goneAfterSendPane is a Claude pane that ends as soon as the launch's message
// is typed.
type goneAfterSendPane struct {
	*mockSendRetryTarget
	sends atomic.Int32
}

func (p *goneAfterSendPane) SendKeysAndEnter(string) error {
	p.sends.Add(1)
	return nil
}

func (p *goneAfterSendPane) CapturePaneFresh() (string, error) {
	if p.sends.Load() > 0 {
		return "", fmt.Errorf("failed to capture pane: %w", tmux.ErrCaptureGone)
	}
	return paneConsumed, nil
}

// Through the launch: Claude ends after its message was sent. There is nothing
// to retry in, and the launch must not report success for a session that isn't
// running. It waits out the check's first look, which takes 10 s.
func TestLaunchNoWait_FailsWhenClaudeEndsAfterItsMessage(t *testing.T) {
	t.Parallel()
	pane := &goneAfterSendPane{mockSendRetryTarget: &mockSendRetryTarget{statuses: []string{"waiting"}}}
	err := sendLaunchMessage(pane, "claude", "explain this code")
	if !errors.Is(err, tmux.ErrCaptureGone) {
		t.Fatalf("err = %v, want the pane that is gone", err)
	}
	if got := pane.sends.Load(); got != 1 {
		t.Errorf("%d sends, want the launch's own only", got)
	}
	assertFailedStart(t, err)
}

// Through the launch: a --no-wait launch whose retry is refused started its
// session without the message. The launch keeps the session
// (splitLaunchSendStop), and its result and journal entry name what stopped
// the message (trustPromptResult). Each case waits out the check's first look,
// which takes 10 s.
func TestLaunchRetryRefused_LaunchReportsAStoppedMessage(t *testing.T) {
	const msg = "explain this code"
	for name, tc := range map[string]struct {
		refusal, want    error
		after            string
		delivery, reason string
	}{
		"trust prompt": {
			tmux.ErrClaudeTrustPrompt, tmux.ErrClaudeTrustPromptAfterText,
			paneConsumed, deliverySendFailed, reasonTrustPrompt,
		},
		"pane unconfirmed": {
			fmt.Errorf("%w: pane %%1 of deck-test:^ has exited", tmux.ErrAgentPaneUnconfirmed), tmux.ErrAgentPaneUnconfirmed,
			paneUnsent(msg), deliveryComposerBlocked, reasonAgentPaneUnconfirmed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pane := &refusedRetryPane{
				mockSendRetryTarget: &mockSendRetryTarget{statuses: []string{"waiting"}},
				before:              paneUnsent(msg),
				after:               tc.after,
				okSends:             1,
				retryErr:            tc.refusal,
			}
			err := sendLaunchMessage(pane, "claude", msg)
			if !pane.retried.Load() || pane.sends.Load() != 2 {
				t.Fatalf("%d send(s), retried %v; want the launch's send and one refused retry", pane.sends.Load(), pane.retried.Load())
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			messageErr, startErr := splitLaunchSendStop(err, false)
			if messageErr != err || startErr != nil {
				t.Fatalf("message error %v, start error %v; want only a message error", messageErr, startErr)
			}
			if res := trustPromptResult(messageErr); res.delivery != tc.delivery || res.reasonCode != tc.reason {
				t.Errorf("result = %q / %q, want %q / %q", res.delivery, res.reasonCode, tc.delivery, tc.reason)
			}
		})
	}
}
