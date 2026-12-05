package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

// CI-only: controlled observations and synthetic storage, with no live pane.
func assertCodexReviewPersistence(t *testing.T, storage *Storage, inst *Instance, id, account string) {
	t.Helper()
	require.Equal(t, id, inst.CodexSessionID)
	require.Equal(t, account, inst.Account)
	require.NoError(t, storage.Close())
	db, err := statedb.Open(storage.dbPath)
	require.NoError(t, err)
	reopened := &Storage{db: db, dbPath: storage.dbPath, profile: storage.profile}
	defer reopened.Close()
	rows, _, err := reopened.LoadLite()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, id, rows[0].CodexSessionID)
	require.Equal(t, account, rows[0].Account)
	require.Equal(t, inst.Command, rows[0].Command)
	require.Equal(t, inst.ProjectPath, rows[0].ProjectPath)
}

func retainCodexReviewFiles(t *testing.T, paths ...string) func() {
	t.Helper()
	bodies := map[string][]byte{}
	infos := map[string]os.FileInfo{}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		require.NoError(t, err)
		info, err := os.Stat(path)
		require.NoError(t, err)
		bodies[path], infos[path] = body, info
	}
	return func() {
		t.Helper()
		for path, body := range bodies {
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			info, err := os.Stat(path)
			require.NoError(t, err)
			require.Equal(t, body, after)
			require.True(t, os.SameFile(infos[path], info))
		}
	}
}

func TestCodexFirstForeignHomeSnapshotSurvivesRefresh(t *testing.T) {
	for _, daemonMode := range []string{"complete", "empty", "failed"} {
		t.Run(daemonMode, func(t *testing.T) {
			for _, consumer := range []string{"live", "bootstrap"} {
				t.Run(consumer, func(t *testing.T) {
					f := newSharedDaemonFixture(t)
					foreignID, currentID, sharedID := uniqueSID(t), uniqueSID(t), uniqueSID(t)
					foreign := writeRollout(t, t.TempDir(), foreignID, f.inst.ProjectPath, "", "", time.Now())
					current, shared := f.rollout(t, currentID), f.rollout(t, sharedID)
					defer retainCodexReviewFiles(t, foreign, current, shared)()
					f.pane(t, []string{foreign}, []string{shared})
					seedCodexClaims(t, f.inst, nil)
					oldPaths := codexPaneOpenPaths
					codexPaneOpenPaths = (*Instance).openCodexProcessPaths
					t.Cleanup(func() { codexPaneOpenPaths = oldPaths })
					ownReads := 0
					codexProcessOpenFiles = func(pid int) ([]string, error) {
						if pid == 101 {
							if daemonMode == "failed" {
								return nil, errors.New("synthetic shared failure")
							}
							if daemonMode == "empty" {
								return nil, nil
							}
							return []string{shared}, nil
						}
						require.Equal(t, 100, pid)
						ownReads++
						if ownReads > 1 {
							return []string{current}, nil
						}
						return []string{foreign}, nil
					}
					originalAccount := f.inst.Account
					storage := newTestStorage(t)
					require.NoError(t, storage.Save([]*Instance{f.inst}))
					if consumer == "live" {
						require.Empty(t, f.inst.LiveCodexThreadID())
					} else {
						id, live := f.inst.liveCodexBootstrapEvidence()
						require.True(t, live)
						require.Empty(t, id)
					}
					require.Equal(t, 1, ownReads, "a later selected-home observation cannot erase the first foreign home")
					assertCodexReviewPersistence(t, storage, f.inst, "", originalAccount)
				})
			}
		})
	}
}

func TestCodexKnownChildUnknownOrigin(t *testing.T) {
	for _, mode := range []string{"exec", "subagent", "user", "unreadable", "contradictory"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id, childID := uniqueSID(t), uniqueSID(t)
			f.inst.runtimeCodexHome = f.home
			main := f.rollout(t, id)
			source, parent := `"cli"`, ""
			if mode == "exec" || mode == "contradictory" {
				source = `"exec"`
			}
			if mode == "subagent" {
				parent = id
			}
			child := writeRolloutSource(t, t.TempDir(), childID, f.inst.ProjectPath, parent, source, "", time.Now())
			outside := filepath.Join(t.TempDir(), filepath.Base(child))
			require.NoError(t, os.Rename(child, outside))
			if mode == "unreadable" {
				require.NoError(t, os.WriteFile(outside, []byte("incomplete\n"), 0o600))
			} else if mode == "contradictory" {
				body, err := os.ReadFile(outside)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(outside, []byte(strings.ReplaceAll(string(body), childID, uniqueSID(t))), 0o600))
			}
			defer retainCodexReviewFiles(t, main, outside)()
			paths := []string{main, outside}
			require.Empty(t, codexRolloutThreadInHome(outside, f.home))
			stubCodexPaneOpenPaths(t, paths, nil)
			want := mode == "exec" || mode == "subagent"
			thread, err := codexSwitchThreadFromPaths(paths, f.home, canonicalDir(f.inst.ProjectPath), nil)
			home, homeErr := codexProcessHomeFromPaths(f.inst, paths)
			if want {
				require.NoError(t, err)
				require.Equal(t, id, thread)
				require.NoError(t, homeErr)
				require.Equal(t, f.home, home)
			} else {
				require.ErrorIs(t, err, errCodexIdentityConflict)
				require.Empty(t, thread)
				require.ErrorIs(t, homeErr, errCodexIdentityConflict)
			}
			require.Equal(t, want, observeNativeCodexResume(f.inst, id, f.home))
			originalAccount := f.inst.Account
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			err = reconcileCodexSwitchBinding(f.inst, storage)
			wantID := ""
			if want {
				require.NoError(t, err)
				wantID = id
			} else {
				require.ErrorIs(t, err, errCodexIdentityConflict)
			}
			assertCodexReviewPersistence(t, storage, f.inst, wantID, originalAccount)
		})
	}
}

func TestCodexWriterLockRolloutContainment(t *testing.T) {
	for _, mode := range []string{"ordinary", "sessions_alias", "escaped_day"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			path := f.rollout(t, id)
			actual := path
			if mode == "sessions_alias" {
				store := filepath.Join(t.TempDir(), "rollout-store")
				require.NoError(t, os.Rename(filepath.Join(f.home, "sessions"), store))
				require.NoError(t, os.Symlink(store, filepath.Join(f.home, "sessions")))
				actual = canonicalDir(path)
			} else if mode == "escaped_day" {
				day, store := filepath.Dir(path), filepath.Join(t.TempDir(), "foreign-day")
				require.NoError(t, os.Rename(day, store))
				require.NoError(t, os.Symlink(store, day))
				actual = filepath.Join(store, filepath.Base(path))
			}
			defer retainCodexReviewFiles(t, actual)()
			stubCodexPaneOpenPaths(t, []string{f.lock(id)}, nil)
			stubCodexPaneProcessPIDs(t, []int{100}, nil)
			originalAccount := f.inst.Account
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			err := reconcileCodexSwitchBinding(f.inst, storage)
			want := id
			if mode == "escaped_day" {
				require.Error(t, err)
				want = ""
			} else {
				require.NoError(t, err)
			}
			assertCodexReviewPersistence(t, storage, f.inst, want, originalAccount)
		})
	}
}

func TestCodexForeignMetadataCannotHideWriterLock(t *testing.T) {
	for _, mode := range []string{"local_exec", "foreign_exec_alias", "foreign_subagent_alias", "missing"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			want := mode != "local_exec"
			var physical string
			if mode != "missing" {
				home, parent, source := f.home, "", `"exec"`
				if mode != "local_exec" {
					home = t.TempDir()
				}
				if mode == "foreign_subagent_alias" {
					parent, source = uniqueSID(t), `"cli"`
				}
				physical = writeRolloutSource(t, home, id, f.inst.ProjectPath, parent, source, "", time.Now())
				if mode != "local_exec" {
					relative, err := filepath.Rel(home, physical)
					require.NoError(t, err)
					alias := filepath.Join(f.home, relative)
					require.NoError(t, os.MkdirAll(filepath.Dir(alias), 0o700))
					require.NoError(t, os.Symlink(physical, alias))
				}
				defer retainCodexReviewFiles(t, physical)()
			}
			require.Equal(t, want, codexConversationFile(f.lock(id), id, f.home))
			thread, conflict := codexThreadIdentityFromPaths([]string{f.lock(id)}, f.home)
			require.False(t, conflict)
			if want {
				require.Equal(t, id, thread)
			} else {
				require.Empty(t, thread)
			}
		})
	}
}

func TestCodexLegacyHeaderWriterLock(t *testing.T) {
	for _, mode := range []string{"matching", "omitted", "contradictory"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			path := f.rollout(t, id)
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			if mode == "omitted" {
				body = []byte(strings.ReplaceAll(string(body), `"id":"`+id+`"`, `"id":""`))
			} else if mode == "contradictory" {
				body = []byte(strings.ReplaceAll(string(body), id, uniqueSID(t)))
			}
			require.NoError(t, os.WriteFile(path, body, 0o600))
			defer retainCodexReviewFiles(t, path)()
			head, ok := readCodexRolloutHead(path)
			require.True(t, ok)
			if mode == "omitted" {
				require.Empty(t, head.ID, "fixture actually omits the legacy identity")
			}
			stubCodexPaneOpenPaths(t, []string{path, f.lock(id)}, nil)
			want := id
			if mode == "contradictory" {
				want = ""
			}
			require.Equal(t, want, f.inst.LiveCodexThreadID())
		})
	}
}

func TestCodexHomeAliasPinnedBeforeSecondObservation(t *testing.T) {
	for _, retarget := range []bool{false, true} {
		name := "stable_alias"
		if retarget {
			name = "retargeted_alias"
		}
		t.Run(name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id, old := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = old
			first := f.rollout(t, id)
			otherHome := t.TempDir()
			second := writeRollout(t, otherHome, id, f.inst.ProjectPath, "", "", time.Now())
			alias := filepath.Join(t.TempDir(), "seat")
			require.NoError(t, os.Symlink(f.home, alias))
			f.inst.runtimeCodexHome = alias
			defer retainCodexReviewFiles(t, first, second)()
			previous := codexPaneOwnPaths
			t.Cleanup(func() { codexPaneOwnPaths = previous })
			reads := 0
			codexPaneOwnPaths = func(*Instance) ([]string, error) {
				reads++
				if reads == 2 && retarget {
					require.NoError(t, os.Remove(alias))
					require.NoError(t, os.Symlink(otherHome, alias))
					return []string{second}, nil
				}
				return []string{first}, nil
			}
			originalAccount := f.inst.Account
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			err := reconcileCodexSwitchBinding(f.inst, storage)
			want := id
			if retarget {
				require.ErrorIs(t, err, errCodexIdentityConflict)
				require.ErrorContains(t, err, "runtime home changed")
				require.Equal(t, alias, f.inst.runtimeCodexHome)
				want = old
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, 2, reads)
			assertCodexReviewPersistence(t, storage, f.inst, want, originalAccount)
		})
	}
}

func TestCodexFreshSwitchPreservesHomeConflict(t *testing.T) {
	for _, mode := range []string{"conflicting_lock", "foreign_lock_only", "incomplete", "complete_empty"} {
		t.Run(mode, func(t *testing.T) {
			// An ambient account would make the instance's account equal the
			// target and skip the history gate under test.
			t.Setenv("AGENTDECK_ACCOUNT", "")
			f := newSharedDaemonFixture(t)
			require.NotEqual(t, "work", f.inst.Account)
			foreignHome := t.TempDir()
			path := writeRollout(t, foreignHome, uniqueSID(t), f.inst.ProjectPath, "", "", time.Now())
			defer retainCodexReviewFiles(t, path)()
			paths := []string{path, filepath.Join(t.TempDir(), "thread-writer-locks", uniqueSID(t)+".lock")}
			failure := errors.New("synthetic partial discovery")
			var probeErr error
			if mode == "incomplete" {
				probeErr = failure
			} else if mode == "complete_empty" {
				paths = nil
			} else if mode == "foreign_lock_only" {
				// The foreign rollout alone also conflicts; without it the
				// other-home writer lock must refuse on its own.
				paths = paths[1:]
			}
			stubCodexPaneOpenPaths(t, paths, probeErr)
			history, err := codexHasMainHistory(f.inst)
			if mode == "complete_empty" {
				require.NoError(t, err)
				require.False(t, history, "complete absence keeps configured-home fallback")
				return
			}
			if mode == "incomplete" {
				require.ErrorIs(t, err, failure)
			} else {
				require.ErrorIs(t, err, errCodexIdentityConflict)
			}
			priorRunning, priorStop := nativeSwitchRunning, nativeSwitchStop
			t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStop = priorRunning, priorStop })
			stops := 0
			nativeSwitchRunning = func(*Instance) bool { return true }
			nativeSwitchStop = func(*Instance) error {
				stops++
				return nil
			}
			originalAccount := f.inst.Account
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			result, err := executeNativeCodexSwitch(nil, f.inst, &SwitchPreview{TargetAccount: "work"}, HarnessSwitchOptions{NoStart: true, Storage: storage}, filepath.Join(t.TempDir(), "journal.json"), nil)
			require.Nil(t, result)
			require.ErrorContains(t, err, "verify fresh Codex session")
			if mode == "incomplete" {
				require.ErrorIs(t, err, failure)
			} else {
				require.ErrorIs(t, err, errCodexIdentityConflict)
			}
			require.NotContains(t, err.Error(), "configuration is unavailable")
			require.Zero(t, stops, "home uncertainty must refuse before stopping the source")
			assertCodexReviewPersistence(t, storage, f.inst, "", originalAccount)
		})
	}
}

func TestCodexOwnershipRefusalSurvivesColdSecondProbe(t *testing.T) {
	for _, mode := range []string{"newer_rollout", "cached", "incomplete_cached", "complete_cold"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			path := f.rollout(t, id)
			if mode == "newer_rollout" {
				path = switchRotationRollout(t, f.home, id, f.inst.ProjectPath, time.Now().Add(-time.Minute))
			} else {
				f.inst.CodexSessionID = id
			}
			defer retainCodexReviewFiles(t, path)()
			failure := errors.New("synthetic incomplete own descriptors")
			var probeErr error
			if mode == "incomplete_cached" {
				probeErr = failure
			}
			stubCodexPaneOpenPaths(t, nil, probeErr)
			previous := codexPaneProcessPIDs
			t.Cleanup(func() { codexPaneProcessPIDs = previous })
			reads := 0
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				reads++
				if reads == 1 && mode != "complete_cold" {
					return []int{100}, nil
				}
				return nil, nil
			}
			got, err := resolveCurrentCodexIdentity(f.inst, nil)
			if mode == "complete_cold" {
				require.NoError(t, err)
				require.Equal(t, id, got)
				return
			}
			require.ErrorIs(t, err, errCodexIdentityConflict)
			require.Empty(t, got)
			if mode == "incomplete_cached" {
				require.ErrorIs(t, err, failure)
			}
			reads = 0
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			priorID, priorAccount := f.inst.CodexSessionID, f.inst.Account
			f.inst.UpdateCodexSession(nil)
			require.Equal(t, 1, reads, "status must not retry ownership as a cold observation")
			assertCodexReviewPersistence(t, storage, f.inst, priorID, priorAccount)
		})
	}
}

func TestCodexNodePackageImageAdmission(t *testing.T) {
	for _, tc := range []struct{ name, image string }{
		{"ordinary_node", "/usr/bin/node"},
		{"package_node", "/srv/app-server-daemon/bin/node"},
		{"package_nodejs", "/srv/app-server-daemon/bin/nodejs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared, err := codexProcessProcKind([]byte("node\x00/opt/codex.js\x00resume\x00"), func() (string, error) { return tc.image, nil })
			if tc.name == "ordinary_node" {
				require.NoError(t, err)
				require.True(t, codex)
				require.False(t, shared)
			} else {
				require.Error(t, err)
				require.False(t, codex)
				require.False(t, shared)
			}
		})
	}
}

func TestCodexStoppedSessionDiscoveryAdapter(t *testing.T) {
	for _, mode := range []string{"confirmed_absent", "timeout", "client_failure"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			f.inst.CodexSessionID = id
			f.inst.tmuxSession = &tmux.Session{Name: "synthetic-stopped-pane"}
			path := f.rollout(t, id)
			defer retainCodexReviewFiles(t, path)()
			oldPresence, oldOwn, oldProcesses, oldPIDs := codexTmuxSessionPresence, codexPaneOwnPaths, codexPaneProcesses, codexPaneProcessPIDs
			t.Cleanup(func() {
				codexTmuxSessionPresence, codexPaneOwnPaths, codexPaneProcesses, codexPaneProcessPIDs = oldPresence, oldOwn, oldProcesses, oldPIDs
			})
			failure := errors.New("synthetic tmux " + mode)
			reads := 0
			codexTmuxSessionPresence = func(*tmux.Session) (bool, error) {
				reads++
				if mode == "confirmed_absent" {
					return false, nil
				}
				return false, failure
			}
			codexPaneOwnPaths = (*Instance).openCodexOwnProcessPaths
			codexPaneProcesses = (*Instance).collectCodexPaneProcesses
			codexPaneProcessPIDs = (*Instance).collectCodexProcessCandidates
			originalAccount := f.inst.Account
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			err := reconcileCodexSwitchBinding(f.inst, storage)
			if mode == "confirmed_absent" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, failure)
			}
			require.Positive(t, reads, "exercise production discovery instead of stubbing PID absence")
			assertCodexReviewPersistence(t, storage, f.inst, id, originalAccount)
		})
	}
}

func TestCodexSharedBindingReadSynchronization(t *testing.T) {
	f := newSharedDaemonFixture(t)
	id := uniqueSID(t)
	shared := []string{f.rollout(t, id), f.lock(id)}
	f.pane(t, nil, shared)
	seedCodexClaims(t, f.inst, nil)
	previous := codexPaneOpenPaths
	codexPaneOpenPaths = (*Instance).openCodexProcessPaths
	t.Cleanup(func() { codexPaneOpenPaths = previous })
	// Production readers and publication use the same mutex. Repeated overlap
	// is checked by CI's race detector; explicit Locked calls cover status's
	// already-held mutex without a reentrant acquisition.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; n < 100; n++ {
			f.inst.mu.Lock()
			f.inst.CodexSessionID = id
			f.inst.CodexDetectedAt = time.Now()
			f.inst.mu.Unlock()
		}
	}()
	for n := 0; n < 100; n++ {
		got := f.inst.LiveCodexThreadID()
		require.True(t, got == "" || got == id)
	}
	wg.Wait()
	f.inst.mu.Lock()
	got := f.inst.liveCodexThreadIDLocked()
	bootstrap, live := f.inst.liveCodexBootstrapEvidenceLocked()
	f.inst.mu.Unlock()
	require.Equal(t, id, got)
	require.Equal(t, id, bootstrap)
	require.True(t, live)
}
