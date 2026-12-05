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

func TestCodexSwitchOwnHome(t *testing.T) {
	for _, mode := range []string{"resolve_multiple_homes", "reconcile_multiple_homes", "reconcile_multiple_homes_reversed", "resolve_same_home", "reconcile_same_home"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, peerID, current := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			cachedPath := f.rollout(t, cached)
			peerPath := f.rollout(t, peerID)
			otherHome := f.home
			ambiguous := strings.Contains(mode, "multiple_homes")
			if ambiguous {
				otherHome = filepath.Join(filepath.Dir(f.home), "other-codex-home")
			}
			currentPath := writeRollout(t, otherHome, current, f.inst.ProjectPath, "", "", time.Now().Add(-48*time.Hour))
			peer := NewInstanceWithTool("peer", f.inst.ProjectPath, "codex")
			peer.CodexSessionID = peerID
			rows := []*Instance{f.inst, peer}
			excluded := codexThreadsOwnedByPeers(f.inst, rows)
			require.True(t, excluded[peerID], "peer filtering must not hide a second observed home")
			require.False(t, excluded[current])
			storage := newTestStorage(t)
			require.NoError(t, storage.Save(rows))
			before := map[string][]byte{}
			for _, path := range []string{cachedPath, peerPath, currentPath} {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			paths := []string{peerPath, currentPath}
			if strings.HasSuffix(mode, "_reversed") {
				paths = []string{currentPath, peerPath}
			}
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)
			priorAccount := f.inst.Account
			wantID := cached
			var err error
			if strings.HasPrefix(mode, "resolve_") {
				var id string
				id, err = resolveCurrentCodexIdentityInHome(f.inst, excluded, f.home)
				if ambiguous {
					require.Empty(t, id)
				} else {
					require.Equal(t, current, id)
				}
			} else {
				err = reconcileCodexSwitchBinding(f.inst, storage)
				if !ambiguous {
					wantID = current
				}
			}
			if ambiguous {
				require.ErrorContains(t, err, "multiple process-owned homes")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, wantID, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, priorAccount, f.inst.Account)
			reloaded, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, reloaded, 2)
			for _, row := range reloaded {
				if row.ID == f.inst.ID {
					require.Equal(t, wantID, row.CodexSessionID, "refusal or paired success survives a storage reload")
					require.Equal(t, priorAccount, row.Account)
				} else {
					require.Equal(t, peer.ID, row.ID)
					require.Equal(t, peerID, row.CodexSessionID)
				}
			}
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
			}
		})
	}
}

func TestCodexSwitchOwnLock(t *testing.T) {
	for _, mode := range []string{"cached_one_sibling", "cached_two_siblings", "rotated_one_sibling", "rotated_two_siblings", "missing_owned_rollout", "malformed_owned_rollout", "wrong_project_owned_rollout", "mismatched_owned_rollout_id", "peer_owned_thread", "incomplete_own_scan", "conflicting_own_lock"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, owned, sibling := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			if strings.HasPrefix(mode, "cached_") {
				owned = cached
			}
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			cachedPath := f.rollout(t, cached)
			before := map[string][]byte{}
			ownedPath := ""
			if mode != "missing_owned_rollout" {
				cwd := f.inst.ProjectPath
				if mode == "wrong_project_owned_rollout" {
					cwd = t.TempDir()
				}
				ownedPath = writeRollout(t, f.home, owned, cwd, "", "", time.Now().Add(-48*time.Hour))
				if mode == "malformed_owned_rollout" {
					require.NoError(t, os.WriteFile(ownedPath, []byte("not a rollout\n"), 0o600))
				}
				if mode == "mismatched_owned_rollout_id" {
					body, err := os.ReadFile(ownedPath)
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(ownedPath, []byte(strings.ReplaceAll(string(body), owned, uniqueSID(t))), 0o600))
				}
			}
			siblingPath := switchRotationRollout(t, f.home, sibling, f.inst.ProjectPath, time.Now().Add(-time.Minute))
			require.True(t, codexRolloutStartedAt(siblingPath).After(f.inst.LastStartedAt))
			pathsToPreserve := []string{cachedPath, siblingPath}
			if ownedPath != "" {
				pathsToPreserve = append(pathsToPreserve, ownedPath)
			}
			if strings.HasSuffix(mode, "_two_siblings") {
				pathsToPreserve = append(pathsToPreserve, switchRotationRollout(t, f.home, uniqueSID(t), f.inst.ProjectPath, time.Now().Add(-time.Minute)))
			}
			for _, path := range pathsToPreserve {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			ownPaths := []string{f.lock(owned)}
			if mode == "conflicting_own_lock" {
				ownPaths = append(ownPaths, f.lock(uniqueSID(t)))
			}
			var probeErr error
			if mode == "incomplete_own_scan" {
				probeErr = errors.New("synthetic incomplete own descriptor scan")
			}
			stubCodexPaneOpenPaths(t, ownPaths, probeErr)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)
			rows := []*Instance{f.inst}
			if mode == "peer_owned_thread" {
				peer := NewInstanceWithTool("peer", f.inst.ProjectPath, "codex")
				peer.CodexSessionID = owned
				rows = append(rows, peer)
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save(rows))
			priorAccount := f.inst.Account
			wantID := cached
			err := reconcileCodexSwitchBinding(f.inst, storage)
			if strings.HasPrefix(mode, "cached_") || strings.HasPrefix(mode, "rotated_") {
				require.NoError(t, err)
				wantID = owned
				require.Equal(t, ownedPath, codexRolloutPathInHome(owned, f.inst.runtimeCodexHome))
			} else {
				require.Error(t, err)
			}
			require.Equal(t, wantID, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, priorAccount, f.inst.Account)
			reloaded, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, reloaded, len(rows))
			for _, row := range reloaded {
				if row.ID == f.inst.ID {
					require.Equal(t, wantID, row.CodexSessionID)
					require.Equal(t, priorAccount, row.Account)
				} else {
					require.Equal(t, owned, row.CodexSessionID)
				}
			}
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after, "identity reconciliation must not change any rollout")
			}
		})
	}
}

func TestCodexSwitchHomeErrors(t *testing.T) {
	for _, mode := range []string{"missing_peer_rollout", "malformed_peer_rollout", "malformed_same_id_copy", "mismatched_peer_rollout", "reversed_malformed_peer"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			owned, other := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = owned
			f.inst.runtimeCodexHome = f.home
			ownPath := f.rollout(t, owned)
			if mode == "malformed_same_id_copy" {
				other = owned
			}
			otherHome := filepath.Join(filepath.Dir(f.home), "other-home")
			otherPath := filepath.Join(otherHome, "sessions", "2026", "12", "05", "rollout-synthetic-"+other+".jsonl")
			before := map[string][]byte{}
			body, err := os.ReadFile(ownPath)
			require.NoError(t, err)
			before[ownPath] = body
			if mode != "missing_peer_rollout" {
				if mode == "mismatched_peer_rollout" {
					otherPath = writeRollout(t, otherHome, other, f.inst.ProjectPath, "", "", time.Now().Add(-48*time.Hour))
					body, err = os.ReadFile(otherPath)
					require.NoError(t, err)
					body = []byte(strings.ReplaceAll(string(body), other, uniqueSID(t)))
				} else {
					require.NoError(t, os.MkdirAll(filepath.Dir(otherPath), 0o700))
					body = []byte("malformed rollout\n")
				}
				require.NoError(t, os.WriteFile(otherPath, body, 0o600))
				before[otherPath] = body
			}
			peer := NewInstanceWithTool("peer", f.inst.ProjectPath, "codex")
			peer.CodexSessionID = other
			rows := []*Instance{f.inst, peer}
			excluded := codexThreadsOwnedByPeers(f.inst, rows)
			if other != owned {
				require.True(t, excluded[other], "incomplete home evidence must survive peer exclusion")
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save(rows))
			paths := []string{ownPath, otherPath}
			if mode == "reversed_malformed_peer" {
				paths = []string{otherPath, ownPath}
			}
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)
			id, err := resolveCurrentCodexIdentityInHome(f.inst, excluded, f.home)
			require.Empty(t, id)
			require.ErrorContains(t, err, "incomplete Codex runtime home")
			require.ErrorContains(t, reconcileCodexSwitchBinding(f.inst, storage), "incomplete Codex runtime home")
			require.Equal(t, owned, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			reloaded, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, reloaded, 2)
			for _, row := range reloaded {
				want := owned
				if row.ID == peer.ID {
					want = other
				} else {
					require.Equal(t, f.inst.ID, row.ID)
				}
				require.Equal(t, want, row.CodexSessionID)
				require.Empty(t, row.Account)
			}
			for path, prior := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, prior, after)
			}
			if mode == "missing_peer_rollout" {
				_, err := os.Stat(otherPath)
				require.True(t, os.IsNotExist(err))
			}
		})
	}
}

func TestCodexSwitchHomeExclusions(t *testing.T) {
	for _, mode := range []string{"subagent", "exec", "other_project"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			owned, child := uniqueSID(t), uniqueSID(t)
			ownPath := f.rollout(t, owned)
			otherHome := filepath.Join(filepath.Dir(f.home), "other-home")
			cwd, parent, source := f.inst.ProjectPath, "", `"cli"`
			switch mode {
			case "subagent":
				parent = owned
			case "exec":
				source = `"exec"`
			case "other_project":
				cwd = t.TempDir()
			}
			otherPath := writeRolloutSource(t, otherHome, child, cwd, parent, source, "", time.Now().Add(-48*time.Hour))
			home, err := codexProcessHomeFromPaths(f.inst, []string{otherPath, ownPath})
			require.NoError(t, err)
			require.Equal(t, f.home, home, "readable excluded metadata must not make home discovery uncertain")
		})
	}
}

func TestCodexSwitchCachedID(t *testing.T) {
	for _, mode := range []string{"cold_mismatched_id", "own_lock_mismatched_id", "cold_newer_mismatched_id", "cold_legacy_omitted_id", "own_lock_legacy_omitted_id"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, other := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			stamp := time.Now().Add(-48 * time.Hour)
			if mode == "cold_newer_mismatched_id" {
				stamp = time.Now().Add(-time.Minute)
			}
			path := switchRotationRollout(t, f.home, cached, f.inst.ProjectPath, stamp)
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			legacy := strings.HasSuffix(mode, "legacy_omitted_id")
			if legacy {
				body = []byte("{\"type\":\"session_meta\",\"payload\":{}}\n")
			} else {
				body = []byte(strings.ReplaceAll(string(body), cached, other))
			}
			require.NoError(t, os.WriteFile(path, body, 0o600))
			var paths []string
			var pids []int
			if strings.HasPrefix(mode, "own_lock_") {
				paths = []string{f.lock(cached)}
				pids = []int{100}
			}
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, pids, nil)
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			id, resolveErr := resolveCurrentCodexIdentity(f.inst, nil)
			err = reconcileCodexSwitchBinding(f.inst, storage)
			if legacy {
				require.NoError(t, resolveErr)
				require.NoError(t, err)
				require.Equal(t, cached, id)
			} else {
				require.Error(t, resolveErr)
				require.Error(t, err)
				require.Empty(t, id)
			}
			require.Equal(t, cached, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			reloaded, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, reloaded, 1)
			require.Equal(t, cached, reloaded[0].CodexSessionID)
			require.Empty(t, reloaded[0].Account)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, body, after)
		})
	}
}

func TestCodexLockHome(t *testing.T) {
	for _, mode := range []string{"fresh_other_home", "same_id_other_home", "peer_other_home", "reversed_other_home", "malformed_other_home", "mismatched_subagent", "cached_subagent_elsewhere", "invalid_lock_name", "fresh_same_home", "matching_same_home", "no_lock", "subagent_other_home", "exec_other_home"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, owned, other := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			cachedPath := f.rollout(t, cached)
			ownPath := f.rollout(t, owned)
			lockHome := filepath.Join(filepath.Dir(f.home), "other-home")
			if mode == "matching_same_home" || mode == "fresh_same_home" {
				lockHome = f.home
			}
			if mode == "same_id_other_home" || mode == "matching_same_home" {
				other = owned
			}
			lockPath := filepath.Join(lockHome, "thread-writer-locks", other+".lock")
			if mode == "invalid_lock_name" {
				lockPath = filepath.Join(lockHome, "thread-writer-locks", "invalid.lock")
			}
			before := map[string][]byte{}
			preserved := []string{cachedPath, ownPath}
			if mode == "subagent_other_home" || mode == "exec_other_home" || mode == "mismatched_subagent" || mode == "malformed_other_home" {
				parent, source := owned, `"cli"`
				if mode == "exec_other_home" {
					parent, source = "", `"exec"`
				}
				path := writeRolloutSource(t, lockHome, other, f.inst.ProjectPath, parent, source, "", time.Now().Add(-48*time.Hour))
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				if mode == "mismatched_subagent" {
					body = []byte(strings.ReplaceAll(string(body), other, uniqueSID(t)))
				} else if mode == "malformed_other_home" {
					body = []byte("malformed rollout\n")
				}
				require.NoError(t, os.WriteFile(path, body, 0o600))
				preserved = append(preserved, path)
			}
			if mode == "cached_subagent_elsewhere" {
				path := f.subagentRollout(t, other, owned)
				meta, ok := codexThreadMetaForSession(other, f.home)
				require.True(t, ok)
				require.Equal(t, "subagent", meta.ThreadSource)
				preserved = append(preserved, path)
			}
			for _, path := range preserved {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			paths := []string{ownPath, lockPath}
			if mode == "reversed_other_home" {
				paths = []string{lockPath, ownPath}
			} else if mode == "no_lock" {
				paths = []string{ownPath}
			}
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)
			rows := []*Instance{f.inst}
			if mode == "peer_other_home" {
				peer := NewInstanceWithTool("peer", f.inst.ProjectPath, "codex")
				peer.CodexSessionID = other
				rows = append(rows, peer)
			}
			excluded := codexThreadsOwnedByPeers(f.inst, rows)
			if mode == "peer_other_home" {
				require.True(t, excluded[other], "peer exclusion must not erase contradictory own lock evidence")
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save(rows))
			priorAccount := f.inst.Account
			allowed := mode == "matching_same_home" || mode == "no_lock" || mode == "subagent_other_home" || mode == "exec_other_home"
			id, resolveErr := resolveCurrentCodexIdentityInHome(f.inst, excluded, f.home)
			require.Equal(t, allowed, observeNativeCodexResume(f.inst, owned, f.home))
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
			reloaded, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, reloaded, len(rows))
			for _, row := range reloaded {
				if row.ID == f.inst.ID {
					require.Equal(t, wantID, row.CodexSessionID, "the identity decision must survive a fresh registry read")
					require.Equal(t, priorAccount, row.Account)
				} else {
					require.Equal(t, rows[1].ID, row.ID)
					require.Equal(t, other, row.CodexSessionID)
				}
			}
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after, "identity and readiness checks must preserve every rollout")
			}
			if mode == "fresh_other_home" || mode == "cached_subagent_elsewhere" {
				require.Empty(t, codexRolloutPathInHome(other, lockHome), "a conflicting fresh lock must remain unflushed")
			}
		})
	}
}
