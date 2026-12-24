package main

import (
	"strings"
	"testing"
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
