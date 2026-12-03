package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// ErrCodeSessionRunning is the JSON error code of `session set <id> account`
// for a running Claude or Codex session: its conversation moves only while it
// is stopped (`session switch-account` stops, moves and restarts it).
const ErrCodeSessionRunning = "SESSION_RUNNING"

// setAccountBySwitch runs `session set <id> account <name>` for a session
// whose account names its conversation (session.AccountNamesConversation:
// Claude- and Codex-compatible tools). It never calls SetField, which would
// change the identity the switch request is computed from, and never saves
// the instance list: session.SetAccount commits to storage itself, either the
// record alone when that provably loses nothing, or through the real switch,
// which moves a stopped session's conversation and refuses a running one.
// When it fails (a non-zero exit) the account has not moved; a switch that
// copied the conversation into the target account before it failed says so
// in a warning, unless the session's record changed during the switch, whose
// error says what happened. A step that fails after the account moved, such
// as writing its receipt, is a warning too. It prints the outcome and returns
// the exit code.
func setAccountBySwitch(out *CLIOutput, storage *session.Storage, inst *session.Instance, account string, archiveDestination bool) int {
	cfg, cfgErr := session.LoadUserConfig()
	if cfgErr != nil {
		// The account the session already has is still a no-op; any other
		// request fails on the missing configuration.
		cfg = nil
	}
	oldAccount := inst.Account
	result, err := session.SetAccount(cfg, inst, account, session.SetAccountOptions{Storage: storage, ArchiveDestination: archiveDestination})
	if err != nil {
		code, message := ErrCodeInvalidOperation, err.Error()
		if cfgErr != nil {
			message = fmt.Sprintf("load the account configuration: %v (%s)", cfgErr, message)
		}
		switch {
		case errors.Is(err, session.ErrSwitchSourceRunning):
			code = ErrCodeSessionRunning
		case errors.Is(err, session.ErrSwitchBusy):
			code = ErrCodeSwitchInProgress
		}
		data := map[string]interface{}{
			"id": inst.ID, "title": inst.Title, "field": session.FieldAccount,
			"old_value": oldAccount, "new_value": account,
			"attempt_id": session.SwitchAttemptID(err), "account_committed": false,
			"record_only": false, "transcript_installed": false,
		}
		progress := session.HarnessSwitchProgressFor(nil, err)
		if progress != nil {
			data["operation_id"] = progress.OperationID
			data["account_committed"] = progress.AccountCommitted
			data["record_only"] = progress.RecordOnly
			data["transcript_installed"] = progress.TranscriptInstalled
		}
		if warning := setAccountInstalledCopyWarning(err, account, oldAccount); warning != "" {
			fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
		}
		out.ErrorWithData(message, code, data)
		return 1
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	data := map[string]interface{}{
		"success":              true,
		"id":                   inst.ID,
		"title":                inst.Title,
		"field":                session.FieldAccount,
		"old_value":            result.OldAccount,
		"new_value":            result.NewAccount,
		"no_op":                result.NoOp,
		"record_only":          result.RecordOnly,
		"proof":                result.Proof,
		"transcript_installed": result.TranscriptInstalled,
		"account_committed":    result.AccountCommitted,
		"destination":          result.Destination,
		"destination_archived": result.DestinationArchived,
		"attempt_id":           result.AttemptID,
		"operation_id":         result.OperationID,
	}
	if len(result.Warnings) > 0 {
		data["warnings"] = result.Warnings
	}
	out.Success(setAccountSummary(result), data)
	return 0
}

// setAccountSummary is the human-readable line for a successful account set.
func setAccountSummary(result *session.SetAccountResult) string {
	head := fmt.Sprintf("Updated account: %q -> %q", result.OldAccount, result.NewAccount)
	switch {
	case result.NoOp:
		return head + "; it was already set, nothing changed"
	case result.RecordOnly:
		return fmt.Sprintf("%s; record only (%s), nothing copied", head, result.Proof)
	case result.TranscriptInstalled:
		return fmt.Sprintf("%s; conversation copied to %s", head, result.Destination)
	default:
		return head + "; no conversation to copy"
	}
}

// setAccountInstalledCopyWarning is the warning for a switch that failed with
// err after it had already installed the conversation in the target account:
// that copy stays (the install only adds to or archives the target's copy),
// and the session still uses its old account. It is empty otherwise, and when
// the session's record changed while the switch ran
// (session.ErrSwitchRecordChanged): the record no longer names the old
// account, and the error already says the session was left stopped.
func setAccountInstalledCopyWarning(err error, account, oldAccount string) string {
	progress := session.HarnessSwitchProgressFor(nil, err)
	if progress == nil || !progress.TranscriptInstalled || progress.AccountCommitted || errors.Is(err, session.ErrSwitchRecordChanged) {
		return ""
	}
	return fmt.Sprintf("the conversation was copied into account %q before the switch failed (attempt %s); the session still uses account %q", account, progress.AttemptID, oldAccount)
}
