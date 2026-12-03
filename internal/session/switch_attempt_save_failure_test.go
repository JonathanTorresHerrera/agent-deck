package session

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// A switch can write its own "success" receipt and then fail the caller's
// follow-up save. The log's last line for that attempt must say failed.
func TestRecordSwitchSaveFailureAppendsFailedLineForSameAttempt(t *testing.T) {
	home := withTempHome(t)
	t.Setenv("AGENTDECK_SEAT_USAGE_REFRESH", "off")
	inst := &Instance{ID: "save-fail", Title: "Save Fail", Tool: "claude", Account: "acct-b"}
	attempt := NewSwitchAttempt(inst, SwitchPreviewTarget{Harness: "claude", Account: "acct-b"}, "cli")
	require.NoError(t, attempt.Finish("success", "verifying", nil))

	saveErr := errors.New("save switched session: disk full")
	result := &HarnessSwitchResult{
		AttemptID: attempt.ID, OldTool: "claude", NewTool: "claude", OldAccount: "acct-a", NewAccount: "acct-b",
		AccountCommitted: true, TranscriptInstalled: true,
		Progress: &HarnessSwitchProgress{OperationID: "op-1"},
	}
	require.NoError(t, RecordSwitchSaveFailure(inst, "cli", result, saveErr))

	rows := readSwitchAttempts(t, home)
	require.Len(t, rows, 2)
	require.Equal(t, "success", rows[0].Outcome)
	last := rows[1]
	require.Equal(t, attempt.ID, last.ID)
	require.Equal(t, "failed", last.Outcome)
	require.Equal(t, "switching_account", last.Step)
	require.Contains(t, last.Error, "disk full")
	require.Equal(t, "op-1", last.OperationID)
	require.Equal(t, "save-fail", last.SessionID)
	require.Equal(t, "Save Fail", last.Title)
	require.Equal(t, "claude", last.Tool)
	require.Equal(t, "claude", last.TargetTool)
	require.Equal(t, "acct-a", last.From)
	require.Equal(t, "acct-b", last.To)
	require.Equal(t, "cli", last.Trigger)
	require.True(t, last.AccountCommitted)
	require.True(t, last.TranscriptInstalled)
	require.False(t, last.RecordOnly)
}

func TestRecordAccountSwitchSaveFailureAppendsFailedLineForSameAttempt(t *testing.T) {
	home := withTempHome(t)
	t.Setenv("AGENTDECK_SEAT_USAGE_REFRESH", "off")
	inst := &Instance{ID: "save-fail-acct", Title: "Acct", Tool: "codex", Account: "acct-b"}
	attempt := NewSwitchAttempt(inst, SwitchPreviewTarget{Harness: "codex", Account: "acct-b"}, "cli")
	require.NoError(t, attempt.Finish("success", "verifying", nil))

	result := &AccountSwitchResult{
		AttemptID: attempt.ID, OperationID: "op-2", OldAccount: "acct-a", NewAccount: "acct-b",
		AccountCommitted: true, RecordOnly: true,
	}
	require.NoError(t, RecordAccountSwitchSaveFailure(inst, "cli", result, errors.New("failed to save session state: locked")))

	rows := readSwitchAttempts(t, home)
	require.Len(t, rows, 2)
	last := rows[1]
	require.Equal(t, attempt.ID, last.ID)
	require.Equal(t, "failed", last.Outcome)
	require.Contains(t, last.Error, "locked")
	require.Equal(t, "op-2", last.OperationID)
	require.Equal(t, "acct-a", last.From)
	require.Equal(t, "acct-b", last.To)
	require.True(t, last.AccountCommitted)
	require.True(t, last.RecordOnly)
}

func TestRecordSwitchSaveFailureWithoutResultStillWritesLine(t *testing.T) {
	home := withTempHome(t)
	require.NoError(t, RecordSwitchSaveFailure(&Instance{ID: "x", Tool: "claude"}, "tui", nil, errors.New("boom")))
	rows := readSwitchAttempts(t, home)
	require.Len(t, rows, 1)
	require.Equal(t, "failed", rows[0].Outcome)
	require.Equal(t, "tui", rows[0].Trigger)
}
