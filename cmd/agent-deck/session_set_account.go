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
// Nothing changes when it fails. It prints the outcome and returns the exit
// code.
func setAccountBySwitch(out *CLIOutput, storage *session.Storage, inst *session.Instance, account string, archiveDestination bool) int {
	cfg, cfgErr := session.LoadUserConfig()
	if cfgErr != nil {
		out.ErrorWithData(fmt.Sprintf("load the account configuration: %v", cfgErr), ErrCodeInvalidOperation, map[string]interface{}{
			"id": inst.ID, "title": inst.Title, "field": session.FieldAccount, "account_committed": false,
		})
		return 1
	}
	oldAccount := inst.Account
	result, err := session.SetAccount(cfg, inst, account, session.SetAccountOptions{Storage: storage, ArchiveDestination: archiveDestination})
	if err != nil {
		code, message := ErrCodeInvalidOperation, err.Error()
		switch {
		case errors.Is(err, session.ErrSwitchSourceRunning):
			code = ErrCodeSessionRunning
		case errors.Is(err, session.ErrSwitchBusy):
			code = ErrCodeSwitchInProgress
		case errors.Is(err, session.ErrSwitchDestinationDivergent):
			message += "; re-run with --archive-destination to archive it and move the conversation anyway"
		}
		data := map[string]interface{}{
			"id": inst.ID, "title": inst.Title, "field": session.FieldAccount,
			"old_value": oldAccount, "new_value": account,
			"attempt_id": session.SwitchAttemptID(err), "account_committed": false,
			"record_only": false, "transcript_installed": false,
		}
		if progress := session.HarnessSwitchProgressFor(nil, err); progress != nil {
			data["operation_id"] = progress.OperationID
			data["account_committed"] = progress.AccountCommitted
			data["record_only"] = progress.RecordOnly
			data["transcript_installed"] = progress.TranscriptInstalled
		}
		if result != nil {
			// Storage took the new account; what failed came after that.
			message = fmt.Sprintf("account set to %q, but: %s", result.NewAccount, message)
			data["account_committed"] = result.AccountCommitted
			data["record_only"] = result.RecordOnly
			data["transcript_installed"] = result.TranscriptInstalled
			data["destination"] = result.Destination
			if result.AttemptID != "" {
				data["attempt_id"] = result.AttemptID
			}
			if result.OperationID != "" {
				data["operation_id"] = result.OperationID
			}
		}
		out.ErrorWithData(message, code, data)
		return 1
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	out.Success(setAccountSummary(result), map[string]interface{}{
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
	})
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
