package session

import (
	"strings"
	"testing"
	"time"
)

// Claude's own menus. The option that is selected first says yes, and a digit
// picks an option without Enter.
var claudeMenus = map[string]string{
	"permission": "● Bash(rm -rf build)\n\n" + strings.Repeat("─", 40) + "\n Bash command\n\n   rm -rf build\n\n" +
		" Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend · ctrl+e to explain\n",
	"permission, no numbers": " Do you want to proceed?\n ❯ Yes\n   No, and tell Claude what to do differently (esc)\n",
	"permission, > marker":   "Do you want to proceed?\n> 1.  Yes\n  2.  No\n\nEsc to cancel · Tab to amend\n",
	"question": " Which approach should I take?\n\n❯ 1. Option A\n     The short way\n  2. Option B\n     The long way\n\n" +
		"Enter to select · ↑/↓ to navigate · Esc to cancel\n",
	"plan, last option": " Would you like to proceed?\n\n   1. Yes, and auto-accept edits\n   2. Yes, and manually approve edits\n ❯ 3. No, keep planning\n",
}

func TestClaudeMenu_NothingIsTyped(t *testing.T) {
	for menu, screen := range claudeMenus {
		inst, keys := startKeyLogPane(t, "claude", screen)
		for name, message := range map[string]string{"one line": "run the tests", "a list": "1. run the tests\n2. Now fix them"} {
			t.Run(menu+", "+name, func(t *testing.T) {
				before := len(keys())
				err := inst.tmuxSession.SendKeysAndEnter(message)
				time.Sleep(300 * time.Millisecond)
				if typed := keys()[before:]; typed != "" {
					t.Errorf("the pane was sent %q at the menu", typed)
				}
				if err == nil || !strings.Contains(err.Error(), "Claude menu") || !strings.Contains(err.Error(), "nothing was sent") {
					t.Errorf("err = %v, want a refusal that names the menu", err)
				}
			})
		}
	}
}

// A menu can also come up while the text is being typed, for example when the
// running turn asks for a permission. Enter would pick its first option.
func TestClaudeMenu_NoEnterIfItComesUpDuringTyping(t *testing.T) {
	for menu, screen := range claudeMenus {
		t.Run(menu, func(t *testing.T) {
			rows := strings.Split(strings.TrimSpace(screen), "\n")
			assertNoEnterIfItComesUp(t, screen, strings.TrimSpace(rows[len(rows)-1]), "Claude menu")
		})
	}
}

// A draft that starts with a digit picks an option without Enter, and a send
// presses Enter again when its message seems to be stuck in the box.
func TestClaudeMenu_NoTextOnlyAndNoSecondEnter(t *testing.T) {
	for menu, screen := range claudeMenus {
		inst, keys := startKeyLogPane(t, "claude", screen)
		pane, err := inst.tmuxSession.PinForSend()
		if err != nil {
			t.Fatal(err)
		}
		for name, send := range map[string]func() error{
			"text only":    func() error { return pane.SendKeysChunked("2 things to do") },
			"second Enter": pane.SendEnter,
		} {
			t.Run(menu+", "+name, func(t *testing.T) {
				before := len(keys())
				err := send()
				time.Sleep(300 * time.Millisecond)
				if typed := keys()[before:]; typed != "" {
					t.Errorf("the pane was sent %q at the menu", typed)
				}
				if err == nil || !strings.Contains(err.Error(), "Claude menu") {
					t.Errorf("err = %v, want a refusal that names the menu", err)
				}
			})
		}
	}
}

// What Claude writes, and what the message says, can look like a menu.
func TestClaudeMenu_OtherScreensStillGetEnter(t *testing.T) {
	box := func(text string) string {
		border := strings.Repeat("─", 40)
		return border + "\n❯ " + strings.ReplaceAll(text, "\n", "\n  ") + "\n" + border + "\n  ⏵⏵ accept edits on (shift+tab to cycle)\n"
	}
	list := "1. fix the parser\n2. run the linter\n3. Enter to confirm"
	for name, tc := range map[string]struct{ message, above string }{
		"an answer to a question in prose": {"Yes", "● The tests pass. Would you like me to push?\n\n"},
		"a list":                           {list, "● Done. Do you want more?\n\n"},
		"a list, sent before too":          {list, "❯ " + strings.ReplaceAll(list, "\n", "\n  ") + "\n\n● Done.\n\n"},
		"a menu quoted above the box":      {"run the tests", claudeMenus["question"] + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			inst, keys := startKeyLogPaneRunning(t, "claude", tc.above+box(tc.message), screenOnFirstByte)
			pane := inst.tmuxSession
			if err := pane.SendKeysAndEnterChecked(tc.message, pane.CapturePaneFresh, untilShown(pane, "accept edits on")); err != nil {
				t.Fatalf("err = %v, want the message sent", err)
			}
			assertKeysArrive(t, keys, "\r")
			// The box still shows the message, as when that Enter got lost.
			pinned, err := pane.PinForSend()
			if err != nil {
				t.Fatal(err)
			}
			if err := pinned.SendEnter(); err != nil {
				t.Errorf("err = %v, want a second Enter", err)
			}
			assertKeysArrive(t, keys, "\r\r")
		})
	}
}
