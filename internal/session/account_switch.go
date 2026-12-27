package session

import (
	"errors"
	"fmt"
	"sort"
)

// Sentinel errors retained for compatibility with the account-only CLI API.
var (
	ErrUnknownAccount             = errors.New("unknown account slot")
	ErrAccountSwitchUnsupported   = errors.New("account switch unsupported for this tool")
	ErrAccountSwitchRestartFailed = errors.New("restart after account switch failed")
)

type AccountSwitchOptions struct {
	NoRestart bool
	Trigger   string
	// Storage, when set, makes the switch persist the account mutation to the
	// registry as part of this same operation instead of requiring the
	// caller's separate CommitAccountSwitch step to be the only place that
	// ever writes it.
	Storage *Storage
	// ArchiveDestination authorizes archiving a destination transcript that is
	// not provably stale instead of refusing the switch; see
	// HarnessSwitchOptions.ArchiveDestination.
	ArchiveDestination bool
}

type AccountSwitchResult struct {
	AttemptID string
	// OperationID names the switch operation (its journal and receipt).
	OperationID string
	OldAccount  string
	NewAccount  string
	// MigratedPath is where this switch installed the conversation, or ""
	// when it installed none (a fresh session, a no-op, a record repair).
	MigratedPath string
	Conversation string
	Restarted    bool
	Warnings     []string
	// DestinationArchived is the path an existing destination transcript was
	// archived to before this switch installed the source's transcript in its
	// place, or "" when no archive happened.
	DestinationArchived string
	// RecordOnly is true when only the record was repaired: a completed
	// switch's record update had been lost, and nothing was copied.
	RecordOnly bool
	// TranscriptInstalled is true when this switch installed the conversation
	// in the new account.
	TranscriptInstalled bool
	// AccountCommitted is true while storage holds the new account this
	// switch wrote. CommitAccountSwitch updates it.
	AccountCommitted bool
	// TargetScreen says what this switch saw on the screen of the session it
	// restarted, or had nothing to restart for: one of the SwitchTarget
	// constants, or "" if it didn't look.
	TargetScreen string

	// nativeResult is the executor-issued storage-CAS capability. It is kept
	// private so compatibility callers cannot construct a result that commits
	// an unbound account mutation.
	nativeResult *HarnessSwitchResult
}

// ConfiguredAccountNames lists profile names with a Claude config_dir binding.
// Presence is configuration evidence only; it does not verify OAuth state.
func ConfiguredAccountNames(cfg *UserConfig) []string {
	if cfg == nil {
		return nil
	}
	var names []string
	for name := range cfg.Profiles {
		if cfg.GetProfileClaudeConfigDir(name) != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// SwitchAccount is the compatibility adapter used by older callers. All
// mutations now go through ExecuteHarnessSwitch, which performs immutable
// exact-ID preflight, source-preserving staging, journaling, locking, and
// destination verification before committing the account field.
func SwitchAccount(cfg *UserConfig, inst *Instance, account string, opts AccountSwitchOptions) (*AccountSwitchResult, error) {
	if inst == nil {
		return nil, RecordSwitchFailure(nil, SwitchPreviewTarget{Account: account}, opts.Trigger, "preflight", errors.New("no session"))
	}
	// Preserve the account-only API's sentinel errors while the shared
	// executor remains the single mutation path.
	preview := PreviewSwitch(cfg, inst, SwitchPreviewTarget{Harness: inst.Tool, Account: account})
	if preview.Refusal != nil {
		sentinel := ErrAccountSwitchUnsupported
		if preview.Refusal.Code == "unknown-account" {
			sentinel = ErrUnknownAccount
		}
		return nil, RecordSwitchFailure(inst, SwitchPreviewTarget{Harness: inst.Tool, Account: account}, opts.Trigger, "preflight", fmt.Errorf("%w: %s", sentinel, preview.Refusal.Message))
	}
	result, err := ExecuteHarnessSwitch(cfg, inst, HarnessSwitchOptions{
		Trigger:            opts.Trigger,
		Target:             SwitchPreviewTarget{Harness: inst.Tool, Account: account},
		NoStart:            opts.NoRestart,
		Storage:            opts.Storage,
		ArchiveDestination: opts.ArchiveDestination,
	})
	if result == nil {
		return nil, err
	}
	if !result.Committed {
		if err == nil {
			err = errors.New("switch did not commit")
		}
		return nil, fmt.Errorf("%w: %w", ErrAccountSwitchRestartFailed, err)
	}
	conversation := result.Conversation
	if conversation == "" {
		conversation = "no conversation to migrate (fresh session)"
	}
	migrated := ""
	if result.TranscriptInstalled {
		migrated = result.DestinationPath
	}
	operationID := ""
	if result.Progress != nil {
		operationID = result.Progress.OperationID
	}
	return &AccountSwitchResult{
		AttemptID:           result.AttemptID,
		OperationID:         operationID,
		OldAccount:          result.OldAccount,
		NewAccount:          result.NewAccount,
		MigratedPath:        migrated,
		Conversation:        conversation,
		Restarted:           result.Restarted,
		Warnings:            result.Warnings,
		DestinationArchived: result.DestinationArchived,
		RecordOnly:          result.RecordOnly,
		TranscriptInstalled: result.TranscriptInstalled,
		AccountCommitted:    result.AccountCommitted,
		TargetScreen:        result.TargetScreen,
		nativeResult:        result,
	}, err
}

// CommitAccountSwitch persists a successful compatibility account switch with
// the same scoped native-result CAS used by the unified CLI and TUI. It must
// replace any legacy full-registry SaveWithGroups call: lifecycle monitoring
// may have changed status or unrelated rows after SwitchAccount loaded them.
func CommitAccountSwitch(storage *Storage, inst *Instance, result *AccountSwitchResult) error {
	if result == nil || result.nativeResult == nil {
		return errors.New("account switch storage commit is incomplete")
	}
	err := storage.CommitNativeHarnessSwitch(inst, result.nativeResult)
	result.AccountCommitted = result.nativeResult.AccountCommitted
	return err
}

// AccountSwitchRestartUnsafe remains a public diagnostic helper for callers
// that want to reject manual restarts without an exact conversation binding.
func AccountSwitchRestartUnsafe(inst *Instance, locatedDir string, wasRunning, noRestart bool) (bool, string) {
	if inst == nil || !wasRunning || noRestart {
		return false, ""
	}
	if locatedDir != "" || inst.ClaudeSessionID != "" || inst.ClaudeDetectedAt.IsZero() {
		return false, ""
	}
	return true, "this session previously held a Claude conversation, but none was found in any " +
		"configured config dir and it has no recorded conversation id; account not switched and " +
		"session NOT restarted (restarting in this state can adopt a transcript belonging to another " +
		"session in the same directory). Re-run with --no-restart to switch the account only, then " +
		"start it manually once the conversation is located"
}
