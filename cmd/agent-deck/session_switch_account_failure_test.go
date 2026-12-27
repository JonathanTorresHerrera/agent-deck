package main

import (
	"errors"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

// The --json fields that say why a switch failed and where the session is now.
// Both CLI commands and the receipts use the same names.
func TestSwitchAccountFailureFields(t *testing.T) {
	require.Equal(t, map[string]any{"attempt_id": "", "account_committed": false},
		switchAccountFailureFields(errors.New("refused before the switch began")))

	progress := &session.HarnessSwitchProgress{AttemptID: "sw-1", OperationID: "op-1", TranscriptInstalled: true}
	want := map[string]any{"attempt_id": "sw-1", "operation_id": "op-1", "account_committed": false, "record_only": false, "transcript_installed": true}
	require.Equal(t, want, switchAccountFailureFields(failedSwitch(progress, errors.New("disk full"))))

	for _, tc := range []struct {
		cause          error
		reason, screen string
	}{
		{session.ErrSwitchAccountDialog, "account_dialog", "account_dialog"},
		{session.ErrSwitchTargetGone, "target_gone", "gone"},
	} {
		progress.ReasonCode, progress.TargetScreen, progress.Rollback = tc.reason, tc.screen, session.SwitchRollbackSourceStarted
		want["reason_code"], want["target_screen"], want["rollback"] = tc.reason, tc.screen, "source_started"
		failure := failedSwitch(progress, tc.cause)
		require.Equal(t, want, switchAccountFailureFields(failure))

		fields := nativeSwitchProgressPayload(session.HarnessSwitchProgressFor(nil, failure))
		for _, name := range []string{"reason_code", "target_screen", "rollback"} {
			require.Equal(t, want[name], fields[name])
		}
	}
}

// A switch that worked says what it saw on the target's screen, if it looked.
func TestSwitchAccountSuccessFields(t *testing.T) {
	inst := &session.Instance{ID: "s-1", Title: "work"}
	fields := switchAccountSuccessFields(inst, &session.AccountSwitchResult{NewAccount: "personal"})
	require.Equal(t, true, fields["success"])
	require.Equal(t, "personal", fields["new_account"])
	require.NotContains(t, fields, "target_screen")

	fields = switchAccountSuccessFields(inst, &session.AccountSwitchResult{TargetScreen: session.SwitchTargetNothing})
	require.Equal(t, "nothing_in_time", fields["target_screen"])
}
