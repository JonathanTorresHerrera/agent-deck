package main

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

// A failed switch that had already installed the copy says so; any other
// outcome adds nothing.
func TestSetAccountInstalledCopyWarning(t *testing.T) {
	require.Empty(t, setAccountInstalledCopyWarning(nil, "acct-b", "acct-a"))
	require.Empty(t, setAccountInstalledCopyWarning(&session.HarnessSwitchProgress{AttemptID: "sw-1"}, "acct-b", "acct-a"))
	require.Empty(t, setAccountInstalledCopyWarning(&session.HarnessSwitchProgress{AttemptID: "sw-1", TranscriptInstalled: true, AccountCommitted: true}, "acct-b", "acct-a"))
	warning := setAccountInstalledCopyWarning(&session.HarnessSwitchProgress{AttemptID: "sw-1", TranscriptInstalled: true}, "acct-b", "acct-a")
	require.Contains(t, warning, `copied into account "acct-b"`)
	require.Contains(t, warning, "(attempt sw-1)")
	require.Contains(t, warning, `still uses account "acct-a"`)
}
