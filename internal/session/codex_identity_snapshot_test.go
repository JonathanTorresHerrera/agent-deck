package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

func TestCodexResolvedRolloutIdentity(t *testing.T) {
	for _, mode := range []string{"resolved_target", "resolved_target_and_lock", "resolved_other_id", "outside_resolved", "prefix_lookalike", "header_mismatch"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id, other := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = id, f.home
			path := f.rollout(t, id)
			sessions := filepath.Join(f.home, "sessions")
			store := filepath.Join(t.TempDir(), "transcript-store")
			require.NoError(t, os.Rename(sessions, store))
			require.NoError(t, os.Symlink(store, sessions))
			resolved, err := filepath.EvalSymlinks(path)
			require.NoError(t, err)
			require.Empty(t, extractCodexSessionIDFromPath(resolved), "the kernel path must exercise the lost sessions segment")
			require.Equal(t, id, codexRolloutThreadInHome(resolved, f.home))
			paths := []string{resolved}
			want := mode == "resolved_target" || mode == "resolved_target_and_lock"
			switch mode {
			case "resolved_target_and_lock":
				paths = append(paths, f.lock(id))
			case "resolved_other_id":
				paths = append(paths, canonicalDir(f.rollout(t, other)))
			case "outside_resolved", "prefix_lookalike":
				outside := t.TempDir()
				if mode == "prefix_lookalike" {
					outside = store + "-other"
					require.NoError(t, os.MkdirAll(outside, 0o700))
				}
				foreign := filepath.Join(outside, filepath.Base(resolved))
				body, err := os.ReadFile(resolved)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(foreign, body, 0o600))
				paths = append(paths, foreign)
			case "header_mismatch":
				body, err := os.ReadFile(resolved)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(resolved, []byte(strings.ReplaceAll(string(body), id, other)), 0o600))
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)
			require.Equal(t, want, observeNativeCodexResume(f.inst, id, f.home))
			got, resolveErr := resolveCurrentCodexIdentity(f.inst, nil)
			if want {
				require.NoError(t, resolveErr)
				require.Equal(t, id, got)
			} else {
				require.Error(t, resolveErr)
				require.Empty(t, got)
			}
			require.Equal(t, id, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Equal(t, id, rows[0].CodexSessionID)
		})
	}
}

func TestCodexLockMetadataIdentity(t *testing.T) {
	for _, mode := range []string{"matching_subagent", "matching_exec", "mismatched_subagent", "mismatched_exec", "missing_header_id", "unreadable", "absent", "foreign_cache"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			a, b, c := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = a, f.home
			own := f.rollout(t, a)
			parent, source := c, `"cli"`
			if strings.HasSuffix(mode, "exec") {
				parent, source = "", `"exec"`
			}
			if mode != "absent" && mode != "foreign_cache" {
				rollout := writeRolloutSource(t, f.home, b, f.inst.ProjectPath, parent, source, "", time.Now().Add(-48*time.Hour))
				body, err := os.ReadFile(rollout)
				require.NoError(t, err)
				if strings.HasPrefix(mode, "mismatched_") {
					body = []byte(strings.ReplaceAll(string(body), b, c))
				} else if mode == "missing_header_id" {
					body = []byte(strings.ReplaceAll(string(body), b, ""))
				} else if mode == "unreadable" {
					body = []byte("incomplete rollout\n")
				}
				require.NoError(t, os.WriteFile(rollout, body, 0o600))
				if strings.HasPrefix(mode, "matching_") || strings.HasPrefix(mode, "mismatched_") {
					head, ok := readCodexRolloutHead(rollout)
					require.True(t, ok)
					wantID := b
					if strings.HasPrefix(mode, "mismatched_") {
						wantID = c
					}
					require.Equal(t, wantID, head.ID)
					require.Equal(t, strings.HasSuffix(mode, "exec"), head.Exec)
					require.Equal(t, strings.HasSuffix(mode, "subagent"), head.Subagent)
				}
			}
			if mode == "foreign_cache" {
				foreignHome := t.TempDir()
				writeRolloutSource(t, foreignHome, b, f.inst.ProjectPath, c, `"cli"`, "", time.Now())
				meta, ok := codexThreadMetaForSession(b, foreignHome)
				require.True(t, ok)
				require.Equal(t, "subagent", meta.ThreadSource)
				t.Cleanup(func() { codexThreadMetaCache.Delete(b) })
			}
			paths := []string{own, f.lock(b)}
			want := mode == "matching_subagent" || mode == "matching_exec"
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			priorAccount, priorDetected := f.inst.Account, f.inst.CodexDetectedAt
			require.Equal(t, want, observeNativeCodexResume(f.inst, a, f.home))
			got, ambiguous := codexThreadIdentityFromPaths(paths, f.home)
			reconcileErr := reconcileCodexSwitchBinding(f.inst, storage)
			if want {
				require.False(t, ambiguous)
				require.Equal(t, a, got)
				require.NoError(t, reconcileErr)
			} else {
				require.True(t, ambiguous)
				require.Empty(t, got)
				require.ErrorIs(t, reconcileErr, errCodexIdentityConflict)
			}
			require.Equal(t, a, f.inst.CodexSessionID)
			require.Equal(t, priorAccount, f.inst.Account)
			require.Equal(t, priorDetected, f.inst.CodexDetectedAt)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Equal(t, a, rows[0].CodexSessionID)
			require.Equal(t, priorAccount, rows[0].Account)
		})
	}
}

func TestCodexFirstHomeObservation(t *testing.T) {
	for _, mode := range []string{"conflict_then_single", "incomplete_then_single", "unreadable_then_single", "missing_id_then_single", "clean_then_other_home", "complete_cold", "cold_without_descriptor_table", "clean_same_home"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			f.inst.CodexSessionID = id
			first := f.rollout(t, id)
			otherHome := t.TempDir()
			other := writeRollout(t, otherHome, id, f.inst.ProjectPath, "", "", time.Now().Add(-48*time.Hour))
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			priorAccount := f.inst.Account
			calls := 0
			old := codexPaneOwnPaths
			t.Cleanup(func() { codexPaneOwnPaths = old })
			codexPaneOwnPaths = func(*Instance) ([]string, error) {
				calls++
				if mode == "cold_without_descriptor_table" {
					return nil, errors.New("synthetic missing pane")
				}
				if mode == "complete_cold" {
					return nil, nil
				}
				if calls == 1 {
					switch mode {
					case "conflict_then_single":
						return []string{first, other}, nil
					case "incomplete_then_single":
						return []string{first}, errors.New("synthetic incomplete own scan")
					case "unreadable_then_single":
						require.NoError(t, os.WriteFile(other, []byte("incomplete rollout\n"), 0o600))
						return []string{first, other}, nil
					case "missing_id_then_single":
						body, readErr := os.ReadFile(other)
						require.NoError(t, readErr)
						require.NoError(t, os.WriteFile(other, []byte(strings.ReplaceAll(string(body), id, "")), 0o600))
						head, ok := readCodexRolloutHead(other)
						require.True(t, ok)
						require.True(t, head.UserThread)
						require.Empty(t, head.ID)
						return []string{first, other}, nil
					}
				} else if mode == "clean_then_other_home" {
					return []string{other}, nil
				}
				return []string{first}, nil
			}
			if mode == "complete_cold" || mode == "cold_without_descriptor_table" {
				stubCodexPaneProcessPIDs(t, nil, nil)
			} else {
				stubCodexPaneProcessPIDs(t, []int{100}, nil)
			}
			err := reconcileCodexSwitchBinding(f.inst, storage)
			if mode == "complete_cold" || mode == "cold_without_descriptor_table" || mode == "clean_same_home" {
				require.NoError(t, err)
				require.Equal(t, 2, calls)
			} else {
				require.Error(t, err)
				require.Empty(t, f.inst.runtimeCodexHome)
				if mode == "clean_then_other_home" {
					require.Equal(t, 2, calls)
					require.ErrorIs(t, err, errCodexIdentityConflict)
				} else {
					require.Equal(t, 1, calls, "a refusal must not be replaced by a narrower snapshot")
				}
			}
			require.Equal(t, id, f.inst.CodexSessionID)
			require.Equal(t, priorAccount, f.inst.Account)
			rows, _, loadErr := storage.LoadLite()
			require.NoError(t, loadErr)
			require.Equal(t, id, rows[0].CodexSessionID)
			require.Equal(t, priorAccount, rows[0].Account)
		})
	}
}

func TestCodexEnvironmentAfterRefusal(t *testing.T) {
	for _, mode := range []string{"ambiguous_own", "incomplete_own", "live_without_own", "complete_cold", "confirmed_own"} {
		t.Run(mode, func(t *testing.T) {
			dir, callsFile := statusPassFixture(t, 1)
			f := newSharedDaemonFixture(t)
			a, b := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = a
			f.inst.CodexDetectedAt = time.Now().Add(-time.Hour)
			f.inst.lastCodexProbeAt = time.Now()
			f.inst.SetTmuxSessionForTest(&tmux.Session{Name: "snapshot-fixture", SocketName: "snapshot"})
			require.NoError(t, os.WriteFile(filepath.Join(dir, "rotation"), []byte("CODEX_SESSION_ID="+b+"\n"), 0o600))
			paths := []string{}
			var probeErr error
			if mode == "ambiguous_own" {
				paths = []string{f.rollout(t, a), f.rollout(t, b)}
			} else if mode == "confirmed_own" {
				paths = []string{f.rollout(t, b)}
			} else if mode == "incomplete_own" {
				probeErr = errors.New("synthetic incomplete own scan")
			}
			stubCodexPaneOpenPaths(t, paths, probeErr)
			if mode == "complete_cold" {
				stubCodexPaneProcessPIDs(t, nil, nil)
			} else if mode == "incomplete_own" {
				stubCodexPaneProcessPIDs(t, nil, probeErr)
			} else {
				stubCodexPaneProcessPIDs(t, []int{100}, nil)
			}
			claims := &codexOwnershipClaims{bySession: map[string]string{"snapshot-fixture": a}, updates: map[string]string{}}
			codexOwnershipCache.Lock()
			codexOwnershipCache.bySocket["snapshot"] = codexOwnershipSnapshot{at: time.Now(), claims: claims}
			codexOwnershipCache.Unlock()
			priorDetected := f.inst.CodexDetectedAt
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			// The save may publish committed group-title metadata through tmux.
			// Measure only the identity refresh, before the later persistence check.
			var priorCalls []byte
			var priorCallsErr error
			if mode == "ambiguous_own" {
				priorCalls, priorCallsErr = os.ReadFile(callsFile)
				if !os.IsNotExist(priorCallsErr) {
					require.NoError(t, priorCallsErr)
				}
			}
			f.inst.updateCodexSessionForPass(map[string]bool{}, false, nil, false)
			if mode == "ambiguous_own" {
				calls, callsErr := os.ReadFile(callsFile)
				if !os.IsNotExist(callsErr) {
					require.NoError(t, callsErr)
				}
				require.Equal(t, os.IsNotExist(priorCallsErr), os.IsNotExist(callsErr), "confirmed conflict must preserve the prior tmux log state")
				require.Equal(t, priorCalls, calls, "confirmed conflict must stop before any narrower fallback or tmux publication")
			}
			want := a
			if mode == "complete_cold" || mode == "confirmed_own" {
				want = b
				require.True(t, f.inst.CodexDetectedAt.After(priorDetected))
			} else {
				require.Equal(t, priorDetected, f.inst.CodexDetectedAt)
				require.Empty(t, claims.updates)
			}
			require.Equal(t, want, f.inst.CodexSessionID)
			require.Equal(t, want, claims.bySession["snapshot-fixture"])
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Equal(t, want, rows[0].CodexSessionID)
		})
	}
}
