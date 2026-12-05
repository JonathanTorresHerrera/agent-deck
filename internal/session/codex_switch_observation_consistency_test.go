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

func TestCodexPartialOwnPaths(t *testing.T) {
	for _, mode := range []string{"partial_cached", "partial_new_disk", "empty_cached", "empty_new_disk"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, owned, newer := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			cachedPath, ownedPath := f.rollout(t, cached), f.rollout(t, owned)
			preserved := []string{cachedPath, ownedPath}
			want := cached
			if strings.HasSuffix(mode, "new_disk") {
				path := switchRotationRollout(t, f.home, newer, f.inst.ProjectPath, time.Now().Add(-time.Minute))
				require.True(t, codexRolloutStartedAt(path).After(f.inst.LastStartedAt))
				preserved = append(preserved, path)
				want = newer
			}
			before := map[string][]byte{}
			for _, path := range preserved {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			var paths []string
			partial := strings.HasPrefix(mode, "partial_")
			if partial {
				paths = []string{ownedPath}
			}
			probeErr := errors.New("synthetic partial own descriptor observation")
			stubCodexPaneOpenPaths(t, paths, probeErr)
			stubCodexPaneProcessPIDs(t, nil, nil)
			pidReads := 0
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				pidReads++
				return nil, nil
			}
			id, err := resolveCurrentCodexIdentity(f.inst, nil)
			if partial {
				require.ErrorIs(t, err, errCodexIdentityConflict)
				require.ErrorIs(t, err, probeErr)
				require.Empty(t, id)
				require.Zero(t, pidReads, "a later cold observation cannot erase partial own evidence")
			} else {
				require.NoError(t, err)
				require.Equal(t, want, id)
				require.Equal(t, 1, pidReads, "empty failed paths still require independent complete absence")
			}
			require.Equal(t, cached, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, cached, rows[0].CodexSessionID)
			require.Equal(t, f.inst.Account, rows[0].Account)
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
			}
		})
	}
}

func TestCodexFirstLockSnapshot(t *testing.T) {
	for _, mode := range []string{"rollout_foreign_lock", "no_rollout_foreign_lock", "rollout_matching_lock", "no_rollout_matching_lock", "rollout_no_lock", "rollout_exec_lock", "rollout_other_lock", "rollout_subagent_lock"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, current, other := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			cachedPath, currentPath := f.rollout(t, cached), f.rollout(t, current)
			first := []string{currentPath}
			if strings.HasPrefix(mode, "no_rollout_") {
				first = nil
			}
			lockHome, lockID := f.home, current
			if strings.HasSuffix(mode, "foreign_lock") || mode == "rollout_exec_lock" {
				lockHome, lockID = filepath.Join(filepath.Dir(f.home), "foreign-lock-home"), other
			}
			if mode == "rollout_other_lock" || mode == "rollout_subagent_lock" {
				lockID = other
			}
			before := map[string][]byte{}
			preserved := []string{cachedPath, currentPath}
			if mode == "rollout_subagent_lock" {
				preserved = append(preserved, f.subagentRollout(t, other, current))
			}
			if mode == "rollout_exec_lock" {
				preserved = append(preserved, writeRolloutSource(t, lockHome, other, f.inst.ProjectPath, "", `"exec"`, "", time.Now().Add(-48*time.Hour)))
			}
			if mode != "rollout_no_lock" {
				first = append(first, filepath.Join(lockHome, "thread-writer-locks", lockID+".lock"))
			}
			for _, path := range preserved {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			stubCodexPaneOpenPaths(t, nil, nil)
			reads := 0
			codexPaneOwnPaths = func(*Instance) ([]string, error) {
				reads++
				if reads == 1 {
					return first, nil
				}
				return []string{currentPath}, nil
			}
			err := reconcileCodexSwitchBinding(f.inst, storage)
			want := current
			if strings.HasSuffix(mode, "foreign_lock") || mode == "rollout_other_lock" {
				require.ErrorIs(t, err, errCodexIdentityConflict)
				require.Equal(t, 1, reads, "do not replace the conflicting first lock snapshot")
				want = cached
			} else {
				require.NoError(t, err)
				require.Equal(t, 2, reads)
			}
			require.Equal(t, want, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, want, rows[0].CodexSessionID, "the refusal or paired binding survives reload")
			require.Equal(t, f.inst.Account, rows[0].Account)
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
			}
		})
	}
}

func TestCodexResumeExecCandidate(t *testing.T) {
	for _, mode := range []string{"exec_first", "user_first", "only_exec"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			f.inst.CodexSessionID = id
			f.inst.runtimeCodexHome = f.home
			earlier, later := time.Now().Add(-72*time.Hour), time.Now().Add(-48*time.Hour)
			execTime, userTime := earlier, later
			if mode == "user_first" {
				execTime, userTime = later, earlier
			}
			execPath := writeRolloutSource(t, f.home, id, f.inst.ProjectPath, "", `"exec"`, "", execTime)
			paths := []string{execPath}
			expected := execPath
			if mode != "only_exec" {
				userPath := writeRollout(t, f.home, id, f.inst.ProjectPath, "", "", userTime)
				paths = append(paths, userPath)
				if mode == "user_first" {
					expected = userPath
				}
			}
			require.Equal(t, expected, codexRolloutPathInHome(id, f.home), "establish the candidate ordering being tested")
			before := map[string][]byte{}
			for _, path := range paths {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			stubCodexPaneOpenPaths(t, paths, nil)
			require.Equal(t, mode == "user_first", observeNativeCodexResume(f.inst, id, f.home))
			require.Equal(t, id, f.inst.CodexSessionID)
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
			}
		})
	}
}
