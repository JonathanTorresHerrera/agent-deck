package session

import (
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// The account check after a spawn. When Start, StartWithMessage, Restart,
// RestartWithEnv or RestartFresh spawns a Claude process, agent-deck asks that
// process which config dir it really got (ProbeProcessAccount) and keeps the
// verdict on the session. A definite mismatch is logged as a lifecycle event,
// and StartWithMessage types nothing into that session. Start and the restarts
// still return nil: their callers read the mismatch (ProcessAccountMismatch)
// and decide how to report it. The process is always left running.
//
// The check runs under the caller's switch lock, so no switch can replace the
// process while it is checked. The switch executors and their rollbacks start
// sessions themselves (startUnderSwitchLock, startWithMessageUnderSwitchLock)
// and do not check: what a switch reports is decided by its own checks.

// processAccountSpawnWait is how long the check after a spawn waits for the
// new Claude process to show up in the pane.
const processAccountSpawnWait = 3 * time.Second

// ErrProcessAccountMismatch reports a Claude process that runs under another
// config dir than the one agent-deck launched it with. The process is left
// running.
var ErrProcessAccountMismatch = errors.New("process account mismatch")

// ProcessAccountMismatchError is ErrProcessAccountMismatch for one session,
// with the verdict that found it.
type ProcessAccountMismatchError struct {
	SessionID string
	Verdict   ProcessAccountVerdict
}

func (e *ProcessAccountMismatchError) Error() string {
	return fmt.Sprintf("%v: session %s: %s; the process was left running", ErrProcessAccountMismatch, e.SessionID, e.Verdict.Summary())
}

func (e *ProcessAccountMismatchError) Unwrap() error { return ErrProcessAccountMismatch }

// ProcessAccount returns the verdict of the account check after the last spawn
// this Instance made through Start, StartWithMessage or a restart, or nil when
// there is none: no check yet, or a later start or restart that replaced the
// process without one. It is kept in memory only.
func (i *Instance) ProcessAccount() *ProcessAccountVerdict {
	return i.processAccount.Load()
}

// ProcessAccountMismatch returns a *ProcessAccountMismatchError when the check
// after the last spawn found the process running on another account, and nil
// otherwise: no check, a match, or a verdict that could not compare.
func (i *Instance) ProcessAccountMismatch() error {
	v := i.processAccount.Load()
	if v == nil || !v.Mismatch() {
		return nil
	}
	return &ProcessAccountMismatchError{SessionID: i.ID, Verdict: *v}
}

// checkProcessAccountIfSpawned runs body, a start or restart body, and checks
// the process it spawned when it spawned one and succeeded. The check never
// changes body's result. bodySpawns changes only when body itself spawned: a
// body that finds the session spawned by another call while it waited for the
// locks returns nil and spawns nothing, and that process is not this call's to
// check.
func (i *Instance) checkProcessAccountIfSpawned(body func() error) error {
	spawns := i.bodySpawns.Load()
	if err := body(); err != nil {
		return err
	}
	if i.bodySpawns.Load() != spawns {
		_ = i.checkProcessAccountAfterSpawn()
	}
	return nil
}

// checkProcessAccountAfterSpawn checks the account of the process this call
// just spawned, keeps the verdict and logs a mismatch. It returns the mismatch
// error, or nil. It never stops the process.
func (i *Instance) checkProcessAccountAfterSpawn() error {
	v := processAccountProbe(i, processAccountSpawnWait)
	i.processAccount.Store(&v)
	if !v.Mismatch() {
		return nil
	}
	detail := v.Summary()
	sessionLog.Warn("process_account_mismatch", slog.String("instance_id", i.ID), slog.String("detail", detail))
	_ = WriteSessionIDLifecycleEvent(SessionIDLifecycleEvent{
		InstanceID: i.ID,
		Tool:       i.Tool,
		Action:     "process_account_mismatch",
		Source:     "process_account_probe",
		Reason:     detail,
	})
	return i.ProcessAccountMismatch()
}
