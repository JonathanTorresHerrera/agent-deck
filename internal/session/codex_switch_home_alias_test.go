package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCodexResumeHomeConflict(t *testing.T) {
	for _, mode := range []string{"target_only", "target_sessions_alias", "same_home_duplicate", "same_home_other_day", "target_home_alias", "foreign_same_id", "foreign_same_id_reversed", "foreign_same_id_other_project", "foreign_same_id_malformed", "foreign_same_id_subagent", "foreign_same_id_exec"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			f.inst.CodexSessionID = id
			f.inst.runtimeCodexHome = f.home
			path := f.rollout(t, id)
			paths := []string{path}
			want := true
			if mode == "target_sessions_alias" {
				sessions := filepath.Join(f.home, "sessions")
				store := filepath.Join(t.TempDir(), "transcript-store")
				require.NoError(t, os.Rename(sessions, store))
				require.NoError(t, os.Symlink(store, sessions))
				require.NotEqual(t, "sessions", filepath.Base(canonicalDir(sessions)))
			} else if mode == "same_home_duplicate" {
				paths = append(paths, path)
			} else if mode != "target_only" {
				otherHome, cwd, parent, source := f.home, f.inst.ProjectPath, "", `"cli"`
				if strings.HasPrefix(mode, "foreign_") {
					otherHome = filepath.Join(filepath.Dir(f.home), "other-home")
					want = false
				}
				if mode == "target_home_alias" {
					otherHome = filepath.Join(filepath.Dir(f.home), "home-alias")
					require.NoError(t, os.Symlink(f.home, otherHome))
				}
				switch mode {
				case "foreign_same_id_other_project":
					cwd = t.TempDir()
				case "foreign_same_id_subagent":
					parent, want = uniqueSID(t), true
				case "foreign_same_id_exec":
					source, want = `"exec"`, true
				}
				other := writeRolloutSource(t, otherHome, id, cwd, parent, source, "", time.Now().Add(-96*time.Hour))
				if mode == "foreign_same_id_malformed" {
					require.NoError(t, os.WriteFile(other, []byte("incomplete rollout\n"), 0o600))
				}
				paths = append(paths, other)
				if mode == "foreign_same_id_reversed" {
					paths = []string{other, path}
				}
			}
			before := map[string][]byte{}
			for _, candidate := range paths {
				body, err := os.ReadFile(candidate)
				require.NoError(t, err)
				before[candidate] = body
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			priorAccount := f.inst.Account
			stubCodexPaneOpenPaths(t, paths, nil)

			require.Equal(t, want, observeNativeCodexResume(f.inst, id, f.home))
			require.Equal(t, id, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, priorAccount, f.inst.Account)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, id, rows[0].CodexSessionID)
			require.Equal(t, priorAccount, rows[0].Account)
			for candidate, body := range before {
				after, err := os.ReadFile(candidate)
				require.NoError(t, err)
				require.Equal(t, body, after, "readiness must not alter either home")
			}
		})
	}
}

func TestCodexLockDirectoryIdentity(t *testing.T) {
	for _, mode := range []string{"target_resolved_lock", "target_resolved_lock_only", "target_alias_lock", "target_resolved_fresh_lock", "other_resolved_fresh_lock", "other_resolved_same_id_lock", "unknown_uuid_lock", "unknown_deleted_uuid_lock", "missing_uuid_parent", "unrelated_non_uuid_lock", "nested_uuid_lock", "target_invalid_name", "target_deleted_uuid_lock", "target_prefix_lookalike"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, owned, other := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			cachedPath, ownPath := f.rollout(t, cached), f.rollout(t, owned)
			resolved := filepath.Join(t.TempDir(), "locks-a")
			targetDir := filepath.Join(f.home, "thread-writer-locks")
			require.NoError(t, os.Rename(targetDir, resolved))
			require.NoError(t, os.Symlink(resolved, targetDir))
			lock := filepath.Join(resolved, owned+".lock")
			allowed := true
			switch mode {
			case "target_alias_lock":
				lock = filepath.Join(targetDir, owned+".lock")
			case "target_resolved_fresh_lock":
				lock, allowed = filepath.Join(resolved, other+".lock"), false
			case "other_resolved_fresh_lock", "other_resolved_same_id_lock":
				otherHome := filepath.Join(filepath.Dir(f.home), "other-home")
				otherDir := filepath.Join(t.TempDir(), "locks-b")
				require.NoError(t, os.MkdirAll(otherHome, 0o700))
				require.NoError(t, os.MkdirAll(otherDir, 0o700))
				require.NoError(t, os.Symlink(otherDir, filepath.Join(otherHome, "thread-writer-locks")))
				if mode == "other_resolved_same_id_lock" {
					other = owned
				}
				lock, allowed = filepath.Join(otherDir, other+".lock"), false
				require.Empty(t, codexRolloutPathInHome(other, otherHome), "the conflicting fresh lock has no rollout")
			case "unknown_uuid_lock":
				lock, allowed = filepath.Join(t.TempDir(), other+".lock"), false
			case "unknown_deleted_uuid_lock":
				lock, allowed = filepath.Join(t.TempDir(), other+".lock (deleted)"), false
			case "missing_uuid_parent":
				lock, allowed = filepath.Join(t.TempDir(), "missing", other+".lock"), false
			case "unrelated_non_uuid_lock":
				lock = filepath.Join(t.TempDir(), "config.lock")
			case "nested_uuid_lock":
				lock, allowed = filepath.Join(resolved, "nested", other+".lock"), false
			case "target_invalid_name":
				lock, allowed = filepath.Join(resolved, "invalid.lock"), false
			case "target_deleted_uuid_lock":
				lock, allowed = filepath.Join(resolved, owned+".lock (deleted)"), false
			case "target_prefix_lookalike":
				lock, allowed = filepath.Join(resolved+"-other", other+".lock"), false
			}
			paths := []string{ownPath, lock}
			if mode == "target_resolved_lock_only" {
				paths = []string{lock}
			}
			before := map[string][]byte{}
			for _, path := range []string{cachedPath, ownPath} {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			priorAccount := f.inst.Account
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)

			id, resolveErr := resolveCurrentCodexIdentityInHome(f.inst, nil, f.home)
			require.Equal(t, allowed && mode != "target_resolved_lock_only", observeNativeCodexResume(f.inst, owned, f.home))
			reconcileErr := reconcileCodexSwitchBinding(f.inst, storage)
			wantID := cached
			if allowed {
				require.NoError(t, resolveErr)
				require.NoError(t, reconcileErr)
				require.Equal(t, owned, id)
				wantID = owned
			} else {
				require.Error(t, resolveErr)
				require.Error(t, reconcileErr)
				require.Empty(t, id)
			}
			require.Equal(t, wantID, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, priorAccount, f.inst.Account)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, wantID, rows[0].CodexSessionID, "the decision survives storage reload")
			require.Equal(t, priorAccount, rows[0].Account)
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
			}
		})
	}
}
