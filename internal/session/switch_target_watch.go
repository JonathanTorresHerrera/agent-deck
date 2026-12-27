package session

import (
	"errors"
	"fmt"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A switch starts the target account's Claude and then looks at its screen for
// a while. Claude can't resume the conversation by itself if another login
// started it. It shows a dialog instead (tmux.ClaudeAccountDialog), and the
// session is not at work on the new account, whatever its record says.

// SwitchReasonAccountDialog is the reason_code of a switch that failed because
// the target's Claude stopped at its account dialog.
const SwitchReasonAccountDialog = "account_dialog"

// ErrSwitchAccountDialog is wrapped by the error of such a switch. The dialog
// is never answered, and its text, which names a login, is never repeated.
var ErrSwitchAccountDialog = errors.New("the target account's Claude did not resume the conversation: it asks a person what to do with a conversation that belongs to another account, and nothing was answered")

// What a switch did with the session after its target failed to come up. This
// is the receipts' "rollback".
const (
	// SwitchRollbackSourceStarted: the record is back on the source account,
	// and the source's Claude was started again. Like any start, that only says
	// it was launched, not that it is ready.
	SwitchRollbackSourceStarted = "source_started"
	// SwitchRollbackSourceStartFailed: the record is back on the source
	// account, but the session is stopped.
	SwitchRollbackSourceStartFailed = "source_start_failed"
	// SwitchRollbackTargetStopped: the session is stopped, and its record could
	// not be put back. It names the target account, or whatever has been
	// written to it since.
	SwitchRollbackTargetStopped = "target_stopped"
	// SwitchRollbackTargetKept: the target's Claude still shows its dialog, and
	// the record was not put back. As above, it can have changed since.
	SwitchRollbackTargetKept = "target_kept"
)

const (
	switchTargetWait = 15 * time.Second
	// The target's screen is drawn piece by piece: a restored conversation can
	// show an input box right before the dialog. So the box must stay for a
	// while, and the dialog must be there on two looks in a row.
	switchTargetReadyLooks  = 6
	switchTargetDialogLooks = 2
)

type switchTargetPane interface {
	CapturePaneFresh() (string, error)
	ProbeExists() (bool, error)
}

// Seams, as in harness_switch.go. nativeSwitchTargetPane is nil for a target
// without a pane to look at.
var (
	nativeSwitchTargetPane = func(inst *Instance) switchTargetPane {
		if pane := inst.GetTmuxSession(); pane != nil {
			return pane
		}
		return nil
	}
	nativeSwitchKillTarget = func(inst *Instance) error {
		err := inst.KillAndWait()
		// The target's start has just noted its tmux session as existing. A start
		// that still believes that takes another tmux name, which the session's
		// record doesn't have.
		if pane := inst.GetTmuxSession(); pane != nil {
			pane.ForgetCachedExistence()
		}
		return err
	}
)

// targetStoppedAtAccountDialog looks at the target's pane until it shows the
// account dialog or an input box, or is gone, but no longer than
// switchTargetWait. It only looks. Anything but the dialog leaves the switch
// as it was before: its readiness is pending.
func targetStoppedAtAccountDialog(pane switchTargetPane) bool {
	deadline := switchExitNow().Add(switchTargetWait)
	ready, dialog := 0, 0
	for {
		raw, err := pane.CapturePaneFresh()
		if err != nil {
			ready, dialog = 0, 0
			if exists, probeErr := pane.ProbeExists(); probeErr == nil && !exists {
				return false
			}
		} else if _, open := tmux.DetectClaudeAccountDialog(raw); open {
			ready = 0
			if dialog++; dialog == switchTargetDialogLooks {
				return true
			}
		} else {
			dialog = 0
			if atBox, _ := switchComposerReady(raw, "claude"); !atBox {
				ready = 0
			} else if ready++; ready == switchTargetReadyLooks {
				return false
			}
		}
		// A dialog seen for the first time gets its second look.
		if dialog == 0 && !switchExitNow().Before(deadline) {
			return false
		}
		switchExitSleep(switchPoll)
	}
}

// failSwitchAtAccountDialog ends a switch whose target stopped at the account
// dialog. It stops that Claude, without a key, and gives the session back to
// its source account. If the session's record has changed since the switch
// wrote it, or if that Claude can't be stopped, giving it back isn't safe, and
// the session is left as it is. It returns what the caller's error says.
func failSwitchAtAccountDialog(storage *Storage, inst *Instance, pane switchTargetPane, j *switchJournal, result *HarnessSwitchResult) error {
	// This look comes before the stop. A stopped target whose record can't be
	// put back is worse than one that waits for a person.
	if err := confirmSwitchTargetRecorded(storage, result, j); err != nil {
		return keepSwitchTarget(j, result, fmt.Errorf("the session was left as it is, because its record changed during the switch: %w", err))
	}
	if err := nativeSwitchKillTarget(inst); err != nil {
		// If the pane is gone all the same, the session is no longer at the
		// dialog, and only the way back is left. Should a process of the target
		// have survived, the source's start refuses by itself.
		if exists, probeErr := pane.ProbeExists(); probeErr != nil || exists {
			return keepSwitchTarget(j, result, fmt.Errorf("the session was left as it is, because that Claude could not be stopped: %w", err))
		}
	}
	if err := rollBackNativeClaudeSwitch(storage, inst, j, result, "target stopped at Claude's account dialog"); err != nil {
		return fmt.Errorf("%w; %w", ErrSwitchAccountDialog, err)
	}
	return fmt.Errorf("%w; the session was put back on its source account and started again", ErrSwitchAccountDialog)
}

func keepSwitchTarget(j *switchJournal, result *HarnessSwitchResult, why error) error {
	result.Committed = false
	result.Rollback = SwitchRollbackTargetKept
	j.Failure = "target stopped at Claude's account dialog; " + why.Error()
	return fmt.Errorf("%w; %w", ErrSwitchAccountDialog, why)
}

// confirmSwitchTargetRecorded checks that storage still holds the target this
// switch committed, which revertNativeSwitchJournalStorage needs.
func confirmSwitchTargetRecorded(storage *Storage, result *HarnessSwitchResult, j *switchJournal) error {
	if !result.nativeStorageAcknowledgement || storage == nil {
		return nil // nothing was committed, so there is nothing to put back
	}
	return storage.confirmNativeSwitchTarget(j.Target)
}

// rollBackNativeClaudeSwitch gives a session whose target did not come up back
// to its source account: first the record, then the source's Claude. The
// target must not run anymore. failed starts the journal's failure text.
func rollBackNativeClaudeSwitch(storage *Storage, inst *Instance, j *switchJournal, result *HarnessSwitchResult, failed string) error {
	result.Committed = false
	inst.Account = result.OldAccount
	inst.ClaudeTranscriptPath = cleanJournalTranscript(j.SourcePath)
	if err := revertNativeSwitchJournalStorage(storage, inst, result.nativeStorageAcknowledgement, j); err != nil {
		// Storage still names the target: so must memory.
		keepCommittedSwitchTarget(inst, j)
		result.Rollback = SwitchRollbackTargetStopped
		j.Failure = fmt.Sprintf("%s; persisted account restore failed: %v", failed, err)
		return fmt.Errorf("the session is stopped, and its record could not be put back on its source account: %w", err)
	}
	result.AccountCommitted = false
	if err := startNativeSwitchInstance(inst); err != nil {
		result.Rollback = SwitchRollbackSourceStartFailed
		j.Failure = fmt.Sprintf("%s; source rollback failed: %v", failed, err)
		return fmt.Errorf("the session was put back on its source account, but did not start again: %w", err)
	}
	result.Rollback = SwitchRollbackSourceStarted
	j.Failure = failed + "; source account restored"
	return nil
}
