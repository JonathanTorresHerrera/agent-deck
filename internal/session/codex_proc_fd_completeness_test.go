package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// CI-only synthetic FD observations. These tests do not inspect foreign
// processes, and the observation seams are restored before each case returns.
func TestCodexProcFDScanRejectsUnreadableOpenDescriptors(t *testing.T) {
	for _, tc := range []struct {
		name, failedFD string
		closed         bool
	}{
		{"unreadable before rollout", "1", false},
		{"unreadable after rollout", "3", false},
		{"closed descriptor", "3", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			rollout := f.rollout(t, id)
			dir := t.TempDir()
			for _, name := range []string{"1", "2", "3"} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
			}
			reads := 0
			targets, scanErr := codexRotationFDTargetsIn(dir, func(path string) (string, error) {
				reads++
				if filepath.Base(path) == tc.failedFD {
					if tc.closed {
						require.NoError(t, os.Remove(path))
						return "", os.ErrNotExist
					}
					_, err := os.Stat(path)
					require.NoError(t, err, "the unreadable descriptor still exists")
					return "", os.ErrPermission
				}
				if filepath.Base(path) == "2" {
					return rollout, nil
				}
				return "pipe:[synthetic]", nil
			})
			require.Equal(t, 3, reads, "a positive rollout must not short-circuit the FD scan")
			require.Contains(t, targets, rollout)
			previous := codexRotationFDTargets
			t.Cleanup(func() { codexRotationFDTargets = previous })
			codexRotationFDTargets = func(pid int) ([]string, error) {
				require.Equal(t, 101, pid)
				return targets, scanErr
			}
			got, err := f.inst.extractCodexSessionIDFromProcFD(101)
			if tc.closed {
				require.NoError(t, err)
				require.Equal(t, id, got)
			} else {
				require.ErrorIs(t, err, os.ErrPermission)
				require.Empty(t, got)
			}
			require.Empty(t, f.inst.CodexSessionID)
		})
	}
}

func TestCodexProcRotationRequiresEveryOwnDescriptorScan(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failedPID int
		shared    bool
	}{
		{"complete own scans", 0, false},
		{"incomplete before positive", 101, false},
		{"incomplete after positive", 102, false},
		{"shared files excluded", 102, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			rollout := f.rollout(t, id)
			previousProcs, previousFDs := codexPaneProcesses, codexRotationFDTargets
			t.Cleanup(func() { codexPaneProcesses, codexRotationFDTargets = previousProcs, previousFDs })
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				return []codexPaneProcess{{pid: 101}, {pid: 102, shared: tc.shared}}, nil
			}
			failure := errors.New("synthetic still-open descriptor denied")
			var reads []int
			codexRotationFDTargets = func(pid int) ([]string, error) {
				reads = append(reads, pid)
				if pid == tc.failedPID {
					return []string{rollout}, failure
				}
				return []string{rollout}, nil
			}
			got, err := f.inst.queryCodexSessionFromHostProcFD()
			if tc.shared {
				require.Equal(t, []int{101}, reads)
			} else {
				require.Equal(t, []int{101, 102}, reads)
			}
			if tc.failedPID != 0 && !tc.shared {
				require.ErrorIs(t, err, failure)
				require.Empty(t, got)
			} else {
				require.NoError(t, err)
				require.Equal(t, id, got)
			}
			require.Empty(t, f.inst.CodexSessionID)
		})
	}
}
