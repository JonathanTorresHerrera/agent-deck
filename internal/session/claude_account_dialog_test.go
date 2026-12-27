package session

import (
	"os"
	"strings"
	"testing"
	"time"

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

// Nothing an agent sends may reach this dialog: not a message, not an Enter
// pressed again, and not the keys that answer Claude's other menus on purpose.
// "1" and Enter approve a permission, but here that Enter ends the session.
func TestClaudeAccountDialog_NoKeyReachesIt(t *testing.T) {
	for marker, screen := range map[string]string{
		">": accountDialogScreen(t),
		"❯": strings.Replace(accountDialogScreen(t), "> Exit", "❯ Exit", 1),
	} {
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
}

// The dialog as Claude really writes it was not recognized before, only a
// variant with a capital in its key hint.
func TestClaudeOwnershipDialog_RealScreen(t *testing.T) {
	shown := accountDialogScreen(t)
	require.True(t, ClaudeOwnershipDialog(shown))
	require.True(t, ClaudeOwnershipDialog(strings.Replace(shown, "> Exit", "❯ Exit", 1)))
	require.True(t, ClaudeOwnershipDialog(strings.Replace(shown, "Logged in as  ", "Logged in as\n  ", 1)), "a narrow pane wraps its rows")
	require.False(t, ClaudeOwnershipDialog(shown+claudeSwitchFrame("")), "quoted above the input box")

	moved := strings.NewReplacer("> Exit", "  Exit", "  Change login", "> Change login").Replace(shown)
	pane := ownershipTestPane{&scriptedSwitchPane{frames: []string{shown, moved}}}
	HighlightClaudeCopy(pane)
	require.Equal(t, []string{"Down", "Down"}, pane.keys, "the option to copy the conversation is highlighted, and not confirmed")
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
