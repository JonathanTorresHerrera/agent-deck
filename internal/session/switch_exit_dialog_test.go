package session

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// exitDialogScreen is Claude's "Background work is running" dialog as Claude
// draws it (see TestClaudeBackgroundExitDialogIsFoundAsClaudeDrawsIt), listing
// tasks tasks, with option selected marked by marker. Claude can put more
// lines between the list and the options, such as one for the tasks it leaves
// out; extra adds them.
func exitDialogScreen(marker string, selected, tasks int, extra ...string) string {
	lines := []string{
		"❯ Start the background jobs.",
		"  Ran 1 shell command",
		"✻ Cogitated for 7s · done 1:43 AM · 1 shell still running",
		strings.Repeat("─", 60),
		"  Background work is running",
		"  The following will stop when you exit:",
		"",
	}
	for i := 1; i <= tasks; i++ {
		lines = append(lines, fmt.Sprintf("  shell · Sleep %d seconds in background", 600+i))
	}
	lines = append(append(lines, extra...), "")
	for i, option := range []string{"1. Exit and stop tasks", "2. Move to background and exit", "3. Stay"} {
		if i+1 == selected {
			lines = append(lines, "  "+marker+option)
		} else {
			lines = append(lines, "    "+option)
		}
	}
	return strings.Join(append(lines, "", "  Enter to confirm · Esc to cancel"), "\n")
}

// fastStopClock makes a stop's waits instant, and reports the agent as exited
// on check number exitsAt.
func fastStopClock(t *testing.T, exitsAt int) {
	t.Helper()
	fastSwitchClock(t) // confirmClaudeBackgroundExit waits through switchExitSleep
	oldNow, oldSleep, oldAlive := gracefulStopNow, gracefulStopSleep, gracefulStopAlive
	t.Cleanup(func() { gracefulStopNow, gracefulStopSleep, gracefulStopAlive = oldNow, oldSleep, oldAlive })
	now := time.Unix(100, 0)
	gracefulStopNow = func() time.Time { return now }
	gracefulStopSleep = func(d time.Duration) { now = now.Add(d) }
	probes := 0
	gracefulStopAlive = func(int) bool { probes++; return probes < exitsAt }
}

// moreOutput is enough output between a quoted dialog and the input box for
// the input box to count as ready.
var moreOutput = strings.Repeat("● more output\n", 12)

// Claude limits the list of tasks so that the whole dialog fits on screen. On
// a tall pane that can still put its title more than 30 lines above its
// options. However long the list, the dialog must be answered.
func TestClaudeBackgroundExitDialogIsFoundWithALongTaskList(t *testing.T) {
	for _, marker := range []string{"> ", "❯ "} {
		for selected := 1; selected <= 3; selected++ {
			screen := exitDialogScreen(marker, selected, 45, "  … 12 more items")
			if got, open := claudeBackgroundExitSelection(screen); !open || got != selected {
				t.Errorf("marker %q, 45 tasks: selection = %d, %v; want %d, true", marker, got, open, selected)
			}
		}
	}
}

func TestGracefulSwitchExitAnswersTheExitDialogWithALongTaskList(t *testing.T) {
	for selected, want := range map[int]string{1: "Down,Enter", 3: "Up,Enter"} {
		t.Run(fmt.Sprintf("option %d selected", selected), func(t *testing.T) {
			fastSwitchClock(t)
			box := claudeSwitchFrame("")
			before, after := exitDialogScreen("❯ ", selected, 45), exitDialogScreen("❯ ", 2, 45)
			pane := &scriptedSwitchPane{frames: []string{box, box, before, before, after}}
			if err := gracefulSwitchExit(pane, "claude", nil); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(pane.keys, ","); got != want || pane.exitKeys != 1 {
				t.Fatalf("keys = %q, exit keys = %d; want %s after the exit keys", got, pane.exitKeys, want)
			}
		})
	}
}

func TestGracefulStopAnswersTheExitDialogWithALongTaskList(t *testing.T) {
	fastStopClock(t, 3)
	before, after := exitDialogScreen("❯ ", 1, 45), exitDialogScreen("❯ ", 2, 45)
	pane := &scriptedSwitchPane{frames: []string{claudeSwitchFrame(""), before, before, after}}
	if !gracefulStopExit(pane, "claude", stopExitCommand("claude"), gracefulStopNow().Add(time.Minute)) {
		t.Fatal("the stop did not end with the agent's own exit")
	}
	if got := strings.Join(pane.keys, ","); got != "Down,Enter" || pane.exitKeys != 1 {
		t.Fatalf("keys = %q, exit keys = %d; want Down,Enter after the exit keys", got, pane.exitKeys)
	}
}

// A conversation can show the dialog's text, with an option marked, above
// Claude's input box. That copy has no keyboard: Down or Up would move through
// the input box's history, and Enter would answer whatever opens there next.
func TestClaudeBackgroundExitSelectionIgnoresTheDialogQuotedAboveTheInputBox(t *testing.T) {
	for _, marker := range []string{"> ", "❯ "} {
		for selected := 1; selected <= 3; selected++ {
			quoted := exitDialogScreen(marker, selected, 1)
			for name, below := range map[string]string{
				"input box":                  claudeSwitchFrame(""),
				"input box and status line":  claudeInputBoxText(),
				"output, then the input box": moreOutput + claudeInputBoxText(),
			} {
				if got, open := claudeBackgroundExitSelection(quoted + "\n" + below); open {
					t.Errorf("%s below it, option %d marked with %q: taken for the dialog (selection %d)", name, selected, marker, got)
				}
			}
		}
	}
}

// Right above the input box, the quoted text keeps the input box from counting
// as ready, so the switch waits and then fails, pressing nothing.
func TestGracefulSwitchExitPressesNothingOnTheDialogQuotedRightAboveTheInputBox(t *testing.T) {
	for _, marker := range []string{"> ", "❯ "} {
		for selected := 1; selected <= 3; selected++ {
			t.Run(fmt.Sprintf("option %d marked with %q", selected, marker), func(t *testing.T) {
				fastSwitchClock(t)
				pane := &scriptedSwitchPane{frames: []string{exitDialogScreen(marker, selected, 1) + "\n" + claudeInputBoxText()}}
				err := gracefulSwitchExit(pane, "claude", nil)
				if len(pane.keys)+len(pane.typed)+pane.exitKeys != 0 {
					t.Errorf("keys = %q, exit keys = %d; want none", pane.keys, pane.exitKeys)
				}
				if err == nil || !strings.Contains(err.Error(), "did not become idle") {
					t.Errorf("the switch must stop here: %v", err)
				}
			})
		}
	}
}

// Higher up, the input box counts as ready and the exit keys go out. While
// Claude exits, the quoted text still gets no key.
func TestGracefulSwitchExitPressesNothingOnTheDialogQuotedHigherUp(t *testing.T) {
	for _, marker := range []string{"> ", "❯ "} {
		for selected := 1; selected <= 3; selected++ {
			t.Run(fmt.Sprintf("option %d marked with %q", selected, marker), func(t *testing.T) {
				fastSwitchClock(t)
				pane := &scriptedSwitchPane{frames: []string{exitDialogScreen(marker, selected, 1) + "\n" + moreOutput + claudeInputBoxText()}}
				if err := gracefulSwitchExit(pane, "claude", nil); err != nil {
					t.Errorf("the source exited, so the switch can go on: %v", err)
				}
				if len(pane.keys) != 0 || pane.exitKeys != 1 || !pane.forgot {
					t.Errorf("keys = %q, exit keys = %d; want only the exit keys", pane.keys, pane.exitKeys)
				}
			})
		}
	}
}

// A stop reads the screen through the same function, after the same exit keys.
func TestGracefulStopPressesNothingOnTheDialogQuotedAboveTheInputBox(t *testing.T) {
	for _, marker := range []string{"> ", "❯ "} {
		for selected := 1; selected <= 3; selected++ {
			t.Run(fmt.Sprintf("option %d marked with %q", selected, marker), func(t *testing.T) {
				fastStopClock(t, 3)
				pane := &scriptedSwitchPane{frames: []string{exitDialogScreen(marker, selected, 1) + "\n" + moreOutput + claudeInputBoxText()}}
				if !gracefulStopExit(pane, "claude", stopExitCommand("claude"), gracefulStopNow().Add(time.Minute)) {
					t.Error("the stop did not end with the agent's own exit")
				}
				if len(pane.keys) != 0 || pane.exitKeys != 1 {
					t.Errorf("keys = %q, exit keys = %d; want only the exit keys", pane.keys, pane.exitKeys)
				}
			})
		}
	}
}

// Claude doesn't always offer "Move to background and exit". Its dialog then
// has only "Exit and stop tasks" and "Stay", and neither keeps the work, so the
// dialog gets no key.
func TestClaudeBackgroundExitDialogWithoutTheBackgroundOptionGetsNoKey(t *testing.T) {
	threeOptions := "  ❯ 1. Exit and stop tasks\n    2. Move to background and exit\n    3. Stay"
	for selected, twoOptions := range map[int]string{
		1: "  ❯ 1. Exit and stop tasks\n    2. Stay",
		2: "    1. Exit and stop tasks\n  ❯ 2. Stay",
	} {
		t.Run(fmt.Sprintf("option %d selected", selected), func(t *testing.T) {
			screen := strings.Replace(exitDialogScreen("❯ ", 1, 1), threeOptions, twoOptions, 1)
			if !strings.Contains(screen, twoOptions) || strings.Contains(screen, "Move to background") {
				t.Fatalf("the screen still has three options:\n%s", screen)
			}
			if got, open := claudeBackgroundExitSelection(screen); open {
				t.Errorf("taken for the dialog with three options (selection %d)", got)
			}
			fastSwitchClock(t)
			box := claudeSwitchFrame("")
			pane := &scriptedSwitchPane{frames: []string{box, box, screen}}
			_ = gracefulSwitchExit(pane, "claude", nil)
			if len(pane.keys) != 0 {
				t.Errorf("keys = %q, want none", pane.keys)
			}
		})
	}
}

// What the dialog shows between its list and its options isn't checked. Its
// title, its three options right above its footer, one of them marked, and
// nothing below the footer make it this dialog.
func TestClaudeBackgroundExitSelectionReadsOnlyTheDialogsOwnLines(t *testing.T) {
	options := "  ❯ 1. Exit and stop tasks\n    2. Move to background and exit\n    3. Stay"
	for name, tc := range map[string]struct {
		screen string
		want   int
	}{
		"a line for the tasks left out": {exitDialogScreen("❯ ", 3, 3, "  … 2 more items"), 3},
		"a refusal above the options":   {exitDialogScreen("❯ ", 3, 1, "  Can't move this work to the background"), 3},
		"no task listed":                {exitDialogScreen("> ", 2, 0), 2},
		"no option marked":              {strings.Replace(exitDialogScreen("❯ ", 1, 1), "❯ 1.", "  1.", 1), 0},
		"two options marked":            {strings.Replace(exitDialogScreen("❯ ", 1, 1), "    3. Stay", "  ❯ 3. Stay", 1), 0},
		"no title":                      {strings.Replace(exitDialogScreen("❯ ", 1, 1), "Background work is running", "", 1), 0},
		"another footer":                {strings.Replace(exitDialogScreen("❯ ", 1, 1), "Esc to cancel", "Esc to go back", 1), 0},
		"options in another order": {strings.Replace(exitDialogScreen("❯ ", 1, 1), options,
			"  ❯ 1. Stay\n    2. Move to background and exit\n    3. Exit and stop tasks", 1), 0},
		"an option with more text": {strings.Replace(exitDialogScreen("❯ ", 1, 1), "3. Stay", "3. Stay here", 1), 0},
		"text below the footer":    {exitDialogScreen("❯ ", 1, 1) + "\n  ? for shortcuts", 0},
	} {
		t.Run(name, func(t *testing.T) {
			got, open := claudeBackgroundExitSelection(tc.screen)
			if open != (tc.want != 0) || got != tc.want {
				t.Errorf("selection = %d, %v; want %d, %v", got, open, tc.want, tc.want != 0)
			}
		})
	}
}
