package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

// A restart that stopped the old process replaced it, even when its own spawn
// then fails, so the verdict kept for that process goes with it. Each case
// stops a session that reads as up, then fails to start the new one because
// its directory cannot exist (its parent is a file), so tmux refuses that
// start before it runs anything. The session reads as up from a seeded session
// cache but was never created on the test's tmux server: the kill finds it
// gone, which counts as stopped, and signals nothing. A call refused before it
// stops anything keeps the verdict
// (TestProcessAccountSpawn_ARefusedSpawnKeepsTheVerdict). The bodies are called
// directly, with a spawn lock that is always free.
func TestProcessAccountSpawn_ARestartThatStoppedTheProcessDropsTheVerdict(t *testing.T) {
	restart := func(i *Instance, before uint64) error { return i.restartSpawnLocked(nil, before) }
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *crsFixture) *Instance
		call  func(*Instance, uint64) error
	}{
		{"a restart that installs a newer conversation copy (KillAndWait)", restartKillInstallPending, restart},
		{"a restart that recreates the session (Kill)", restartKillShell, restart},
		{"RestartFresh (Kill)", restartKillShell, func(i *Instance, _ uint64) error { return i.RestartFresh() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCRSFixture(t)
			refusalSpawnLock(t)
			refusalNoOwnershipProbes(t)
			inst := tc.setup(t, f)
			kept := spawnMismatchVerdict("/srv/claude/work", "/srv/claude/personal")
			inst.processAccount.Store(&kept)
			before := spawnGenerationSnapshot(inst.ID)

			err := tc.call(inst, before)

			require.ErrorIs(t, err, tmux.ErrWorkDirUnavailable, "the new session must fail to start, after the kill")
			require.Equal(t, before, spawnGenerationSnapshot(inst.ID), "the failed restart must not record a spawn")
			if got := inst.ProcessAccount(); got != nil {
				t.Fatalf("ProcessAccount() = %+v; want nil: the restart stopped the process that verdict described", got)
			}
		})
	}
}

// restartKillNoDir is a project directory that cannot exist because its parent
// is a file: tmux refuses to start a session in it, and nothing can create it.
func restartKillNoDir(t *testing.T, f *crsFixture) string {
	t.Helper()
	parent := filepath.Join(f.home, "not-a-dir")
	require.NoError(t, os.WriteFile(parent, nil, 0o600))
	return filepath.Join(parent, "proj")
}

// restartKillUpSession gives inst a tmux session that reads as up: its name is
// in the seeded session cache, but no such session exists on the test's tmux
// server.
func restartKillUpSession(t *testing.T, inst *Instance) {
	t.Helper()
	sess := tmux.NewSession(inst.Title, inst.ProjectPath)
	sess.SocketName = tmux.DefaultSocketName()
	tmux.SeedSessionCacheForTest(t, sess.Name)
	inst.tmuxSession = sess
	require.True(t, sess.Exists(), "precondition: the session reads as up")
}

// restartKillInstallPending is the fixture's Claude session with a newer copy
// of its conversation in acct-c, so restart skips its respawn fast path and
// recreates the session, killing the old one with KillAndWait.
func restartKillInstallPending(t *testing.T, f *crsFixture) *Instance {
	t.Helper()
	f.inst.ProjectPath = restartKillNoDir(t, f)
	crsWrite(t, f.path("acct-a"), crsConv("u1", "u2"))
	crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4"))
	require.NoError(t, f.inst.guardClaudeResumeSource(), "precondition: the preflight guard passes")
	require.True(t, f.inst.restartMustRecreateForResumeInstall(), "precondition: acct-c's copy is pending install")
	restartKillUpSession(t, f.inst)
	return f.inst
}

// restartKillShell is a shell session. Restart has no respawn fast path for
// it, so it recreates the session, killing the old one with Kill.
func restartKillShell(t *testing.T, f *crsFixture) *Instance {
	t.Helper()
	t.Setenv("AGENTDECK_ACCOUNT", "")
	inst := NewInstance("rk-shell", restartKillNoDir(t, f))
	require.Equal(t, "shell", inst.Tool, "precondition: NewInstance makes a shell session")
	restartKillUpSession(t, inst)
	return inst
}
