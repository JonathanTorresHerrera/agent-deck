package ui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The TUI switches a local session in one place, whichever dialog asked for it
// (Edit Session included), and that switch leaves Claude's account dialog to
// the person at the TUI. session.SwitchAccount, which can't, is the CLI's.
func TestLocalSwitch_LeavesTheAccountDialogToThePerson(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`session\.(?:ExecuteHarnessSwitch|SwitchAccount)\([^\n]*`)
	var calls []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call.FindAllString(string(source), -1)...)
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "session.ExecuteHarnessSwitch(") || !strings.Contains(calls[0], "LeaveAccountDialog: true") {
		t.Errorf("the TUI's switches are %q, want one that sets LeaveAccountDialog", calls)
	}
}
