package session

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// CI-only synthetic observations. A real fixture file represents the own
// writer lock, but no process, tmux pane or account is started or stopped.
func TestCodexSwitchRejectsBoundSharedAfterLateOwnLock(t *testing.T) {
	for _, operation := range []string{"resolve", "reconcile"} {
		t.Run(operation, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			bound, current := uniqueSID(t), uniqueSID(t)
			boundPath := f.rollout(t, bound)
			shared := []string{boundPath, f.lock(bound)}
			f.inst.CodexSessionID = bound
			f.pane(t, nil, shared)
			seedCodexClaims(t, f.inst, nil)
			require.Equal(t, bound, f.inst.LiveCodexThreadID(), "status may confirm the existing binding")
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			before, err := os.ReadFile(boundPath)
			require.NoError(t, err)
			priorHome, priorAccount := f.inst.runtimeCodexHome, f.inst.Account

			ownReads, sharedReads := 0, 0
			finalRead := 1
			if operation == "reconcile" {
				finalRead = 2 // Runtime-home observation, then identity observation.
			}
			var lock *os.File
			t.Cleanup(func() {
				if lock != nil {
					require.NoError(t, lock.Close())
				}
			})
			codexProcessOpenFiles = func(pid int) ([]string, error) {
				if pid == 101 {
					sharedReads++
					return shared, nil
				}
				require.Equal(t, 100, pid)
				ownReads++
				var snapshot []string
				if lock != nil {
					snapshot = []string{lock.Name()}
				}
				if ownReads == finalRead {
					// The final own snapshot is empty, then B opens its lock
					// before the caller receives that snapshot. No finite scan
					// can certify that shared A is the current pane identity.
					require.Empty(t, snapshot)
					lock, err = os.OpenFile(f.lock(current), os.O_CREATE|os.O_RDWR, 0o600)
					require.NoError(t, err)
				}
				return snapshot, nil
			}

			if operation == "resolve" {
				id, resolveErr := resolveCurrentCodexIdentity(f.inst, nil)
				require.ErrorContains(t, resolveErr, "uncertain Codex session ID")
				require.Empty(t, id, "shared A must not become current identity")
			} else {
				require.ErrorContains(t, reconcileCodexSwitchBinding(f.inst, storage), "uncertain Codex session ID")
			}
			require.Equal(t, finalRead, ownReads, "no reread is used as an atomicity substitute")
			require.Zero(t, sharedReads, "identity-critical observations never read shared descriptors")
			require.NotNil(t, lock)
			_, err = lock.Stat()
			require.NoError(t, err)
			require.Empty(t, codexRolloutPathInHome(current, f.home), "B's fresh composer has no rollout")
			require.Equal(t, bound, f.inst.CodexSessionID)
			require.Equal(t, priorAccount, f.inst.Account)
			require.Equal(t, priorHome, f.inst.runtimeCodexHome)
			rows, err := storage.Load()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, bound, rows[0].CodexSessionID, "refusal preserves the durable binding")
			require.Equal(t, priorAccount, rows[0].Account, "refusal preserves the durable account")
			after, err := os.ReadFile(boundPath)
			require.NoError(t, err)
			require.Equal(t, before, after, "refusal leaves A's transcript unchanged")
		})
	}
}

func TestCodexSwitchOwnOrColdIdentityControls(t *testing.T) {
	for _, mode := range []string{"own cached rollout", "own current rollout", "own cached writer lock", "current writer lock without rollout", "complete cold cached recovery", "shared only live pane", "own rollout with different writer lock", "own rollout beside exec child", "own rollout beside subagent"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			bound, current := uniqueSID(t), uniqueSID(t)
			boundPath := f.rollout(t, bound)
			f.inst.CodexSessionID = bound
			shared := []string{boundPath, f.lock(bound)}
			var own []string
			want := bound
			switch mode {
			case "own cached rollout":
				own = []string{boundPath}
			case "own current rollout":
				own = []string{f.rollout(t, current)}
				want = current
			case "own cached writer lock":
				own = []string{f.lock(bound)}
			case "current writer lock without rollout":
				own = []string{f.lock(current)}
				want = ""
			case "shared only live pane":
				want = ""
			case "own rollout with different writer lock":
				own = []string{boundPath, f.lock(current)}
				want = ""
			case "own rollout beside exec child":
				child := writeRolloutSource(t, f.home, current, f.inst.ProjectPath, "", `"exec"`, "", time.Now().Add(-48*time.Hour))
				own = []string{boundPath, child, f.lock(current)}
			case "own rollout beside subagent":
				own = []string{boundPath, f.subagentRollout(t, current, bound), f.lock(current)}
			}
			f.pane(t, own, shared)
			if mode == "complete cold cached recovery" {
				stubCodexPaneProcesses(t, nil, nil)
			}
			id, err := resolveCurrentCodexIdentity(f.inst, nil)
			if want == "" {
				require.Error(t, err)
				require.Empty(t, id)
			} else {
				require.NoError(t, err)
				require.Equal(t, want, id)
			}
			require.Equal(t, bound, f.inst.CodexSessionID, "observation never persists a new binding")
			if mode == "current writer lock without rollout" || mode == "own rollout with different writer lock" {
				require.Empty(t, codexRolloutPathInHome(current, f.home))
			}
		})
	}
}

func TestCodexSwitchResumeRequiresOwnDescriptor(t *testing.T) {
	for _, own := range []bool{false, true} {
		name := "shared confirmation only"
		if own {
			name = "own rollout"
		}
		t.Run(name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			path := f.rollout(t, id)
			f.inst.CodexSessionID = id
			var ownPaths []string
			if own {
				ownPaths = []string{path}
			}
			f.pane(t, ownPaths, []string{path, f.lock(id)})
			seedCodexClaims(t, f.inst, nil)
			require.Equal(t, id, f.inst.LiveCodexThreadID(), "status still confirms the same binding")
			require.Equal(t, own, observeNativeCodexResume(f.inst, id, f.home))
			wantHome := ""
			if own {
				wantHome = f.home
			}
			require.Equal(t, wantHome, codexProcessHome(f.inst))
			require.Equal(t, id, f.inst.CodexSessionID)
		})
	}
}
