package tmux

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestClaudeMenuOpen(t *testing.T) {
	const (
		rule       = "────────────────────\n"
		permission = " Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend\n"
		listInBox  = "● Done. Do you want more?\n\n" + rule + "❯ 1. fix the parser\n  2. run the linter\n" + rule + "  ? for shortcuts\n"
	)
	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"permission":               {permission, true},
		"permission, > marker":     {"Do you want to proceed?\n> 1.  Yes\n  2.  No\n\nEsc to cancel · Tab to amend", true},
		"permission under a line":  {rule + " Bash command\n\n   rm -rf build\n\n" + permission, true},
		"permission in a frame":    {"╭──────────╮\n│ Do you want to proceed? │\n│ ❯ 1. Yes │\n│   2. No  │\n╰──────────╯\n", true},
		"coloured":                 {" Do you want to proceed?\n \x1b[36m❯\x1b[39m \x1b[2m1.\x1b[22m Yes\n   \x1b[2m2.\x1b[22m No\n", true},
		"last option selected":     {"   1. Yes\n   2. No\n ❯ 3. Keep planning\n", true},
		"wrapped option above":     {"   1. Yes\n   2. Yes, and don't ask again for\n      rm commands\n ❯ 3. No\n\n Esc to cancel · Tab to amend\n", true},
		"options without numbers":  {" ❯ Yes\n   No, and tell Claude what to do differently (esc)\n", true},
		"line between the options": {rule + " Approach\n\n❯ 1. A\n  2. B\n" + rule + "  3. Chat about this\n\nEnter to select\n", true},
		"option below that line":   {rule + " Approach\n\n  1. A\n  2. B\n" + rule + "❯ 3. Chat about this\n\nEnter to select\n", true},
		"below an old input box":   {rule + "❯ \n" + rule + "\n" + permission, true},
		"below an old shell box":   {"❯ hi\n\n" + rule + "! ls\n" + rule + "\n" + permission, true},

		"empty box":                    {rule + "❯\u00a0\n" + rule, false},
		"list in the box":              {listInBox, false},
		"list in a framed box":         {"╭──────────╮\n│ > 1. fix │\n│   2. run │\n╰──────────╯\n  ? for shortcuts\n", false},
		"list with a quote in the box": {rule + "❯ do this:\n  1. fix the parser\n  > as I said\n  2. run the linter\n" + rule, false},
		"list in a named box":          {"──────── my-session ─\n> 1. fix\n  2. run\n" + rule, false},
		"answered menu above the box":  {permission + "\n" + rule + "❯ \n" + rule, false},
		"numbered reply above the box": {"● Plan:\n  1. a\n  2. b\n\n" + rule + "❯ yes\n" + rule, false},
		"shell mode under a list":      {"❯ what is left?\n\n● Plan:\n  1. a\n  2. b\n\n" + rule + "!\u00a0ls\n" + rule + "  ! for shell mode\n", false},
		"no marked row":                {"● Would you like me to push?\n", false},
		"a shell prompt":               {"~/scratch\n❯ ", false},
		"nothing":                      {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ClaudeMenuOpen(tc.screen); got != tc.want {
				t.Errorf("ClaudeMenuOpen = %v, want %v for:\n%s", got, tc.want, tc.screen)
			}
		})
	}
}

// boxMarker matches the line above the input box and the box's marker.
var boxMarker = regexp.MustCompile(`(?m)(^[^\n]*─{3}[^\n]*\n[\s│]*)❯`)

// Real screens, with most of their words masked. Only these show a dialog. A
// wrong "yes" for any other screen would refuse every message to that session.
func TestClaudeMenuOpen_RealScreens(t *testing.T) {
	dialogs := map[string]bool{
		"claude-local-codex-bar_e2e1c2e8":               true, // an MCP server to approve
		"claude-local-fix_3e3ec13e":                     true, // a question
		"claude-local-fork-eval_de8f6582":               true, // the trust prompt
		"claude-local-fork-submodule_cd203d56":          true, // the trust prompt
		"claude-local-meeting-watcher_33b50278":         true, // a question
		"claude-local-tets_8d1c8e35":                    true, // the trust prompt
		"claude-remote-agentbox-LEDGER-proj-a_fd8d422e": true, // a usage limit
	}
	files, err := filepath.Glob("testdata/status_corpus/claude-*.txt")
	if err != nil || len(files) < 40 {
		t.Fatalf("found %d screens, err = %v", len(files), err)
	}
	found, shells := 0, 0
	for _, file := range files {
		screen, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		want := dialogs[strings.TrimSuffix(filepath.Base(file), ".txt")]
		if want {
			found++
		}
		if got := ClaudeMenuOpen(string(screen)); got != want {
			t.Errorf("%s: ClaudeMenuOpen = %v, want %v", file, got, want)
		}
		// The same screen with its input box in shell mode, for a command like "!ls".
		if shell := boxMarker.ReplaceAllString(string(screen), "$1!"); !want && shell != string(screen) {
			shells++
			if ClaudeMenuOpen(shell) {
				t.Errorf("%s: a menu is reported when the input box is in shell mode", file)
			}
		}
	}
	if found != len(dialogs) {
		t.Errorf("found %d of the %d screens with a dialog", found, len(dialogs))
	}
	if shells < 40 {
		t.Errorf("only %d screens have an input box to put in shell mode", shells)
	}
}
