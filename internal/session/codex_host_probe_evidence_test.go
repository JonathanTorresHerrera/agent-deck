package session

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCodexHostExtensionlessNodeLauncherRemainsIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name    string
		argv    []string
		owner   bool
		wantErr bool
	}{
		{"extensionless", []string{"node", "/opt/bin/codex", "resume", "A"}, false, true},
		{"extensionless_exe", []string{"nodejs", "/opt/bin/Codex.exe", "resume", "A"}, false, true},
		{"extensionless_source_maps", []string{"node", "--enable-source-maps", "/opt/bin/codex", "resume", "A"}, false, true},
		{"supported_script", []string{"node", "/opt/bin/codex.js", "resume", "A"}, true, false},
		{"supported_spaced_script", []string{"node", "/opt/Agent Tools/codex.js", "resume", "A"}, true, false},
		{"unrelated_script", []string{"node", "/opt/worker", "resume", "A"}, false, false},
		{"unrelated_script_data", []string{"node", "/opt/worker", "codex", "resume", "A"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared, err := codexProcessProcKind([]byte(strings.Join(tc.argv, "\x00")+"\x00"), func() (string, error) {
				return "/usr/bin/node", nil
			})
			require.Equal(t, tc.owner, codex)
			require.False(t, shared)
			require.Equal(t, tc.wantErr, err != nil, "unsupported Codex launchers cannot prove a cold pane")
		})
	}
}

func TestCodexPSExecutableBoundaryRetainsUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name, comm, args string
		owner, shared    bool
		wantErr          bool
	}{
		{"basename_spaced_daemon", "codex", "/opt/Agent Tools/codex app-server --listen unix://", false, false, true},
		{"absolute_comm_spaced_daemon", "/opt/bin/codex", "/opt/Agent Tools/codex app-server --listen unix://", false, false, true},
		{"codex_named_fragment", "codex", "/opt/Agent codex app-server", false, false, true},
		{"first_fragment_named_codex", "codex", "/opt/codex Tools/codex app-server", false, false, true},
		{"absolute_comm_first_fragment_named_codex", "/opt/bin/codex", "/opt/codex Tools/codex app-server", false, false, true},
		{"relative_spaced_path", "codex", "codex Tools/codex app-server", false, false, true},
		{"partial_comm_prefix", "/opt/bin/codex", "/opt/bin/codex-reader app-server", false, false, true},
		{"spaced_ordinary_unknown_boundary", "codex", "/opt/Agent Tools/codex resume", false, false, true},
		{"complete_spaced_executable", "/opt/Agent Tools/codex", "/opt/Agent Tools/codex resume", true, false, false},
		{"basename_single_token_owner", "codex", "/usr/bin/codex resume A", true, false, false},
		{"absolute_comm_single_token_owner", "/opt/bin/codex", "/usr/bin/codex resume A", true, false, false},
		{"basename_single_token_daemon", "codex", "/usr/bin/codex app-server", false, false, true},
		{"absolute_comm_single_token_daemon", "/opt/bin/codex", "/usr/bin/codex app-server", false, false, true},
		{"package_executable_argv_alias", "/srv/app-server-daemon/bin/server", "worker --listen unix://", true, true, false},
		// Spaced data loses its token boundary in ps. A later daemon marker
		// keeps this unsupported layout uncertain, without granting ownership.
		{"unrelated_script_data", "/usr/bin/less", "/usr/bin/less /opt/Agent Tools/codex app-server", false, false, true},
		{"unrelated_plain_data", "/usr/bin/less", "/usr/bin/less /opt/Agent Tools/codex resume", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared, err := codexProcessPSProbe(tc.args, func() ([]byte, error) {
				return []byte(tc.comm), nil
			})
			require.Equal(t, tc.owner, codex)
			require.Equal(t, tc.shared, shared)
			require.Equal(t, tc.wantErr, err != nil)
			argv, argvErr := CodexArgvFromPS(tc.comm, tc.args)
			if tc.wantErr {
				require.ErrorIs(t, argvErr, ErrCodexPSArgvUncertain, "notification routing must retain probe uncertainty")
				require.Nil(t, argv)
			} else {
				require.NoError(t, argvErr)
			}
			if strings.Contains(tc.name, "single_token_daemon") {
				// Keep daemon-command recognition, while refusing the existing
				// ps ambiguity between a command and one spaced prompt argument.
				require.True(t, IsCodexAppServerArgv(ArgvFromPS(tc.comm, tc.args)))
				require.EqualError(t, err, "codex process probe: incomplete ps launcher arguments")
			}
		})
	}
}

func TestCodexHostUncertainLauncherPreservesBinding(t *testing.T) {
	for _, tc := range []struct {
		name     string
		classify func() (bool, bool, error)
	}{
		{"extensionless_node", func() (bool, bool, error) {
			return codexProcessProcKind([]byte("node\x00/opt/bin/codex\x00resume\x00A\x00"), func() (string, error) {
				return "/usr/bin/node", nil
			})
		}},
		{"spaced_ps_executable", func() (bool, bool, error) {
			return codexProcessPSProbe("/opt/Agent Tools/codex app-server", func() ([]byte, error) {
				return []byte("codex"), nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			rollout := f.rollout(t, id)
			f.inst.CodexSessionID = id
			beforeHome := f.inst.runtimeCodexHome
			before, err := os.ReadFile(rollout)
			require.NoError(t, err)
			beforeInfo, err := os.Stat(rollout)
			require.NoError(t, err)
			stubCodexPaneProcesses(t, nil, nil)
			oldExists := codexPaneExists
			t.Cleanup(func() { codexPaneExists = oldExists })
			codexPaneExists = func(*Instance) bool { return true }
			probe := func() ([]codexPaneProcess, error) {
				codex, shared, err := tc.classify()
				if !codex {
					return nil, err
				}
				return []codexPaneProcess{{pid: 101, shared: shared}}, err
			}
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) { return probe() }
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				procs, err := probe()
				var pids []int
				for _, proc := range procs {
					pids = append(pids, proc.pid)
				}
				return pids, err
			}
			fileReads := 0
			codexProcessOpenFiles = func(int) ([]string, error) {
				fileReads++
				return []string{rollout, f.lock(id)}, nil
			}
			got, err := resolveCurrentCodexIdentity(f.inst, nil)
			require.Error(t, err)
			require.Empty(t, got)
			require.Empty(t, f.inst.LiveCodexThreadID())
			require.True(t, codexPaneMayRunCodex(f.inst), "uncertainty must not certify the pane is cold")
			require.Zero(t, fileReads, "unsupported launcher evidence must not admit descriptors")
			require.Equal(t, id, f.inst.CodexSessionID)
			require.Equal(t, beforeHome, f.inst.runtimeCodexHome)
			after, err := os.ReadFile(rollout)
			require.NoError(t, err)
			afterInfo, err := os.Stat(rollout)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.True(t, os.SameFile(beforeInfo, afterInfo))
		})
	}
}

// CI-only source regressions. These tests use synthetic process observations,
// never a real pane, process scan or process lifecycle. Keep them serial: the
// existing observation seams and fixture environment are package-wide.
func TestCodexPSProbeRequiresCommForPaneOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, args, comm string
		readErr          error
		reads            int
		codex, shared    bool
		wantErr          bool
	}{
		{"reader executable contains codex prefix", "/opt/bin/codex tools/read-rollout --follow", "/opt/bin/codex tools/read-rollout", nil, 1, false, false, false},
		{"ordinary comm missing", "/opt/bin/codex resume", "", nil, 1, false, false, true},
		{"ordinary comm denied", "/opt/bin/codex resume", "", os.ErrPermission, 1, false, false, true},
		{"confirmed ordinary executable", "/opt/bin/codex resume", "/opt/bin/codex", nil, 1, true, false, false},
		{"confirmed ordinary basename", "/opt/bin/codex resume", "codex", nil, 1, true, false, false},
		{"confirmed node script", "node /opt/bin/codex.js resume", "node", nil, 1, false, false, true},
		{"recognized daemon stays excluded", "/opt/bin/codex app-server", "/opt/bin/codex", nil, 1, false, false, true},
		{"unrelated executable", "/usr/bin/tail -f /tmp/rollout", "/usr/bin/tail", nil, 1, false, false, false},
		{"blank_native_args", "", "/opt/bin/codex", nil, 1, false, false, true},
		{"whitespace_native_args", " \t\n", "/opt/bin/codex", nil, 1, false, false, true},
		{"blank_package_args", "", "/srv/app-server-daemon/bin/app-server", nil, 1, false, false, true},
		{"blank_unrelated_args", "", "/usr/bin/tail", nil, 1, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			codex, shared, err := codexProcessPSProbe(tc.args, func() ([]byte, error) {
				reads++
				return []byte(tc.comm), tc.readErr
			})
			require.Equal(t, tc.reads, reads)
			require.Equal(t, tc.codex, codex)
			require.Equal(t, tc.shared, shared)
			require.Equal(t, tc.wantErr, err != nil)
			if tc.name == "confirmed node script" || tc.name == "recognized daemon stays excluded" {
				// comm proves the image, not script or daemon-command boundaries.
				require.EqualError(t, err, "codex process probe: incomplete ps launcher arguments")
			}
		})
	}
}

func TestCodexPSBlankEvidenceRefusesOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, args, comm string
	}{
		{"native", "", "/opt/bin/codex"},
		{"native_whitespace", " \t\n", "/opt/bin/codex"},
		{"package", "", "/srv/app-server-daemon/bin/app-server"},
		{"unrelated", "", "/usr/bin/tail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			rollout := f.rollout(t, id)
			f.inst.CodexSessionID = id
			beforeHome := f.inst.runtimeCodexHome
			before, err := os.ReadFile(rollout)
			require.NoError(t, err)
			beforeInfo, err := os.Stat(rollout)
			require.NoError(t, err)
			stubCodexPaneProcesses(t, nil, nil)
			oldExists := codexPaneExists
			t.Cleanup(func() { codexPaneExists = oldExists })
			codexPaneExists = func(*Instance) bool { return true }
			commReads, fileReads := 0, 0
			probe := func() ([]codexPaneProcess, error) {
				codex, shared, err := codexProcessPSProbe(tc.args, func() ([]byte, error) {
					commReads++
					return []byte(tc.comm), nil
				})
				if !codex {
					return nil, err
				}
				return []codexPaneProcess{{pid: 101, shared: shared}}, err
			}
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) { return probe() }
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				procs, err := probe()
				var pids []int
				for _, proc := range procs {
					pids = append(pids, proc.pid)
				}
				return pids, err
			}
			codexProcessOpenFiles = func(int) ([]string, error) {
				fileReads++
				return []string{rollout, f.lock(id)}, nil
			}
			got, err := resolveCurrentCodexIdentity(f.inst, nil)
			require.Error(t, err)
			require.Empty(t, got, "blank command text cannot certify a cached binding")
			require.Empty(t, f.inst.LiveCodexThreadID())
			require.Positive(t, commReads)
			require.Zero(t, fileReads, "blank command text must never admit process descriptors")
			require.Equal(t, id, f.inst.CodexSessionID)
			require.Equal(t, beforeHome, f.inst.runtimeCodexHome)
			after, err := os.ReadFile(rollout)
			require.NoError(t, err)
			afterInfo, err := os.Stat(rollout)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.True(t, os.SameFile(beforeInfo, afterInfo))
		})
	}
}

func TestCodexPSReaderCannotSuppressSoleDaemonThread(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)
	hostFiles := []string{f.rollout(t, host), f.lock(host)}
	f.pane(t, []string{f.rollout(t, rider), f.lock(rider)}, hostFiles)
	seedCodexClaims(t, f.inst, nil)
	previousPaths := codexPaneOpenPaths
	codexPaneOpenPaths = (*Instance).openCodexProcessPaths
	t.Cleanup(func() { codexPaneOpenPaths = previousPaths })
	codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
		codex, shared, err := codexProcessPSProbe("/opt/bin/codex tools/read-rollout --follow", func() ([]byte, error) {
			return []byte("/opt/bin/codex tools/read-rollout"), nil
		})
		procs := []codexPaneProcess{{pid: 101, shared: true}}
		if codex {
			procs = append(procs, codexPaneProcess{pid: 100, shared: shared})
		}
		return procs, err
	}
	reads := 0
	codexProcessOpenFiles = func(pid int) ([]string, error) {
		require.Equal(t, 101, pid, "the non-Codex reader must never enter descriptor admission")
		reads++
		return hostFiles, nil
	}
	paths, err := f.inst.openCodexProcessPaths()
	require.NoError(t, err)
	require.Empty(t, paths)
	require.Equal(t, 1, reads)
	require.Empty(t, f.inst.LiveCodexThreadID(), "rejecting a non-Codex reader does not establish ownership of the daemon thread")
	require.Empty(t, f.inst.CodexSessionID, "observation must not write a binding")

	f.inst.CodexSessionID = host
	paths, err = f.inst.openCodexProcessPaths()
	require.NoError(t, err)
	require.Equal(t, hostFiles, paths)
	require.Equal(t, host, f.inst.LiveCodexThreadID(), "reader evidence must not suppress confirmation of the same existing binding")
	require.Equal(t, host, f.inst.CodexSessionID)
}

func TestCodexDaemonFDUncertaintyRetainsOnlyCompleteOwnEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, own, want                     string
		listingError, ownError, daemonError bool
		bound                               bool
	}{
		{"daemon failure keeps own", "one", "own", false, false, true, false},
		{"daemon failure with no own cannot bootstrap", "none", "none", false, false, true, false},
		{"daemon failure cannot resolve ambiguous own", "two", "none", false, false, true, false},
		{"own failure withholds both", "one", "none", false, true, false, false},
		{"both FD failures withhold both", "one", "none", false, true, true, false},
		{"listing failure withholds own", "one", "none", true, false, false, false},
		{"complete own still wins", "one", "own", false, false, false, false},
		{"complete sole daemon cannot bootstrap", "none", "none", false, false, false, false},
		{"failed daemon cannot confirm existing binding", "none", "none", false, false, true, true},
		{"complete sole daemon confirms existing binding", "none", "daemon", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			ownID, otherOwnID, daemonID := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			var own []string
			if tc.own != "none" {
				own = []string{f.rollout(t, ownID), f.lock(ownID)}
			}
			if tc.own == "two" {
				own = append(own, f.rollout(t, otherOwnID), f.lock(otherOwnID))
			}
			shared := []string{f.rollout(t, daemonID), f.lock(daemonID)}
			f.pane(t, own, shared)
			seedCodexClaims(t, f.inst, nil)
			originalBinding := ""
			if tc.bound {
				originalBinding = daemonID
				f.inst.CodexSessionID = originalBinding
			}
			previousPaths := codexPaneOpenPaths
			codexPaneOpenPaths = (*Instance).openCodexProcessPaths
			t.Cleanup(func() { codexPaneOpenPaths = previousPaths })
			listingFailure := errors.New("synthetic incomplete process list")
			ownFailure := errors.New("synthetic own descriptor lost")
			daemonFailure := errors.New("synthetic daemon descriptor lost")
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				procs := []codexPaneProcess{{pid: 100}, {pid: 101, shared: true}}
				if tc.listingError {
					return procs, listingFailure
				}
				return procs, nil
			}
			ownReads := 0
			codexProcessOpenFiles = func(pid int) ([]string, error) {
				if pid == 100 {
					ownReads++
					if tc.own == "two" && ownReads > 1 {
						return own[:2], nil // A refresh cannot erase the first A+B conflict.
					}
					if tc.ownError {
						return own, ownFailure
					}
					return own, nil
				}
				require.Equal(t, 101, pid)
				if tc.daemonError {
					return shared, daemonFailure
				}
				return shared, nil
			}
			paths, err := f.inst.openCodexProcessPaths()
			if tc.listingError {
				require.ErrorIs(t, err, listingFailure)
			} else if tc.ownError {
				require.ErrorIs(t, err, ownFailure)
			} else if tc.own == "two" {
				// The first observation names two own threads: the adapter
				// carries that refusal instead of a re-readable path list.
				require.ErrorIs(t, err, errCodexIdentityConflict)
			} else {
				require.NoError(t, err)
			}
			if tc.want == "daemon" {
				require.Equal(t, shared, paths)
			} else {
				require.Equal(t, own, paths, "partial daemon files must never be appended")
			}
			want := ""
			if tc.want == "own" {
				want = ownID
			} else if tc.want == "daemon" {
				want = daemonID
			}
			if tc.own == "two" {
				require.Equal(t, 1, ownReads)
			}
			ownReads = 0
			require.Equal(t, want, f.inst.LiveCodexThreadID())
			if tc.own == "two" {
				require.Equal(t, 1, ownReads)
			}
			ownReads = 0
			id, live := f.inst.liveCodexBootstrapEvidence()
			require.Equal(t, want, id)
			if tc.own == "two" {
				require.Equal(t, 1, ownReads)
			}
			require.True(t, live, "a failed daemon scan never proves the pane is absent")
			require.Equal(t, originalBinding, f.inst.CodexSessionID, "read-only observation must not write a binding")
		})
	}
}
