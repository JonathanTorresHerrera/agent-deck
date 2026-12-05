package session

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Both rollouts predate the current launch. No newer disk candidate can mask
// a stale cached ID when the live descriptor scan is incomplete.
func TestCodexSwitchCachedIdentityRequiresCompleteOrColdEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fdError  bool
		pids     []int
		pidError bool
		want     string
	}{
		{"incomplete live scan", true, []int{100}, false, ""},
		{"incomplete process discovery", true, nil, true, ""},
		{"partial process discovery", true, []int{100}, true, ""},
		{"independently cold cached recovery", true, nil, false, "cached"},
		{"complete own scan overrides cache", false, []int{100}, false, "current"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, current := uniqueSID(t), uniqueSID(t)
			stamp := time.Now().Add(-48 * time.Hour)
			cachedPath := switchRotationRollout(t, f.home, cached, f.inst.ProjectPath, stamp)
			currentPath := switchRotationRollout(t, f.home, current, f.inst.ProjectPath, stamp)
			f.inst.CodexSessionID = cached
			require.True(t, codexRolloutStartedAt(currentPath).Before(f.inst.LastStartedAt))
			sourceBefore, err := os.ReadFile(cachedPath)
			require.NoError(t, err)
			var fdErr, pidErr error
			if tc.fdError {
				fdErr = errors.New("synthetic unrelated descriptor closed during own scan")
			}
			if tc.pidError {
				pidErr = errors.New("synthetic incomplete process discovery")
			}
			paths := []string{currentPath}
			if tc.want == "cached" {
				// Independent absence can recover only an empty failed snapshot.
				// A partial path remains conflicting even if a later PID scan is cold.
				paths = nil
			}
			stubCodexPaneOpenPaths(t, paths, fdErr)
			stubCodexPaneProcessPIDs(t, tc.pids, pidErr)
			id, err := resolveCurrentCodexIdentity(f.inst, nil)
			if tc.want == "" {
				require.ErrorContains(t, err, "uncertain Codex session ID")
				require.ErrorIs(t, err, errCodexIdentityConflict)
				require.ErrorIs(t, err, fdErr)
				require.Empty(t, id)
				storage := newTestStorage(t)
				require.NoError(t, storage.Save([]*Instance{f.inst}))
				require.ErrorContains(t, reconcileCodexSwitchBinding(f.inst, storage), "uncertain Codex session ID")
				rows, loadErr := storage.Load()
				require.NoError(t, loadErr)
				require.Len(t, rows, 1)
				require.Equal(t, cached, rows[0].CodexSessionID, "refusal must preserve the durable binding")
				require.Empty(t, rows[0].Account)
			} else {
				require.NoError(t, err)
				want := current
				if tc.want == "cached" {
					want = cached
				}
				require.Equal(t, want, id)
			}
			require.Equal(t, cached, f.inst.CodexSessionID, "observation must not update the cached binding")
			sourceAfter, err := os.ReadFile(cachedPath)
			require.NoError(t, err)
			require.Equal(t, sourceBefore, sourceAfter)
		})
	}
}
