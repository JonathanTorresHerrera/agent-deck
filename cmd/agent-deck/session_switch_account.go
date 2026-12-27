package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// handleSessionSwitchAccount switches a Claude session to another named
// account (#924) and migrates the conversation file into the target account's
// config dir, so the restarted session resumes with full context. The
// migration is copy-only: the old account keeps its copy.
//
// The flow itself lives in session.SwitchAccount, a front of
// session.ExecuteHarnessSwitch, which `session switch` and the TUI (Edit Session
// included) call directly; this handler only parses flags, resolves the
// session, persists the result and renders output.
func handleSessionSwitchAccount(profile string, args []string) {
	fs := flag.NewFlagSet("session switch-account", flag.ContinueOnError)
	trigger := fs.String("trigger", "", "Switch origin: cli or rotator")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	noRestart := fs.Bool("no-restart", false, "Do not restart a running session after the switch")
	archiveDestination := fs.Bool("archive-destination", false, "Archive a destination conversation that is newer or diverged instead of refusing")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session switch-account <id|title> <account> [options]")
		fmt.Println()
		fmt.Println("Switch a Claude session to another account and carry the conversation over.")
		fmt.Println()
		fmt.Printf("<account> must have a [profiles.<account>.claude].config_dir block in %s.\n", effectiveUserConfigPathForHelp())
		fmt.Println("Run `agent-deck accounts` to list the configured accounts.")
		fmt.Println("The conversation file is COPIED into the target account's config dir (the")
		fmt.Println("source account keeps its copy), the session's account field is updated, and")
		fmt.Println("a running session is restarted so `claude --resume` continues the")
		fmt.Println("conversation under the new account. When the target account already holds")
		fmt.Println("the conversation, the switch may update the account field alone and copy")
		fmt.Println("nothing.")
		fmt.Println()
		fmt.Println("If the session has no recorded conversation id and the only candidate is the")
		fmt.Println("newest transcript in its working directory (which may belong to another")
		fmt.Println("session sharing that directory), the switch is refused instead of guessing:")
		fmt.Println("nothing is copied, the account is not switched, and a running session is left")
		fmt.Println("untouched. Name the conversation explicitly with")
		fmt.Println("`agent-deck session set claude-session-id <uuid>` and re-run.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck session switch-account my-project work")
		fmt.Println("  agent-deck session switch-account my-project personal --no-restart")
	}

	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		logged := session.RecordSwitchFailure(nil, session.SwitchPreviewTarget{Account: fs.Arg(1)}, *trigger, "parse", err)
		NewCLIOutput(*jsonOutput, false).ErrorWithData(logged.Error(), ErrCodeInvalidOperation, map[string]any{"attempt_id": session.SwitchAttemptID(logged)})
		os.Exit(1)
	}
	if fs.NArg() < 2 {
		logged := session.RecordSwitchFailure(nil, session.SwitchPreviewTarget{Account: fs.Arg(1)}, *trigger, "parse", fmt.Errorf("requires a session ID/title and target account"))
		NewCLIOutput(*jsonOutput, false).ErrorWithData(logged.Error(), ErrCodeInvalidOperation, map[string]any{"attempt_id": session.SwitchAttemptID(logged)})
		os.Exit(1)
	}

	identifier := fs.Arg(0)
	account := strings.TrimSpace(fs.Arg(1))
	quietMode := *quiet || *quietShort
	out := NewCLIOutput(*jsonOutput, quietMode)

	userConfig, _ := session.LoadUserConfig()

	storage, instances, _, err := loadSessionData(profile)
	if err != nil {
		logged := session.RecordSwitchFailure(&session.Instance{ID: identifier}, session.SwitchPreviewTarget{Account: account}, *trigger, "load_session", err)
		out.ErrorWithData(logged.Error(), ErrCodeNotFound, map[string]any{"attempt_id": session.SwitchAttemptID(logged)})
		os.Exit(1)
	}
	inst, errMsg, errCode := ResolveSession(identifier, instances)
	if inst == nil {
		logged := session.RecordSwitchFailure(&session.Instance{ID: identifier}, session.SwitchPreviewTarget{Account: account}, *trigger, "resolve_session", fmt.Errorf("%s", errMsg))
		out.ErrorWithData(logged.Error(), errCode, map[string]any{"attempt_id": session.SwitchAttemptID(logged)})
		if errCode == ErrCodeNotFound {
			os.Exit(2)
		}
		os.Exit(1)
		return // unreachable, satisfies staticcheck SA5011
	}

	result, switchErr := session.SwitchAccount(userConfig, inst, account, session.AccountSwitchOptions{
		Trigger:            *trigger,
		NoRestart:          *noRestart,
		Storage:            storage,
		ArchiveDestination: *archiveDestination,
	})
	if result == nil {
		// Every abort path leaves nothing for this command to persist. The
		// receipt says whether storage still holds the new account (a failed
		// start whose rollback could not restore the old one).
		message := switchErr.Error()
		if errors.Is(switchErr, session.ErrSwitchDestinationDivergent) {
			message += "; re-run with --archive-destination to archive it and switch anyway"
		}
		out.ErrorWithData(message, ErrCodeInvalidOperation, switchAccountFailureFields(switchErr))
		os.Exit(1)
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}

	if err := session.CommitAccountSwitch(storage, inst, result); err != nil {
		// The switch already wrote its own receipt line; say the save failed.
		saveErr := fmt.Errorf("failed to save session state: %w", err)
		logged := &session.SwitchAttemptError{AttemptID: result.AttemptID, Cause: errors.Join(saveErr, session.RecordAccountSwitchSaveFailure(inst, *trigger, result, saveErr))}
		out.ErrorWithData(logged.Error(), ErrCodeInvalidOperation, map[string]any{
			"attempt_id": result.AttemptID, "operation_id": result.OperationID,
			"account_committed": result.AccountCommitted, "record_only": result.RecordOnly, "transcript_installed": result.TranscriptInstalled,
		})
		os.Exit(1)
	}

	if switchErr != nil {
		message := switchErr.Error()
		if errors.Is(switchErr, session.ErrAccountSwitchRestartFailed) {
			// The account WAS switched and the conversation migrated (both
			// now persisted); only the restart failed.
			message = fmt.Sprintf("account switched to %q and conversation migrated, but %v", account, switchErr)
		}
		// A switch that committed can still end in an error (its restart, or
		// its receipt): the flags tell a --json caller what moved.
		out.ErrorWithData(message, ErrCodeInvalidOperation, map[string]any{
			"attempt_id": result.AttemptID, "operation_id": result.OperationID,
			"account_committed": result.AccountCommitted, "record_only": result.RecordOnly, "transcript_installed": result.TranscriptInstalled,
		})
		os.Exit(1)
	}

	conversation := result.Conversation
	if result.RecordOnly {
		conversation += "; record repaired, nothing copied"
	}
	out.Success(fmt.Sprintf("Switched %s: account %q -> %q; %s", inst.Title, result.OldAccount, result.NewAccount, conversation),
		switchAccountSuccessFields(inst, result))
}

// switchAccountSuccessFields are the --json fields of a switch that happened.
// target_screen is there only if the switch looked at the session it restarted,
// or at one that runs on the account already.
func switchAccountSuccessFields(inst *session.Instance, result *session.AccountSwitchResult) map[string]any {
	data := map[string]any{
		"attempt_id":           result.AttemptID,
		"success":              true,
		"id":                   inst.ID,
		"title":                inst.Title,
		"old_account":          result.OldAccount,
		"new_account":          result.NewAccount,
		"migrated_path":        result.MigratedPath,
		"destination_archived": result.DestinationArchived,
		"claude_session_id":    inst.ClaudeSessionID,
		"restarted":            result.Restarted,
		"operation_id":         result.OperationID,
		"record_only":          result.RecordOnly,
		"transcript_installed": result.TranscriptInstalled,
		"account_committed":    result.AccountCommitted,
	}
	if result.TargetScreen != "" {
		data["target_screen"] = result.TargetScreen
	}
	return data
}

// switchAccountFailureFields are the --json fields of a switch that did not
// happen. reason_code is there only for a failure that has a stable name,
// target_screen only if the switch looked at the target it started, or at the
// session it had nothing to start for, and rollback only if that one is not at
// work on the new account.
func switchAccountFailureFields(switchErr error) map[string]any {
	data := map[string]any{"attempt_id": session.SwitchAttemptID(switchErr), "account_committed": false}
	progress := session.HarnessSwitchProgressFor(nil, switchErr)
	if progress == nil {
		return data
	}
	data["operation_id"] = progress.OperationID
	data["account_committed"] = progress.AccountCommitted
	data["record_only"] = progress.RecordOnly
	data["transcript_installed"] = progress.TranscriptInstalled
	if progress.ReasonCode != "" {
		data["reason_code"] = progress.ReasonCode
	}
	if progress.TargetScreen != "" {
		data["target_screen"] = progress.TargetScreen
	}
	if progress.Rollback != "" {
		data["rollback"] = progress.Rollback
	}
	return data
}
