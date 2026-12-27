package statedb

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// toolDataKeys decodes a row's tool_data into its raw values by key.
func toolDataKeys(t *testing.T, row *InstanceRow) map[string]json.RawMessage {
	t.Helper()
	fields := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal(row.ToolData, &fields))
	return fields
}

// The transcript path moves with the account in the same compare-and-swap,
// an empty value clears it, the identity's own keys can't be set this way, and
// a stale source writes nothing.
func TestCommitNativeHarnessSwitchWithToolData_MovesExtrasInTheSameCAS(t *testing.T) {
	db := newTestDB(t)
	const sid = "11111111-2222-3333-4444-555555555555"
	row := supersessionRow("sess-1", "claude", "acct-a", "claude", sid, false)
	row.ToolData = json.RawMessage(`{"claude_session_id":"` + sid + `","claude_transcript_path":"/acct-a/projects/p/` + sid + `.jsonl","unrelated":"kept"}`)
	require.NoError(t, db.SaveInstance(row))
	source := supersessionIdentity(row)
	target := source
	target.Account = "acct-b"

	moved := "/acct-b/projects/p/" + sid + ".jsonl"
	committed, err := db.CommitNativeHarnessSwitchWithToolData(source, target, map[string]string{"claude_transcript_path": moved})
	require.NoError(t, err)
	require.Equal(t, "acct-b", committed.Account)
	stored := rowByID(t, db, "sess-1")
	require.Equal(t, "acct-b", stored.Account)
	fields := toolDataKeys(t, stored)
	require.JSONEq(t, `"`+moved+`"`, string(fields["claude_transcript_path"]))
	require.JSONEq(t, `"kept"`, string(fields["unrelated"]), "other keys are left alone")
	require.JSONEq(t, `"`+sid+`"`, string(fields["claude_session_id"]))

	back := target
	back.Account = "acct-a"
	_, err = db.CommitNativeHarnessSwitchWithToolData(target, back, map[string]string{"claude_transcript_path": ""})
	require.NoError(t, err)
	stored = rowByID(t, db, "sess-1")
	require.Equal(t, "acct-a", stored.Account)
	require.NotContains(t, toolDataKeys(t, stored), "claude_transcript_path", "an empty value clears the key")

	for _, key := range []string{"claude_session_id", "codex_session_id", ""} {
		_, err = db.CommitNativeHarnessSwitchWithToolData(back, target, map[string]string{key: "x"})
		require.Error(t, err, "key %q", key)
	}
	_, err = db.CommitNativeHarnessSwitchWithToolData(target, back, map[string]string{"claude_transcript_path": moved})
	require.ErrorContains(t, err, "identity conflict", "the source no longer matches")
	stored = rowByID(t, db, "sess-1")
	require.Equal(t, "acct-a", stored.Account)
	require.NotContains(t, toolDataKeys(t, stored), "claude_transcript_path", "a refused CAS writes nothing")

	// The plain commit is the same CAS with no extras: it leaves a recorded
	// path as it is.
	_, err = db.CommitNativeHarnessSwitchWithToolData(back, back, map[string]string{"claude_transcript_path": moved})
	require.NoError(t, err)
	_, err = db.CommitNativeHarnessSwitch(back, target)
	require.NoError(t, err)
	stored = rowByID(t, db, "sess-1")
	require.Equal(t, "acct-b", stored.Account)
	require.JSONEq(t, `"`+moved+`"`, string(toolDataKeys(t, stored)["claude_transcript_path"]), "a commit with no extras keeps the path")
	require.JSONEq(t, `"kept"`, string(toolDataKeys(t, stored)["unrelated"]))
}

// A target that changed, or was deleted, is told apart from a row that can't be
// read. A database that is busy for a moment is neither: it is asked again.
func TestConfirmNativeHarnessSwitchTarget_AConflictIsTyped(t *testing.T) {
	const sid = "11111111-2222-3333-4444-555555555555"
	dbPath := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Migrate())
	row := supersessionRow("sess-1", "claude", "acct-a", "claude", sid, false)
	require.NoError(t, db.SaveInstance(row))
	target := supersessionIdentity(row)

	released := briefWriteLock(t, dbPath, 200*time.Millisecond)
	_, err = db.ConfirmNativeHarnessSwitchTarget(target)
	require.NoError(t, err, "a database that is busy for a moment")
	<-released

	other := target
	other.Account = "acct-b"
	_, err = db.ConfirmNativeHarnessSwitchTarget(other)
	require.ErrorIs(t, err, ErrNativeSwitchTargetConflict)
	require.ErrorContains(t, err, "target identity conflict for instance sess-1")

	require.NoError(t, db.DeleteInstance("sess-1"))
	_, err = db.ConfirmNativeHarnessSwitchTarget(target)
	require.ErrorIs(t, err, ErrNativeSwitchTargetConflict)
	require.ErrorContains(t, err, "its row was deleted")

	require.NoError(t, db.Close())
	_, err = db.ConfirmNativeHarnessSwitchTarget(target)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNativeSwitchTargetConflict, "nobody could read the row")
}

// A source that changed, or was deleted, after the switch read it is refused
// with ErrNativeSwitchSourceConflict, which the busy retry passes on as it is:
// a caller that has already stopped the source tells it apart from a busy or
// broken database by it.
func TestCommitNativeHarnessSwitch_ASourceConflictIsTyped(t *testing.T) {
	db := newTestDB(t)
	const sid = "11111111-2222-3333-4444-555555555555"
	row := supersessionRow("sess-1", "claude", "acct-a", "claude", sid, false)
	require.NoError(t, db.SaveInstance(row))
	source := supersessionIdentity(row)
	target := source
	target.Account = "acct-b"

	stale := source
	stale.Account = "acct-c"
	_, err := db.CommitNativeHarnessSwitch(stale, target)
	require.ErrorIs(t, err, ErrNativeSwitchSourceConflict)
	require.ErrorContains(t, err, "source identity conflict for instance sess-1")
	require.Equal(t, "acct-a", rowByID(t, db, "sess-1").Account, "a refused CAS writes nothing")

	require.NoError(t, db.DeleteInstance("sess-1"))
	_, err = db.CommitNativeHarnessSwitch(source, target)
	require.ErrorIs(t, err, ErrNativeSwitchSourceConflict)
	require.ErrorContains(t, err, "its row was deleted")
}
