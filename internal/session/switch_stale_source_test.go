package session

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A switch stops its session before it commits the new account, and that
// commit is bound to the record the switch started from. A switch from a copy
// loaded before something else changed the record stopped the session, failed
// its commit, and restarted the session on the copy's account: the session ran
// on one account while its record named another. So a switch reads the record
// under its lock, before it does anything, and refuses a stale copy. A record
// that changes after that check, while the switch stops the session, can no
// longer be refused: the switch leaves the session stopped rather than restart
// it on an account its record no longer names.

// moveStoredAccount changes the stored account as another process would. Raw
// SQL: the storage writers have guards of their own for account changes, which
// these tests must not depend on.
func moveStoredAccount(t *testing.T, storage *Storage, id, account string) {
	t.Helper()
	_, err := storage.db.DB().Exec("UPDATE instances SET account = ? WHERE id = ?", account, id)
	require.NoError(t, err)
}

// recordSwitchStarts records the account of every session the switch starts,
// until the test ends.
func recordSwitchStarts(t *testing.T) *[]string {
	t.Helper()
	restore := nativeSwitchStart
	t.Cleanup(func() { nativeSwitchStart = restore })
	starts := &[]string{}
	nativeSwitchStart = func(inst *Instance) error {
		*starts = append(*starts, inst.Account)
		return nil
	}
	return starts
}

// lastSwitchAttempt is the receipt of the newest switch attempt.
func lastSwitchAttempt(t *testing.T, home string) SwitchAttempt {
	t.Helper()
	rows := readSwitchAttempts(t, home)
	require.NotEmpty(t, rows)
	return rows[len(rows)-1]
}

// storedRunningClaude saves a running Claude session on work, with its
// transcript, and returns the copy storage loads for it, as the CLI and the
// TUI get theirs.
func storedRunningClaude(t *testing.T, f *switchLeftoverFixture, storage *Storage, id string) *Instance {
	t.Helper()
	f.running = true
	f.transcript(t, "work", f.project)
	require.NoError(t, storage.Save([]*Instance{f.claude(id, "work")}))
	return recordOnlyStoredRow(t, storage, id)
}

// personalCopy is where a switch to personal installs the fixture's transcript.
func personalCopy(f *switchLeftoverFixture) string {
	return filepath.Join(f.home, ".claude-personal", "projects", ConvertToClaudeDirName(f.project), leftoverSID+".jsonl")
}

// Another process switched the session to personal after this copy was loaded.
// The copy still says work, so its switch to personal would stop the session
// and then fail its commit.
func TestSwitchStaleSource_AStaleCopyIsRefusedBeforeAnythingIsStopped(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	storage := newTestStorage(t)
	inst := storedRunningClaude(t, f, storage, "stale-copy")
	moveStoredAccount(t, storage, inst.ID, "personal")
	starts := recordSwitchStarts(t)

	result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), Storage: storage})

	require.Zero(t, f.stops, "a stale copy must not stop the session")
	require.Empty(t, *starts, "nothing is started")
	require.Nil(t, result)
	require.ErrorIs(t, err, ErrStaleSessionRecord)
	require.ErrorContains(t, err, `account "personal"`, "the error names the stored account")
	require.Equal(t, "personal", recordOnlyStoredRow(t, storage, inst.ID).Account)
	require.Equal(t, "work", inst.Account, "the copy is left as it was")
	require.NoFileExists(t, personalCopy(f), "nothing is copied")
	require.Empty(t, switchJournalsOf(t, inst.ID), "no journal is saved")
	attempt := lastSwitchAttempt(t, f.home)
	require.Equal(t, "failed", attempt.Outcome)
	require.Equal(t, "preflight", attempt.Step)
	require.False(t, attempt.AccountCommitted)
}

// The record was removed after this copy was loaded. A switch that commits to
// storage could never commit: it would stop the session, fail that commit, and
// leave the session stopped with no record to start it from. It refuses before
// it stops anything.
func TestSwitchStaleSource_ARemovedRecordIsRefusedBeforeAnythingIsStopped(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	storage := newTestStorage(t)
	inst := storedRunningClaude(t, f, storage, "removed-copy")
	require.NoError(t, storage.db.DeleteInstance(inst.ID))
	starts := recordSwitchStarts(t)

	result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), Storage: storage})

	require.Zero(t, f.stops, "a removed record must not stop the session")
	require.Empty(t, *starts, "nothing is started")
	require.Nil(t, result)
	require.ErrorIs(t, err, ErrStaleSessionRecord)
	require.NotErrorIs(t, err, ErrSwitchRecordChanged, "that error says the session was stopped")
	require.ErrorContains(t, err, "removed", "the error says the record was removed")
	require.Equal(t, "work", inst.Account, "the copy is left as it was")
	require.NoFileExists(t, personalCopy(f), "nothing is copied")
	require.Empty(t, switchJournalsOf(t, inst.ID), "no journal is saved")
	attempt := lastSwitchAttempt(t, f.home)
	require.Equal(t, "failed", attempt.Outcome)
	require.Equal(t, "preflight", attempt.Step)
	require.False(t, attempt.AccountCommitted)
	rows, err := storage.Load()
	require.NoError(t, err)
	require.Empty(t, rows, "nothing writes the record back")
}

// The record changes after the switch read it, while the switch stops the
// session. The commit fails, and the switch must not restart the session on
// work, which the record no longer names. It leaves the session stopped, says
// what the record names now, and writes nothing to the record.
func TestSwitchStaleSource_ARecordThatMovesDuringTheStopLeavesTheSessionStopped(t *testing.T) {
	for name, tc := range map[string]struct {
		move func(t *testing.T, storage *Storage, id string)
		want []string
		kept bool // the record is still there
	}{
		"its account moved": {
			kept: true,
			want: []string{"changed during the switch", `account "personal"`, "left stopped", "Start it again"},
			move: func(t *testing.T, storage *Storage, id string) { moveStoredAccount(t, storage, id, "personal") },
		},
		"it was removed": {
			want: []string{"changed during the switch", "removed", "left stopped"},
			move: func(t *testing.T, storage *Storage, id string) { require.NoError(t, storage.db.DeleteInstance(id)) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			storage := newTestStorage(t)
			inst := storedRunningClaude(t, f, storage, "moved-at-stop")
			starts := recordSwitchStarts(t)
			f.onStop = func() { tc.move(t, storage, inst.ID) }

			result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), Storage: storage})

			require.Equal(t, 1, f.stops)
			require.Empty(t, *starts, "the session must not be restarted on an account its record no longer names")
			require.Nil(t, result)
			for _, want := range tc.want {
				require.ErrorContains(t, err, want)
			}
			require.ErrorIs(t, err, ErrSwitchRecordChanged)
			require.NotErrorIs(t, err, ErrStaleSessionRecord, "that error says nothing was stopped")
			require.Equal(t, "work", inst.Account, "memory is back on the source")
			require.False(t, lastSwitchAttempt(t, f.home).AccountCommitted)
			journals := switchJournalsOf(t, inst.ID)
			require.Len(t, journals, 1)
			for _, journal := range journals {
				require.Equal(t, switchFailed, journal.State)
				require.Contains(t, journal.Failure, "left stopped")
			}
			rows, err := storage.Load()
			require.NoError(t, err)
			if !tc.kept {
				require.Empty(t, rows, "a removed record is not written back")
				return
			}
			require.Len(t, rows, 1)
			require.Equal(t, "personal", rows[0].Account)
			require.Empty(t, rows[0].ClaudeTranscriptPath, "the switch's commit wrote nothing")
			require.FileExists(t, personalCopy(f), "a start on personal resumes the copy the switch installed")
		})
	}
}

// The session was waiting when the switch began, and the switch stops it, as
// the stop does by marking it stopped. The refused commit restores the source
// identity, status included, and starts nothing, so the status it restores must
// not leave a stopped session looking like it is still waiting.
func TestSwitchStaleSource_ALeftStoppedSessionIsStoppedInMemory(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	storage := newTestStorage(t)
	inst := storedRunningClaude(t, f, storage, "moved-at-stop")
	inst.Status = StatusWaiting // the fixture saves it stopped, which would pass without the fix
	starts := recordSwitchStarts(t)
	f.onStop = func() {
		inst.Status = StatusStopped
		moveStoredAccount(t, storage, inst.ID, "personal")
	}

	_, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), Storage: storage})

	require.ErrorIs(t, err, ErrSwitchRecordChanged)
	require.Empty(t, *starts, "nothing is started")
	require.Equal(t, StatusStopped, inst.Status, "the switch stopped it and started nothing")
}

// The same for Codex. Here the record moves to the account the switch was
// moving the session to, so a start resumes the rollout the switch installed
// there: that copy stays.
func TestSwitchStaleSource_ACodexRecordThatMovesDuringTheStopLeavesTheSessionStopped(t *testing.T) {
	home := withTempHome(t)
	sourceHome := filepath.Join(home, ".codex")
	targetHome := filepath.Join(home, "work")
	t.Setenv("CODEX_HOME", sourceHome)
	noPaneProcess(t)
	now := time.Now()
	cwd := t.TempDir()
	const sid = "01a14c0c-85c6-7310-b63a-3e450ab5c59a"
	switchRotationRollout(t, sourceHome, sid, cwd, now.Add(-time.Minute))
	cfg := &UserConfig{Profiles: map[string]ProfileSettings{"work": {Codex: ProfileCodexSettings{ConfigDir: targetHome}}}}
	require.NoError(t, SaveUserConfig(cfg))
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{{ID: "codex-moved", Title: "codex-moved", Tool: "codex", Command: "codex", ProjectPath: cwd, CodexSessionID: sid, LastStartedAt: now.Add(-time.Hour)}}))
	inst := recordOnlyStoredRow(t, storage, "codex-moved")
	oldRunning, oldStop := nativeSwitchRunning, nativeSwitchStop
	t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStop = oldRunning, oldStop })
	nativeSwitchRunning = func(*Instance) bool { return true }
	stops := 0
	nativeSwitchStop = func(*Instance) error {
		stops++
		moveStoredAccount(t, storage, inst.ID, "work")
		return nil
	}
	starts := recordSwitchStarts(t)

	result, err := ExecuteHarnessSwitch(cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}, Storage: storage})

	require.Equal(t, 1, stops)
	require.Empty(t, *starts, "the session must not be restarted on an account its record no longer names")
	require.Nil(t, result)
	for _, want := range []string{"changed during the switch", `account "work"`, "left stopped", "Start it again"} {
		require.ErrorContains(t, err, want)
	}
	require.ErrorIs(t, err, ErrSwitchRecordChanged)
	require.NotErrorIs(t, err, ErrStaleSessionRecord, "that error says nothing was stopped")
	require.Empty(t, inst.Account, "memory is back on the source")
	require.Equal(t, sourceHome, inst.ResolvedCodexHome())
	require.False(t, lastSwitchAttempt(t, home).AccountCommitted)
	require.Equal(t, "work", recordOnlyStoredRow(t, storage, inst.ID).Account)
	installed, err := filepath.Glob(filepath.Join(targetHome, "sessions", "*", "*", "*", "*.jsonl"))
	require.NoError(t, err)
	require.Len(t, installed, 1, "a start on work resumes the rollout the switch installed there")
}

// Only the command changed during the stop: the record still names work and
// claude. The commit fails as it always has, and the session restarts on work.
func TestSwitchStaleSource_AnotherChangeDuringTheStopStillRestartsTheSource(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	storage := newTestStorage(t)
	inst := storedRunningClaude(t, f, storage, "command-at-stop")
	starts := recordSwitchStarts(t)
	f.onStop = func() {
		_, err := storage.db.DB().Exec("UPDATE instances SET command = ? WHERE id = ?", "claude --verbose", inst.ID)
		require.NoError(t, err)
	}

	result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), Storage: storage})

	require.Equal(t, 1, f.stops)
	require.Equal(t, []string{"work"}, *starts, "the record still names work, so the session restarts there")
	require.Nil(t, result)
	require.ErrorContains(t, err, "source identity conflict")
	require.NotErrorIs(t, err, ErrSwitchRecordChanged)
	require.NotContains(t, err.Error(), "left stopped")
	require.Equal(t, "work", inst.Account)
	stored := recordOnlyStoredRow(t, storage, inst.ID)
	require.Equal(t, "work", stored.Account)
	require.Equal(t, "claude --verbose", stored.Command)
}
