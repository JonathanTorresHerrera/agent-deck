package main

import (
	"strings"
	"testing"
)

// `session send --help` says which pane a Claude send types into, and what
// refuses it there.
func TestSessionSendHelpNamesThePaneAndItsRefusals(t *testing.T) {
	out, stderr, code := runAgentDeck(t, t.TempDir(), "session", "send", "--help")
	if code != 0 {
		t.Fatalf("session send --help exited %d:\n%s%s", code, out, stderr)
	}
	for _, want := range []string{
		"uses the first pane of the session's",
		"folder-trust prompt is open",
		"can't confirm that pane",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("session send --help does not say %q:\n%s", want, out)
		}
	}
}
