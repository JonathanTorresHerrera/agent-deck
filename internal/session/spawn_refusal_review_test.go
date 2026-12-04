package session

import (
	"errors"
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

// refusalNoOwnershipProbes keeps the ownership re-claim a refused restart runs
// on its way out (commitOwnershipAfterRestart) away from tmux: the pane pid is
// unreadable and the session is gone, so nothing is claimed.
func refusalNoOwnershipProbes(t *testing.T) {
	t.Helper()
	prevPID, prevProbe := ownershipPanePID, ownershipSessionProbe
	t.Cleanup(func() { ownershipPanePID, ownershipSessionProbe = prevPID, prevProbe })
	ownershipPanePID = func(*tmux.Session) (int, error) { return 0, errors.New("test: no pane") }
	ownershipSessionProbe = func(*tmux.Session) (bool, error) { return false, nil }
}

// refusalOrphanedBackupFixture writes the conversation only as an orphaned
// backup in acct-a (the instance's account) and as a copy in acct-c that has
// diverged from it. The preflight guard sees one copy, so it passes and plans
// an install; restoring the backup makes the copies diverge. It returns the
// target path the backup restores to.
func refusalOrphanedBackupFixture(t *testing.T, f *crsFixture) string {
	t.Helper()
	target := f.path("acct-a")
	crsWrite(t, target+".bak-1", crsConv("u1", "u2", "a3"))
	crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "c3", "c4"))
	require.NoError(t, f.inst.guardClaudeResumeSource(), "precondition: the preflight guard passes")
	require.True(t, f.inst.restartMustRecreateForResumeInstall(), "precondition: acct-c's copy is planned for install")
	return target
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
		{"StartWithMessage", func(i *Instance, before uint64) error { return i.startWithMessageSpawnLocked("x", before, true) }},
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

// B. The start body's prelude restores the orphaned backup after the
// preflight guard passed. With a pane that may still run, the reconcile step
// writes nothing, so it must check the copies again rather than refuse only a
// pending install.
func TestSpawnRefusal_StartLivePaneChecksCopiesAfterBackupRestore(t *testing.T) {
	f := newCRSFixture(t)
	refusalPaneMayStillRun(t, true)
	f.inst.tmuxSession = tmux.NewSession(f.inst.Title, f.project)
	target := refusalOrphanedBackupFixture(t, f)

	f.inst.ensureClaudeSessionIDFromDisk() // the prelude Start runs before the reconcile step
	require.Equal(t, crsConv("u1", "u2", "a3"), crsRead(t, target), "precondition: the backup was restored")
	require.False(t, f.inst.restartMustRecreateForResumeInstall(), "the pending check alone no longer refuses")
	before := crsSnapshot(t, f.accounts())

	err := f.inst.reconcileResumeSourceBeforeStart()

	require.ErrorIs(t, err, ErrClaudeResumeSourceDivergent)
	crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
}

// B. The same on the restart path. Restart restores the backup after its
// preflight guard ran, and with the session up the Claude respawn fast path
// resumes without a reconcile, so restart must check the copies again once
// it has restored the backup.
func TestSpawnRefusal_RestartChecksCopiesAfterBackupRestore(t *testing.T) {
	f := newCRSFixture(t)
	refusalSpawnLock(t)
	refusalNoOwnershipProbes(t)
	sess := tmux.NewSession(f.inst.Title, f.project)
	sess.SocketName = tmux.DefaultSocketName()
	tmux.SeedSessionCacheForTest(t, sess.Name)
	f.inst.tmuxSession = sess
	require.True(t, sess.Exists(), "precondition: the session reads as up, so the respawn fast path applies")
	target := refusalOrphanedBackupFixture(t, f)
	before := spawnGenerationSnapshot(f.inst.ID)

	err := f.inst.restartSpawnLocked(nil, before)

	require.ErrorIs(t, err, ErrClaudeResumeSourceDivergent)
	require.Equal(t, crsConv("u1", "u2", "a3"), crsRead(t, target), "the restored copy is left as it is")
	require.Empty(t, crsGlob(t, target+".pre-resume-*"), "nothing was installed")
	require.Equal(t, before, spawnGenerationSnapshot(f.inst.ID), "a refused restart must not record a spawn")
}

// C. With an install pending, restart replaces the conversation copy only once
// KillAndWait has confirmed the old process dead or the pane is provably gone.
// Exists() also reads a probe that could not run as "gone"; here it does not
// see the session while the pane probe cannot rule out a running pane, so
// restart must refuse before it kills, writes or starts anything.
func TestSpawnRefusal_RestartRefusesInstallWhilePaneMayStillRun(t *testing.T) {
	f := newCRSFixture(t)
	refusalSpawnLock(t)
	refusalNoOwnershipProbes(t)
	refusalPaneMayStillRun(t, true)
	f.inst.tmuxSession = tmux.NewSession(f.inst.Title, f.project)
	require.False(t, f.inst.tmuxSession.Exists(), "precondition: Exists() does not see the session")
	target := crsWrite(t, f.path("acct-a"), crsConv("u1", "u2"))
	crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4"))
	require.NoError(t, f.inst.guardClaudeResumeSource(), "precondition: the preflight guard passes")
	require.True(t, f.inst.restartMustRecreateForResumeInstall(), "precondition: acct-c's copy is pending install")
	before := crsSnapshot(t, f.accounts())
	generation := spawnGenerationSnapshot(f.inst.ID)

	err := f.inst.restartSpawnLocked(nil, generation)

	require.Error(t, err)
	require.Contains(t, err.Error(), "pane may still be running")
	crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
	require.Empty(t, crsGlob(t, target+".pre-resume-*"), "the target copy was not backed up for an install")
	require.Equal(t, generation, spawnGenerationSnapshot(f.inst.ID), "a refused restart must not record a spawn")
	rec, recErr := readSpawnFailureRecord(f.inst.ID)
	require.NoError(t, recErr)
	require.NotNil(t, rec)
	require.Equal(t, "prepare_failed", rec.Reason)
}
