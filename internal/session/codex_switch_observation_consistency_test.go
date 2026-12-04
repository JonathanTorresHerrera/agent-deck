package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCodexSwitchReconcileRequiresPairedRuntimeHome(t *testing.T) {
	for _, mode := range []string{"changed_home_unpinned", "changed_home_pinned", "same_home_unpinned", "same_home_pinned"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			bound, current := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = bound
			priorHome := ""
			if strings.HasSuffix(mode, "_pinned") {
				priorHome = filepath.Join(filepath.Dir(f.home), "prior-home")
			}
			f.inst.runtimeCodexHome = priorHome
			firstHome := filepath.Join(filepath.Dir(f.home), "first-observed-home")
			secondHome := firstHome
			changed := strings.HasPrefix(mode, "changed")
			if changed {
				secondHome = filepath.Join(filepath.Dir(f.home), "replacement-home")
			}
			stamp := time.Now().Add(-48 * time.Hour)
			firstPath := writeRollout(t, firstHome, bound, f.inst.ProjectPath, "", "", stamp)
			secondPath := writeRollout(t, secondHome, current, f.inst.ProjectPath, "", "", stamp)
			firstBefore, err := os.ReadFile(firstPath)
			require.NoError(t, err)
			secondBefore, err := os.ReadFile(secondPath)
			require.NoError(t, err)
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			priorAccount := f.inst.Account
			stubCodexPaneOpenPaths(t, nil, nil)
			reads := 0
			codexPaneOwnPaths = func(*Instance) ([]string, error) {
				reads++
				if reads == 1 {
					return []string{firstPath}, nil
				}
				return []string{secondPath}, nil
			}

			err = reconcileCodexSwitchBinding(f.inst, storage)
			require.Equal(t, 2, reads, "compare the two observations without retrying the changed process")
			wantID := current
			if changed {
				require.ErrorContains(t, err, "runtime home changed")
				wantID = bound
				require.Equal(t, priorHome, f.inst.runtimeCodexHome, "refusal restores the original runtime pin")
			} else {
				require.NoError(t, err)
				require.Equal(t, firstHome, f.inst.runtimeCodexHome)
				require.Equal(t, current, f.inst.CodexSessionID)
				require.Equal(t, secondPath, codexRolloutPathInHome(current, f.inst.runtimeCodexHome))
			}
			require.Equal(t, wantID, f.inst.CodexSessionID)
			require.Equal(t, priorAccount, f.inst.Account)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, wantID, rows[0].CodexSessionID, "the paired identity or refused original survives storage reload")
			require.Equal(t, priorAccount, rows[0].Account)
			firstAfter, err := os.ReadFile(firstPath)
			require.NoError(t, err)
			secondAfter, err := os.ReadFile(secondPath)
			require.NoError(t, err)
			require.Equal(t, firstBefore, firstAfter)
			require.Equal(t, secondBefore, secondAfter)
		})
	}
}

func TestCodexNativeResumeRequiresUnambiguousOwnConversation(t *testing.T) {
	for _, mode := range []string{"target_rollout_only", "target_rollout_and_lock", "conflicting_fresh_writer_lock", "conflicting_user_rollout", "exec_child_excluded", "subagent_child_excluded", "target_lock_without_open_rollout", "incomplete_own_scan"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			target, other := uniqueSID(t), uniqueSID(t)
			path := f.rollout(t, target)
			f.inst.CodexSessionID = target
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			paths := []string{path}
			want := true
			var probeErr error
			switch mode {
			case "target_rollout_and_lock":
				paths = append(paths, f.lock(target))
			case "conflicting_fresh_writer_lock":
				paths = append(paths, f.lock(other))
				want = false
				require.Empty(t, codexRolloutPathInHome(other, f.home))
			case "conflicting_user_rollout":
				paths = append(paths, f.rollout(t, other))
				want = false
			case "exec_child_excluded":
				child := writeRolloutSource(t, f.home, other, f.inst.ProjectPath, "", `"exec"`, "", time.Now().Add(-48*time.Hour))
				paths = append(paths, child, f.lock(other))
			case "subagent_child_excluded":
				paths = append(paths, f.subagentRollout(t, other, target), f.lock(other))
			case "target_lock_without_open_rollout":
				paths = []string{f.lock(target)}
				want = false
			case "incomplete_own_scan":
				probeErr = errors.New("synthetic incomplete own descriptor scan")
				want = false
			}
			stubCodexPaneOpenPaths(t, paths, probeErr)
			require.Equal(t, want, observeNativeCodexResume(f.inst, target, f.home))
			require.Equal(t, target, f.inst.CodexSessionID, "readiness observation never changes the binding")
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}
