package session

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// CI-only deterministic observations: no live pane or process is inspected.
// The synthetic writer opens its lock during the shared scan, after the first
// own snapshot. Keep these serial because the observation seams are global.
func TestCodexSharedAdmissionRefreshesOwnLockAfterDaemonScan(t *testing.T) {
	for _, newProcess := range []bool{false, true} {
		name := "existing-own-process"
		if newProcess {
			name = "new-own-process"
		}
		t.Run(name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			ownID, daemonID := uniqueSID(t), uniqueSID(t)
			shared := []string{f.rollout(t, daemonID), f.lock(daemonID)}
			f.pane(t, nil, shared)
			seedCodexClaims(t, f.inst, nil)
			require.Empty(t, f.inst.codexSharedDaemonEvidence(nil, shared), "an unbound pane cannot adopt a daemon from empty own evidence")
			previousPaths := codexPaneOpenPaths
			codexPaneOpenPaths = (*Instance).openCodexProcessPaths
			t.Cleanup(func() { codexPaneOpenPaths = previousPaths })
			var lock *os.File
			t.Cleanup(func() {
				if lock != nil {
					require.NoError(t, lock.Close())
				}
			})
			lists := 0
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				lists++
				if newProcess && lock == nil {
					return []codexPaneProcess{{pid: 101, shared: true}}, nil
				}
				return []codexPaneProcess{{pid: 100}, {pid: 101, shared: true}}, nil
			}
			var reads []int
			codexProcessOpenFiles = func(pid int) ([]string, error) {
				reads = append(reads, pid)
				if pid == 100 {
					if lock == nil {
						return nil, nil
					}
					_, err := lock.Stat()
					require.NoError(t, err, "the own writer lock remains open")
					return []string{lock.Name()}, nil
				}
				require.Equal(t, 101, pid)
				if lock == nil {
					var err error
					lock, err = os.OpenFile(f.lock(ownID), os.O_CREATE|os.O_RDWR, 0o600)
					require.NoError(t, err)
				}
				return shared, nil
			}

			paths, err := f.inst.openCodexProcessPaths()
			require.NoError(t, err)
			require.Equal(t, []string{f.lock(ownID)}, paths)
			require.Equal(t, 2, lists, "admission must rediscover processes after the daemon scan")
			if newProcess {
				require.Equal(t, []int{101, 100}, reads)
			} else {
				require.Equal(t, []int{100, 101, 100}, reads)
			}
			require.Equal(t, ownID, f.inst.LiveCodexThreadID())
			id, live := f.inst.liveCodexBootstrapEvidence()
			require.True(t, live)
			require.Equal(t, ownID, id, "bootstrap must not receive the daemon conversation")
			require.Empty(t, f.inst.CodexSessionID, "observations never write a binding")
		})
	}
}

func TestCodexSharedAdmissionRejectsOwnLockOpenedAfterRefresh(t *testing.T) {
	f := newSharedDaemonFixture(t)
	ownID, daemonID := uniqueSID(t), uniqueSID(t)
	shared := []string{f.rollout(t, daemonID), f.lock(daemonID)}
	f.pane(t, nil, shared)
	seedCodexClaims(t, f.inst, nil)
	previousPaths := codexPaneOpenPaths
	codexPaneOpenPaths = (*Instance).openCodexProcessPaths
	t.Cleanup(func() { codexPaneOpenPaths = previousPaths })
	var lock *os.File
	t.Cleanup(func() {
		if lock != nil {
			require.NoError(t, lock.Close())
		}
	})
	lists, ownReads := 0, 0
	codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
		lists++
		return []codexPaneProcess{{pid: 100}, {pid: 101, shared: true}}, nil
	}
	var reads []int
	codexProcessOpenFiles = func(pid int) ([]string, error) {
		reads = append(reads, pid)
		if pid == 101 {
			return shared, nil
		}
		require.Equal(t, 100, pid)
		ownReads++
		var snapshot []string
		if lock != nil {
			snapshot = []string{lock.Name()}
		}
		if ownReads == 2 {
			// Capture the final empty snapshot, then open the own writer lock
			// before admission receives it. Another finite scan is no fence.
			require.Empty(t, snapshot)
			var err error
			lock, err = os.OpenFile(f.lock(ownID), os.O_CREATE|os.O_RDWR, 0o600)
			require.NoError(t, err)
		}
		return snapshot, nil
	}

	paths, err := f.inst.openCodexProcessPaths()
	require.NoError(t, err)
	require.Empty(t, paths, "a stale final snapshot must not authorize the daemon conversation")
	require.Equal(t, 2, lists)
	require.Equal(t, []int{100, 101, 100}, reads)
	require.NotNil(t, lock)
	_, err = lock.Stat()
	require.NoError(t, err, "the own writer lock opened after the snapshot remains held")
	require.Empty(t, codexRolloutPathInHome(ownID, f.home), "the own composer has no rollout")
	require.Empty(t, f.inst.CodexSessionID, "refusal never writes the daemon binding")

	// A later observation sees the pane's real own lock and may bootstrap it,
	// even though its rollout has not been created yet.
	require.Equal(t, ownID, f.inst.LiveCodexThreadID())
	id, live := f.inst.liveCodexBootstrapEvidence()
	require.True(t, live)
	require.Equal(t, ownID, id)
	require.Empty(t, f.inst.CodexSessionID, "observations never write a binding")
}

func TestCodexSharedAdmissionRejectsIncompleteOwnRefresh(t *testing.T) {
	for _, discoveryFails := range []bool{false, true} {
		name := "descriptor-refresh"
		if discoveryFails {
			name = "process-refresh"
		}
		t.Run(name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			ownID, daemonID := uniqueSID(t), uniqueSID(t)
			shared := []string{f.rollout(t, daemonID), f.lock(daemonID)}
			f.pane(t, nil, shared)
			seedCodexClaims(t, f.inst, nil)
			failure := errors.New("synthetic incomplete own refresh")
			previousPaths := codexPaneOpenPaths
			codexPaneOpenPaths = (*Instance).openCodexProcessPaths
			t.Cleanup(func() { codexPaneOpenPaths = previousPaths })
			daemonRead := false
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				procs := []codexPaneProcess{{pid: 100}, {pid: 101, shared: true}}
				if daemonRead && discoveryFails {
					return procs, failure
				}
				return procs, nil
			}
			codexProcessOpenFiles = func(pid int) ([]string, error) {
				if pid == 101 {
					daemonRead = true
					return shared, nil
				}
				require.Equal(t, 100, pid)
				if daemonRead {
					if !discoveryFails {
						return []string{f.lock(ownID)}, failure
					}
					return []string{f.lock(ownID)}, nil
				}
				return nil, nil
			}
			paths, err := f.inst.openCodexProcessPaths()
			require.ErrorIs(t, err, failure)
			require.Equal(t, []string{f.lock(ownID)}, paths, "retain partial own evidence, never append daemon files")
			daemonRead = false
			require.Empty(t, f.inst.LiveCodexThreadID())
			require.True(t, daemonRead, "the live observation must reach the daemon scan before its refresh fails")
			require.Empty(t, f.inst.CodexSessionID)
		})
	}
}
