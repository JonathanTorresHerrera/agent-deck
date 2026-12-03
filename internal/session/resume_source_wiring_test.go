package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Tests for the resume-source wiring (WO-DECK-RESUME-STALE-01): where Start,
// StartWithMessage, Restart, the import and the locator call selection. No
// tmux, no processes. The public entry points run against the stubbed spawn
// lock from restart_switch_lock_test.go, which refuses with
// errSwitchLockSpawnStop: a refusal returned before it means nothing past the
// guards ran. The steps that sit behind the spawn lock (reconcile, the restart
// predicate) are called directly. Fixtures are the synthetic ones of
// claude_resume_source_test.go and codex_resume_source_test.go.

// wiringStubSpawn keeps the switch-lock files in the test's temp dirs and
// replaces the spawn lock with one that refuses. It returns the spawn-lock
// call count.
func wiringStubSpawn(t *testing.T) func() int32 {
	t.Helper()
	withTempLockDir(t)
	calls := stubSwitchLockSeams(t, time.Second)
	return calls.Load
}

// wiringLargerStaleCopy writes, in acct, a stale copy that ends at u3 but is
// padded past 2 MB with suppressed records, so it is larger than the superset.
func wiringLargerStaleCopy(t *testing.T, f *crsFixture, acct string) string {
	t.Helper()
	var pad strings.Builder
	for n := 0; pad.Len() < 2<<20; n++ {
		fmt.Fprintf(&pad, `{"type":"history-suppression","sessionId":%q,"uuid":"s-%d","note":%q}`+"\n", crsSID, n, strings.Repeat("x", 1000))
	}
	return crsWrite(t, f.path(acct), crsConv("u1", "u2", "u3")+pad.String())
}

func wiringSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Size()
}

// wiringRequireSame asserts that every path is in both snapshots and that its
// bytes, mode and mtime did not change.
func wiringRequireSame(t *testing.T, before, after map[string]crsFileState, paths ...string) {
	t.Helper()
	for _, p := range paths {
		b, inBefore := before[p]
		a, inAfter := after[p]
		require.True(t, inBefore && inAfter, "%s missing from a snapshot", p)
		require.True(t, crsSameState(b, a), "%s changed", p)
	}
}

// The spawn entry points the guards protect. RestartFresh is left out on
// purpose: it clears the binding and resumes nothing, so it is not guarded.
var wiringEntries = []switchLockEntry{switchLockStart, switchLockStartWithMessage, switchLockRestart, switchLockRestartWithEnv}

func TestResumeSourceWiring_ClaudeDivergentRefusesBeforeSpawn(t *testing.T) {
	for _, entry := range wiringEntries {
		t.Run(entry.name, func(t *testing.T) {
			f := newCRSFixture(t)
			spawnCalls := wiringStubSpawn(t)
			crsWrite(t, f.path("acct-a"), crsConv("u1", "u2", "a3"))
			crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "c3", "c4"))
			before := crsSnapshot(t, f.accounts())

			err := entry.call(f.inst)
			require.ErrorIs(t, err, ErrClaudeResumeSourceDivergent)
			var derr *ClaudeResumeDivergenceError
			require.True(t, errors.As(err, &derr), "got %#v", err)
			require.Len(t, derr.Copies, 2)
			require.EqualValues(t, 0, spawnCalls(), "refused before the spawn lock")
			crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
			rec, recErr := readSpawnFailureRecord(f.inst.ID)
			require.NoError(t, recErr)
			require.NotNil(t, rec)
			require.Equal(t, "prepare_failed", rec.Reason)
			require.Contains(t, rec.DyingOutput, "diverged")
		})
	}
}

func TestResumeSourceWiring_CodexDivergentRefusesBeforeSpawn(t *testing.T) {
	for _, entry := range wiringEntries {
		t.Run(entry.name, func(t *testing.T) {
			f := newCodexRSFixture(t)
			spawnCalls := wiringStubSpawn(t)
			target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"), codexRSLine("A2"))
			other := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("B2"), codexRSLine("B3"))
			targetState, otherState := codexRSState(t, target), codexRSState(t, other)

			err := entry.call(f.inst)
			require.ErrorIs(t, err, ErrCodexResumeSourceDivergent)
			var derr *CodexResumeDivergenceError
			require.True(t, errors.As(err, &derr), "got %#v", err)
			require.EqualValues(t, 0, spawnCalls(), "refused before the spawn lock")
			requireCodexRSUnchanged(t, target, targetState)
			requireCodexRSUnchanged(t, other, otherState)
			requireNoCodexRSLitter(t, f.acctA, f.acctB)
			rec, recErr := readSpawnFailureRecord(f.inst.ID)
			require.NoError(t, recErr)
			require.NotNil(t, rec)
			require.Equal(t, "prepare_failed", rec.Reason)
			require.Contains(t, rec.DyingOutput, "diverged")
		})
	}
}

// The start bodies' reconcile step (reconcileResumeSourceBeforeStart) cannot
// be reached through Start without tmux: a nil tmux session returns before it,
// and a real one goes on to spawn. So the step is called directly, as the body
// calls it once the old process is ruled out, followed by the builder the body
// runs next.
func TestResumeSourceWiring_ClaudeStartStepInstallsSupersetBeforeResume(t *testing.T) {
	f := newCRSFixture(t)
	stale := wiringLargerStaleCopy(t, f, "acct-b")
	superset := crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4", "u5"))
	require.Greater(t, wiringSize(t, stale), wiringSize(t, superset), "precondition: the stale copy is the larger one")
	before := crsSnapshot(t, f.accounts())

	require.NoError(t, f.inst.guardClaudeResumeSource())
	require.True(t, f.inst.restartMustRecreateForResumeInstall(), "an install is pending before the step")

	require.NoError(t, f.inst.reconcileResumeSourceBeforeStart())
	target := f.path("acct-a")
	require.Equal(t, "u5", crsLastUUID(t, target), "the target ends at the superset's last record")
	require.False(t, f.inst.restartMustRecreateForResumeInstall(), "nothing is pending after the install")
	wiringRequireSame(t, before, crsSnapshot(t, f.accounts()), stale, superset)

	cmd := f.inst.buildClaudeResumeCommand()
	require.Contains(t, cmd, "--resume "+crsSID)
	require.NotContains(t, cmd, "--session-id")
}

func TestResumeSourceWiring_CodexStartStepInstallsSuperset(t *testing.T) {
	f := newCodexRSFixture(t)
	target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
	superset := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"), codexRSLine("L3"), codexRSLine("L4"))
	supersetState := codexRSState(t, superset)
	require.True(t, f.inst.restartMustRecreateForResumeInstall(), "an install is pending before the step")

	require.NoError(t, f.inst.reconcileResumeSourceBeforeStart())
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, supersetState.body, string(got), "the target holds the superset")
	requireCodexRSUnchanged(t, superset, supersetState)
	require.False(t, f.inst.restartMustRecreateForResumeInstall(), "nothing is pending after the install")
}

func TestRestartMustRecreateForResumeInstall(t *testing.T) {
	claude := func(t *testing.T, files map[string]string) *crsFixture {
		t.Helper()
		f := newCRSFixture(t)
		for acct, content := range files {
			crsWrite(t, f.path(acct), content)
		}
		return f
	}
	claudeInstall := map[string]string{"acct-a": crsConv("u1", "u2"), "acct-c": crsConv("u1", "u2", "u3", "u4")}
	codex := func(t *testing.T, a, b []string) *codexRSFixture {
		t.Helper()
		f := newCodexRSFixture(t)
		writeCodexCopy(t, f.acctA, f.cwd, a...)
		writeCodexCopy(t, f.acctB, f.cwd, b...)
		return f
	}
	l := func(tags ...string) []string {
		lines := make([]string, len(tags))
		for n, tag := range tags {
			lines[n] = codexRSLine(tag)
		}
		return lines
	}

	cases := []struct {
		name  string
		setup func(t *testing.T) *Instance
		want  bool
	}{
		{"ClaudeNewerCopyElsewhere", func(t *testing.T) *Instance { return claude(t, claudeInstall).inst }, true},
		{"ClaudeTargetIsSuperset", func(t *testing.T) *Instance {
			return claude(t, map[string]string{"acct-a": crsConv("u1", "u2", "u3", "u4"), "acct-c": crsConv("u1", "u2")}).inst
		}, false},
		{"ClaudeDiverged", func(t *testing.T) *Instance {
			return claude(t, map[string]string{"acct-a": crsConv("u1", "u2", "a3"), "acct-c": crsConv("u1", "u2", "c3")}).inst
		}, false},
		{"ClaudeNoSessionID", func(t *testing.T) *Instance {
			inst := claude(t, claudeInstall).inst
			inst.ClaudeSessionID = ""
			return inst
		}, false},
		{"ClaudeForkAwaitingStart", func(t *testing.T) *Instance {
			inst := claude(t, claudeInstall).inst
			inst.IsForkAwaitingStart = true
			return inst
		}, false},
		{"ClaudeIDFromDiskScan", func(t *testing.T) *Instance {
			inst := claude(t, claudeInstall).inst
			inst.claudeSessionIDsFromDiskScan = map[string]bool{crsSID: true}
			return inst
		}, false},
		{"NotClaudeOrCodex", func(t *testing.T) *Instance {
			inst := claude(t, claudeInstall).inst
			inst.Tool = "gemini"
			return inst
		}, false},
		{"CodexNewerCopyElsewhere", func(t *testing.T) *Instance { return codex(t, l("L1", "L2"), l("L1", "L2", "L3")).inst }, true},
		{"CodexTargetIsSuperset", func(t *testing.T) *Instance { return codex(t, l("L1", "L2", "L3"), l("L1")).inst }, false},
		{"CodexDiverged", func(t *testing.T) *Instance { return codex(t, l("L1", "A2"), l("L1", "B2")).inst }, false},
		{"CodexNoSessionID", func(t *testing.T) *Instance {
			inst := codex(t, l("L1"), l("L1", "L2")).inst
			inst.CodexSessionID = ""
			return inst
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := tc.setup(t)
			require.Equal(t, tc.want, inst.restartMustRecreateForResumeInstall())
		})
	}
}

// The import runs inside conversationIsResumable, the resume decision.
func TestImportConversationForResume_SupersetBeatsLargerStale(t *testing.T) {
	f := newCRSFixture(t)
	stale := wiringLargerStaleCopy(t, f, "acct-b")
	superset := crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4", "u5"))
	before := crsSnapshot(t, f.accounts())
	target := f.path("acct-a")
	_, err := os.Stat(target)
	require.True(t, errors.Is(err, os.ErrNotExist), "precondition: the target has no copy")

	require.True(t, conversationIsResumable(f.inst, crsSID))
	require.Equal(t, "u5", crsLastUUID(t, target), "imported the superset, not the larger stale copy")
	require.Equal(t, crsRead(t, superset), crsRead(t, target))
	require.Empty(t, crsGlob(t, filepath.Join(filepath.Dir(target), "*.bak-*")))
	require.Empty(t, crsGlob(t, target+".pre-resume-*"), "there was no target copy to back up")
	wiringRequireSame(t, before, crsSnapshot(t, f.accounts()), stale, superset)
}

func TestImportConversationForResume_DivergentImportsNothing(t *testing.T) {
	f := newCRSFixture(t)
	crsWrite(t, f.path("acct-b"), crsConv("u1", "u2", "b3"))
	crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "c3", "c4"))
	before := crsSnapshot(t, f.accounts())

	require.False(t, conversationIsResumable(f.inst, crsSID))
	_, err := os.Stat(f.path("acct-a"))
	require.True(t, errors.Is(err, os.ErrNotExist), "no target copy may be created")
	crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
}

func TestLocateConversationConfigDir_PicksSuperset(t *testing.T) {
	locate := func(t *testing.T, f *crsFixture) (string, string, int64) {
		t.Helper()
		return LocateConversationConfigDir(crsConfig(t), f.inst, GetClaudeConfigDirForInstance(f.inst))
	}

	t.Run("SupersetOverLargerStale", func(t *testing.T) {
		f := newCRSFixture(t)
		wiringLargerStaleCopy(t, f, "acct-b")
		superset := crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4", "u5"))
		before := crsSnapshot(t, f.accounts())

		dir, sid, size := locate(t, f)
		require.Equal(t, f.acct["acct-c"], dir)
		require.Equal(t, crsSID, sid)
		require.Equal(t, wiringSize(t, superset), size)
		crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))

		// The stat-only locator behind the status path keeps the old answer:
		// it never reads a transcript.
		dir, _, _ = locateConversationConfigDirByStat(crsConfig(t), f.inst, GetClaudeConfigDirForInstance(f.inst))
		require.Equal(t, f.acct["acct-b"], dir)
	})

	t.Run("DivergentReturnsOwnCopy", func(t *testing.T) {
		f := newCRSFixture(t)
		own := crsWrite(t, f.path("acct-a"), crsConv("u1", "u2", "a3"))
		crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "c3", "c4", "c5"))

		dir, sid, size := locate(t, f)
		require.Equal(t, f.acct["acct-a"], dir)
		require.Equal(t, crsSID, sid)
		require.Equal(t, wiringSize(t, own), size)
	})

	t.Run("DivergentWithoutOwnCopy", func(t *testing.T) {
		f := newCRSFixture(t)
		crsWrite(t, f.path("acct-b"), crsConv("u1", "u2", "b3"))
		crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "c3"))

		dir, sid, size := locate(t, f)
		require.Empty(t, dir)
		require.Empty(t, sid)
		require.Zero(t, size)
	})
}
