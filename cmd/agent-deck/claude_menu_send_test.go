package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const claudePermissionMenu = " Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend\n"

// A send that finds a menu open says so. The menu isn't a draft, and a queued
// send tries again after a person has answered it.
func TestExecuteSend_NamesTheOpenClaudeMenu(t *testing.T) {
	mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudePermissionMenu}}
	res, err := executeSend(mock, "claude", "run the tests", false,
		testGuardTuning(sendRetryOptions{maxRetries: 3, verifyDelivery: true}))
	if got := keystrokes(mock); got != 0 {
		t.Errorf("sent %d keystroke call(s) to the menu", got)
	}
	if err == nil || !strings.Contains(err.Error(), "Claude menu") || !strings.Contains(err.Error(), "nothing was sent") {
		t.Errorf("err = %v, want a refusal that names the menu", err)
	}
	if res.delivery != deliveryDialogBlocked || res.reasonCode != "claude_menu" {
		t.Errorf("delivery=%q reason_code=%q, want %q and %q", res.delivery, res.reasonCode, deliveryDialogBlocked, "claude_menu")
	}
	fields := res.jsonFields()
	fields["success"] = false
	if outcome, _ := classifyChild(fields, 1); outcome != childNotSent {
		t.Errorf("a queued send would not be tried again: %v", fields)
	}
}

// The dialog Claude shows when it resumes a conversation that another login
// started. "Exit Claude Code" is selected, so the send's Enter used to end the
// session. Its second question leads back there. With a real pane, because a ">" marker is no input box to the checks
// above the pane's own.
func TestExecuteSend_RefusesAtClaudeAccountDialog(t *testing.T) {
	read := func(file string) string {
		data, err := os.ReadFile("../../internal/tmux/testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	shown, second := read("claude_account_dialog.txt"), read("claude_account_copy_question.txt")
	for name, screen := range map[string]string{
		"real screen":      shown,
		"❯ marker":         strings.Replace(shown, "> Exit", "❯ Exit", 1),
		"narrow pane":      strings.NewReplacer("belongs to another", "belongs to\n  another", "enter to confirm", "enter to\n  confirm").Replace(shown),
		"title off screen": shown[strings.Index(shown, "Started as"):],
		"covered key hint": strings.Replace(shown, "enter to confirm · esc to exit", "Not answered yet · ↓ after a second", 1),

		"second question":                   second,
		"second question, ❯ marker":         strings.Replace(second, "> Go", "❯ Go", 1),
		"second question, narrow pane":      strings.NewReplacer("in a new account", "in\n  a new account", "enter to confirm", "enter to\n  confirm").Replace(second),
		"second question, title off screen": second[strings.Index(second, "    Continue\n"):],
		"second question, covered key hint": strings.Replace(second, "enter to confirm · esc to cancel", "Not answered yet · ↓ after a second", 1),
	} {
		inst, keys := startToolKeyLogPane(t, "claude", screen)
		for _, noWait := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, noWait=%v", name, noWait), func(t *testing.T) {
				before := len(readKeyLog(t, keys))
				res, err := executeSend(inst.GetTmuxSession(), "claude", "run the tests", noWait,
					testGuardTuning(sendRetryOptions{maxRetries: 3, verifyDelivery: true}))
				time.Sleep(300 * time.Millisecond)
				if sent := readKeyLog(t, keys)[before:]; sent != "" {
					t.Errorf("the pane was sent %q at the dialog", sent)
				}
				if err == nil || !strings.Contains(err.Error(), "Claude menu") || !strings.Contains(err.Error(), "nothing was sent") {
					t.Errorf("err = %v, want a refusal that names the menu", err)
				}
				if res.delivery != deliveryDialogBlocked || res.reasonCode != "claude_menu" {
					t.Errorf("delivery=%q reason_code=%q, want %q and %q", res.delivery, res.reasonCode, deliveryDialogBlocked, "claude_menu")
				}
			})
		}
	}
}
