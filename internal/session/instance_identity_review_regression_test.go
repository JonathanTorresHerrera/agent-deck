package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/procfd"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/stretchr/testify/require"
)

// CI only; all process observations are synthetic callbacks.
func TestCodexHostRotationChecksObservedHeader(t *testing.T) {
	for _, mode := range []string{"matching", "omitted", "contradictory", "contradictory_fallback"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id, other := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = other, f.home
			path := f.rollout(t, id)
			headerID := id
			if mode == "omitted" {
				headerID = ""
			} else if mode == "contradictory" || mode == "contradictory_fallback" {
				headerID = other
			}
			body := []byte(fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q,"thread_source":"user","source":"cli"}}`+"\n", headerID, f.inst.ProjectPath))
			require.NoError(t, os.WriteFile(path, body, 0600))
			store := filepath.Join(t.TempDir(), "rollout-store")
			require.NoError(t, os.Rename(filepath.Join(f.home, "sessions"), store))
			require.NoError(t, os.Symlink(store, filepath.Join(f.home, "sessions")))
			path = canonicalDir(path)
			require.Empty(t, extractCodexSessionIDFromPath(path))
			beforeInfo, err := os.Stat(path)
			require.NoError(t, err)
			var got string
			if mode == "contradictory_fallback" {
				stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 101}}, nil)
				oldNative, oldLook := procfdOpenVnodePaths, codexLsofLookPath
				t.Cleanup(func() { procfdOpenVnodePaths, codexLsofLookPath = oldNative, oldLook })
				procfdOpenVnodePaths = func(int) ([]string, error) { return []string{path}, nil }
				codexLsofLookPath = func(string) (string, error) {
					t.Fatal("identity conflict must not reach compatibility fallback")
					return "", os.ErrInvalid
				}
				got, _, err = f.inst.queryCodexSessionFromHostNativeOrLsof()
			} else {
				got, err = f.inst.acceptedCodexHostRollout(path)
			}
			if headerID != "" && headerID != id {
				require.ErrorIs(t, err, errCodexIdentityConflict)
				require.Empty(t, got)
				require.Empty(t, f.inst.resolveCodexDetectionCandidate(got, err))
			} else {
				require.NoError(t, err)
				require.Equal(t, id, got)
			}
			require.Equal(t, other, f.inst.CodexSessionID)
			reviewAssertCodexReopen(t, f.inst, other)
			after, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			require.Equal(t, body, after)
			afterInfo, statErr := os.Stat(path)
			require.NoError(t, statErr)
			require.True(t, os.SameFile(beforeInfo, afterInfo))
		})
	}
}

func TestCodexDockerAggregationExcludesOnlyKnownExec(t *testing.T) {
	oldHeaders := codexDockerRolloutHeaders
	t.Cleanup(func() { codexDockerRolloutHeaders = oldHeaders })
	codexDockerRolloutHeaders = func(_ string, paths []string) (map[string]codexRolloutHead, error) {
		heads := make(map[string]codexRolloutHead)
		for _, path := range paths {
			if head, ok := readCodexRolloutHead(path); ok {
				heads[path] = head
			}
		}
		return heads, nil
	}
	for _, mode := range []string{"known_exec_first", "known_exec_last", "two_interactive", "missing_metadata", "contradictory_exec_header"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			own, other := uniqueSID(t), uniqueSID(t)
			ownPath, otherPath := f.rollout(t, own), f.rollout(t, other)
			if mode != "two_interactive" {
				headerID := other
				if mode == "contradictory_exec_header" {
					headerID = uniqueSID(t)
				}
				body := []byte(fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q,"source":"exec"}}`+"\n", headerID, f.inst.ProjectPath))
				if mode == "missing_metadata" {
					body = []byte("not flushed yet\n")
				}
				require.NoError(t, os.WriteFile(otherPath, body, 0600))
			}
			output := ownPath + "\n" + otherPath + "\n"
			if mode == "known_exec_first" {
				output = otherPath + "\n" + ownPath + "\n"
			}
			got, err := f.inst.acceptedCodexSessionIDFromOutput([]byte(output))
			if mode == "known_exec_first" || mode == "known_exec_last" {
				require.NoError(t, err)
				require.Equal(t, own, got)
			} else {
				require.ErrorIs(t, err, errCodexProbeAmbiguous)
				require.Empty(t, got)
			}
			require.Empty(t, f.inst.CodexSessionID, "observation must not publish a binding")
		})
	}
}

func TestCodexEmptyLsofRetainsPartialNativeUncertainty(t *testing.T) {
	for _, mode := range []string{"partial_empty", "partial_selected", "unsupported_empty", "unsupported_with_path", "mixed_failure"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			path := f.rollout(t, id)
			stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 101}, {pid: 102}}, nil)
			seedCodexClaims(t, f.inst, map[string]string{})
			oldNative, oldLook, oldOutput := procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput
			t.Cleanup(func() { procfdOpenVnodePaths, codexLsofLookPath, codexLsofOutput = oldNative, oldLook, oldOutput })
			failure := errors.New("synthetic incomplete native observation")
			procfdOpenVnodePaths = func(pid int) ([]string, error) {
				switch mode {
				case "unsupported_empty":
					return nil, procfd.ErrUnsupported
				case "unsupported_with_path":
					return []string{path}, procfd.ErrUnsupported
				case "mixed_failure":
					if pid == 101 {
						return nil, procfd.ErrUnsupported
					}
					return nil, failure
				case "partial_selected":
					return []string{path}, failure
				default:
					return nil, failure
				}
			}
			codexLsofLookPath = func(string) (string, error) { return "/synthetic/lsof", nil }
			reads := 0
			codexLsofOutput = func(pid int) ([]byte, error) {
				reads++
				return codexLsofFixtureOutput(pid, nil), nil
			}
			got, missing, err := f.inst.queryCodexSessionFromHostNativeOrLsof()
			require.Empty(t, got)
			require.Empty(t, missing)
			require.Equal(t, 2, reads)
			if mode == "unsupported_empty" {
				require.NoError(t, err)
				stubCodexPaneProcessPIDs(t, nil, nil)
				require.Equal(t, id, f.inst.resolveCodexDetectionCandidate(got, err), "wholly unsupported native scans retain confirmed-cold disk recovery")
			} else {
				require.Error(t, err)
				if mode != "unsupported_with_path" {
					require.ErrorIs(t, err, failure)
				}
				require.Empty(t, f.inst.resolveCodexDetectionCandidate(got, err), "partial native evidence cannot unlock a disk guess")
			}
			require.Empty(t, f.inst.CodexSessionID)
			reviewAssertCodexReopen(t, f.inst, "")
		})
	}
}

func TestCodexEnvironmentHintRequiresHostAbsence(t *testing.T) {
	for _, mode := range []string{"host_cold", "host_live", "host_incomplete", "sandbox_host_cold", "sandbox_host_incomplete"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			bound := uniqueSID(t)
			f.inst.CodexSessionID = bound
			if mode == "sandbox_host_cold" || mode == "sandbox_host_incomplete" {
				f.inst.Sandbox = &SandboxConfig{Enabled: true}
			}
			old := codexPaneProcessPIDs
			t.Cleanup(func() { codexPaneProcessPIDs = old })
			reads := 0
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				reads++
				if mode == "host_live" {
					return []int{101}, nil
				}
				if mode == "host_incomplete" || mode == "sandbox_host_incomplete" {
					return nil, os.ErrPermission
				}
				return nil, nil
			}
			require.Equal(t, mode == "host_cold", f.inst.codexEnvironmentHintCanBind())
			if f.inst.IsSandboxed() {
				require.Zero(t, reads, "host absence cannot establish container absence")
			} else {
				require.Equal(t, 1, reads)
			}
			require.Equal(t, bound, f.inst.CodexSessionID)
			reviewAssertCodexReopen(t, f.inst, bound)
		})
	}
}

// The writer is the actual async-attempt publication path; the reader is the
// public live API used by launch. Race-enabled CI checks the shared lock.
func TestCodexAsyncPublicationAndLiveReadsShareLock(t *testing.T) {
	f := newSharedDaemonFixture(t)
	a, b := uniqueSID(t), uniqueSID(t)
	pathA := f.rollout(t, a)
	f.rollout(t, b)
	f.pane(t, nil, []string{pathA})
	seedCodexClaims(t, f.inst, nil)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for n := 0; n < 128; n++ {
			id := a
			if n%2 != 0 {
				id = b
			}
			got, err, _ := f.inst.detectCodexSessionAttempt(func() (string, string, error) { return id, "", nil })
			if err != nil || got != id {
				t.Errorf("async attempt = %q, %v", got, err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for n := 0; n < 128; n++ {
			if got := f.inst.LiveCodexThreadID(); got != "" && got != a {
				t.Errorf("foreign live confirmation %q", got)
				return
			}
		}
	}()
	close(start)
	wg.Wait()
	require.Equal(t, b, f.inst.CodexSessionID)
	require.False(t, f.inst.CodexDetectedAt.IsZero())
	reviewAssertCodexReopen(t, f.inst, b)
	before := f.inst.CodexDetectedAt
	failure := errors.New("synthetic refused async observation")
	got, err, _ := f.inst.detectCodexSessionAttempt(func() (string, string, error) { return "", "", failure })
	require.Empty(t, got)
	require.ErrorIs(t, err, failure)
	require.Equal(t, b, f.inst.CodexSessionID)
	require.Equal(t, before, f.inst.CodexDetectedAt)
}

func reviewAssertCodexReopen(t *testing.T, inst *Instance, expected string) {
	t.Helper()
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{inst}))
	require.NoError(t, storage.Close())
	db, err := statedb.Open(storage.dbPath)
	require.NoError(t, err)
	reopened := &Storage{db: db, dbPath: storage.dbPath, profile: storage.profile}
	t.Cleanup(func() { _ = reopened.Close() })
	rows, _, err := reopened.LoadLite()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, inst.ID, rows[0].ID)
	require.Equal(t, expected, rows[0].CodexSessionID)
	require.Equal(t, inst.ProjectPath, rows[0].ProjectPath)
	require.Equal(t, inst.Account, rows[0].Account)
}
