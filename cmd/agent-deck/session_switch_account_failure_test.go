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

	progress.ReasonCode, progress.Rollback = session.SwitchReasonAccountDialog, session.SwitchRollbackSourceStarted
	want["reason_code"], want["rollback"] = "account_dialog", "source_started"
	failure := failedSwitch(progress, session.ErrSwitchAccountDialog)
	require.Equal(t, want, switchAccountFailureFields(failure))

	fields := nativeSwitchProgressPayload(session.HarnessSwitchProgressFor(nil, failure))
	require.Equal(t, "account_dialog", fields["reason_code"])
	require.Equal(t, "source_started", fields["rollback"])
}
