package session

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// Run in CI. The first complete own snapshot contains two user rollouts;
// a later snapshot narrows to one. Storage ownership, not that narrowing,
// determines whether the first observation contains a real conflict.
func TestCodexFirstSnapshotThreadFiltering(t *testing.T) {
	for _, peerOwnsOther := range []bool{false, true} {
		name := "unclaimed_second_rollout"
		if peerOwnsOther {
			name = "peer_second_rollout"
		}
		t.Run(name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, current, other := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			priorAccount, priorCommand := f.inst.Account, f.inst.Command
			cachedPath, currentPath, otherPath := f.rollout(t, cached), f.rollout(t, current), f.rollout(t, other)
			before := map[string][]byte{}
			for _, path := range []string{cachedPath, currentPath, otherPath} {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			rows := []*Instance{f.inst}
			wantIDs := map[string]string{f.inst.ID: cached}
			wantAccounts := map[string]string{f.inst.ID: priorAccount}
			wantCommands := map[string]string{f.inst.ID: priorCommand}
			if peerOwnsOther {
				peer := NewInstanceWithTool("peer", f.inst.ProjectPath, "codex")
				peer.CodexSessionID = other
				rows = append(rows, peer)
				wantIDs[peer.ID] = other
				wantAccounts[peer.ID] = peer.Account
				wantCommands[peer.ID] = peer.Command
			}
			excluded := codexThreadsOwnedByPeers(f.inst, rows)
			require.Equal(t, peerOwnsOther, excluded[other])
			require.False(t, excluded[current])
			storage := newTestStorage(t)
			require.NoError(t, storage.Save(rows))

			stubCodexPaneOpenPaths(t, nil, nil)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)
			reads, pidReads := 0, 0
			codexPaneOwnPaths = func(*Instance) ([]string, error) {
				reads++
				if reads == 1 {
					return []string{currentPath, otherPath}, nil
				}
				return []string{currentPath}, nil
			}
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				pidReads++
				return []int{100}, nil
			}
			err := reconcileCodexSwitchBinding(f.inst, storage)
			if peerOwnsOther {
				require.NoError(t, err)
				require.Equal(t, 2, reads, "a proven peer exclusion permits the second observation")
				wantIDs[f.inst.ID] = current
			} else {
				require.ErrorIs(t, err, errCodexIdentityConflict)
				require.Equal(t, 1, reads, "a later narrower snapshot cannot erase the first A+B conflict")
			}
			require.Zero(t, pidReads, "complete own evidence must not fall through to cold recovery")
			require.Equal(t, wantIDs[f.inst.ID], f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, priorAccount, f.inst.Account)
			require.Equal(t, priorCommand, f.inst.Command)
			reloaded, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, reloaded, len(rows))
			seen := map[string]bool{}
			for _, row := range reloaded {
				require.Contains(t, wantIDs, row.ID)
				require.False(t, seen[row.ID])
				seen[row.ID] = true
				require.Equal(t, wantIDs[row.ID], row.CodexSessionID, "the binding or refusal must survive storage reload")
				require.Equal(t, wantAccounts[row.ID], row.Account)
				require.Equal(t, wantCommands[row.ID], row.Command)
			}
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
			}
		})
	}
}
