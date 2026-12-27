package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A switch starts the target account's Claude and then looks at its screen for
// a while. Claude can't resume the conversation by itself if another login
// started it. It shows a dialog instead (tmux.ClaudeAccountDialog), and the
// session is not at work on the new account, whatever its record says. Nor is
// it if that Claude ends right away.

// The reason_code of a switch whose target was started and is not at work.
const (
	// SwitchReasonAccountDialog: it stopped at Claude's account dialog.
	SwitchReasonAccountDialog = "account_dialog"
	// SwitchReasonTargetGone: it ended.
	SwitchReasonTargetGone = "target_gone"
)

// ErrSwitchAccountDialog and ErrSwitchTargetGone are wrapped by the errors of
// such switches. The dialog is never answered, and its text, which names a
// login, is never repeated.
var (
	ErrSwitchAccountDialog = errors.New("the target account's Claude did not resume the conversation: it asks a person what to do with a conversation that belongs to another account, and nothing was answered")
	ErrSwitchTargetGone    = errors.New("the target account's Claude ended right after it was started")
)

// What a switch saw on its target's screen: the receipts' "target_screen". It
// is empty if the switch did not look.
const (
	// SwitchTargetInputBox: an input box that stayed. It doesn't say whose
	// conversation it belongs to.
	SwitchTargetInputBox = "input_box"
	// SwitchTargetNothing: neither an input box nor the dialog came up in time,
	// or the screen could not be read. Claude may still be starting, or ask
	// something else.
	SwitchTargetNothing = "nothing_in_time"
	// SwitchTargetGone: the target's tmux session, or the process in its pane,
	// has ended.
	SwitchTargetGone = "gone"
	// SwitchTargetAccountDialog: Claude's account dialog, or the second question
	// it asks once a person has chosen to copy the conversation.
	SwitchTargetAccountDialog = "account_dialog"
)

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
	// SwitchRollbackTargetStopped: the target's tmux session is gone, the record
	// was not put back, and nothing was started. Either the record could not be
	// put back, or a process of the target may still run. The record names the
	// target account, or whatever has been written to it since.
	SwitchRollbackTargetStopped = "target_stopped"
	// SwitchRollbackTargetKept: the target's Claude was left as it is, and the
	// record was not put back. As above, it can have changed since.
	SwitchRollbackTargetKept = "target_kept"
)

// What only a switch's journal says about its way back. They are written before
// the step they stand for can go wrong, so a command that is killed on its way
// leaves one of them, and otherwise a SwitchRollback constant follows.
const (
	// switchRollbackBegun: the target is about to be stopped, or has ended. The
	// record still names it.
	switchRollbackBegun = "started"
	// switchRollbackRecordRestored: the record names the source again, and the
	// source is about to be started.
	switchRollbackRecordRestored = "record_restored"
)

const (
	// How long a switch waits for an input box or the dialog to come up, and how
	// much longer at most until what came up has stayed for its looks.
	switchTargetWait   = 15 * time.Second
	switchTargetSettle = 6 * time.Second

	// How many looks in a row, one every switchPoll, make sure of what is on
	// screen. Claude draws a restored conversation piece by piece, and an input
	// box can be there seconds before the dialog. The dialog stops a session, so
	// one that is only quoted there for a moment must not count. A dialog that
	// never shows all of itself, or whose process can't be told, is reported
	// after twice its looks, but its session isn't stopped. Nor is the session of
	// a person who is answering it. They get all of the time above.
	switchTargetReadyLooks  = 20
	switchTargetDialogLooks = 6
	switchTargetGoneLooks   = 2

	// How many looks a switch that has nothing to start takes at most, until one
	// of them sees something (see checkRepeatedSwitch).
	switchRepeatLooks = 8
)

type switchTargetPane interface {
	CapturePaneFresh() (string, error)
	ProbeExists() (bool, error)
	ProbePaneDead() (bool, error)
	PanePID() (int, error)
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

// switchTargetLook is one look at the target's pane. seen is a SwitchTarget
// constant, but "" if there was neither an input box nor the dialog. pid is the
// pane's process if the dialog is there from Claude's line above its title to its
// key hint, which is what a stop needs, and 0 otherwise. copyQuestion says that
// it is the dialog's second question.
type switchTargetLook struct {
	seen         string
	pid          int
	copyQuestion bool
}

// switchTargetWatch is a switch's watch on its target's pane.
type switchTargetWatch struct {
	pane switchTargetPane
	// until is when it stops waiting for something to come up.
	until time.Time
	// shown says that an input box or the dialog was there on some look. Claude
	// has come up then, so a look that sees nothing doesn't end the watch.
	shown bool
	// answering says that the dialog's second question was there on some look, so
	// a person is answering. "Go Back" leads back to the dialog, so what is there
	// later doesn't change that, and the session is never stopped.
	answering bool
}

func (w *switchTargetWatch) look() switchTargetLook {
	look := lookAtSwitchTarget(w.pane)
	w.shown = w.shown || look.seen == SwitchTargetInputBox || look.seen == SwitchTargetAccountDialog
	w.answering = w.answering || look.copyQuestion
	return look
}

func lookAtSwitchTarget(pane switchTargetPane) switchTargetLook {
	// A pane can outlive its process, with the last screen still on it.
	if dead, err := pane.ProbePaneDead(); err == nil && dead {
		return switchTargetLook{seen: SwitchTargetGone}
	}
	raw, err := pane.CapturePaneFresh()
	if err != nil {
		if exists, probeErr := pane.ProbeExists(); probeErr == nil && !exists {
			return switchTargetLook{seen: SwitchTargetGone}
		}
		return switchTargetLook{}
	}
	if dialog, open := tmux.DetectClaudeAccountDialog(raw); open {
		look := switchTargetLook{seen: SwitchTargetAccountDialog, copyQuestion: dialog.CopyQuestion}
		if pid, err := pane.PanePID(); err == nil && dialog.Ruled {
			look.pid = pid
		}
		return look
	}
	if atBox, _ := switchComposerReady(raw, "claude"); atBox {
		return switchTargetLook{seen: SwitchTargetInputBox}
	}
	return switchTargetLook{}
}

// run looks at the target's pane until one thing has been there for its looks,
// or until its time is up. That is sooner if neither an input box nor the dialog
// was ever there. It only looks. The dialog comes with the pid of the process
// that showed all of it on every one of its looks, or 0 if none did. While a
// person is answering it, the watch takes the whole time unless an input box
// stays or the target is gone, and the dialog never has a pid.
func (w *switchTargetWatch) run() switchTargetLook {
	var last switchTargetLook
	same, whole := 0, 0 // looks in a row that saw the same, and the whole dialog of one process
	for {
		look, before := w.look(), last.seen
		if look.seen != before {
			same = 0
		}
		if look != last {
			whole = 0
		}
		same++
		if look.pid != 0 {
			whole++
		}
		last = look
		now := switchExitNow()
		switch look.seen {
		case SwitchTargetGone:
			if same == switchTargetGoneLooks {
				return look
			}
		case SwitchTargetInputBox:
			if same == switchTargetReadyLooks {
				return look
			}
		case SwitchTargetAccountDialog:
			if !w.answering && whole == switchTargetDialogLooks {
				return look
			}
			if (!w.answering && same == 2*switchTargetDialogLooks) || !now.Before(w.until.Add(switchTargetSettle)) {
				return switchTargetLook{seen: look.seen}
			}
		default:
			if !w.shown && !now.Before(w.until) {
				return switchTargetLook{seen: SwitchTargetNothing}
			}
		}
		if !now.Before(w.until.Add(switchTargetSettle)) {
			if look.seen == "" && before == SwitchTargetAccountDialog {
				// One look that sees nothing is no sign that it was answered.
				return switchTargetLook{seen: before}
			}
			return switchTargetLook{seen: SwitchTargetNothing}
		}
		switchExitSleep(switchPoll)
	}
}

// settleNativeClaudeTarget watches the target a switch has just started, and
// ends the switch if that target stopped at the account dialog or is gone: it
// stops what is left of it, without a key, and gives the session back to its
// source account. It returns the switch's error, or nil for a switch that stays
// pending.
func settleNativeClaudeTarget(storage *Storage, inst *Instance, pane switchTargetPane, journalPath string, j *switchJournal, result *HarnessSwitchResult) error {
	// The record already names the target, so the journal has nothing left to
	// wait for. If it stayed committed and the command were killed during the
	// watch, the session's next switch, to whichever account, would only confirm
	// this one. A failed save is reported when the caller completes the switch.
	if result.nativeStorageAcknowledgement && completeNativeHarnessSwitchJournal(result) == nil {
		j.State = switchCompleted
	}
	watch := &switchTargetWatch{pane: pane, until: switchExitNow().Add(switchTargetWait)}
	for {
		look := watch.run()
		result.TargetScreen = look.seen
		if look.seen != SwitchTargetAccountDialog && look.seen != SwitchTargetGone {
			return nil
		}
		changed, err := failSwitchAtTarget(storage, inst, watch, look, journalPath, j, result)
		if !changed {
			return err
		}
		switchExitSleep(switchPoll)
	}
}

// checkRepeatedSwitch looks at the session of a switch that found nothing to
// start, because the record names the account already or an earlier switch had
// done the work. That session can still be at the account dialog: a switch leaves
// it there if it can't stop it safely, and so does one that is killed during its
// watch. Then this one did not work either. Nothing is stopped or put back. It
// takes no time if the first look sees an input box, and doesn't wait for one to
// stay.
func checkRepeatedSwitch(inst *Instance, opts HarnessSwitchOptions, result *HarnessSwitchResult) error {
	if opts.LeaveAccountDialog || result == nil || !result.Committed || result.Restarted ||
		!IsClaudeCompatible(result.OldTool) || !IsClaudeCompatible(result.NewTool) || !nativeSwitchRunning(inst) {
		return nil
	}
	pane := nativeSwitchTargetPane(inst)
	if pane == nil {
		return nil
	}
	look := lookAtSwitchTarget(pane)
	for n := 1; look.seen == "" && n < switchRepeatLooks; n++ {
		switchExitSleep(switchPoll)
		look = lookAtSwitchTarget(pane)
	}
	if look.seen == "" {
		look.seen = SwitchTargetNothing
	}
	result.TargetScreen = look.seen
	if look.seen != SwitchTargetAccountDialog {
		return nil
	}
	setSwitchStep(opts, "verifying")
	result.Committed = false
	result.Rollback = SwitchRollbackTargetKept
	return fmt.Errorf("%w; the session was left as it is, because it was on that account already and this switch started nothing", ErrSwitchAccountDialog)
}

// failSwitchAtTarget ends a switch whose target is at the account dialog or
// gone, as look says. Giving the session back isn't safe if its record has
// changed since the switch wrote it, or if its Claude can't be stopped. The
// session is then left as it is. If the last look before the stop doesn't see
// what look saw, nothing is done, and changed is true: a person has answered the
// dialog, or started the session again. A person who is still answering it when
// the watch ends keeps the session as it is.
func failSwitchAtTarget(storage *Storage, inst *Instance, watch *switchTargetWatch, look switchTargetLook, journalPath string, j *switchJournal, result *HarnessSwitchResult) (changed bool, err error) {
	cause, failed, left := ErrSwitchAccountDialog, "target stopped at Claude's account dialog", SwitchRollbackTargetKept
	if look.seen == SwitchTargetGone {
		cause, failed, left = ErrSwitchTargetGone, "target ended after its start", SwitchRollbackTargetStopped
	}
	leave := func(rollback string, why error) error {
		result.Committed = false
		result.Rollback = rollback
		j.Failure = failed + "; " + why.Error()
		return fmt.Errorf("%w; %w", cause, why)
	}

	// This check comes before the stop. A stopped target whose record can't be
	// put back is worse than one that waits for a person.
	if err := confirmSwitchTargetRecorded(storage, result, j); err != nil {
		why := "its record could not be checked"
		if errors.Is(err, statedb.ErrNativeSwitchTargetConflict) {
			why = "its record changed during the switch"
		}
		return false, leave(left, fmt.Errorf("the session was left as it is, because %s: %w", why, err))
	}
	if look.seen == SwitchTargetAccountDialog && watch.answering {
		return false, leave(left, errors.New("the session was left as it is, because a person is answering that question"))
	}
	if look.seen == SwitchTargetAccountDialog && look.pid == 0 {
		return false, leave(left, errors.New("the session was left as it is, because the dialog was never on screen as a whole, with Claude's line above it, or its process could not be told"))
	}
	// From here on, a command that is killed must not leave a journal that a
	// later switch takes for a completed one.
	before := *j
	if err := noteSwitchRollback(journalPath, j, switchRollbackBegun, failed); err != nil {
		*j = before
		return false, leave(left, fmt.Errorf("the session was left as it is, because the switch's journal could not be saved: %w", err))
	}
	if watch.look() != look {
		*j = before
		if err := writeSwitchJournal(journalPath, j); err != nil {
			return false, leave(SwitchRollbackTargetKept, fmt.Errorf("its screen changed before it was stopped, so the session was left as it is, but the switch's journal could not be saved: %w", err))
		}
		return true, nil
	}
	if err := nativeSwitchKillTarget(inst); err != nil {
		// Whatever the pane shows, a process of the target may still run. Two
		// Claudes must not have one conversation, so the source isn't started.
		if exists, probeErr := watch.pane.ProbeExists(); look.seen == SwitchTargetAccountDialog && (probeErr != nil || exists) {
			return false, leave(SwitchRollbackTargetKept, fmt.Errorf("the session was left as it is, because that Claude could not be stopped: %w", err))
		}
		return false, leave(SwitchRollbackTargetStopped, fmt.Errorf("the session was not started again, because a process of that Claude may still run: %w", err))
	}
	if err := rollBackNativeClaudeSwitch(storage, inst, journalPath, j, result, failed); err != nil {
		return false, fmt.Errorf("%w; %w", cause, err)
	}
	return false, fmt.Errorf("%w; the session was put back on its source account and started again", cause)
}

// noteSwitchRollback saves in the switch's journal that the switch failed and
// how far its way back is. A failed journal never stands in for a switch, and
// never blocks the session's next one.
func noteSwitchRollback(journalPath string, j *switchJournal, step, failed string) error {
	j.State, j.Rollback, j.Failure = switchFailed, step, failed
	return writeSwitchJournal(journalPath, j)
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
func rollBackNativeClaudeSwitch(storage *Storage, inst *Instance, journalPath string, j *switchJournal, result *HarnessSwitchResult, failed string) error {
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
	// Only for a command that is killed now. The caller saves how it ended.
	_ = noteSwitchRollback(journalPath, j, switchRollbackRecordRestored, failed+"; source account restored")
	if err := startNativeSwitchInstance(inst); err != nil {
		result.Rollback = SwitchRollbackSourceStartFailed
		j.Failure = fmt.Sprintf("%s; source rollback failed: %v", failed, err)
		return fmt.Errorf("the session was put back on its source account, but did not start again: %w", err)
	}
	result.Rollback = SwitchRollbackSourceStarted
	return nil
}

// checkNoSwitchLeftStopped refuses to call a stopped session switched because
// its record names the account already, if the switch that wrote that record
// failed and could not put it back, or was killed before it did. A session that
// has been started since is later than that switch's journal.
func checkNoSwitchLeftStopped(inst *Instance) error {
	if nativeSwitchRunning(inst) {
		return nil
	}
	root, err := runtimeDataPath("harness-switch")
	if err != nil {
		return err
	}
	names, err := fs.Glob(os.DirFS(root), switchOperationID(inst.ID)+"-*.json")
	if err != nil {
		return err
	}
	for _, name := range names {
		if strings.Contains(name, ".superseded-") {
			continue // history, see laterSwitchJournalPath
		}
		path := filepath.Join(root, name)
		j, err := loadSwitchJournal(path)
		if err != nil {
			return err
		}
		if j == nil || j.State != switchFailed || (j.Rollback != switchRollbackBegun && j.Rollback != SwitchRollbackTargetStopped) ||
			j.Target.Account != inst.Account || !j.UpdatedAt.After(inst.LastStartedAt) {
			continue
		}
		if later, err := laterSwitchJournalPath(inst.ID, path, j); err != nil {
			return err
		} else if later != "" {
			continue
		}
		source := displaySwitchAccount(j.Source.Account)
		return fmt.Errorf("the session is stopped, and its record names %q only because an earlier switch from %q did not work and could not be undone: switch it to %q, or start it as it is",
			displaySwitchAccount(j.Target.Account), source, source)
	}
	return nil
}
