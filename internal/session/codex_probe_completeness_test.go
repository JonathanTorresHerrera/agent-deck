package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// CI-only controls. Keep these serial because the existing observation seams
// and fixture environment are package-wide. No real pane or Docker is queried.
func TestCodexPSSharedAuthorityRequiresComm(t *testing.T) {
	for _, tc := range []struct {
		name, args, comm string
		readErr          error
		codex, shared    bool
		wantErr          bool
	}{
		{"reader with daemon data and empty comm", "/opt/bin/codex tools/read-rollout app-server", "", nil, false, false, true},
		{"reader with confirmed nonowner comm", "/opt/bin/codex tools/read-rollout app-server", "/opt/bin/codex tools/read-rollout", nil, false, false, true},
		{"daemon comm denied", "/opt/bin/codex app-server", "", os.ErrPermission, false, false, true},
		{"confirmed Codex daemon", "/opt/bin/codex app-server", "/opt/bin/codex", nil, false, false, true},
		{"confirmed managed daemon", "/opt/bin/codex --managed-daemon=1", "/opt/bin/codex", nil, false, false, true},
		{"confirmed package executable", "/srv/packages/app-server-daemon/bin/server --listen", "/srv/packages/app-server-daemon/bin/server", nil, true, true, false},
		{"confirmed package Node script", "node /srv/packages/app-server-daemon/server.js", "node", nil, false, false, true},
		{"package executable comm missing", "/srv/packages/app-server-daemon/bin/server", "", nil, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			codex, shared, err := codexProcessPSProbe(tc.args, func() ([]byte, error) {
				reads++
				return []byte(tc.comm), tc.readErr
			})
			require.Equal(t, 1, reads)
			require.Equal(t, tc.codex, codex)
			require.Equal(t, tc.shared, shared)
			require.Equal(t, tc.wantErr, err != nil)
			if tc.name == "confirmed package Node script" {
				// comm confirms Node only; ps has lost its script boundaries.
				require.EqualError(t, err, "codex process probe: incomplete ps launcher arguments")
			}
		})
	}
}

func TestCodexPSUnconfirmedDaemonCannotBootstrap(t *testing.T) {
	for _, tc := range []struct {
		name, args, comm string
		wantShared       bool
	}{
		{"missing comm", "/opt/bin/codex tools/read-rollout app-server", "", false},
		{"confirmed reader", "/opt/bin/codex tools/read-rollout app-server", "/opt/bin/codex tools/read-rollout", false},
		{"confirmed daemon", "/opt/bin/codex app-server", "/opt/bin/codex", false},
		{"confirmed package daemon", "/srv/packages/app-server-daemon/bin/server --listen", "/srv/packages/app-server-daemon/bin/server", true},
		{"package_basename", "app-server --listen unix://", "/srv/packages/app-server-daemon/bin/app-server", true},
		{"basename_missing_comm", "app-server --listen unix://", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			files := []string{f.rollout(t, id), f.lock(id)}
			f.pane(t, nil, files)
			seedCodexClaims(t, f.inst, nil)
			require.Empty(t, f.inst.codexSharedDaemonEvidence(nil, files), "even a confirmed shared daemon cannot bootstrap an unbound pane")
			previousPaths := codexPaneOpenPaths
			codexPaneOpenPaths = (*Instance).openCodexProcessPaths
			t.Cleanup(func() { codexPaneOpenPaths = previousPaths })
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				codex, shared, err := codexProcessPSProbe(tc.args, func() ([]byte, error) {
					return []byte(tc.comm), nil
				})
				if err != nil || !codex {
					return nil, err
				}
				return []codexPaneProcess{{pid: 101, shared: shared}}, nil
			}
			reads := 0
			codexProcessOpenFiles = func(pid int) ([]string, error) {
				require.True(t, tc.wantShared, "unconfirmed PS identity must not reach descriptor admission")
				require.Equal(t, 101, pid)
				reads++
				return files, nil
			}
			paths, err := f.inst.openCodexProcessPaths()
			if tc.wantShared {
				require.NoError(t, err)
				require.Empty(t, paths)
				require.Equal(t, 1, reads)
				require.Empty(t, f.inst.LiveCodexThreadID())
			} else {
				require.Error(t, err)
				require.Empty(t, paths)
				require.Empty(t, f.inst.LiveCodexThreadID())
				require.Zero(t, reads)
			}
			require.Empty(t, f.inst.CodexSessionID, "observation never writes a binding")
			if tc.wantShared {
				f.inst.CodexSessionID = id
				require.Equal(t, id, f.inst.LiveCodexThreadID(), "confirmed shared evidence still confirms the same existing binding")
				require.Equal(t, id, f.inst.CodexSessionID)
			}
		})
	}
}

func TestCodexHostProcRotationRejectsIncompleteDiscovery(t *testing.T) {
	if !procFSAvailable() {
		t.Skip("needs the current test process's own /proc descriptors")
	}
	for _, incomplete := range []bool{true, false} {
		name := "complete"
		if incomplete {
			name = "incomplete"
		}
		t.Run(name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			wantID := uniqueSID(t)
			file, err := os.Open(f.rollout(t, wantID))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, file.Close()) })
			// This is the test's retained descriptor, not a foreign process or
			// synthetic PID. Prove the positive read before injecting discovery.
			id, err := f.inst.extractCodexSessionIDFromProcFD(os.Getpid())
			require.NoError(t, err)
			require.Equal(t, wantID, id)
			previous := codexPaneProcesses
			t.Cleanup(func() { codexPaneProcesses = previous })
			failure := errors.New("synthetic incomplete process discovery")
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				procs := []codexPaneProcess{{pid: os.Getpid()}}
				if incomplete {
					return procs, failure
				}
				return procs, nil
			}
			id, err = f.inst.queryCodexSessionFromHostProcFD()
			if incomplete {
				require.ErrorIs(t, err, failure)
				require.Empty(t, id)
			} else {
				require.NoError(t, err)
				require.Equal(t, wantID, id)
			}
			require.Empty(t, f.inst.CodexSessionID)
		})
	}
}

func TestCodexHostNativeRotationRejectsIncompleteDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		incomplete, shared, positive bool
		wantReads                    int
	}{
		{"partial list with native match", true, false, true, 0},
		{"partial list without native match", true, false, false, 0},
		{"complete own match", false, false, true, 1},
		{"complete own absence", false, false, false, 1},
		{"complete shared excluded", false, true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			wantID := uniqueSID(t)
			rollout := f.rollout(t, wantID)
			previousProcs, previousNative := codexPaneProcesses, procfdOpenVnodePaths
			t.Cleanup(func() { codexPaneProcesses, procfdOpenVnodePaths = previousProcs, previousNative })
			failure := errors.New("synthetic incomplete process discovery")
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				procs := []codexPaneProcess{{pid: 101, shared: tc.shared}}
				if tc.incomplete {
					return procs, failure
				}
				return procs, nil
			}
			reads := 0
			procfdOpenVnodePaths = func(pid int) ([]string, error) {
				reads++
				require.Equal(t, 101, pid)
				if tc.positive {
					return []string{rollout}, nil
				}
				return nil, nil
			}
			// Neither an incomplete list nor a complete native answer may
			// fall through to a real lsof invocation on this synthetic fixture.
			t.Setenv("PATH", t.TempDir())
			id, missing, err := f.inst.queryCodexSessionFromHostNativeOrLsof()
			require.Empty(t, missing)
			require.Equal(t, tc.wantReads, reads)
			if tc.incomplete {
				require.ErrorIs(t, err, failure)
				require.Empty(t, id)
			} else {
				require.NoError(t, err)
				if tc.positive && !tc.shared {
					require.Equal(t, wantID, id)
				} else {
					require.Empty(t, id)
				}
			}
			require.Empty(t, f.inst.CodexSessionID)
		})
	}
}

func TestCodexDockerProcProbeSkipsConfirmedUnrelatedExecutable(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
		exe  string
	}{
		{"probe shell with Codex script data", []string{"sh", "-lc", "classify codex /srv/app-server-daemon/example"}, "/usr/bin/dash"},
		{"rollout reader", []string{"tail", "-f", containerProbeRider}, "/usr/bin/tail"},
		{"unrelated Node script", []string{"node", "/opt/helper.js", containerProbeRider}, "/usr/bin/node"},
		{"unrelated Node script with maps", []string{"node", "--enable-source-maps", "/opt/First Last/helper.mjs", "/opt/codex.js"}, "/usr/bin/node"},
		{"unrelated NodeJS script", []string{"nodejs", "/opt/helper.cjs", "app-server"}, "/usr/bin/nodejs"},
		{"unrelated executable with spaces", []string{"/opt/Agent Tools/reader", containerProbeRider}, "/opt/Agent Tools/reader"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", tc.argv, containerProbeRider)
			exe := filepath.Join(f.root, "100", "exe")
			require.NoError(t, os.Symlink(tc.exe, exe))
			out, calls := f.probe(t)
			require.Empty(t, out, "a confirmed unrelated executable proves no owned rollout here")
			require.Equal(t, exe+"\n", calls, "only executable identity is inspected, never unrelated FDs")
			f.writeProcess(t, "200", []string{"codex", "resume"}, containerProbeOwn)
			writeContainerProbeExecutable(t, filepath.Join(f.root, "200"), "/opt/bin/codex")
			out, calls = f.probe(t)
			require.Equal(t, containerProbeOwn, out)
			require.Equal(t, exe+"\n"+exe+"\n"+filepath.Join(f.root, "200", "exe")+"\n"+filepath.Join(f.root, "200", "fd", "3")+"\n", calls)
		})
	}
}

func TestCodexDockerProcProbeKeepsUnresolvedExecutableIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name, exe string
		readFails bool
	}{
		{"missing identity", "", false},
		{"relative identity", "reader", false},
		{"deleted identity", "/usr/bin/reader (deleted)", false},
		{"Codex identity behind other argv", "/opt/bin/codex", false},
		{"possible Codex wrapper", "/opt/bin/codex-wrapper", false},
		{"Node identity behind other argv", "/usr/bin/node", false},
		{"NodeJS identity behind other argv", "/usr/bin/nodejs", false},
		{"package identity behind other argv", "/srv/packages/app-server-daemon/bin/server", false},
		{"readlink fails", "/usr/bin/tail", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerOwnerProbeFixture(t)
			f.writeProcess(t, "100", []string{"reader", containerProbeRider}, containerProbeRider)
			exe := filepath.Join(f.root, "100", "exe")
			if tc.exe != "" {
				require.NoError(t, os.Symlink(tc.exe, exe))
			}
			if tc.readFails {
				t.Setenv("PROBE_REAL_READLINK", filepath.Join(t.TempDir(), "missing-readlink"))
			}
			out, calls := f.probe(t)
			require.Equal(t, codexProbeIncompleteSentinel, out)
			if tc.exe == "" {
				require.Empty(t, calls)
			} else {
				require.Equal(t, exe+"\n", calls)
			}
			require.NotContains(t, calls, string(filepath.Separator)+"fd"+string(filepath.Separator))
		})
	}
}
