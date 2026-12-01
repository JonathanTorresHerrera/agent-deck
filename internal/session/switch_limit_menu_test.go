package session

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Claude keeps this menu open while its account is at its weekly limit. A
// switch could never move such a session to another account: the menu holds the
// keyboard, so the source never counted as idle. Option 3 spends money.
func weeklyLimitMenuLines() []string {
	return []string{
		"  ⎿ \u00a0You've hit your weekly limit · resets Dec 2, 12am (America/New_York)",
		"     /usage-credits to finish what you’re working on.",
		strings.Repeat("▔", 60),
		"  What do you want to do?",
		"",
		"  > 1. Stop and wait for limit to reset",
		"    2. Wait here, then continue automatically at Dec 2, 12am",
		"    3. Switch to usage credits",
		"",
		"  Enter to confirm · Esc to cancel",
		"",
	}
}

func menuFrame(edit func([]string) []string) string {
	lines := weeklyLimitMenuLines()
	if edit != nil {
		lines = edit(lines)
	}
	return "earlier output\n" + strings.Join(lines, "\n")
}

func replaceLine(old, with string) func([]string) []string {
	return func(lines []string) []string {
		for i, line := range lines {
			lines[i] = strings.Replace(line, old, with, 1)
		}
		return lines
	}
}

// fastSwitchClock makes the idle and exit waits instant, and reports the source
// as exited on the second check.
func fastSwitchClock(t *testing.T) {
	t.Helper()
	oldNow, oldSleep, oldAlive := switchExitNow, switchExitSleep, switchExitAlive
	t.Cleanup(func() { switchExitNow, switchExitSleep, switchExitAlive = oldNow, oldSleep, oldAlive })
	now := time.Unix(100, 0)
	switchExitNow = func() time.Time { return now }
	switchExitSleep = func(d time.Duration) { now = now.Add(d) }
	probes := 0
	switchExitAlive = func(int) bool { probes++; return probes < 2 }
}

func TestGracefulSwitchExitClosesTheWeeklyLimitMenuWithOneEsc(t *testing.T) {
	for name, frame := range map[string]string{
		"> marker, first option":   menuFrame(nil),
		"❯ marker, first option":   menuFrame(replaceLine("> 1.", "❯ 1.")),
		"third option highlighted": menuFrame(func(l []string) []string { return replaceLine("    3.", "  > 3.")(replaceLine("  > 1.", "    1.")(l)) }),
		"limit message wrapped": menuFrame(func(l []string) []string {
			wrapped := []string{"  ⎿ \u00a0You've hit your weekly limit · resets", "     Dec 2, 12am (America/New_York)", "     /usage-credits to finish what", "     you’re working on."}
			return append(wrapped, l[2:]...)
		}),
		"option 2 without its date": menuFrame(replaceLine("automatically at Dec 2, 12am", "automatically at 12am")),
		"message without its date":  menuFrame(replaceLine("resets Dec 2, 12am", "resets 12am")),
		"a different reset time":    menuFrame(replaceLine("Dec 2, 12am", "Jan 14, 3:30pm")),
		"colour codes in the frame": menuFrame(replaceLine("What do you want to do?", "\x1b[1mWhat do you want to do?\x1b[0m")),
	} {
		t.Run(name, func(t *testing.T) {
			fastSwitchClock(t)
			// It is there on two checks in a row, and for a moment after Esc.
			// Then the input box is back.
			pane := &scriptedSwitchPane{frames: []string{frame, frame, frame, claudeSwitchFrame(""), claudeSwitchFrame("")}}
			if err := gracefulSwitchExit(pane, "claude", nil); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(pane.keys, ","); got != "Escape" {
				t.Fatalf("keys pressed = %q, want exactly one Escape", got)
			}
			if pane.exitKeys != 1 || len(pane.typed) != 0 || !pane.forgot {
				t.Fatalf("the normal exit should follow: %+v", pane)
			}
		})
	}
}

func TestGracefulSwitchExitNeedsTheInputBoxBackAfterEsc(t *testing.T) {
	for name, after := range map[string]string{
		"the menu stays open":     menuFrame(nil),
		"another dialog replaces": "Approve this operation?\n> 1. Yes\n  2. No\nEnter to confirm",
		"a draft is in the box":   claudeSwitchFrame("operator draft"),
		"a turn starts":           claudeSwitchFrame("") + "\n✻ Working… (3s · esc to interrupt)\n",
	} {
		t.Run(name, func(t *testing.T) {
			fastSwitchClock(t)
			pane := &scriptedSwitchPane{frames: []string{menuFrame(nil), menuFrame(nil), after}}
			err := gracefulSwitchExit(pane, "claude", nil)
			if err == nil || !strings.Contains(err.Error(), "did not become idle") {
				t.Fatalf("the switch must stop here: %v", err)
			}
			if got := strings.Join(pane.keys, ","); got != "Escape" || pane.exitKeys != 0 || len(pane.typed) != 0 {
				t.Fatalf("only one Escape may ever be pressed: %+v", pane)
			}
		})
	}
}

func TestGracefulSwitchExitPressesNothingOnAnyOtherScreen(t *testing.T) {
	drop := func(text string) func([]string) []string {
		return func(lines []string) []string {
			var kept []string
			for _, line := range lines {
				if !strings.Contains(line, text) {
					kept = append(kept, line)
				}
			}
			return kept
		}
	}
	add := func(text string) func([]string) []string {
		return func(lines []string) []string { return append(lines, text) }
	}
	for name, frame := range map[string]string{
		"session-limit menu":      menuFrame(replaceLine("weekly limit", "session limit")),
		"no limit message above":  menuFrame(drop("hit your weekly limit")),
		"limit message far above": menuFrame(func(l []string) []string { return append(append([]string{l[0]}, "a", "b", "c", "d", "e"), l[1:]...) }),
		"an option is missing":    menuFrame(drop("3. Switch to usage credits")),
		"an extra option": menuFrame(func(l []string) []string {
			return replaceLine("    3. Switch", "    3. Upgrade your plan\n    4. Switch")(l)
		}),
		"option 1 has more text":        menuFrame(replaceLine("limit to reset", "limit to reset now")),
		"option 2 is reworded":          menuFrame(replaceLine("continue automatically", "carry on automatically")),
		"option 2 has another date":     menuFrame(replaceLine("automatically at Dec 2", "automatically at Dec 3")),
		"option 2 has another time":     menuFrame(replaceLine("automatically at Dec 2, 12am", "automatically at 2am")),
		"message has no time zone":      menuFrame(replaceLine(" (America/New_York)", "")),
		"option 2 has no date":          menuFrame(replaceLine("automatically at Dec 2, 12am", "automatically at")),
		"option 3 is reworded":          menuFrame(replaceLine("3. Switch to usage credits", "3. Buy usage credits")),
		"no border above the question":  menuFrame(replaceLine(strings.Repeat("▔", 60), "")),
		"another border":                menuFrame(replaceLine(strings.Repeat("▔", 60), strings.Repeat("─", 60))),
		"options in another order":      menuFrame(func(l []string) []string { l[5], l[7] = l[7], l[5]; return l }),
		"different option text":         menuFrame(replaceLine("Stop and wait for limit to reset", "Stop and wait")),
		"a different question":          menuFrame(replaceLine("What do you want to do?", "Continue?")),
		"no option highlighted":         menuFrame(replaceLine("  > 1.", "    1.")),
		"two options highlighted":       menuFrame(replaceLine("    2.", "  > 2.")),
		"a different footer":            menuFrame(replaceLine("Esc to cancel", "Esc to exit")),
		"text below the menu":           menuFrame(add("  ? for shortcuts")),
		"quoted above a real input box": menuFrame(nil) + "\n" + claudeSwitchFrame("operator draft"),
		"folder-trust prompt":           "Quick safety check: Is this a project you created or one you trust?\n> No, exit\n  Yes, I trust this folder\nEnter to confirm · Esc to cancel",
		"model confirmation":            "Switch model?\n❯ 1. Yes, switch\n  2. No, go back\nEnter to confirm · Esc to cancel",
	} {
		t.Run(name, func(t *testing.T) {
			fastSwitchClock(t)
			pane := &scriptedSwitchPane{frames: []string{frame}}
			if err := gracefulSwitchExit(pane, "claude", nil); err == nil || !strings.Contains(err.Error(), "did not become idle") {
				t.Fatalf("the switch must stop here: %v", err)
			}
			if len(pane.keys) != 0 || pane.exitKeys != 0 || len(pane.typed) != 0 {
				t.Fatalf("nothing may be pressed: %+v", pane)
			}
		})
	}
	t.Run("codex", func(t *testing.T) {
		fastSwitchClock(t)
		pane := &scriptedSwitchPane{frames: []string{menuFrame(nil)}}
		if err := gracefulSwitchExit(pane, "codex", nil); err == nil || len(pane.keys) != 0 || len(pane.typed) != 0 {
			t.Fatalf("a Codex pane must not be touched: %v, %+v", err, pane)
		}
	})
}

// A menu that is drawn for a moment, or on a screen that is still changing, may
// be gone before Esc gets there.
func TestGracefulSwitchExitNeedsTheSameMenuTwiceInARow(t *testing.T) {
	other := menuFrame(replaceLine("Dec 2", "Dec 9"))
	for name, frames := range map[string][]string{
		"seen only once":           {menuFrame(nil), claudeSwitchFrame("operator draft")},
		"seen twice, not in a row": {menuFrame(nil), claudeSwitchFrame("operator draft"), menuFrame(nil), claudeSwitchFrame("operator draft")},
		"the menu changed":         {menuFrame(nil), other, claudeSwitchFrame("operator draft")},
		"the text above changed":   {"1 line\n" + menuFrame(nil), "2 lines\n" + menuFrame(nil), claudeSwitchFrame("operator draft")},
	} {
		t.Run(name, func(t *testing.T) {
			fastSwitchClock(t)
			pane := &scriptedSwitchPane{frames: frames}
			if err := gracefulSwitchExit(pane, "claude", nil); err == nil || !strings.Contains(err.Error(), "did not become idle") {
				t.Fatalf("the switch must stop here: %v", err)
			}
			if len(pane.keys) != 0 || pane.exitKeys != 0 || len(pane.typed) != 0 {
				t.Fatalf("nothing may be pressed: %+v", pane)
			}
		})
	}
}

// A conversation can quote Claude's dialog about background work right above
// the real menu. That dialog is answered with Enter, which here would choose
// the menu's highlighted option.
func TestGracefulSwitchExitNeverAnswersAQuotedExitDialogAboveTheMenu(t *testing.T) {
	for name, marked := range map[string]int{"option 1 marked": 1, "option 2 marked": 2, "option 3 marked": 3} {
		for _, selected := range []string{"1.", "3."} {
			t.Run(name+", menu on "+selected, func(t *testing.T) {
				fastSwitchClock(t)
				menu := menuFrame(func(l []string) []string {
					if selected == "3." {
						l = replaceLine("    3.", "  > 3.")(replaceLine("  > 1.", "    1.")(l))
					}
					return l
				})
				frame := claudeBackgroundExitFrame(marked) + "\n" + menu
				pane := &scriptedSwitchPane{frames: []string{frame, frame, claudeSwitchFrame(""), claudeSwitchFrame("")}}
				if err := gracefulSwitchExit(pane, "claude", nil); err != nil {
					t.Fatal(err)
				}
				if got := strings.Join(pane.keys, ","); got != "Escape" {
					t.Fatalf("keys pressed = %q, want exactly one Escape", got)
				}
			})
		}
	}
	// The real dialog is still answered.
	if selected, open := claudeBackgroundExitSelection(claudeBackgroundExitFrame(2)); !open || selected != 2 {
		t.Fatalf("the real dialog was not seen: %d, %v", selected, open)
	}
}

func TestGracefulSwitchExitStopsIfEscCannotBeSent(t *testing.T) {
	fastSwitchClock(t)
	pane := &failingKeyPane{scriptedSwitchPane{frames: []string{menuFrame(nil)}}}
	err := gracefulSwitchExit(pane, "claude", nil)
	if err == nil || !strings.Contains(err.Error(), "close the weekly-limit menu") || pane.reads != 2 || pane.exitKeys != 0 {
		t.Fatalf("a failed Esc must stop the switch at once: %v, %+v", err, pane)
	}
}

type failingKeyPane struct{ scriptedSwitchPane }

func (p *failingKeyPane) SendNamedKey(string) error { return errors.New("pane is gone") }
