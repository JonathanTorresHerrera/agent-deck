package tmux

import (
	"os"
	"strings"
	"testing"
)

// accountDialogScreen is a real screen: Claude resumed a conversation that
// another login started. "Exit Claude Code" is selected, so any Enter ends the
// session. Its options have no numbers and its key hint is in lower case. The
// blank rows were taken out, and so was the address.
func accountDialogScreen(t *testing.T) string {
	t.Helper()
	screen, err := os.ReadFile("testdata/claude_account_dialog.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(screen)
}

// copyQuestionScreen is the second question, which Claude asks once "Copy to …
// and continue" was chosen at that dialog. "Go Back" is selected and leads back
// to the dialog, where a second Enter ends the session. The address was
// replaced here too.
func copyQuestionScreen(t *testing.T) string {
	t.Helper()
	screen, err := os.ReadFile("testdata/claude_account_copy_question.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(screen)
}

// selectCopyContinue moves the marker from "Go Back" to "Continue".
func selectCopyContinue(screen string) string {
	return strings.NewReplacer("  > Go Back", "    Go Back", "    Continue\n", "  > Continue\n").Replace(screen)
}

// selectAccountOption moves the marker from "Exit Claude Code" to option.
func selectAccountOption(screen, option string) string {
	return strings.Replace(strings.Replace(screen, "> Exit", "  Exit", 1), "  "+option, "> "+option, 1)
}

// accountDialogScreens are screens on which that dialog waits for an answer.
func accountDialogScreens(t *testing.T) map[string]string {
	shown := accountDialogScreen(t)
	rows := strings.Split(strings.TrimSuffix(shown, "\n"), "\n")
	const hint = "enter to confirm · esc to exit"
	screens := map[string]string{
		"real screen":             shown,
		"❯ marker":                strings.Replace(shown, "> Exit", "❯ Exit", 1),
		"marker, no-break space":  strings.Replace(shown, "> Exit", "❯\u00a0Exit", 1),
		"blank rows between":      strings.Join(rows, "\n\n") + "\n\n\n",
		"second option selected":  selectAccountOption(shown, "Change login"),
		"last option selected":    selectAccountOption(shown, "Copy to"),
		"upper-case hint":         strings.Replace(shown, "enter to confirm · esc to exit", "Enter to confirm · Esc to exit", 1),
		"coloured":                strings.Replace(shown, "> Exit Claude Code", "\x1b[36m> \x1b[1mExit Claude\x1b[22m Code\x1b[39m", 1),
		"exit key pressed once":   strings.Replace(shown, "enter to confirm · esc to exit", "Press Ctrl-C again to exit", 1),
		"below an old input box":  strings.Repeat("─", 40) + "\n❯ \n" + strings.Repeat("─", 40) + "\n" + shown,
		"below the quoted dialog": "● Claude shows this:\n" + shown + "\n● Done.\n\n" + shown,
		"after Go Back":           copyQuestionScreen(t) + shown,
		"wrapped at 24 columns": "  This session belongs\n  to another account\n  Started as    another\n  account\n" +
			"  Logged in as\n  someone@example.com\n  > Exit Claude Code\n    Change login\n    Copy to\n" +
			"    someone@example.com\n    and continue\n  enter to confirm · esc\n  to exit\n",
		"wrapped at 14 columns": "  This session\n  belongs to\n  another\n  account\n  Started as\n  another\n  account\n" +
			"  Logged in as\n  someone@exam\nple.com\n  > Exit Claude\n    Code\n    Change\n    login\n    Copy to\n    someone@ex\nample.com\n" +
			"    and\n    continue\n  enter to\n  confirm ·\n  esc to exit\n",
	}
	// What covers the key hint after Claude dropped a key, and hints that a
	// narrow pane cuts off.
	for _, covered := range []string{
		"Not answered yet · wait a second, then press again",
		"Not answered yet · ↓ after a second",
		"Not answered yet · wait a sec…",
		"Not answered…",
		"enter to confirm ·\n  Not answered yet · ↓ after a second",
		"enter to confirm · es…",
		"Enter to conf…",
		"Press Ctrl-C ag…",
	} {
		screens["key hint "+covered] = strings.Replace(shown, hint, covered, 1)
	}
	return screens
}

// accountDialogTops are screens too low for the whole dialog: its title is
// above them. Its options and its key hint are there, and so is the danger.
func accountDialogTops(t *testing.T) map[string]string {
	shown := accountDialogScreen(t)
	return map[string]string{
		"title off screen":        shown[strings.Index(shown, "Started as"):],
		"starts at the login":     shown[strings.Index(shown, "Logged in as"):],
		"only the options":        shown[strings.Index(shown, "  > Exit"):],
		"only the options, ❯":     strings.Replace(shown[strings.Index(shown, "  > Exit"):], ">", "❯", 1),
		"only the options, quote": "● Claude shows this:\n" + shown + "\n● Done.\n\n" + shown[strings.Index(shown, "  > Exit"):],
	}
}

// copyQuestionScreens are screens on which the second question waits for an
// answer. Its options and its key hint are always there, its title isn't.
func copyQuestionScreens(t *testing.T) map[string]string {
	shown := copyQuestionScreen(t)
	rows := strings.Split(strings.TrimSuffix(shown, "\n"), "\n")
	options := shown[strings.Index(shown, "    Continue\n"):]
	const hint = "enter to confirm · esc to cancel"
	screens := map[string]string{
		"real screen":                shown,
		"❯ marker":                   strings.Replace(shown, "> Go", "❯ Go", 1),
		"marker, no-break space":     strings.Replace(shown, "> Go", "❯\u00a0Go", 1),
		"blank rows between":         strings.Join(rows, "\n\n") + "\n\n\n",
		"Continue selected":          selectCopyContinue(shown),
		"upper-case hint":            strings.Replace(shown, hint, "Enter to confirm · Esc to cancel", 1),
		"coloured":                   strings.Replace(shown, "> Go Back", "\x1b[36m> \x1b[1mGo\x1b[22m Back\x1b[39m", 1),
		"exit key pressed once":      strings.Replace(shown, hint, "Press Ctrl-C again to exit", 1),
		"below an old input box":     strings.Repeat("─", 40) + "\n❯ \n" + strings.Repeat("─", 40) + "\n" + shown,
		"below the quoted question":  "● Claude shows this:\n" + shown + "\n● Done.\n\n" + shown,
		"below the account dialog":   accountDialogScreen(t) + shown,
		"title off screen":           shown[strings.Index(shown, "Continuing this"):],
		"title partly off screen":    shown[strings.Index(shown, "session to"):],
		"only the options":           options,
		"only the options, ❯":        strings.Replace(options, ">", "❯", 1),
		"only the options, Continue": selectCopyContinue(options),
		"wrapped at 24 columns": "  Copy this session to\n  someone@example.com?\n  Continuing this\n  conversation in a new\n" +
			"  account shares its\n  history, including the\n  files that Claude\n  read, with that\n  account.\n" +
			"    Continue\n  > Go Back\n  enter to confirm · esc\n  to cancel\n",
		"wrapped at 12 columns": "  Copy this\n  session to\n  someone@ex\nample.com?\n  Continuing\n  this\n  conversati\non in a new\n" +
			"  account\n  shares its\n  history,\n  including\n  the files\n  that\n  Claude\n  read, with\n  that\n  account.\n" +
			"    Continu\ne\n  > Go\n    Back\n  enter to\n  confirm ·\n  esc to\n  cancel\n",
	}
	for _, covered := range []string{
		"Not answered yet · wait a second, then press again",
		"Not answered yet · ↓ after a second",
		"Not answered…",
		"enter to confirm ·\n  Not answered yet · ↓ after a second",
		"enter to confirm · esc to cance…",
		"enter to confirm · es…",
		"Enter to conf…",
		"Press Ctrl-C ag…",
	} {
		screens["key hint "+covered] = strings.Replace(shown, hint, covered, 1)
	}
	return screens
}

// copyQuestionQuotes are screens after that question, or with its words only. A
// message to such a session must get through.
func copyQuestionQuotes(t *testing.T) map[string]string {
	shown := copyQuestionScreen(t)
	options := shown[strings.Index(shown, "    Continue\n"):]
	const copied = "  Copied to someone@example.com. The original stays with the account that started it.\n"
	rule := strings.Repeat("─", 40) + "\n"
	footer := "  ? for shortcuts\n"
	box, oldBox := rule+"❯ \n"+rule+footer, rule+"> \n"+rule+footer
	return map[string]string{
		"copied":                           copied + "\n" + box,
		"copied, > box":                    copied + "\n" + oldBox,
		"copied, before the box is there":  copied,
		"copied, below the question":       shown + "\n" + copied + "\n" + box,
		"copied, below both questions":     accountDialogScreen(t) + shown + "\n" + copied + "\n" + oldBox,
		"copied, narrow pane":              "  Copied to\n  someone@example.com.\n  The original stays with\n  the account that started\n  it.\n\n" + box,
		"quoted in a reply":                "● Claude shows this:\n" + shown + "\n" + box,
		"quoted in a reply, > box":         "● Claude shows this:\n" + shown + "\n" + oldBox,
		"quoted in a reply, shell mode":    "● Claude shows this:\n" + shown + "\n" + rule + "!\u00a0ls\n" + rule + "  ! for shell mode\n",
		"options quoted in a reply":        "● It offers this:\n" + options + "\n" + box,
		"options quoted in a reply, > box": "● It offers this:\n" + options + "\n" + oldBox,
		"covered hint quoted in a reply":   "● Claude shows this:\n" + strings.Replace(shown, "enter to confirm · esc to cancel", "Not answered yet · ↓ after a second", 1) + "\n" + box,
		"named in a reply":                 "● Choose Continue or Go Back.\n\n" + box,
		"typed in the input box":           "● Done.\n\n" + rule + "❯ " + strings.ReplaceAll(strings.TrimSpace(shown), "\n", "\n  ") + "\n" + rule + footer,
		"typed in the input box, > box":    "● Done.\n\n" + rule + "> " + strings.ReplaceAll(strings.TrimSpace(shown), "\n", "\n  ") + "\n" + rule + footer,
	}
}

// accountDialogQuotes are screens that only contain the dialog's words. A
// message to such a session must get through.
func accountDialogQuotes(t *testing.T) map[string]string {
	shown := accountDialogScreen(t)
	rule := strings.Repeat("─", 40) + "\n"
	footer := "  ? for shortcuts\n"
	typed := strings.TrimSpace(shown[strings.Index(shown, "This session"):])
	return map[string]string{
		"quoted in a reply":                  "● Claude shows this:\n" + shown + "\n" + rule + "❯ \n" + rule + footer,
		"quoted in a reply, > box":           "● Claude shows this:\n" + shown + "\n" + rule + "> \n" + rule + footer,
		"quoted in a reply, shell mode":      "● Claude shows this:\n" + shown + "\n" + rule + "!\u00a0ls\n" + rule + "  ! for shell mode\n",
		"options quoted in a reply":          "● It offers this:\n" + shown[strings.Index(shown, "  > Exit"):] + "\n" + rule + "❯ \n" + rule + footer,
		"options quoted in a reply, > box":   "● It offers this:\n" + shown[strings.Index(shown, "  > Exit"):] + "\n" + rule + "> \n" + rule + footer,
		"options typed in the input box":     "● Done.\n\n" + rule + "❯ " + strings.ReplaceAll(typed[strings.Index(typed, "> Exit"):], "\n", "\n  ") + "\n" + rule + footer,
		"covered hint quoted in a reply":     "● Claude shows this:\n" + strings.Replace(shown, "enter to confirm · esc to exit", "Not answered yet · ↓ after a second", 1) + "\n" + rule + "❯ \n" + rule + footer,
		"title quoted in a reply":            "● It says \"This session belongs to another account\".\n\n" + rule + "❯ \n" + rule + footer,
		"hint quoted in a reply":             "❯ what does it say?\n\n● It ends with \"enter to confirm · esc to exit\".\n\n" + rule + "❯ \n" + rule + footer,
		"hint as the reply's last words":     "● Press enter to confirm\n" + rule + "❯ yes\n" + rule + footer,
		"typed in the input box":             "● Done.\n\n" + rule + "❯ " + strings.ReplaceAll(typed, "\n", "\n  ") + "\n" + rule + footer,
		"typed in the input box, > box":      "● Done.\n\n" + rule + "> " + strings.ReplaceAll(typed, "\n", "\n  ") + "\n" + rule + footer,
		"hint typed in the input box":        "● Done.\n\n" + rule + "❯ press enter to confirm\n" + rule + footer,
		"hint typed on the box's second row": "● Done.\n\n" + rule + "❯ It says:\n  > enter to confirm · esc to exit\n  What now?\n" + rule + footer,
	}
}

func TestClaudeMenuOpen_AccountDialog(t *testing.T) {
	for _, screens := range []map[string]string{accountDialogScreens(t), accountDialogTops(t), copyQuestionScreens(t)} {
		for name, screen := range screens {
			if !ClaudeMenuOpen(screen) {
				t.Errorf("%s: not reported as an open menu:\n%s", name, screen)
			}
		}
	}
	for _, screens := range []map[string]string{accountDialogQuotes(t), copyQuestionQuotes(t)} {
		for name, screen := range screens {
			if ClaudeMenuOpen(screen) {
				t.Errorf("%s: reported as an open menu:\n%s", name, screen)
			}
		}
	}
}

// Claude has written its key hints with a capital and without one. Both mean
// the same menu.
func TestClaudeMenuOpen_KeyHintsInAnyCase(t *testing.T) {
	const options = " Which one?\n ❯ First\n   Second\n\n"
	for _, hint := range []string{
		" Enter to select · Esc to cancel\n",
		" enter to select · esc to cancel\n",
		" Enter to confirm · Esc to cancel\n",
		" enter to confirm · esc to cancel\n",
		" enter to\n confirm · esc\n to cancel\n",
		" no, and tell Claude what to do differently\n",
	} {
		if !ClaudeMenuOpen(options + hint) {
			t.Errorf("not reported as an open menu with the hint %q", hint)
		}
	}
	if ClaudeMenuOpen(options) {
		t.Error("two rows without a key hint or numbers were reported as a menu")
	}
}

// A menu's key hint starts a row, or follows a "·". A narrow pane wraps it. The
// same letters inside another text are no hint, wherever its rows break.
func TestClaudeMenuOpen_KeyHintStartsARow(t *testing.T) {
	const options = " Which one?\n ❯ First\n   Second\n\n"
	for _, row := range []string{
		" ↑/↓ to navigate · Enter to select\n",
		" ↑/↓ to navigate · Enter\n to select\n",
		" Enter to sel\nect · Esc to cancel\n",
		"│ Enter to confirm · Esc to cancel │\n",
		"│ Enter to │\n│ confirm  │\n",
		" Press Enter to confirm or Esc to go back\n",
		" Enter to select/Esc to cancel\n",
		" Enter to select\n Esc to cancel\n",
		" Enter to select",
		"   No, and tell Claude what to\n   do differently (esc)\n",
	} {
		if !ClaudeMenuOpen(options + row) {
			t.Errorf("not reported as an open menu with the hint %q", row)
		}
	}
	for _, row := range []string{
		" Each data center to select is listed above.\n",
		" Pick the data center\n to select it.\n",
		" The call center to confirm it is closed.\n",
		" Enter\n\n to select\n",
		" Enter to selectAll() is a method.\n",
		" Enter to sel\nectAll() is a method.\n",
		" press Enter to confirmation pages\n",
		" ↑/↓ to navigate · Enter to select2\n",
	} {
		if ClaudeMenuOpen(options + row) {
			t.Errorf("reported as an open menu because of the words %q", row)
		}
	}
}

func TestClaudeTrustPromptOpen_KeyHintInAnyCase(t *testing.T) {
	const options = " > No, exit\n   Yes, I trust this folder\n\n"
	border := strings.Repeat("─", 40)
	for _, hint := range []string{" enter to confirm · esc to cancel\n", " enter to confirm ·\n esc to cancel\n", " press ctrl-c again to exit\n"} {
		if !ClaudeTrustPromptOpen(options + hint) {
			t.Errorf("the prompt was missed with the hint %q", hint)
		}
		if ClaudeTrustPromptOpen(options + hint + border + "\n❯ \n" + border + "\n") {
			t.Errorf("a prompt quoted above the input box was taken for an open one, with the hint %q", hint)
		}
	}
}

// The login and the marked option are read from every way the dialog can look.
func TestDetectClaudeAccountDialog(t *testing.T) {
	for name, screen := range accountDialogScreens(t) {
		want := 1
		switch name {
		case "second option selected":
			want = 2
		case "last option selected":
			want = 3
		}
		// Two of the screens were written by hand, without Claude's line.
		ruled := !strings.HasPrefix(name, "wrapped")
		dialog, open := DetectClaudeAccountDialog(screen)
		if !open || dialog.CopyQuestion || dialog.LoggedInAs != "someone@example.com" || dialog.CopyTo != dialog.LoggedInAs || dialog.Selected != want || dialog.Ruled != ruled {
			t.Errorf("%s: dialog = %+v, open = %v, want option %d selected, and Ruled = %v", name, dialog, open, want, ruled)
		}
	}
	// No login is read from a dialog without its title: that is how a caller
	// that needs the whole dialog tells the two apart.
	for name, screen := range accountDialogTops(t) {
		dialog, open := DetectClaudeAccountDialog(screen)
		if !open || dialog.CopyQuestion || dialog.LoggedInAs != "" || dialog.CopyTo != "someone@example.com" || dialog.Selected != 1 || dialog.Ruled {
			t.Errorf("%s: dialog = %+v, open = %v, want it open and without a login", name, dialog, open)
		}
	}
	for name, screen := range accountDialogQuotes(t) {
		if _, open := DetectClaudeAccountDialog(screen); open {
			t.Errorf("%s: taken for an open dialog", name)
		}
	}
	shown := accountDialogScreen(t)
	for name, screen := range map[string]string{
		"no option marked":     strings.Replace(shown, "> Exit", "  Exit", 1),
		"two options marked":   strings.Replace(shown, "  Change", "> Change", 1),
		"an option is missing": strings.Replace(shown, "    Change login\n", "", 1),
		"empty":                "",
	} {
		if _, open := DetectClaudeAccountDialog(screen); open {
			t.Errorf("%s: taken for an open dialog", name)
		}
	}
	other := strings.Replace(shown, "Copy to someone@", "Copy to other@", 1)
	if dialog, open := DetectClaudeAccountDialog(other); !open || dialog.CopyTo != "other@example.com" {
		t.Errorf("another login to copy to: dialog = %+v, open = %v", dialog, open)
	}
}

// Only Claude draws its line in the pane's first column, right above the title. A
// dialog that a reply quotes is indented as a whole, or has no line. Such a dialog
// still keeps keys away, but nobody may stop a session because of it.
func TestDetectClaudeAccountDialog_Rule(t *testing.T) {
	shown := accountDialogScreen(t)
	above, below, found := strings.Cut(shown, "▔\n")
	if !found {
		t.Fatal("the real screen has no line above its title")
	}
	line := above[strings.LastIndex(above, "\n")+1:] + "▔"
	indented := "● Claude shows this:\n\n  " + strings.ReplaceAll(strings.TrimSuffix(shown, "\n"), "\n", "\n  ") + "\n"
	for name, tc := range map[string]struct {
		screen string
		ruled  bool
	}{
		"real screen":                        {shown, true},
		"coloured":                           {strings.Replace(shown, line, "\x1b[38;5;246m"+line+"\x1b[39m", 1), true},
		"line wrapped by a narrow pane":      {strings.Replace(shown, line, line+"\n▔▔▔▔", 1), true},
		"title wrapped by a narrow pane":     {strings.Replace(shown, "belongs to another", "belongs\n  to another", 1), true},
		"a line in an old reply too":         {line + "\n  Another box\n\n" + shown, true},
		"no line":                            {below, false},
		"another kind of line":               {strings.Repeat("─", 20) + "\n" + below, false},
		"text between the line and title":    {strings.Replace(shown, line, line+"\n  Something else", 1), false},
		"line with a name in it":             {strings.Replace(shown, line, line+" work ▔", 1), false},
		"quoted, and indented":               {indented, false},
		"quoted below an answered one":       {shown + "\n● Done.\n" + indented, false},
		"quoted without a line, below a one": {shown + "\n● Done.\n" + below, false},
	} {
		if dialog, open := DetectClaudeAccountDialog(tc.screen); !open || dialog.LoggedInAs == "" || dialog.Ruled != tc.ruled {
			t.Errorf("%s: dialog = %+v, open = %v, want it open, whole and Ruled = %v", name, dialog, open, tc.ruled)
		}
	}
}

// The second question is part of the dialog. No login is read from it, so
// nobody can act on it as on the first one.
func TestDetectClaudeAccountDialog_CopyQuestion(t *testing.T) {
	for name, screen := range copyQuestionScreens(t) {
		want := 2
		if name == "Continue selected" || name == "only the options, Continue" {
			want = 1
		}
		dialog, open := DetectClaudeAccountDialog(screen)
		if want := (ClaudeAccountDialog{CopyQuestion: true, CopyTitled: true, Selected: want}); !open || dialog != want {
			t.Errorf("%s: dialog = %+v, open = %v, want %+v", name, dialog, open, want)
		}
	}
	for name, screen := range copyQuestionQuotes(t) {
		if _, open := DetectClaudeAccountDialog(screen); open {
			t.Errorf("%s: taken for an open dialog", name)
		}
	}
	// Another menu with the same options keeps keys away, too, but it is not that
	// question.
	shown := copyQuestionScreen(t)
	options := shown[strings.Index(shown, "    Continue\n"):]
	for name, above := range map[string]string{
		"another title":             "  Start with a new plan?\n  The old one is kept.\n",
		"its text in another text":  "  Continuing this conversation in a new account shares its history.\n",
		"more below its whole text": strings.TrimSuffix(shown, options) + "  Are you sure?\n",
	} {
		dialog, open := DetectClaudeAccountDialog(above + options)
		if want := name == "more below its whole text"; !open || !dialog.CopyQuestion || dialog.CopyTitled != want {
			t.Errorf("%s: dialog = %+v, open = %v, want it open and CopyTitled = %v", name, dialog, open, want)
		}
	}
	for name, screen := range map[string]string{
		"no option marked":     strings.Replace(shown, "> Go", "  Go", 1),
		"two options marked":   strings.Replace(shown, "    Continue\n", "  > Continue\n", 1),
		"an option is missing": strings.Replace(shown, "    Continue\n", "", 1),
	} {
		if _, open := DetectClaudeAccountDialog(screen); open {
			t.Errorf("%s: taken for an open dialog", name)
		}
	}
}
