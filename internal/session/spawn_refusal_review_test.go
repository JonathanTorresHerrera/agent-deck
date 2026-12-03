package session

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

// Tests for three review findings on the spawn bodies (startSpawnLocked,
// startWithMessageSpawnLocked, restartSpawnLocked), called directly with a
// spawn lock that is always free. Fixtures are the synthetic ones of
// claude_resume_source_test.go. Every call here is refused before anything is
// started, and the pane probe is answered by the test, not by tmux.

// refusalSpawnLock keeps the spawn lock and stamp files in the test's temp dir
// and replaces the spawn lock with one that is always free.
func refusalSpawnLock(t *testing.T) {
	t.Helper()
	withTempLockDir(t)
	prev := instanceSpawnLockAcquireFn
	t.Cleanup(func() { instanceSpawnLockAcquireFn = prev })
	instanceSpawnLockAcquireFn = func(string) (func(), error) { return func() {}, nil }
}

// refusalPaneMayStillRun answers paneMayStillRun for every session that is
// not nil.
func refusalPaneMayStillRun(t *testing.T, running bool) {
	t.Helper()
	prev := paneMayStillRunProbe
	t.Cleanup(func() { paneMayStillRunProbe = prev })
	paneMayStillRunProbe = func(*tmux.Session) bool { return running }
}

// refusalDivergedCopies writes copies of the conversation in acct-a (the
// instance's account) and acct-c that share u1,u2 and then differ.
func refusalDivergedCopies(t *testing.T, f *crsFixture) {
	t.Helper()
	crsWrite(t, f.path("acct-a"), crsConv("u1", "u2", "a3"))
	crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "c3", "c4"))
}

// A. A restart refused by its reconcile step started nothing, so the spawn
// generation must not advance: a restart waiting for the lock reads an advance
// as a replacement already running and returns nil. With no tmux session the
// body goes straight to the recreate path, whose reconcile finds the diverged
// copies.
func TestSpawnRefusal_RestartReconcileRefusalRecordsNoSpawn(t *testing.T) {
	f := newCRSFixture(t)
	refusalSpawnLock(t)
	refusalDivergedCopies(t, f)
	before := spawnGenerationSnapshot(f.inst.ID)

	err := f.inst.restartSpawnLocked(nil, before)

	require.ErrorIs(t, err, ErrClaudeResumeSourceDivergent)
	require.Equal(t, before, spawnGenerationSnapshot(f.inst.ID), "a refused restart must not record a spawn")
}

// A. The start bodies refused by their reconcile step: the same rule. The pane
// probe says the pane is gone, so the step reconciles and finds the diverged
// copies before anything is started.
func TestSpawnRefusal_StartReconcileRefusalRecordsNoSpawn(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(*Instance, uint64) error
	}{
		{"Start", (*Instance).startSpawnLocked},
		{"StartWithMessage", func(i *Instance, before uint64) error { return i.startWithMessageSpawnLocked("x", before) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCRSFixture(t)
			refusalSpawnLock(t)
			refusalPaneMayStillRun(t, false)
			f.inst.tmuxSession = tmux.NewSession(f.inst.Title, f.project)
			refusalDivergedCopies(t, f)
			before := spawnGenerationSnapshot(f.inst.ID)

			err := tc.call(f.inst, before)

			require.ErrorIs(t, err, ErrClaudeResumeSourceDivergent)
			require.Equal(t, before, spawnGenerationSnapshot(f.inst.ID), "a refused start must not record a spawn")
		})
	}
}
