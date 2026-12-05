package session

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Asynchronous startup detection serves one launch. When that launch ends
// (stopped, or Codex exited and closed its host pane) before Codex wrote a
// rollout, the confirmed absent pane must not read as a cold pane whose thread
// the disk fallback may adopt: the newest same-project rollout is then another
// conversation, such as an unbound sibling's. CI only: the pane observation and
// the tmux client are synthetic; production discovery runs between them.
func TestCodexStartupDetectionStopsWhenPaneGone(t *testing.T) {
	setup := func(t *testing.T) (inst *Instance, foreign, tmuxCalls string) {
		inst, codexHome := newUnboundCodexForBootstrap(t)
		foreign = uniqueSID(t)
		seedProjectRollout(t, codexHome, foreign, inst.ProjectPath)
		inst.tmuxSession = &tmux.Session{Name: "synthetic-ended-launch"}
		inst.Status = StatusStarting
		tmuxCalls = codexCountingTmux(t, 0)
		// A complete, empty peer enumeration, so the claim cache exists.
		seedCodexClaims(t, inst, map[string]string{})
		oldPresence, oldOwn, oldProcesses, oldPIDs := codexTmuxSessionPresence, codexPaneOwnPaths, codexPaneProcesses, codexPaneProcessPIDs
		t.Cleanup(func() {
			codexTmuxSessionPresence, codexPaneOwnPaths, codexPaneProcesses, codexPaneProcessPIDs = oldPresence, oldOwn, oldProcesses, oldPIDs
		})
		return inst, foreign, tmuxCalls
	}
	claimOf := func(t *testing.T, inst *Instance) (string, bool) {
		t.Helper()
		codexOwnershipCache.Lock()
		claims := codexOwnershipCache.bySocket[inst.tmuxSession.SocketName].claims
		codexOwnershipCache.Unlock()
		require.NotNil(t, claims)
		claims.Lock()
		defer claims.Unlock()
		owner, claimed := claims.bySession[inst.tmuxSession.Name]
		return owner, claimed
	}

	for _, mode := range []string{"stopped", "exited"} {
		t.Run(mode, func(t *testing.T) {
			inst, _, tmuxCalls := setup(t)
			presenceReads, attempts := 0, 0
			codexTmuxSessionPresence = func(*tmux.Session) (bool, error) {
				presenceReads++
				return false, nil
			}
			codexPaneOwnPaths = (*Instance).openCodexOwnProcessPaths
			codexPaneProcesses = func(i *Instance) ([]codexPaneProcess, error) {
				attempts++ // the process probe reads it once per attempt
				return i.collectCodexPaneProcesses()
			}
			codexPaneProcessPIDs = (*Instance).collectCodexProcessCandidates

			if mode == "stopped" {
				// What killInternal leaves: a superseded generation, and the
				// pane killed with StatusStopped published under i.mu.
				inst.bumpSpawnGenAndBarrier()
				inst.mu.Lock()
				inst.Status = StatusStopped
				inst.mu.Unlock()
			}

			inst.detectCodexSessionAsync() // synchronous: one launch's detector

			require.Positive(t, presenceReads, "exercise production pane discovery")
			assert.Empty(t, inst.CodexSessionID, "an ended launch adopted a foreign rollout")
			assert.True(t, inst.CodexDetectedAt.IsZero())
			calls, err := os.ReadFile(tmuxCalls)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			assert.NotContains(t, string(calls), "set-environment", "nothing may reach the tmux environment")
			owner, claimed := claimOf(t, inst)
			assert.False(t, claimed, "recorded an ownership claim on %q", owner)
			assert.Equal(t, 1, attempts, "detection must stop once its launch is gone")
		})
	}

	// Control: a present pane whose Codex has not started keeps the disk
	// fallback through the guarded production attempt.
	t.Run("pane_present", func(t *testing.T) {
		inst, foreign, _ := setup(t)
		presenceReads := 0
		codexTmuxSessionPresence = func(*tmux.Session) (bool, error) {
			presenceReads++
			return true, nil
		}
		stubCodexPaneProcesses(t, nil, nil)

		got, err, _ := inst.detectCodexSessionAttempt(inst.queryCodexSessionFromProcessFiles)

		require.NoError(t, err)
		require.Equal(t, foreign, got)
		require.Equal(t, foreign, inst.CodexSessionID)
		require.Equal(t, 2, presenceReads, "only the launch guard reads presence, before and after the scan")
		owner, claimed := claimOf(t, inst)
		require.True(t, claimed)
		require.Equal(t, foreign, owner)
	})

	// A sandboxed Codex writes its rollouts in the container's own home, a
	// separate bind-mounted directory. An empty container scan is not absence,
	// and no rollout in this controller's home is ever the pane's: startup must
	// not run the disk fallback there.
	t.Run("sandboxed_pane_present", func(t *testing.T) {
		inst, _, tmuxCalls := setup(t)
		inst.Sandbox = &SandboxConfig{Enabled: true}
		inst.SandboxContainer = "synthetic"
		presenceReads := 0
		codexTmuxSessionPresence = func(*tmux.Session) (bool, error) {
			presenceReads++
			return true, nil
		}

		// The container probe's complete, empty result; no container is contacted.
		got, err, _ := inst.detectCodexSessionAttempt(func() (string, string, error) { return "", "", nil })

		require.NoError(t, err)
		require.Empty(t, got)
		require.Equal(t, 1, presenceReads, "the launch guard ran; the disk scan did not")
		assert.Empty(t, inst.CodexSessionID, "a sandboxed launch adopted a controller-home rollout")
		assert.True(t, inst.CodexDetectedAt.IsZero())
		calls, readErr := os.ReadFile(tmuxCalls)
		if readErr != nil && !os.IsNotExist(readErr) {
			t.Fatal(readErr)
		}
		assert.NotContains(t, string(calls), "set-environment", "nothing may reach the tmux environment")
		owner, claimed := claimOf(t, inst)
		assert.False(t, claimed, "recorded an ownership claim on %q", owner)
	})

	// The launch can end while the disk scan runs: the rollout it selected is
	// then a guess for an ended launch and must not be claimed or published.
	t.Run("ended_during_scan", func(t *testing.T) {
		inst, _, tmuxCalls := setup(t)
		presenceReads := 0
		codexTmuxSessionPresence = func(*tmux.Session) (bool, error) {
			presenceReads++
			return presenceReads == 1, nil
		}
		stubCodexPaneProcesses(t, nil, nil)

		got, err, _ := inst.detectCodexSessionAttempt(inst.queryCodexSessionFromProcessFiles)

		require.ErrorIs(t, err, errCodexLaunchPaneGone)
		require.Empty(t, got)
		require.Equal(t, 2, presenceReads, "the scan ran between the two reads")
		assert.Empty(t, inst.CodexSessionID, "an ended launch adopted a foreign rollout")
		assert.True(t, inst.CodexDetectedAt.IsZero())
		calls, readErr := os.ReadFile(tmuxCalls)
		if readErr != nil && !os.IsNotExist(readErr) {
			t.Fatal(readErr)
		}
		assert.NotContains(t, string(calls), "set-environment", "nothing may reach the tmux environment")
		owner, claimed := claimOf(t, inst)
		assert.False(t, claimed, "recorded an ownership claim on %q", owner)
	})
}
