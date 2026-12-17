package session

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaudeOwnershipDialog(t *testing.T) {
	const frame = "\x1b[33mThis session belongs to another account\x1b[0m\n\nStarted as   another account\nLogged in as   owner@example.invalid\n\n> Exit Claude Code\n  Change login\n  Copy to owner@example.invalid and continue\n\nEnter to confirm · Esc to exit\n"
	require.True(t, ClaudeOwnershipDialog(frame))
	require.True(t, ClaudeOwnershipDialog(strings.NewReplacer("> Exit", "  Exit", "  Copy", "❯ Copy").Replace(frame)))
	for _, other := range []string{frame + claudeSwitchFrame(""), frame + "new text", strings.Replace(frame, "> Exit", "  Exit", 1), strings.Replace(frame, "Change login", "Other", 1), menuFrame(nil)} {
		require.False(t, ClaudeOwnershipDialog(other))
	}
	pane := &scriptedSwitchPane{frames: []string{frame}}
	err := realWait(t, pane, "claude")
	require.ErrorContains(t, err, "Claude account choice required")
	require.NotContains(t, err.Error(), "owner@example.invalid")
	require.Equal(t, 1, pane.reads)
	require.Empty(t, pane.keys)
	require.Empty(t, pane.typed)
	require.Zero(t, pane.exitKeys)
}
