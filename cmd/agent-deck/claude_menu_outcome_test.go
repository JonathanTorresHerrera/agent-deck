package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The menu came up after the guard's look at the pane.
func TestExecuteSend_ClaudeMenuDuringTheSend(t *testing.T) {
	for want, refusal := range map[string]error{
		deliveryDialogBlocked: tmux.ErrClaudeMenu,
		deliverySendFailed:    tmux.ErrClaudeMenuAfterText,
	} {
		t.Run(want, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("")},
				sendKeysErr: fmt.Errorf("send: %w", refusal)}
			res, err := executeSend(mock, "claude", "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 3}))
			if res.delivery != want || res.reasonCode != send.ClaudeMenu || !errors.Is(err, refusal) {
				t.Errorf("delivery=%q reason_code=%q err=%v, want %q, %q and the refusal", res.delivery, res.reasonCode, err, want, send.ClaudeMenu)
			}
		})
	}
}

// The pane could not be read during the send. Before the text, a queued message
// is tried again, so it isn't lost. After it, the message must not be typed a
// second time.
func TestExecuteSend_UnreadableScreen(t *testing.T) {
	for name, tc := range map[string]struct {
		refusal  error
		delivery string
		queued   childOutcome
	}{
		"before the text": {fmt.Errorf("%w: its screen could not be read: busy", tmux.ErrAgentPaneUnconfirmed), deliveryComposerBlocked, childNotSent},
		"after the text":  {tmux.ErrClaudeScreenUnreadAfterText, deliverySendFailed, childUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("")},
				sendKeysErr: fmt.Errorf("send: %w", tc.refusal)}
			res, err := executeSend(mock, "claude", "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 3}))
			if res.delivery != tc.delivery || res.reasonCode != reasonAgentPaneUnconfirmed || !errors.Is(err, tc.refusal) {
				t.Errorf("delivery=%q reason_code=%q err=%v, want %q, %q and the refusal", res.delivery, res.reasonCode, err, tc.delivery, reasonAgentPaneUnconfirmed)
			}
			if stopped := sendEventDetail(res, err, time.Now())["stopped_by"]; stopped != reasonAgentPaneUnconfirmed {
				t.Errorf("journal stopped_by = %v, want %v", stopped, reasonAgentPaneUnconfirmed)
			}
			fields := res.jsonFields()
			fields["success"] = false
			if outcome, _ := classifyChild(fields, 1); outcome != tc.queued {
				t.Errorf("the queue takes %v for outcome %v, want %v", fields, outcome, tc.queued)
			}
		})
	}
}

// A launch presses Enter before its check, so a menu at the retry can be
// Claude asking for a permission for that message. The launch must not say the
// message was not sent: someone would send it twice.
func TestLaunchRetryRefused_ByAClaudeMenu(t *testing.T) {
	const msg = "explain this code"
	for name, tc := range map[string]struct {
		message, before string
		enterRetry      bool
		refusal         error
	}{
		"retype, refused before the text": {msg, paneUnsent(msg), false, tmux.ErrClaudeMenu},
		"retype, refused before Enter":    {msg, paneUnsent(msg), false, tmux.ErrClaudeMenuAfterText},
		"bare Enter, refused":             {threeLineMessage, paneThreeLineMarkerComposer, true, tmux.ErrClaudeMenuAfterText},
	} {
		t.Run(name, func(t *testing.T) {
			pane := &refusedRetryPane{
				mockSendRetryTarget: &mockSendRetryTarget{},
				before:              tc.before,
				after:               claudePermissionMenu,
				enterRetry:          tc.enterRetry,
				retryErr:            tc.refusal,
			}
			var warn bytes.Buffer
			err := verifyPromptConsumedAfterLaunchAttributed(pane, tc.message, true, 20*time.Millisecond, time.Millisecond, &warn)
			if err != nil {
				t.Errorf("err = %v, want only a warning", err)
			}
			if sent := pane.sends.Load() + pane.enters.Load(); !pane.retried.Load() || sent != 1 {
				t.Errorf("retried %v with %d send(s), want one refused retry", pane.retried.Load(), sent)
			}
			if got := warn.String(); !strings.Contains(got, "Claude menu") || strings.Count(got, "\n") != 1 {
				t.Errorf("warning %q, want one line that names the menu", got)
			}
		})
	}
}

// Usually the menu is already open when the launch looks: Claude took the
// message and asks for a permission.
func TestLaunchCheck_AtAClaudeMenu(t *testing.T) {
	mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudePermissionMenu}}
	var warn bytes.Buffer
	if err := verifyPromptConsumedAfterLaunch(mock, "explain this code", 20*time.Millisecond, time.Millisecond, &warn); err != nil {
		t.Errorf("err = %v, want only a warning", err)
	}
	if got := keystrokes(mock); got != 0 {
		t.Errorf("sent keys %d time(s) to the menu", got)
	}
	if got := warn.String(); !strings.Contains(got, "Claude menu") || strings.Count(got, "\n") != 1 {
		t.Errorf("warning %q, want one line that names the menu", got)
	}
}
