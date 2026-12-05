package session

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

// Match lsof's documented -F0n transport without starting a process. Older
// versions' optional descriptor fields are exercised separately below.
func codexLsofFixtureOutput(pid int, paths []string) []byte {
	var output bytes.Buffer
	fmt.Fprintf(&output, "p%d\x00\n", pid)
	for _, path := range paths {
		fmt.Fprintf(&output, "n%s\x00\n", path)
	}
	return output.Bytes()
}

func TestCodexLiveStatusHome(t *testing.T) {
	for _, mode := range []string{"selected", "selected_deleted", "foreign", "foreign_deleted", "same_id_two_homes", "selected_alias", "alias_escape", "fresh_writer_lock", "own_rollout_foreign_lock", "incomplete", "unknown_origin"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			bound, id := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = bound, f.home
			f.inst.CodexDetectedAt = time.Now().Add(-time.Hour)
			before := f.inst.CodexDetectedAt
			path := f.rollout(t, id)
			foreign := writeRollout(t, t.TempDir(), id, f.inst.ProjectPath, "", "", time.Now())
			paths := []string{path}
			var probeErr error
			want := id
			switch mode {
			case "selected_deleted":
				// The kernel reports the unlinked file by its resolved old name.
				paths = []string{canonicalDir(path) + " (deleted)"}
				require.NoError(t, os.Remove(path))
			case "foreign":
				paths, want = []string{foreign}, ""
			case "foreign_deleted":
				paths, want = []string{foreign + " (deleted)"}, ""
			case "same_id_two_homes":
				paths, want = []string{path, foreign}, ""
			case "selected_alias":
				store := filepath.Join(t.TempDir(), "rollout store")
				require.NoError(t, os.Rename(filepath.Join(f.home, "sessions"), store))
				require.NoError(t, os.Symlink(store, filepath.Join(f.home, "sessions")))
				paths = []string{canonicalDir(path)}
				require.Empty(t, extractCodexSessionIDFromPath(paths[0]))
			case "alias_escape":
				alias := filepath.Join(f.home, "sessions", filepath.Base(foreign))
				require.NoError(t, os.Symlink(foreign, alias))
				paths, want = []string{alias}, ""
			case "fresh_writer_lock":
				fresh := uniqueSID(t)
				paths, want = []string{f.lock(fresh)}, fresh
			case "own_rollout_foreign_lock":
				// A fresh writer in another home holds only its lock, so the
				// selected home's rollout cannot name the pane's thread.
				paths, want = []string{path, filepath.Join(t.TempDir(), "thread-writer-locks", uniqueSID(t)+".lock")}, ""
			case "incomplete":
				probeErr, want = errors.New("synthetic incomplete descriptors"), ""
			case "unknown_origin":
				paths, want = []string{filepath.Join(t.TempDir(), filepath.Base(path))}, ""
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			stubCodexPaneOpenPaths(t, paths, probeErr)
			require.Equal(t, want, f.inst.LiveCodexThreadID())
			if mode == "foreign" {
				// Broad recognition is still needed by switch conflict detection.
				require.Equal(t, id, codexRolloutThreadInHome(foreign, f.home))
				require.False(t, codexPathInSessions(foreign, f.home))
			}
			if mode == "own_rollout_foreign_lock" {
				stubCodexPaneProcessPIDs(t, []int{101}, nil)
				threadID, live := f.inst.liveCodexBootstrapEvidence()
				require.True(t, live)
				require.Empty(t, threadID)
			}
			require.Equal(t, bound, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, before, f.inst.CodexDetectedAt)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Equal(t, bound, rows[0].CodexSessionID)
		})
	}
}

func TestCodexSharedStatusHome(t *testing.T) {
	for _, mode := range []string{"selected_bound", "selected_deleted", "foreign_bound", "foreign_deleted", "selected_alias", "same_id_two_homes", "own_foreign", "peer_claim", "unknown_origin"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = id, f.home
			before := f.inst.CodexDetectedAt
			selected := f.rollout(t, id)
			foreign := writeRollout(t, t.TempDir(), id, f.inst.ProjectPath, "", "", time.Now())
			shared := []string{selected}
			var own []string
			want := mode == "selected_bound" || mode == "selected_deleted" || mode == "selected_alias"
			switch mode {
			case "selected_deleted":
				shared = []string{canonicalDir(selected) + " (deleted)"}
				require.NoError(t, os.Remove(selected))
			case "foreign_bound":
				shared = []string{foreign}
			case "foreign_deleted":
				shared = []string{foreign + " (deleted)"}
			case "selected_alias":
				store := filepath.Join(t.TempDir(), "shared store")
				require.NoError(t, os.Rename(filepath.Join(f.home, "sessions"), store))
				require.NoError(t, os.Symlink(store, filepath.Join(f.home, "sessions")))
				shared = []string{canonicalDir(selected)}
			case "same_id_two_homes":
				shared = []string{selected, foreign}
			case "own_foreign":
				own = []string{foreign}
			case "unknown_origin":
				shared = []string{filepath.Join(t.TempDir(), filepath.Base(selected))}
			}
			f.pane(t, own, shared)
			seedCodexClaims(t, f.inst, nil)
			if mode == "peer_claim" {
				seedCodexClaims(t, f.inst, map[string]string{"other-pane": id})
			}
			previous := codexPaneOpenPaths
			t.Cleanup(func() { codexPaneOpenPaths = previous })
			codexPaneOpenPaths = (*Instance).openCodexProcessPaths
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			if want {
				require.Equal(t, shared, f.inst.codexSharedDaemonEvidence(own, shared))
				require.Equal(t, id, f.inst.LiveCodexThreadID())
			} else {
				require.Empty(t, f.inst.codexSharedDaemonEvidence(own, shared))
				require.Empty(t, f.inst.LiveCodexThreadID())
			}
			require.Equal(t, id, f.inst.CodexSessionID)
			require.Equal(t, before, f.inst.CodexDetectedAt)
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Equal(t, id, rows[0].CodexSessionID)
		})
	}
}

// A daemon scan makes status re-read the pane's own descriptors. An other-home
// writer lock seen on the first read cannot be erased by that narrower refresh.
func TestCodexStatusRefreshKeepsForeignLock(t *testing.T) {
	f := newSharedDaemonFixture(t)
	id := uniqueSID(t)
	f.inst.CodexSessionID, f.inst.runtimeCodexHome = id, f.home
	path := f.rollout(t, id)
	lock := filepath.Join(t.TempDir(), "thread-writer-locks", uniqueSID(t)+".lock")
	f.pane(t, nil, []string{path})
	seedCodexClaims(t, f.inst, nil)
	ownReads := 0
	codexProcessOpenFiles = func(pid int) ([]string, error) {
		if pid == 101 {
			return []string{path}, nil
		}
		ownReads++
		if ownReads == 1 {
			return []string{path, lock}, nil
		}
		return []string{path}, nil
	}
	previous := codexPaneOpenPaths
	t.Cleanup(func() { codexPaneOpenPaths = previous })
	codexPaneOpenPaths = (*Instance).openCodexProcessPaths
	require.Empty(t, f.inst.LiveCodexThreadID())
	require.Equal(t, id, f.inst.CodexSessionID)
}

func TestCodexRotationHome(t *testing.T) {
	for _, adapter := range []string{"native", "procfd", "lsof"} {
		t.Run(adapter, func(t *testing.T) {
			for _, mode := range []string{"selected", "selected_deleted", "deleted_exec_replacement", "foreign", "foreign_deleted", "same_id_two_homes", "selected_alias", "alias_escape", "unknown_origin"} {
				t.Run(mode, func(t *testing.T) {
					f := newSharedDaemonFixture(t)
					id := uniqueSID(t)
					f.inst.runtimeCodexHome = f.home
					selected := f.rollout(t, id)
					foreign := writeRollout(t, t.TempDir(), id, f.inst.ProjectPath, "", "", time.Now())
					paths := []string{selected}
					want := mode == "selected" || mode == "selected_deleted" || mode == "selected_alias"
					wantErr := errCodexProbeForeignHome
					switch mode {
					case "selected_deleted":
						paths = []string{canonicalDir(selected) + " (deleted)"}
						require.NoError(t, os.Remove(selected))
					case "deleted_exec_replacement":
						// A same-ID exec rollout now at the unlinked name is not the
						// held file. It cannot exclude that file, so a second
						// conversation leaves the probe ambiguous.
						paths, wantErr = []string{canonicalDir(selected) + " (deleted)", f.rollout(t, uniqueSID(t))}, errCodexProbeAmbiguous
						require.NoError(t, os.Remove(selected))
						header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q,"source":"exec"}}`+"\n", id, f.inst.ProjectPath)
						require.NoError(t, os.WriteFile(selected, []byte(header), 0o600))
					case "foreign":
						paths = []string{foreign}
					case "foreign_deleted":
						paths = []string{foreign + " (deleted)"}
					case "same_id_two_homes":
						paths = []string{selected, foreign}
					case "selected_alias":
						store := filepath.Join(t.TempDir(), "rotation store")
						require.NoError(t, os.Rename(filepath.Join(f.home, "sessions"), store))
						require.NoError(t, os.Symlink(store, filepath.Join(f.home, "sessions")))
						paths = []string{canonicalDir(selected)}
					case "alias_escape":
						alias := filepath.Join(f.home, "sessions", filepath.Base(foreign))
						require.NoError(t, os.Symlink(foreign, alias))
						paths = []string{alias}
					case "unknown_origin":
						paths = []string{filepath.Join(t.TempDir(), filepath.Base(selected))}
					}
					stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 101}}, nil)
					oldNative, oldFDs, oldLook, oldOutput := procfdOpenVnodePaths, codexRotationFDTargets, codexLsofLookPath, codexLsofOutput
					t.Cleanup(func() {
						procfdOpenVnodePaths, codexRotationFDTargets = oldNative, oldFDs
						codexLsofLookPath, codexLsofOutput = oldLook, oldOutput
					})
					reads := 0
					probe := func(pid int) ([]string, error) {
						require.Equal(t, 101, pid)
						reads++
						return paths, nil
					}
					procfdOpenVnodePaths, codexRotationFDTargets = probe, probe
					codexLsofLookPath = func(string) (string, error) { return "/synthetic/lsof", nil }
					codexLsofOutput = func(pid int) ([]byte, error) {
						paths, err := probe(pid)
						return codexLsofFixtureOutput(pid, paths), err
					}
					var got, missing string
					var err error
					switch adapter {
					case "native":
						got, err = f.inst.queryCodexSessionFromHostNative([]int{101})
					case "procfd":
						got, err = f.inst.queryCodexSessionFromHostProcFD()
					case "lsof":
						got, missing, err = f.inst.queryCodexSessionFromHostLsof([]int{101})
					}
					require.Equal(t, 1, reads)
					require.Empty(t, missing)
					if want {
						require.NoError(t, err)
						require.Equal(t, id, got)
					} else {
						require.ErrorIs(t, err, wantErr)
						require.Empty(t, got)
					}
					require.Empty(t, f.inst.CodexSessionID)
				})
			}
		})
	}
}

func TestCodexLsofPathFields(t *testing.T) {
	f := newSharedDaemonFixture(t)
	id := uniqueSID(t)
	path := f.rollout(t, id)
	valid := codexLsofFixtureOutput(101, []string{path})
	for _, tc := range []struct {
		name    string
		output  []byte
		wantID  string
		wantErr bool
	}{
		{"complete", valid, id, false},
		{"legacy_descriptor", []byte("p101\x00\nf3\x00n" + path + "\x00\n"), id, false},
		{"missing_nul", []byte("p101\x00\nn" + path + "\n"), "", true},
		{"missing_set_end", bytes.TrimSuffix(valid, []byte("\n")), "", true},
		{"foreign_pid", codexLsofFixtureOutput(202, []string{path}), "", true},
		{"duplicate_pid", append(append([]byte{}, valid...), valid...), "", true},
		{"unassociated_name", []byte("n" + path + "\x00\n"), "", true},
		{"duplicate_name", []byte("p101\x00\nn" + path + "\x00n" + path + "\x00\n"), "", true},
		{"descriptor_without_name", []byte("p101\x00\nf3\x00\n"), "", true},
		{"newline_is_not_a_field", []byte("p101\x00\nn/dev/null\nn" + path + "\x00\n"), "", true},
		{"truncated_after_positive", append(append([]byte{}, valid...), []byte("n/unclosed")...), "", true},
		{"oversized_field", []byte("p101\x00\nn" + strings.Repeat("x", 65536) + "\x00\n"), "", true},
		{"oversized_output", bytes.Repeat([]byte("x"), 8*1024*1024+1), "", true},
		{"empty", nil, "", true},
		{"pid_only", []byte("p101\x00\n"), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.inst.acceptedCodexHostLsofOutput(tc.output, 101)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.wantID, got)
		})
	}
}

func TestCodexForeignNativeStopsFallback(t *testing.T) {
	f := newSharedDaemonFixture(t)
	id := uniqueSID(t)
	selected := f.rollout(t, id)
	foreign := writeRollout(t, t.TempDir(), id, f.inst.ProjectPath, "", "", time.Now())
	stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 101}}, nil)
	oldNative, oldLook, oldOutput := procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput
	t.Cleanup(func() { procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput = oldNative, oldLook, oldOutput })
	procfdOpenVnodePaths = func(int) ([]string, error) { return []string{foreign}, nil }
	lookups, reads := 0, 0
	codexLsofLookPath = func(string) (string, error) { lookups++; return "/synthetic/lsof", nil }
	codexLsofOutput = func(pid int) ([]byte, error) {
		reads++
		return codexLsofFixtureOutput(pid, []string{selected}), nil
	}
	got, missing, err := f.inst.queryCodexSessionFromHostNativeOrLsof()
	require.ErrorIs(t, err, errCodexProbeForeignHome)
	require.Empty(t, got)
	require.Empty(t, missing)
	require.Zero(t, lookups)
	require.Zero(t, reads)
}

func TestCodexPartialNativeEvidence(t *testing.T) {
	for _, mode := range []string{"foreign", "same_id_two_homes", "distinct_selected", "selected_direct", "selected_fallback", "empty_fallback", "selected_empty_fallback", "selected_failed_fallback"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			bound, id, otherID := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = bound, f.home
			f.inst.CodexDetectedAt = time.Now().Add(-time.Hour)
			before, account := f.inst.CodexDetectedAt, f.inst.Account
			selected, other := f.rollout(t, id), f.rollout(t, otherID)
			foreign := writeRollout(t, t.TempDir(), id, f.inst.ProjectPath, "", "", time.Now())
			require.Equal(t, id, f.inst.filterCodexProcessProbeCandidate(id))
			require.Equal(t, otherID, f.inst.filterCodexProcessProbeCandidate(otherID))
			require.True(t, codexPathInSessions(selected, f.home))
			require.False(t, codexPathInSessions(foreign, f.home))
			paths := []string{selected}
			wantForeign, wantAmbiguous := false, false
			switch mode {
			case "foreign":
				paths, wantForeign = []string{foreign}, true
			case "same_id_two_homes":
				paths, wantForeign = []string{selected, foreign}, true
			case "distinct_selected":
				paths, wantAmbiguous = []string{selected, other}, true
			case "empty_fallback":
				paths = nil
			}
			stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 101}}, nil)
			oldNative, oldLook, oldOutput := procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput
			t.Cleanup(func() { procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput = oldNative, oldLook, oldOutput })
			nativeFailure := errors.New("synthetic partial native scan")
			fallbackFailure := errors.New("synthetic incomplete fallback")
			var calls []string
			procfdOpenVnodePaths = func(pid int) ([]string, error) {
				require.Equal(t, 101, pid)
				calls = append(calls, "native")
				return paths, nativeFailure
			}
			codexLsofLookPath = func(name string) (string, error) {
				require.Equal(t, "lsof", name)
				calls = append(calls, "lookup")
				return "/synthetic/lsof", nil
			}
			codexLsofOutput = func(pid int) ([]byte, error) {
				require.Equal(t, 101, pid)
				calls = append(calls, "lsof")
				// The foreign or conflicting descriptor has closed by this
				// later scan. Its disappearance cannot erase observed evidence.
				if mode == "selected_empty_fallback" {
					return codexLsofFixtureOutput(pid, nil), nil
				}
				if mode == "selected_failed_fallback" {
					return codexLsofFixtureOutput(pid, []string{selected}), fallbackFailure
				}
				return codexLsofFixtureOutput(pid, []string{selected}), nil
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			var got, missing string
			var err error
			if mode == "selected_direct" {
				got, err = f.inst.queryCodexSessionFromHostNative([]int{101})
			} else {
				got, missing, err = f.inst.queryCodexSessionFromHostNativeOrLsof()
			}
			wantFallback := !wantForeign && !wantAmbiguous && mode != "selected_direct"
			wantCalls := []string{"native"}
			if wantFallback {
				wantCalls = append(wantCalls, "lookup", "lsof")
			}
			require.Equal(t, wantCalls, calls)
			require.Empty(t, missing)
			require.Equal(t, wantForeign, errors.Is(err, errCodexProbeForeignHome))
			require.Equal(t, wantAmbiguous, errors.Is(err, errCodexProbeAmbiguous))
			if !wantFallback || mode == "selected_failed_fallback" || mode == "selected_empty_fallback" {
				require.ErrorIs(t, err, nativeFailure)
				require.Empty(t, got)
			} else {
				require.NoError(t, err)
				require.Equal(t, id, got)
			}
			require.Equal(t, mode == "selected_failed_fallback", errors.Is(err, fallbackFailure))
			require.Equal(t, bound, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, account, f.inst.Account)
			require.Equal(t, before, f.inst.CodexDetectedAt)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			rows, _, loadErr := storage.LoadLite()
			require.NoError(t, loadErr)
			require.Len(t, rows, 1)
			require.Equal(t, bound, rows[0].CodexSessionID)
			require.Equal(t, account, rows[0].Account)
		})
	}
}

func TestCodexRotationHomePersistence(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		name := "selected"
		if foreign {
			name = "foreign"
		}
		t.Run(name, func(t *testing.T) {
			dir, callsFile := statusPassFixture(t, 1)
			f := newSharedDaemonFixture(t)
			oldID, newID := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = oldID, f.home
			f.inst.CodexDetectedAt = time.Now().Add(-time.Hour)
			priorDetected, priorAccount := f.inst.CodexDetectedAt, f.inst.Account
			f.inst.SetTmuxSessionForTest(&tmux.Session{Name: "home-fixture", SocketName: "home"})
			require.NoError(t, os.WriteFile(filepath.Join(dir, "rotation"), []byte("CODEX_SESSION_ID="+newID+"\n"), 0o600))
			path := f.rollout(t, newID)
			if foreign {
				path = writeRollout(t, t.TempDir(), newID, f.inst.ProjectPath, "", "", time.Now())
			}
			stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 101}}, nil)
			oldOwn, oldNative, oldFDs := codexPaneOwnPaths, procfdOpenVnodePaths, codexRotationFDTargets
			oldLook, oldOutput := codexLsofLookPath, codexLsofOutput
			t.Cleanup(func() {
				codexPaneOwnPaths, procfdOpenVnodePaths, codexRotationFDTargets = oldOwn, oldNative, oldFDs
				codexLsofLookPath, codexLsofOutput = oldLook, oldOutput
			})
			// The first complete observation is cold and has no exact historical
			// binding. A Codex process appears before the later rotation probe;
			// an initially live but unreadable process must not use this path.
			codexPaneOwnPaths = func(*Instance) ([]string, error) { return nil, nil }
			previousPIDs := codexPaneProcessPIDs
			t.Cleanup(func() { codexPaneProcessPIDs = previousPIDs })
			pidReads := 0
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				pidReads++
				if pidReads == 1 {
					return nil, nil
				}
				return []int{101}, nil
			}
			defer retainCodexReviewFiles(t, path)()
			reads := 0
			probe := func(pid int) ([]string, error) {
				require.Equal(t, 101, pid)
				reads++
				return []string{path}, nil
			}
			procfdOpenVnodePaths, codexRotationFDTargets = probe, probe
			codexLsofLookPath = func(string) (string, error) { return "/synthetic/lsof", nil }
			codexLsofOutput = func(pid int) ([]byte, error) {
				paths, err := probe(pid)
				return codexLsofFixtureOutput(pid, paths), err
			}
			seedCodexClaims(t, f.inst, map[string]string{"home-fixture": oldID})
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			before, beforeErr := os.ReadFile(callsFile)
			if !os.IsNotExist(beforeErr) {
				require.NoError(t, beforeErr)
			}
			f.inst.updateCodexSessionForPass(map[string]bool{}, true, nil, false)
			after, err := os.ReadFile(callsFile)
			require.NoError(t, err)
			require.True(t, bytes.HasPrefix(after, before))
			calls := string(after[len(before):])
			require.Equal(t, 1, strings.Count(calls, "show-environment"), "the rotation path must be reached after reading the stale environment hint")
			require.Equal(t, 1, reads)
			require.Equal(t, 2, pidReads, "completed absence precedes the live environment-hint check")
			want := newID
			if foreign {
				want = oldID
				require.NotContains(t, calls, "set-environment")
				require.Equal(t, priorDetected, f.inst.CodexDetectedAt)
			} else {
				// The rotation publishes the new thread to tmux, and only it.
				var published []string
				for _, line := range strings.Split(calls, "\n") {
					if _, args, ok := strings.Cut(line, "set-environment"); ok {
						fields := strings.Fields(args)
						require.GreaterOrEqual(t, len(fields), 2, "set-environment call %q", line)
						published = append(published, fields[len(fields)-2]+"="+fields[len(fields)-1])
					}
				}
				require.Equal(t, []string{"CODEX_SESSION_ID=" + newID}, published)
				require.True(t, f.inst.CodexDetectedAt.After(priorDetected))
			}
			require.Equal(t, want, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, priorAccount, f.inst.Account)
			codexOwnershipCache.Lock()
			claim := codexOwnershipCache.bySocket["home"].claims.bySession["home-fixture"]
			codexOwnershipCache.Unlock()
			require.Equal(t, want, claim)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			rows, _, err := storage.LoadLite()
			require.NoError(t, err)
			require.Equal(t, want, rows[0].CodexSessionID)
			require.Equal(t, priorAccount, rows[0].Account)
			assertCodexReviewPersistence(t, storage, f.inst, want, priorAccount)
		})
	}
}

// A live but unreadable first observation cannot be retried as a narrower
// rotation observation, even if that later snapshot would name a valid rollout.
func TestCodexRotationHomePersistenceIncompleteSnapshot(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		name := "selected"
		if foreign {
			name = "foreign"
		}
		t.Run(name, func(t *testing.T) {
			dir, callsFile := statusPassFixture(t, 1)
			f := newSharedDaemonFixture(t)
			oldID, newID := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = oldID, f.home
			f.inst.CodexDetectedAt = time.Now().Add(-time.Hour)
			priorDetected, priorAccount := f.inst.CodexDetectedAt, f.inst.Account
			f.inst.SetTmuxSessionForTest(&tmux.Session{Name: "home-fixture", SocketName: "home"})
			require.NoError(t, os.WriteFile(filepath.Join(dir, "rotation"), []byte("CODEX_SESSION_ID="+newID+"\n"), 0o600))
			require.NoError(t, os.WriteFile(callsFile, nil, 0o600))
			path := f.rollout(t, newID)
			if foreign {
				path = writeRollout(t, t.TempDir(), newID, f.inst.ProjectPath, "", "", time.Now())
			}
			defer retainCodexReviewFiles(t, path)()
			stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 101}}, nil)
			oldOwn, oldNative, oldFDs := codexPaneOwnPaths, procfdOpenVnodePaths, codexRotationFDTargets
			oldLook, oldOutput := codexLsofLookPath, codexLsofOutput
			t.Cleanup(func() {
				codexPaneOwnPaths, procfdOpenVnodePaths, codexRotationFDTargets = oldOwn, oldNative, oldFDs
				codexLsofLookPath, codexLsofOutput = oldLook, oldOutput
			})
			firstFailure := errors.New("synthetic first snapshot unavailable")
			ownReads, fallbackReads := 0, 0
			codexPaneOwnPaths = func(*Instance) ([]string, error) {
				ownReads++
				return nil, firstFailure
			}
			probe := func(pid int) ([]string, error) {
				require.Equal(t, 101, pid)
				fallbackReads++
				return []string{path}, nil
			}
			procfdOpenVnodePaths, codexRotationFDTargets = probe, probe
			codexLsofLookPath = func(string) (string, error) { return "/synthetic/lsof", nil }
			codexLsofOutput = func(pid int) ([]byte, error) {
				paths, err := probe(pid)
				return codexLsofFixtureOutput(pid, paths), err
			}
			seedCodexClaims(t, f.inst, map[string]string{"home-fixture": oldID})
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			before, err := os.ReadFile(callsFile)
			require.NoError(t, err)
			f.inst.updateCodexSessionForPass(map[string]bool{}, true, nil, false)
			after, err := os.ReadFile(callsFile)
			require.NoError(t, err)
			require.Equal(t, before, after, "an incomplete first observation cannot read or publish a tmux hint")
			require.Equal(t, 1, ownReads)
			require.Zero(t, fallbackReads, "a later narrower FD scan must not erase the first refusal")
			require.Equal(t, oldID, f.inst.CodexSessionID)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, priorAccount, f.inst.Account)
			require.Equal(t, priorDetected, f.inst.CodexDetectedAt)
			codexOwnershipCache.Lock()
			claim := codexOwnershipCache.bySocket["home"].claims.bySession["home-fixture"]
			codexOwnershipCache.Unlock()
			require.Equal(t, oldID, claim)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			assertCodexReviewPersistence(t, storage, f.inst, oldID, priorAccount)
		})
	}
}
