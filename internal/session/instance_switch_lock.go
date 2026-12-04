package session

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Start, StartWithMessage, Restart and RestartFresh against an account switch.
//
// A switch (ExecuteHarnessSwitch, ExecuteCrossHarnessSwitch) holds the
// session's switch source lock from its preflight to its storage commit. A
// start or restart used to take only the per-instance spawn lock, so it could
// launch in the middle of a switch, or launch from a copy of the session that
// a long-lived process (the TUI, the web server) loaded before another process
// switched it. That copy still names the old account, so the restart resumed
// the conversation the switch had just moved away from.
//
// So every public start and restart now:
//  1. snapshots the spawn generation, before it waits, so a spawn the switch
//     makes while it waits counts as "already started" (#1040);
//  2. takes the switch source lock, waiting at most spawnSwitchLockWait;
//  3. under that lock, returns nil if something spawned the session meanwhile
//     (except RestartFresh, and a restart with a one-shot environment, which
//     replace that process as they always replaced a concurrent spawn);
//  4. re-reads the stored record and refuses with ErrStaleSessionRecord when
//     its account or tool no longer matches this copy;
//  5. runs underSwitchLockPreflight;
//  6. runs its spawn-locked body, holding the switch lock until it returns.
//
// Lock order, one direction only:
//
//	switch source lock (ConfigFileLock: in-process mutex + flock; NOT reentrant)
//	 ├─ switch request journal lock → destination install lock (switch only)
//	 └─ instance spawn lock → SQLite write transaction
//
// Never take the switch lock while holding a spawn lock, a journal or install
// lock, or a database transaction. Code that already holds the switch lock (the
// switch executors and their rollbacks) must call startUnderSwitchLock or
// startWithMessageUnderSwitchLock: the public entry points would wait for a
// lock their own caller holds and fail with ErrSwitchInProgress.
//
// One nesting is deliberate: a cross-harness switch holds its source's lock
// while it starts the new target through the public StartWithMessage, which
// takes the target's lock. They are different files, and the target is a new
// session; the bounded wait keeps any contention there from becoming a hang.

// ErrSwitchInProgress is returned by Start, StartWithMessage, Restart,
// RestartWithEnv and RestartFresh when the session's switch source lock is
// still held after spawnSwitchLockWait. The holder is an account switch, or
// another start or restart of the same session: they all take this lock.
// Nothing was started or stopped. It wraps ErrSwitchBusy; the returned error
// also wraps ErrConfigLockBusy.
var ErrSwitchInProgress = fmt.Errorf("%w: an account switch, or another start or restart, holds this session; try again when it finishes", ErrSwitchBusy)

// ErrStaleSessionRecord is returned by the same entry points when the stored
// record's account or tool differs from this in-memory copy: something else,
// normally an account switch, changed the session after this copy was loaded.
// ExecuteHarnessSwitch returns it too, and, when it commits to storage, also
// for a record that was removed. Nothing was started or stopped. Reload the
// session and try again.
var ErrStaleSessionRecord = errors.New("session record changed since it was loaded")

// spawnSwitchLockWait bounds how long a start or restart waits for a switch
// to release the session. It is a var so tests can shorten it.
var spawnSwitchLockWait = 5 * time.Second

// acquireSpawnSwitchLockFn takes the session's switch source lock, the same
// lock ExecuteHarnessSwitch holds, waiting at most wait. A busy lock returns an
// error wrapping ErrConfigLockBusy. Tests replace it.
var acquireSpawnSwitchLockFn = func(id string, wait time.Duration) (*ConfigFileLock, error) {
	path, err := harnessSwitchSourceLockPath(id)
	if err != nil {
		return nil, err
	}
	return AcquireConfigFileLockTimeout(path, wait)
}

// The operations that take the switch lock, as named in their errors and
// passed to underSwitchLockPreflight.
const (
	switchLockOpStart            = "start"
	switchLockOpStartWithMessage = "start-with-message"
	switchLockOpRestart          = "restart"
	switchLockOpRestartFresh     = "restart-fresh"
)

// lockAgainstSwitch takes this session's switch source lock for op. A lock
// still busy after spawnSwitchLockWait returns an error wrapping both
// ErrSwitchInProgress (and so ErrSwitchBusy) and ErrConfigLockBusy. Any other
// failure to take the lock is returned as well: the caller must not start
// without it (fail closed, as the spawn lock does).
func (i *Instance) lockAgainstSwitch(op string) (func(), error) {
	lock, err := acquireSpawnSwitchLockFn(i.ID, spawnSwitchLockWait)
	if err != nil {
		if errors.Is(err, ErrConfigLockBusy) {
			return nil, fmt.Errorf("%s of session %s refused: %w: %w", op, i.ID, ErrSwitchInProgress, err)
		}
		return nil, fmt.Errorf("%s of session %s: take the switch lock: %w", op, i.ID, err)
	}
	return lock.Release, nil
}

// checkStoredRecordUnchanged refuses with ErrStaleSessionRecord when the
// session's stored account or tool no longer matches this copy. It runs under
// the switch lock, so no switch can commit between this read and the spawn.
//
// It compares only the account and the storage tool, the two fields a switch
// rewrites. Native session IDs are not compared: hooks and detection change
// them legitimately while a session runs. It reads the fields without i.mu,
// like the start and restart bodies it guards.
func (i *Instance) checkStoredRecordUnchanged() error {
	// An instance never loaded from or saved to a Storage has no record that
	// could be stale. withOwningStateDB would fall back to the process's global
	// handle here, which may belong to another profile, or to no one.
	if i.restartDB.Load() == nil {
		return nil
	}
	var row *statedb.InstanceRow
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		var loadErr error
		row, loadErr = db.LoadInstanceByID(i.ID)
		return loadErr
	})
	switch {
	case errors.Is(err, errNoStateDB):
		return nil
	case err != nil:
		return fmt.Errorf("session %s: read its stored record before starting: %w", i.ID, err)
	case row == nil:
		// Removed from storage meanwhile. That is not a switch; the start or
		// restart reports it on its own (see recordRestartOutcome).
		return nil
	}
	storedAccount, account := strings.TrimSpace(row.Account), strings.TrimSpace(i.Account)
	storedTool, tool := strings.TrimSpace(row.Tool), strings.TrimSpace(i.Tool)
	if storedAccount == account && storedToolStillMatches(storedTool, tool) {
		return nil
	}
	return fmt.Errorf("%w: session %s is stored with account %q and tool %q, but this copy has account %q and tool %q; reload it and try again",
		ErrStaleSessionRecord, i.ID, storedAccount, storedTool, account, tool)
}

// checkStoredRecordStillExists refuses with ErrStaleSessionRecord when the
// session's stored record was removed after this copy was loaded. Only a
// switch that commits to storage calls it (ExecuteHarnessSwitch): that commit
// could never succeed, and it fails only after the session was stopped, which
// leaves the session stopped with no record to start it from. Start and
// restart let a missing record through (checkStoredRecordUnchanged). It reads
// the record when checkStoredRecordUnchanged does, and refuses a read error
// with the same words.
func (i *Instance) checkStoredRecordStillExists() error {
	if i.restartDB.Load() == nil {
		return nil
	}
	var row *statedb.InstanceRow
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		var loadErr error
		row, loadErr = db.LoadInstanceByID(i.ID)
		return loadErr
	})
	switch {
	case errors.Is(err, errNoStateDB):
		return nil
	case err != nil:
		return fmt.Errorf("session %s: read its stored record before starting: %w", i.ID, err)
	case row == nil:
		return fmt.Errorf("%w: session %s was removed from storage after this copy was loaded, so a switch has no record to commit to; nothing was stopped",
			ErrStaleSessionRecord, i.ID)
	}
	return nil
}

// storedToolStillMatches reports whether the stored tool and this copy's tool
// name the same runtime. A tool that is empty or "shell" on either side has no
// runtime identity of its own: status polling rewrites it in memory when it
// sees a known CLI in the pane (see the tool detection in updateStatus), and a
// switch never writes it. Every tool change a switch makes is between two
// runtimes, and that is what this check is for.
func storedToolStillMatches(stored, current string) bool {
	if stored == current {
		return true
	}
	return stored == "" || stored == "shell" || current == "" || current == "shell"
}

// underSwitchLockPreflight is the extension point for further checks a public
// start or restart makes while it holds the switch lock, after
// checkStoredRecordUnchanged and before it spawns anything. op is one of the
// switchLockOp constants. A non-nil error refuses the start with nothing done.
//
// It guards the resume source (WO-DECK-RESUME-STALE-01): when the copies of
// the Claude conversation this spawn would resume have diverged, it refuses
// with ErrClaudeResumeSourceDivergent and writes nothing
// (guardClaudeResumeSource records the failure itself). RestartFresh is not
// guarded, because it clears the binding and resumes nothing. Codex has its
// own guard, guardCodexRecovery, which every spawn body already runs. Planned:
// refuse when the stored record and the session's live transcript disagree
// about the account.
//
// Never call it, or checkStoredRecordUnchanged, from startUnderSwitchLock or
// startWithMessageUnderSwitchLock. During a switch, the in-memory record is
// ahead of both the stored row and the transcript the hooks last reported, on
// purpose, so a check here would refuse the switch's own start of its target.
// Refusing diverged copies is safe there, because it compares only the copies
// on disk: a switch start's reconcile refuses them, and when its pane may
// still run, reconcileResumeSourceBeforeStart calls guardClaudeResumeSource.
func (i *Instance) underSwitchLockPreflight(op string) error {
	if op == switchLockOpRestartFresh {
		return nil
	}
	return i.guardClaudeResumeSource()
}
