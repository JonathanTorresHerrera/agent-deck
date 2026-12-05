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

// These regressions run in CI only. All process observations are scripted;
// no live pane or PID supplies ownership evidence.
func TestCodexOwnConflictSurvivesSharedRefresh(t *testing.T) {
	for _, consumer := range []string{"paths", "live", "bootstrap"} {
		t.Run(consumer, func(t *testing.T) {
			for _, daemonFails := range []bool{false, true} {
				name := "complete_daemon"
				if daemonFails {
					name = "failed_daemon"
				}
				t.Run(name, func(t *testing.T) {
					f := newSharedDaemonFixture(t)
					a, b, shared := uniqueSID(t), uniqueSID(t), uniqueSID(t)
					first := []string{f.rollout(t, a), f.rollout(t, b)}
					sharedPaths := []string{f.rollout(t, shared)}
					f.pane(t, first, sharedPaths)
					seedCodexClaims(t, f.inst, nil)
					old := codexPaneOpenPaths
					codexPaneOpenPaths = (*Instance).openCodexProcessPaths
					t.Cleanup(func() { codexPaneOpenPaths = old })
					daemonRead, ownReads := false, 0
					codexProcessOpenFiles = func(pid int) ([]string, error) {
						if pid == 101 {
							daemonRead = true
							if daemonFails {
								return sharedPaths, errors.New("synthetic daemon failure")
							}
							return sharedPaths, nil
						}
						require.Equal(t, 100, pid)
						ownReads++
						if daemonRead {
							return first[1:], nil
						}
						return first, nil
					}
					switch consumer {
					case "paths":
						paths, err := f.inst.openCodexProcessPaths()
						id, conflict := codexThreadIdentityFromPaths(paths, f.home)
						require.Empty(t, id, "closing A cannot turn the original A+B conflict into B authority")
						require.True(t, conflict || err != nil)
					case "live":
						require.Empty(t, f.inst.LiveCodexThreadID())
					case "bootstrap":
						id, live := f.inst.liveCodexBootstrapEvidence()
						require.True(t, live)
						require.Empty(t, id)
					}
					require.True(t, daemonRead)
					require.Equal(t, 1, ownReads, "do not narrow an already conflicting own observation")
					require.Empty(t, f.inst.CodexSessionID)
				})
			}
		})
	}
}

func TestCodexResolvedRolloutHeaderMustMatchFilename(t *testing.T) {
	for _, mode := range []string{"matching", "mismatching", "mismatching_beside_valid", "fresh_lock"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id, other := uniqueSID(t), uniqueSID(t)
			store := filepath.Join(filepath.Dir(f.home), "transcript-store")
			require.NoError(t, os.MkdirAll(store, 0700))
			require.NoError(t, os.Symlink(store, filepath.Join(f.home, "sessions")))
			var paths []string
			before := map[string][]byte{}
			if mode == "fresh_lock" {
				paths = []string{f.lock(id)}
				require.Empty(t, codexRolloutPathInHome(id, f.home))
			} else {
				path := f.rollout(t, id)
				resolved, err := filepath.EvalSymlinks(path)
				require.NoError(t, err)
				require.NotContains(t, resolved, string(filepath.Separator)+"sessions"+string(filepath.Separator))
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				if strings.HasPrefix(mode, "mismatching") {
					body = []byte(strings.ReplaceAll(string(body), id, other))
					require.NoError(t, os.WriteFile(path, body, 0600))
				}
				before[path] = body
				paths = []string{resolved}
				if mode == "mismatching_beside_valid" {
					valid := f.rollout(t, uniqueSID(t))
					paths = append(paths, valid)
				}
			}
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, []int{101}, nil)
			want := id
			if strings.HasPrefix(mode, "mismatching") {
				want = ""
			}
			require.Equal(t, want, f.inst.LiveCodexThreadID())
			got, live := f.inst.liveCodexBootstrapEvidence()
			require.True(t, live)
			require.Equal(t, want, got)
			require.Empty(t, f.inst.CodexSessionID, "read-only evidence must not mutate the binding")
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
			}
		})
	}
}

func TestCodexSwitchRejectsForeignCWDThreadAlias(t *testing.T) {
	for _, mode := range []string{"foreign_home_and_cwd", "matching_rollout", "matching_lock_only"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, current := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = cached
			f.inst.runtimeCodexHome = f.home
			selected := f.rollout(t, current)
			paths := []string{selected}
			if mode == "foreign_home_and_cwd" {
				foreignHome := filepath.Join(filepath.Dir(f.home), "foreign-home")
				foreignCWD := t.TempDir()
				paths = []string{writeRollout(t, foreignHome, current, foreignCWD, "", "", time.Now().Add(-72*time.Hour))}
			} else if mode == "matching_lock_only" {
				paths = []string{f.lock(current)}
			}
			before := map[string][]byte{}
			for _, path := range append([]string{selected}, paths...) {
				if filepath.Ext(path) != ".jsonl" {
					continue
				}
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				before[path] = body
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			stubCodexPaneOpenPaths(t, paths, nil)
			stubCodexPaneProcessPIDs(t, []int{101}, nil)
			err := reconcileCodexSwitchBinding(f.inst, storage)
			want := current
			if mode == "foreign_home_and_cwd" {
				require.ErrorIs(t, err, errCodexIdentityConflict)
				want = cached
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, want, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, want, rows[0].CodexSessionID, "selected-home copies cannot replace the persisted owner binding")
			require.Equal(t, f.inst.Account, rows[0].Account)
			for path, body := range before {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
			}
		})
	}
}

func TestCodexNativeFallbackKeepsObservedThread(t *testing.T) {
	for _, mode := range []string{"different_id_same_pid", "different_id_later_pid", "matching_id", "no_observed_id", "complete_empty_fallback"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			a, b := uniqueSID(t), uniqueSID(t)
			aPath, bPath := f.rollout(t, a), f.rollout(t, b)
			f.inst.CodexSessionID = a
			f.inst.runtimeCodexHome = f.home
			defer retainCodexReviewFiles(t, aPath, bPath)()
			priorAccount := f.inst.Account
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			oldNative, oldLook, oldOutput := procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput
			t.Cleanup(func() { procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput = oldNative, oldLook, oldOutput })
			procs := []codexPaneProcess{{pid: 101}}
			if mode == "different_id_later_pid" {
				procs = append(procs, codexPaneProcess{pid: 202})
			}
			stubCodexPaneProcesses(t, procs, nil)
			failure := errors.New("synthetic partial native descriptor scan")
			var reads []string
			procfdOpenVnodePaths = func(pid int) ([]string, error) {
				reads = append(reads, "native")
				if pid == 202 {
					return nil, failure
				}
				require.Equal(t, 101, pid)
				if mode == "no_observed_id" {
					return nil, failure
				}
				if mode == "different_id_later_pid" {
					return []string{aPath}, nil
				}
				return []string{aPath}, failure
			}
			codexLsofLookPath = func(string) (string, error) { return "/synthetic/lsof", nil }
			codexLsofOutput = func(pid int) ([]byte, error) {
				reads = append(reads, "lsof")
				var paths []string
				if pid == 101 && mode != "complete_empty_fallback" {
					paths = []string{bPath}
					if mode == "matching_id" {
						paths = []string{aPath}
					}
				}
				return codexLsofFixtureOutput(pid, paths), nil
			}
			id, missing, err := f.inst.queryCodexSessionFromHostNativeOrLsof()
			require.Empty(t, missing)
			if strings.HasPrefix(mode, "different_id") || mode == "complete_empty_fallback" {
				require.ErrorIs(t, err, failure, "later compatibility evidence cannot erase partial native evidence")
				require.Empty(t, id)
				// With a verified-empty pane-process list and a selectable
				// rollout, only the retained error can keep disk recovery shut.
				selectable := uniqueSID(t)
				seedProjectRollout(t, f.home, selectable, f.inst.ProjectPath)
				restorePIDs := codexPaneProcessPIDs
				stubCodexPaneProcessPIDs(t, nil, nil)
				require.Equal(t, selectable, f.inst.resolveCodexDetectionCandidate(id, nil), "a complete empty probe lets disk recovery select the rollout")
				require.Empty(t, f.inst.resolveCodexDetectionCandidate(id, err), "retained uncertainty cannot unlock disk recovery")
				codexPaneProcessPIDs = restorePIDs
			} else {
				require.NoError(t, err)
				want := b
				if mode == "matching_id" {
					want = a
				}
				require.Equal(t, want, id)
			}
			wantReads := []string{"native", "lsof"}
			if mode == "different_id_later_pid" {
				wantReads = []string{"native", "native", "lsof", "lsof"}
			}
			require.Equal(t, wantReads, reads, "one native and one compatibility scan, without retry")
			require.Equal(t, a, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			assertCodexReviewPersistence(t, storage, f.inst, a, priorAccount)
		})
	}
}

func TestCodexSwitchUnavailableDiscoveryRefusesPreflightExport(t *testing.T) {
	f := newSharedDaemonFixture(t)
	old, current := uniqueSID(t), uniqueSID(t)
	f.inst.CodexSessionID = old
	f.inst.runtimeCodexHome = f.home
	original := f.rollout(t, old)
	newer := switchRotationRollout(t, f.home, current, f.inst.ProjectPath, time.Now().Add(-time.Minute))
	before := map[string][]byte{}
	for _, path := range []string{original, newer} {
		body, err := os.ReadFile(path)
		require.NoError(t, err)
		before[path] = body
	}
	failure := errors.New("synthetic unavailable pane discovery")
	stubCodexPaneOpenPaths(t, nil, failure)
	pidCalls := 0
	restorePIDs := codexPaneProcessPIDs
	t.Cleanup(func() { codexPaneProcessPIDs = restorePIDs })
	codexPaneProcessPIDs = func(*Instance) ([]int, error) {
		pidCalls++
		return nil, failure
	}
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{f.inst}))
	targetHome := filepath.Join(filepath.Dir(f.home), "target-account")
	cfg := &UserConfig{Profiles: map[string]ProfileSettings{"work": {Codex: ProfileCodexSettings{ConfigDir: targetHome}}}}
	priorAccount := f.inst.Account
	_, err := ExecuteHarnessSwitch(cfg, f.inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}, NoStart: true, Storage: storage})
	require.ErrorIs(t, err, failure)
	require.Positive(t, pidCalls, "the switch must reach pane process discovery")
	require.Equal(t, priorAccount, f.inst.Account)
	require.Equal(t, old, f.inst.CodexSessionID)
	rows, _, err := storage.LoadLite()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, old, rows[0].CodexSessionID)
	require.Equal(t, priorAccount, rows[0].Account)
	_, err = os.Stat(filepath.Join(targetHome, "sessions"))
	require.True(t, os.IsNotExist(err), "unknown discovery must not export any disk candidate")
	for path, body := range before {
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, body, after)
	}
}
