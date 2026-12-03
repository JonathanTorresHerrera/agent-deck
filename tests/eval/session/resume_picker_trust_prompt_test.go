//go:build eval_smoke

package session_test

import (
	"testing"
	"time"
)

// After a start, agent-deck presses Enter to close Claude's resume picker when
// it sees the picker's text on screen. Old picker text can still be there when
// Claude's folder-trust prompt comes up below it, and Enter would answer the
// prompt. A launch with --no-wait looks for the picker before it sends its
// message, so the message's own refusal at the prompt comes too late to stop
// that Enter. Only the real binary shows this: the Enter belongs to the
// launch's own follow-up, between starting the session and sending to it.
func TestEval_Session_LaunchNoWaitPressesNothingAtTheTrustPrompt(t *testing.T) {
	t.Parallel()
	sb := newTrustPromptSandbox(t, oldResumePicker, "")
	sb.messageNotSent(sb.launch("picker", "--no-wait", "--startup-query", "hello", "--json")...)
	time.Sleep(300 * time.Millisecond)
	if keys := sb.keys(); keys != "" {
		t.Errorf("the trust prompt was sent %q", keys)
	}
}
