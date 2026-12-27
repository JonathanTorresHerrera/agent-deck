package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

// accountDialogAddress is the login on the real screen of accountDialogScreen.
// No error, record or receipt may repeat it.
const accountDialogAddress = "someone@example.com"

// accountDialogScreen is a real screen of the dialog Claude shows when it
// resumes a conversation that another login started. "Exit Claude Code" is
// selected, so any Enter ends the session.
func accountDialogScreen(t *testing.T) string {
	t.Helper()
	screen, err := os.ReadFile("../tmux/testdata/claude_account_dialog.txt")
	require.NoError(t, err)
	return string(screen)
}

// copyQuestionScreen is the real screen of the second question. Claude asks it
// once "Copy to … and continue" was chosen at the dialog. "Go Back" is selected
// and leads back to the dialog, so two Enters end the session.
func copyQuestionScreen(t *testing.T) string {
	t.Helper()
	screen, err := os.ReadFile("../tmux/testdata/claude_account_copy_question.txt")
	require.NoError(t, err)
	return string(screen)
}

// copyQuestionScreens are ways that question can look.
func copyQuestionScreens(t *testing.T) map[string]string {
	shown := copyQuestionScreen(t)
	return map[string]string{
		"second question":                    shown,
		"second question, ❯":                 strings.Replace(shown, "> Go", "❯ Go", 1),
		"second question, Continue selected": strings.NewReplacer("  > Go", "    Go", "    Continue\n", "  > Continue\n").Replace(shown),
		"second question, title off screen":  shown[strings.Index(shown, "with that account"):],
		"second question, covered key hint":  strings.Replace(shown, "enter to confirm · esc to cancel", "Not answered yet · ↓ after a second", 1),
		"second question, narrow pane": strings.NewReplacer("this session to", "this session\n  to", "in a new account", "in\n  a new account",
			"including the files", "including\n  the files", "enter to confirm", "enter to\n  confirm").Replace(shown),
	}
}

// Nothing an agent sends may reach this dialog or its second question: not a
// message, not an Enter pressed again, and not the keys that answer Claude's
// other menus on purpose. "1" and Enter approve a permission, but here that
// Enter ends the session, or leads to where the next one does.
func TestClaudeAccountDialog_NoKeyReachesIt(t *testing.T) {
	shown := accountDialogScreen(t)
	screens := copyQuestionScreens(t)
	screens[">"] = shown
	screens["❯"] = strings.Replace(shown, "> Exit", "❯ Exit", 1)
	screens["title off screen"] = shown[strings.Index(shown, "Started as"):]
	screens["covered key hint"] = strings.Replace(shown, "enter to confirm · esc to exit", "Not answered yet · ↓ after a second", 1)
	for marker, screen := range screens {
		inst, keys := startKeyLogPane(t, "claude", screen)
		pane := inst.tmuxSession
		pinned, err := pane.PinForSend()
		require.NoError(t, err)
		for name, send := range map[string]func() error{
			"message":           func() error { return pane.SendKeysAndEnter("run the tests") },
			"list":              func() error { return pane.SendKeysAndEnter("1. run the tests\n2. Now fix them") },
			"text only":         func() error { return pinned.SendKeysChunked("run the tests") },
			"second Enter":      pinned.SendEnter,
			"menu answer":       func() error { return pane.AnswerMenu("1") },
			"menu answer Enter": pinned.AnswerMenuWithEnter,
		} {
			t.Run(marker+", "+name, func(t *testing.T) {
				before := len(keys())
				err := send()
				time.Sleep(300 * time.Millisecond)
				if sent := keys()[before:]; sent != "" {
					t.Errorf("the pane was sent %q at the dialog", sent)
				}
				if err == nil || !strings.Contains(err.Error(), "Claude menu") {
					t.Errorf("err = %v, want a refusal that names the menu", err)
				}
			})
		}
	}
}

func TestClaudeAccountDialog_NoEnterIfItComesUpDuringTyping(t *testing.T) {
	assertNoEnterIfItComesUp(t, accountDialogScreen(t), "enter to confirm", "Claude menu")
	for name, screen := range copyQuestionScreens(t) {
		t.Run(name, func(t *testing.T) { assertNoEnterIfItComesUp(t, screen, "Go Back", "Claude menu") })
	}
}

// The dialog as Claude really writes it was not recognized before, only a
// variant with a capital in its key hint.
func TestClaudeOwnershipDialog_RealScreen(t *testing.T) {
	shown := accountDialogScreen(t)
	require.True(t, ClaudeOwnershipDialog(shown))
	require.True(t, ClaudeOwnershipDialog(strings.Replace(shown, "> Exit", "❯ Exit", 1)))
	require.True(t, ClaudeOwnershipDialog(strings.Replace(shown, "Logged in as  ", "Logged in as\n  ", 1)), "a narrow pane wraps its rows")
	require.False(t, ClaudeOwnershipDialog(shown+claudeSwitchFrame("")), "quoted above the input box")

	low := shown[strings.Index(shown, "Started as"):]
	require.True(t, ClaudeOwnershipDialog(low), "a low pane doesn't show its title")
	lowPane := ownershipTestPane{&scriptedSwitchPane{frames: []string{low}}}
	HighlightClaudeCopy(lowPane)
	require.Empty(t, lowPane.keys, "without its top it doesn't say who is logged in")

	moved := strings.NewReplacer("> Exit", "  Exit", "  Change login", "> Change login").Replace(shown)
	pane := ownershipTestPane{&scriptedSwitchPane{frames: []string{shown, moved}}}
	HighlightClaudeCopy(pane)
	require.Equal(t, []string{"Down", "Down"}, pane.keys, "the option to copy the conversation is highlighted, and not confirmed")
}

// The second question is part of the dialog for whoever waits for a person. The
// helper that highlights the option to copy has nothing to do there, whichever
// option is selected, and also if the question comes up between its two keys.
func TestClaudeOwnershipDialog_SecondQuestion(t *testing.T) {
	for name, screen := range copyQuestionScreens(t) {
		require.True(t, ClaudeOwnershipDialog(screen), name)
		require.False(t, ClaudeOwnershipDialog(screen+claudeSwitchFrame("")), "%s, quoted above the input box", name)
		pane := ownershipTestPane{&scriptedSwitchPane{frames: []string{screen}}}
		HighlightClaudeCopy(pane)
		require.Empty(t, pane.keys, name)
		pane = ownershipTestPane{&scriptedSwitchPane{frames: []string{accountDialogScreen(t), screen}}}
		HighlightClaudeCopy(pane)
		require.Equal(t, []string{"Down"}, pane.keys, "%s, after the first key", name)

		// A switch that finds its source there leaves it alone, and says why.
		source := &scriptedSwitchPane{frames: []string{screen}}
		err := realWait(t, source, "claude")
		require.ErrorContains(t, err, "Claude account choice required", name)
		require.NotContains(t, err.Error(), accountDialogAddress, name)
		require.Equal(t, 1, source.reads, name)
		require.Empty(t, source.keys, name)
		require.Empty(t, source.typed, name)
		require.Zero(t, source.exitKeys, name)
	}
	require.False(t, ClaudeOwnershipDialog("  Copied to "+accountDialogAddress+". The original stays with the account that started it.\n"+claudeSwitchFrame("")))
}

// The screens a switch or a start answers by itself end in the same key hint,
// which Claude also writes without a capital.
func TestClaudeKeyHints_LowerCaseFootersAreRecognized(t *testing.T) {
	lower := func(screen string) string {
		changed := strings.Replace(screen, "Enter to confirm · Esc to cancel", "enter to confirm · esc to cancel", 1)
		require.NotEqual(t, screen, changed)
		return changed
	}
	require.True(t, looksLikeClaudeResumePicker(lower(currentPickerText(1))))
	require.False(t, looksLikeClaudeResumePicker(lower(currentPickerText(1))+claudeSwitchFrame("")))
	selected, ok := claudeBackgroundExitSelection(lower(claudeBackgroundExitFrame(1)))
	require.True(t, ok)
	require.Equal(t, 1, selected)
	require.NotEmpty(t, claudeWeeklyLimitMenu(lower(menuFrame(nil))))
}

// failCaptures puts a tmux on PATH whose next capture-pane calls go as the plan
// says, one letter each: "o" works, "x" fails, "X" fails from then on, and "g"
// says that the pane is gone. It works again once the plan is used up.
// Everything else goes to the real tmux. pauses are the times between the end of
// a failed call and the start of the next call, since the last plan.
func failCaptures(t *testing.T) (plan func(string), pauses func() []time.Duration) {
	t.Helper()
	realTmux, err := exec.LookPath("tmux")
	require.NoError(t, err)
	dir := t.TempDir()
	planFile, clock := filepath.Join(dir, "plan"), filepath.Join(dir, "clock")
	plan = func(steps string) {
		require.NoError(t, os.WriteFile(planFile, []byte(steps), 0o600))
		require.NoError(t, os.WriteFile(clock, nil, 0o600))
	}
	plan("")
	pauses = func() (all []time.Duration) {
		data, err := os.ReadFile(clock)
		require.NoError(t, err)
		failed := 0
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var what string
			var at int
			_, err := fmt.Sscan(line, &what, &at)
			require.NoError(t, err, "%q", line)
			if what == "start" && failed != 0 {
				all = append(all, time.Duration(at-failed))
			}
			failed = 0
			if what == "failed" {
				failed = at
			}
		}
		return all
	}
	script := fmt.Sprintf(`#!/bin/sh
for a in "$@"; do
  if [ "$a" = capture-pane ]; then
    date +"start %%s%%N" >> %[3]q
    plan=$(cat %[1]q)
    case "$plan" in
      X*) echo busy >&2; exit 1 ;;
      x*) printf %%s "${plan#x}" > %[1]q; echo busy >&2; date +"failed %%s%%N" >> %[3]q; exit 1 ;;
      g*) printf %%s "${plan#g}" > %[1]q; echo "can't find pane: %%1" >&2; exit 1 ;;
      o*) printf %%s "${plan#o}" > %[1]q ;;
    esac
    break
  fi
done
exec %[2]q "$@"
`, planFile, realTmux, clock)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return plan, pauses
}

// A dialog can be behind a screen that can't be read. So nothing is typed
// there, and no menu is answered. One failed read is no reason to refuse: it is
// tried again.
func TestClaudeGuard_AnUnreadableScreenGetsNoKey(t *testing.T) {
	inst, keys := startKeyLogPane(t, "claude", claudeInputBoxText())
	pane := inst.tmuxSession
	pinned, err := pane.PinForSend()
	require.NoError(t, err)
	plan, pauses := failCaptures(t)
	for name, tc := range map[string]struct {
		send func() error
		keys string // what a send that gets through types
		// typed says that the text of the send was typed before this key, so
		// the send must not be reported as safe to repeat.
		typed bool
	}{
		"message":           {send: func() error { return pane.SendKeysAndEnter("run the tests") }, keys: "run the tests\r"},
		"text only":         {send: func() error { return pinned.SendKeysChunked("run the tests") }, keys: "run the tests"},
		"menu answer":       {send: func() error { return pane.AnswerMenu("1") }, keys: "1\r"},
		"second Enter":      {send: pinned.SendEnter, keys: "\r", typed: true},
		"menu answer Enter": {send: pinned.AnswerMenuWithEnter, keys: "\r", typed: true},
	} {
		t.Run(name, func(t *testing.T) {
			before := len(keys())
			plan("X")
			err := tc.send()
			plan("")
			time.Sleep(300 * time.Millisecond)
			require.Empty(t, keys()[before:], "sent without a look at the screen")
			require.ErrorContains(t, err, "could not be read")
			require.Equal(t, !tc.typed, errors.Is(err, tmux.ErrAgentPaneUnconfirmed), "that error says that nothing was typed")
			require.NotErrorIs(t, err, tmux.ErrCaptureGone, "the pane is there")

			// A pane that is gone doesn't come back, so it is asked only once.
			plan("g")
			err = tc.send()
			plan("")
			require.ErrorIs(t, err, tmux.ErrCaptureGone)
			require.Equal(t, !tc.typed, errors.Is(err, tmux.ErrAgentPaneUnconfirmed), "that error says that nothing was typed")
			time.Sleep(300 * time.Millisecond)
			require.Empty(t, keys()[before:], "sent to a pane that is gone")

			failed := 1
			if tc.typed {
				failed = 4 // the text waits for this Enter, so more is tried
			}
			plan(strings.Repeat("x", failed))
			require.NoError(t, tc.send(), "a failed read is tried again")
			require.Len(t, pauses(), failed)
			require.GreaterOrEqual(t, slices.Min(pauses()), 150*time.Millisecond, "but not at once: what made it fail can still be there")
			require.Eventually(t, func() bool { return keys()[before:] == tc.keys }, 5*time.Second, 50*time.Millisecond, "the pane was not sent %q", tc.keys)
		})
	}

	// The same with the dialog and its second question behind it: one failed read
	// must not hide them.
	for name, screen := range map[string]string{"dialog": accountDialogScreen(t), "second question": copyQuestionScreen(t)} {
		inst, keys := startKeyLogPane(t, "claude", screen)
		pane := inst.tmuxSession
		pinned, err := pane.PinForSend()
		require.NoError(t, err)
		for send, run := range map[string]func() error{
			"message":           func() error { return pane.SendKeysAndEnter("run the tests") },
			"second Enter":      pinned.SendEnter,
			"menu answer":       func() error { return pane.AnswerMenu("1") },
			"menu answer Enter": pinned.AnswerMenuWithEnter,
		} {
			t.Run(name+", "+send, func(t *testing.T) {
				before := len(keys())
				plan("x")
				require.ErrorContains(t, run(), "Claude menu", "one failed read")
				plan("X")
				err := run()
				plan("")
				require.ErrorContains(t, err, "could not be read")
				time.Sleep(300 * time.Millisecond)
				require.Empty(t, keys()[before:])
			})
		}
	}

	for name, tc := range map[string]struct {
		plan string // the look before the text, then those before its Enter
		gone bool
	}{
		"after the text":           {plan: "oX"},
		"after the text, all five": {plan: "oxxxxx"},
		"after the text, gone":     {plan: "og", gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			before := len(keys())
			plan(tc.plan)
			err := pane.SendKeysAndEnter("run the tests")
			plan("")
			time.Sleep(300 * time.Millisecond)
			require.Equal(t, "run the tests", keys()[before:], "Enter was pressed without a look at the screen")
			require.ErrorContains(t, err, "Enter was not pressed")
			require.NotErrorIs(t, err, tmux.ErrAgentPaneUnconfirmed, "that error says that nothing was typed")
			require.Equal(t, tc.gone, errors.Is(err, tmux.ErrCaptureGone))
		})
	}
	t.Run("after the text, for a moment", func(t *testing.T) {
		before := len(keys())
		plan("oxxxx")
		defer plan("")
		require.NoError(t, pane.SendKeysAndEnter("run the tests"))
		require.Eventually(t, func() bool { return keys()[before:] == "run the tests\r" }, 5*time.Second, 50*time.Millisecond, "the text was left in the session without its Enter")
	})

	// Claude ends during a send. That is not a session that only missed its
	// message (core.MessageStopped).
	t.Run("really gone", func(t *testing.T) {
		inst, _ := startKeyLogPane(t, "claude", claudeInputBoxText())
		pinned, err := inst.tmuxSession.PinForSend()
		require.NoError(t, err)
		require.NoError(t, inst.tmuxSession.Kill())
		require.ErrorIs(t, pinned.SendKeysAndEnter("run the tests"), tmux.ErrCaptureGone)
		require.ErrorIs(t, pinned.SendEnter(), tmux.ErrCaptureGone)
	})

	// Other tools have no such dialogs, and their screens aren't looked at.
	t.Run("another tool", func(t *testing.T) {
		pane.SetClaudeTrustGuard(false)
		before := len(keys())
		plan("X")
		defer plan("")
		require.NoError(t, pane.SendKeysAndEnter("run the tests"))
		time.Sleep(300 * time.Millisecond)
		require.Equal(t, "run the tests\r", keys()[before:])
	})
}
