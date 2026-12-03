package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

// failedSwitch is the error a switch returns when it fails after it has begun:
// the attempt's error around the failure that carries its progress.
func failedSwitch(progress *session.HarnessSwitchProgress, cause error) error {
	return &session.SwitchAttemptError{AttemptID: progress.AttemptID, Cause: &session.HarnessSwitchFailure{Progress: progress, Cause: cause}}
}

// A failed switch that had already installed the copy says so; any other
// outcome adds nothing.
func TestSetAccountInstalledCopyWarning(t *testing.T) {
	commitFailed := errors.New("persist account to session record: database is locked")
	require.Empty(t, setAccountInstalledCopyWarning(errors.New("refused before the switch began"), "acct-b", "acct-a"))
	require.Empty(t, setAccountInstalledCopyWarning(failedSwitch(&session.HarnessSwitchProgress{AttemptID: "sw-1"}, commitFailed), "acct-b", "acct-a"))
	require.Empty(t, setAccountInstalledCopyWarning(failedSwitch(&session.HarnessSwitchProgress{AttemptID: "sw-1", TranscriptInstalled: true, AccountCommitted: true}, commitFailed), "acct-b", "acct-a"))
	warning := setAccountInstalledCopyWarning(failedSwitch(&session.HarnessSwitchProgress{AttemptID: "sw-1", TranscriptInstalled: true}, commitFailed), "acct-b", "acct-a")
	require.Contains(t, warning, `copied into account "acct-b"`)
	require.Contains(t, warning, "(attempt sw-1)")
	require.Contains(t, warning, `still uses account "acct-a"`)
}

// A switch whose session record changed while it ran (another account, or the
// record removed) fails its commit and leaves the session stopped. The record
// no longer names the old account, so saying the session still uses it is
// wrong; the error already says the session was left stopped and what to do.
func TestSetAccountInstalledCopyWarning_RecordChangedDuringTheSwitch(t *testing.T) {
	recordChanged := fmt.Errorf("%w: it now names account %q and tool %q; the session was left stopped. Start it again to run it on the account its record names",
		session.ErrSwitchRecordChanged, "personal", "claude")
	warning := setAccountInstalledCopyWarning(failedSwitch(&session.HarnessSwitchProgress{AttemptID: "sw-1", TranscriptInstalled: true}, recordChanged), "personal", "work")
	require.NotContains(t, warning, "still uses account")
	require.Empty(t, warning, "nothing is added to the error")
}
