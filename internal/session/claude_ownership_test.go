package session

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaudeOwnershipDialog(t *testing.T) {
	const frame = "\x1b[33mThis session belongs to another account\x1b[0m\n\nStarted as   another account\nLogged in as   example-user\n\n> Exit Claude Code\n  Change login\n  Copy to example-user and continue\n\nEnter to confirm · Esc to exit\n"
	require.True(t, ClaudeOwnershipDialog(frame))
	require.True(t, ClaudeOwnershipDialog(strings.NewReplacer("> Exit", "  Exit", "  Copy", "❯ Copy").Replace(frame)))
	for _, other := range []string{frame + claudeSwitchFrame(""), frame + "new text", strings.Replace(frame, "> Exit", "  Exit", 1), strings.Replace(frame, "Change login", "Other", 1), menuFrame(nil)} {
		require.False(t, ClaudeOwnershipDialog(other))
	}
	pane := &scriptedSwitchPane{frames: []string{frame}}
	err := realWait(t, pane, "claude")
	require.ErrorContains(t, err, "Claude account choice required")
	require.NotContains(t, err.Error(), "example-user")
	require.Equal(t, 1, pane.reads)
	require.Empty(t, pane.keys)
	require.Empty(t, pane.typed)
	require.Zero(t, pane.exitKeys)
}

type ownershipTestPane struct {
	*scriptedSwitchPane
}

func (p ownershipTestPane) MoveOwnershipDown() error {
	return p.SendNamedKey("Down")
}

func TestHighlightClaudeCopy(t *testing.T) {
	const exit = "This session belongs to another account\nStarted as other\nLogged in as example-user\n> Exit Claude Code\n  Change login\n  Copy to example-user and continue\nEnter to confirm · Esc to exit"
	const copyQuestion = "Copy this session to example-user?\nContinuing shares its history with that account.\n  Continue\n> Go Back\nEnter to confirm · Esc to cancel"
	change := strings.NewReplacer("> Exit", "  Exit", "  Change", "> Change").Replace(exit)
	copyChoice := strings.NewReplacer("> Exit", "  Exit", "  Copy", "> Copy").Replace(exit)
	for name, tc := range map[string]struct {
		frames []string
		downs  int
	}{
		"select copy without confirming": {[]string{exit, change}, 2},
		"wait for repaint":               {[]string{exit, exit, change}, 2},
		"preserve manual choice":         {[]string{change}, 0},
		"already on copy":                {[]string{copyChoice}, 0},
		"menu gone":                      {[]string{exit, "composer"}, 1},
		"different login":                {[]string{exit, strings.ReplaceAll(change, "example-user", "other-user")}, 1},
		"destination mismatch":           {[]string{strings.Replace(exit, "Copy to example-user", "Copy to other-user", 1)}, 0},
		"quoted dialog":                  {[]string{exit + "\nnow typing"}, 0},
		"second question":                {[]string{copyQuestion}, 0},
		"second question, Continue":      {[]string{strings.NewReplacer("> Go", "  Go", "  Continue\n", "> Continue\n").Replace(copyQuestion)}, 0},
		"second question comes up":       {[]string{exit, copyQuestion}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			p := ownershipTestPane{&scriptedSwitchPane{frames: tc.frames}}
			HighlightClaudeCopy(p)
			require.Len(t, p.keys, tc.downs)
			for _, key := range p.keys {
				require.Equal(t, "Down", key)
			}
			require.Empty(t, p.typed)
		})
	}
}
