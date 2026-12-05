package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Root cause C, second path (WO-DECK-CODEX-DELIVERY-01 follow-up). Codex's
// shared app-server daemon is a child of the first TUI in its CODEX_HOME, so
// it runs in that host session's pane tree and holds the rollout and writer
// lock of every thread it serves, riders' included. The pane probes must not
// read those files as the host pane's own.

type sharedDaemonFixture struct {
	inst *Instance
	home string
}

func newSharedDaemonFixture(t *testing.T) sharedDaemonFixture {
	t.Helper()
	inst, home := newCodexGateInstance(t)
	require.NoError(t, os.MkdirAll(filepath.Join(home, "thread-writer-locks"), 0o700))
	inst.LastStartedAt = time.Now().Add(-time.Hour)
	return sharedDaemonFixture{inst: inst, home: home}
}

// rollout writes a user rollout in the instance's project, last written two
// days before this launch, so the disk branch's launch window never sees it.
func (f sharedDaemonFixture) rollout(t *testing.T, id string) string {
	t.Helper()
	return writeRollout(t, f.home, id, f.inst.ProjectPath, "", "", time.Now().Add(-48*time.Hour))
}

func (f sharedDaemonFixture) subagentRollout(t *testing.T, id, parent string) string {
	t.Helper()
	return writeRollout(t, f.home, id, f.inst.ProjectPath, parent, "", time.Now().Add(-48*time.Hour))
}

func (f sharedDaemonFixture) lock(id string) string {
	return filepath.Join(f.home, "thread-writer-locks", id+".lock")
}

// pane makes the host pane run a Codex TUI (pid 100) holding tuiFiles and the
// shared daemon (pid 101) holding daemonFiles.
func (f sharedDaemonFixture) pane(t *testing.T, tuiFiles, daemonFiles []string) {
	t.Helper()
	stubCodexPaneProcesses(t,
		[]codexPaneProcess{{pid: 100}, {pid: 101, shared: true}},
		map[int][]string{100: tuiFiles, 101: daemonFiles})
}

// stubCodexPaneProcesses makes procs the pane's Codex processes, each holding
// files[pid] open, and keeps the pid-only seam consistent with them.
func stubCodexPaneProcesses(t *testing.T, procs []codexPaneProcess, files map[int][]string) {
	t.Helper()
	restoreProcs, restoreFiles := codexPaneProcesses, codexProcessOpenFiles
	t.Cleanup(func() { codexPaneProcesses, codexProcessOpenFiles = restoreProcs, restoreFiles })
	codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) { return procs, nil }
	codexProcessOpenFiles = func(pid int) ([]string, error) { return files[pid], nil }
	pids := make([]int, 0, len(procs))
	for _, p := range procs {
		pids = append(pids, p.pid)
	}
	stubCodexPaneProcessPIDs(t, pids, nil)
}

// holdFilesOpen starts a process that keeps paths open, in order, from
// descriptor 3 up, until the test ends, and returns its pid.
func holdFilesOpen(t *testing.T, paths ...string) int {
	t.Helper()
	if !procFSAvailable() {
		t.Skip("needs /proc")
	}
	files := make([]*os.File, 0, len(paths))
	closeFiles := func() {
		for _, file := range files {
			_ = file.Close()
		}
		files = nil
	}
	defer closeFiles()
	for _, path := range paths {
		file, err := os.Open(path)
		require.NoError(t, err)
		files = append(files, file)
	}
	cmd := exec.Command("sleep", "300")
	cmd.ExtraFiles = files
	err := cmd.Start()
	closeFiles()
	require.NoError(t, err)
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		open, _ := procFDLinkTargets(cmd.Process.Pid)
		held := 0
		for _, target := range open {
			for _, p := range paths {
				if canonicalDir(target) == canonicalDir(p) {
					held++
				}
			}
		}
		if held == len(paths) {
			return cmd.Process.Pid
		}
	}
	t.Fatalf("helper never held %v open", paths)
	return 0
}

// seedCodexClaims records live sessions' thread claims (tmux session name ->
// thread) in the ownership cache for inst's tmux socket.
func seedCodexClaims(t *testing.T, inst *Instance, claims map[string]string) {
	t.Helper()
	resetCodexOwnershipCache(t)
	codexOwnershipCache.Lock()
	defer codexOwnershipCache.Unlock()
	codexOwnershipCache.bySocket[inst.tmuxSession.SocketName] = codexOwnershipSnapshot{
		at:     time.Now(),
		claims: &codexOwnershipClaims{bySession: claims},
	}
}

func TestCodexSharedDaemon_HostKeepsItsThreadBesideARider(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)
	f.inst.CodexSessionID = host
	f.pane(t, nil, []string{f.rollout(t, rider), f.lock(rider), f.rollout(t, host), f.lock(host)})

	id, err := resolveCurrentCodexIdentity(f.inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID", "shared files cannot certify the current switch identity")
	require.Empty(t, id)
	require.Equal(t, host, f.inst.CodexSessionID, "status retains the stored host binding")
	require.Empty(t, f.inst.LiveCodexThreadID(), "a daemon serving two conversations does not say which one is this pane's")
}

func TestCodexSharedDaemon_NeverMovesABinding(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)
	f.rollout(t, host)
	f.inst.CodexSessionID = host
	// The host's own files are closed; the daemon still serves the rider.
	f.pane(t, nil, []string{f.rollout(t, rider), f.lock(rider)})

	id, err := resolveCurrentCodexIdentity(f.inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id, "neither cached host nor shared rider is current switch evidence")
	require.Equal(t, host, f.inst.CodexSessionID, "the host binding must not move onto the rider")
	require.Empty(t, f.inst.LiveCodexThreadID(), "the rider's thread read as the host pane's live thread")
}

func TestCodexSharedDaemon_RotationProbeSkipsTheDaemon(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)
	f.inst.CodexSessionID = host
	// The rider's rollout sits on the lower descriptor, so a first-match scan
	// of these descriptors meets it first.
	holder := holdFilesOpen(t, f.rollout(t, rider), f.rollout(t, host))
	setProcs := func(shared bool) {
		restore := codexPaneProcesses
		t.Cleanup(func() { codexPaneProcesses = restore })
		codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
			return []codexPaneProcess{{pid: holder, shared: shared}}, nil
		}
	}

	setProcs(true)
	id, err := f.inst.queryCodexSessionFromHostProcFD()
	require.NoError(t, err)
	require.Empty(t, id, "the rotation probe read the shared daemon's descriptors as the host pane's")

	// Two own conversations are ambiguous; descriptor order cannot choose one.
	setProcs(false)
	id, err = f.inst.queryCodexSessionFromHostProcFD()
	require.ErrorContains(t, err, "multiple own conversations")
	require.Empty(t, id)
	require.Equal(t, host, f.inst.CodexSessionID)

	// A real holder of one own conversation remains a positive control.
	holder = holdFilesOpen(t, f.rollout(t, host))
	id, err = f.inst.queryCodexSessionFromHostProcFD()
	require.NoError(t, err)
	require.Equal(t, host, id)
}

func TestCodexSharedDaemon_FreshHostRequiresOwnWriterLock(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)

	// A sole shared conversation cannot establish a fresh pane's identity.
	f.pane(t, nil, []string{f.lock(host)})
	require.Empty(t, f.inst.LiveCodexThreadID(), "shared evidence must not bootstrap an unbound pane")

	f.pane(t, nil, []string{f.lock(host), f.lock(rider)})
	require.Empty(t, f.inst.LiveCodexThreadID(), "with a rider's thread there too, neither is attributable")

	// Its own writer lock still identifies the fresh composer before a rollout.
	f.pane(t, []string{f.lock(host)}, []string{f.lock(rider)})
	require.Empty(t, codexRolloutPathInHome(host, f.home))
	require.Equal(t, host, f.inst.LiveCodexThreadID())
	require.Empty(t, f.inst.CodexSessionID, "observation never writes a binding")
}

func TestCodexSharedDaemon_SubagentsDoNotCountAsConversations(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, child := uniqueSID(t), uniqueSID(t)
	f.inst.CodexSessionID = host
	f.pane(t, nil, []string{f.rollout(t, host), f.lock(host), f.subagentRollout(t, child, host)})

	require.Equal(t, host, f.inst.LiveCodexThreadID())
	id, err := resolveCurrentCodexIdentity(f.inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id, "shared status confirmation is not current switch identity")
	require.Equal(t, host, f.inst.CodexSessionID)
}

func TestCodexSharedDaemon_ThreadAPeerClaimsIsNotEvidence(t *testing.T) {
	f := newSharedDaemonFixture(t)
	rider := uniqueSID(t)
	// A host already misbound to its rider's thread before this fix shipped.
	f.inst.CodexSessionID = rider
	f.pane(t, nil, []string{f.rollout(t, rider)})
	seedCodexClaims(t, f.inst, map[string]string{"agentdeck_rider_peer": rider, f.inst.tmuxSession.Name: rider})

	require.Empty(t, f.inst.LiveCodexThreadID(), "the daemon confirmed a thread another live session is bound to")
}

func TestCodexSharedDaemon_PaneOwnFilesComeFirst(t *testing.T) {
	f := newSharedDaemonFixture(t)
	old, current := uniqueSID(t), uniqueSID(t)
	f.inst.CodexSessionID = old
	f.pane(t, []string{f.rollout(t, current), f.lock(current)}, []string{f.rollout(t, old), f.lock(old)})

	require.Equal(t, current, f.inst.LiveCodexThreadID(), "the pane's own Codex process is the authority on its thread")
	id, err := resolveCurrentCodexIdentity(f.inst, nil)
	require.NoError(t, err)
	require.Equal(t, current, id)
}

func TestCodexSharedDaemon_HomeDriftRefusesOwnWriterLock(t *testing.T) {
	for _, binding := range []string{"unbound", "matching-shared-binding"} {
		t.Run(binding, func(t *testing.T) {
			for _, metadata := range []string{"missing", "subagent-in-changed-home"} {
				t.Run(metadata, func(t *testing.T) {
					f := newSharedDaemonFixture(t)
					host, rider := uniqueSID(t), uniqueSID(t)
					ownLock := f.lock(host)
					require.NoError(t, os.WriteFile(ownLock, nil, 0o600))
					shared := []string{f.rollout(t, rider), f.lock(rider)}
					if binding == "matching-shared-binding" {
						f.inst.CodexSessionID = rider
					}
					originalBinding := f.inst.CodexSessionID
					f.pane(t, []string{ownLock}, shared)
					require.Empty(t, f.inst.runtimeCodexHome, "this is an ordinary unpinned launch")
					require.Equal(t, f.home, f.inst.getCodexHomeDir())
					if originalBinding == "" {
						require.Empty(t, f.inst.codexSharedDaemonEvidence(nil, shared), "unbound panes never adopt shared evidence")
					} else {
						require.Equal(t, shared, f.inst.codexSharedDaemonEvidence(nil, shared), "the sole daemon conversation may confirm the existing binding")
					}
					require.Empty(t, f.inst.codexSharedDaemonEvidence([]string{ownLock}, shared), "own lock precedes the daemon before drift")

					changedHome := filepath.Join(filepath.Dir(f.home), "changed-codex")
					require.NoError(t, os.MkdirAll(filepath.Join(changedHome, "thread-writer-locks"), 0o700))
					t.Setenv("CODEX_HOME", changedHome)
					require.Equal(t, changedHome, f.inst.getCodexHomeDir())
					require.Empty(t, codexOpenFileThread(ownLock, codexWriterLockDir(changedHome)), "the old-home lock is outside the recomputed directory")
					require.Equal(t, rider, codexOpenFileThread(shared[0], codexWriterLockDir(changedHome)), "rollout recognition alone does not establish pane ownership")
					if metadata == "subagent-in-changed-home" {
						writeRollout(t, changedHome, host, f.inst.ProjectPath, uniqueSID(t), "", time.Now().Add(-48*time.Hour))
						require.True(t, codexConversationFile(ownLock, host, changedHome), "only the actual old-home metadata may exclude its own lock")
					}

					require.Empty(t, f.inst.codexSharedDaemonEvidence([]string{ownLock}, shared))
					paths, err := f.inst.openCodexProcessPaths()
					require.NoError(t, err)
					require.Equal(t, []string{ownLock}, paths, "retain own evidence without appending any shared rider path")
					require.Empty(t, f.inst.LiveCodexThreadID())
					require.Empty(t, codexProcessHome(f.inst), "a shared rider must not supply the running home")
					id, err := resolveCurrentCodexIdentity(f.inst, nil)
					require.Error(t, err, "no exact conversation is known in the changed home")
					require.Empty(t, id)
					require.Equal(t, originalBinding, f.inst.CodexSessionID, "observation must not mutate the stored binding")

					unrelated := uniqueSID(t)
					recent := switchRotationRollout(t, changedHome, unrelated, f.inst.ProjectPath, time.Now().Add(-time.Minute))
					require.True(t, codexRolloutStartedAt(recent).After(f.inst.LastStartedAt), "exercise a genuinely fresh session, not only a recent mtime")
					candidates := codexUserRolloutsForCwd(changedHome, canonicalDir(f.inst.EffectiveWorkingDir()), f.inst.LastStartedAt, nil)
					require.Len(t, candidates, 1)
					require.Equal(t, unrelated, candidates[0].id)
					id, err = resolveCurrentCodexIdentity(f.inst, nil)
					require.ErrorContains(t, err, "ambiguous Codex runtime home: process-owned writer lock in another home; refusing to pair thread and home", "a disk candidate must not bypass withheld process evidence")
					require.Empty(t, id)
					require.Equal(t, originalBinding, f.inst.CodexSessionID)
				})
			}
		})
	}
}

func TestCodexSharedDaemon_SameHomeOwnLockKeepsPriority(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)
	shared := []string{f.rollout(t, rider), f.lock(rider)}
	ownLock := f.lock(host)
	f.pane(t, []string{ownLock}, shared)
	paths, err := f.inst.openCodexProcessPaths()
	require.NoError(t, err)
	require.Equal(t, []string{ownLock}, paths)
	require.Equal(t, host, f.inst.LiveCodexThreadID(), "a same-home own lock remains authoritative before its rollout exists")

	f.pane(t, nil, shared)
	paths, err = f.inst.openCodexProcessPaths()
	require.NoError(t, err)
	require.Empty(t, paths)
	require.Empty(t, f.inst.LiveCodexThreadID(), "without an own lock, shared evidence cannot bootstrap an unbound pane")
	require.Empty(t, codexProcessHome(f.inst))
	require.Empty(t, f.inst.CodexSessionID, "observation alone must not persist a binding")

	f.inst.CodexSessionID = rider
	paths, err = f.inst.openCodexProcessPaths()
	require.NoError(t, err)
	require.Equal(t, shared, paths)
	require.Equal(t, rider, f.inst.LiveCodexThreadID(), "a sole shared conversation may confirm the same existing binding")
	require.Empty(t, codexProcessHome(f.inst), "shared confirmation cannot select a runtime home for a switch")
	require.Equal(t, rider, f.inst.CodexSessionID)
}

func TestCodexSharedDaemon_HomeDriftIncompleteProbeNeverBinds(t *testing.T) {
	for _, failedProbe := range []string{"processes", "own-files"} {
		t.Run(failedProbe, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			host, rider := uniqueSID(t), uniqueSID(t)
			own := []string{f.lock(host)}
			shared := []string{f.rollout(t, rider), f.lock(rider)}
			f.pane(t, own, shared)
			changedHome := filepath.Join(filepath.Dir(f.home), "changed-codex")
			require.NoError(t, os.MkdirAll(changedHome, 0o700))
			t.Setenv("CODEX_HOME", changedHome)
			require.Equal(t, changedHome, f.inst.getCodexHomeDir())
			unrelated := uniqueSID(t)
			recent := switchRotationRollout(t, changedHome, unrelated, f.inst.ProjectPath, time.Now().Add(-time.Minute))
			require.True(t, codexRolloutStartedAt(recent).After(f.inst.LastStartedAt))
			probeErr := fmt.Errorf("synthetic incomplete pane probe")
			if failedProbe == "processes" {
				codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
					return []codexPaneProcess{{pid: 101, shared: true}}, probeErr
				}
			} else {
				codexProcessOpenFiles = func(pid int) ([]string, error) {
					if pid == 100 {
						return own, probeErr
					}
					require.Equal(t, 101, pid)
					return shared, nil
				}
			}
			_, err := f.inst.openCodexProcessPaths()
			require.ErrorIs(t, err, probeErr)
			require.Empty(t, f.inst.LiveCodexThreadID())
			require.Empty(t, codexProcessHome(f.inst))
			id, err := resolveCurrentCodexIdentity(f.inst, nil)
			require.ErrorContains(t, err, "uncertain Codex session ID")
			require.Empty(t, id)
			require.Empty(t, f.inst.CodexSessionID)
		})
	}
}

func TestCodexSharedDaemon_RecentDiskCandidateRequiresOwnershipOrAbsence(t *testing.T) {
	for _, evidence := range []string{"own-rollout", "own-writer-lock", "complete-empty", "unknown-nil-pane"} {
		t.Run(evidence, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			current := uniqueSID(t)
			recent := switchRotationRollout(t, f.home, current, f.inst.ProjectPath, time.Now().Add(-time.Minute))
			require.True(t, codexRolloutStartedAt(recent).After(f.inst.LastStartedAt))
			switch evidence {
			case "own-rollout":
				f.pane(t, []string{recent}, nil)
			case "own-writer-lock":
				f.pane(t, []string{f.lock(current)}, nil)
			case "complete-empty":
				stubCodexPaneProcesses(t, nil, nil)
			case "unknown-nil-pane":
				stubCodexPaneProcesses(t, nil, nil)
				stubCodexPaneProcessPIDs(t, nil, fmt.Errorf("synthetic unknown process state"))
				f.inst.tmuxSession = nil
			}
			id, err := resolveCurrentCodexIdentity(f.inst, nil)
			if evidence == "unknown-nil-pane" {
				require.ErrorContains(t, err, "uncertain Codex session ID")
				require.Empty(t, id)
			} else {
				require.NoError(t, err)
				require.Equal(t, current, id)
			}
			require.Empty(t, f.inst.CodexSessionID, "identity observation alone must not persist the candidate")
		})
	}
}

func TestIsCodexAppServerArgv(t *testing.T) {
	const pkg = "/home/u/.codex/packages/app-server-daemon/releases/0.172.0-x86_64-unknown-linux-musl/bin/"
	for _, tc := range []struct {
		name string
		argv []string
		want bool
	}{
		{"daemon", []string{pkg + "codex", "app-server", "--listen", "unix://"}, true},
		{"daemon helper", []string{pkg + "codex-code-mode-host", "--listen", "grpc+stdio://"}, true},
		{"package binary not named codex", []string{pkg + "app-server", "--listen", "unix://"}, true},
		{"behind a launcher", []string{"/usr/bin/node", pkg + "server.js"}, true},
		{"behind launcher options", []string{"node", "--enable-source-maps", "/home/u/.codex/packages/app-server-daemon/bin/server.js", "app-server"}, true},
		{"later package marker without codex text", []string{"node", "--enable-source-maps", "/srv/agents/packages/app-server-daemon/bin/server.js"}, true},
		{"another install run as app-server", []string{"/opt/bin/codex", "app-server"}, true},
		{"managed daemon flag", []string{"/opt/bin/codex", "serve", "--managed-daemon=1"}, true},
		{"tui", []string{"/opt/bin/codex", "--yolo", "resume", "01b0"}, false},
		{"script named codex", []string{"/usr/bin/python3", "/opt/codex_bridge.py"}, false},
		{"empty", nil, false},
	} {
		require.Equal(t, tc.want, IsCodexAppServerArgv(tc.argv), tc.name)
	}
}

func TestCodexProcessKindMarksTheSharedDaemon(t *testing.T) {
	// Classifier assertions do not require CONFIG_PROC_CHILDREN or spawn a
	// process. Real native executable custody is covered by the CLI fixtures.
	for _, tc := range []struct {
		name          string
		argv          []string
		executable    string
		codex, shared bool
	}{
		{"daemon", []string{"codex", "app-server"}, "/opt/bin/codex", true, true},
		{"tui", []string{"codex", "resume"}, "/opt/bin/codex", true, false},
		{"other", []string{"sh", "-c", "read -r _"}, "/bin/sh", false, false},
		{"package daemon without codex in argv", []string{"/srv/agents/packages/app-server-daemon/bin/server"}, "/srv/agents/packages/app-server-daemon/bin/server", true, true},
	} {
		reads := 0
		codex, shared, err := codexProcessProcKind([]byte(strings.Join(tc.argv, "\x00")+"\x00"), func() (string, error) {
			reads++
			return tc.executable, nil
		})
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.codex, codex, tc.name)
		require.Equal(t, tc.shared, shared, tc.name)
		require.Equal(t, 1, reads, "the kernel executable must be consulted: %s", tc.name)
	}
}

func TestCodexProcessKindFromPSPreservesPackageDaemons(t *testing.T) {
	for _, tc := range []struct {
		name, comm, args string
		codex, shared    bool
	}{
		{"package daemon", "/srv/agents/packages/app-server-daemon/bin/app-server", "/srv/agents/packages/app-server-daemon/bin/app-server --listen unix://", true, true},
		{"package daemon with spaces", "/srv/Agent Home/packages/app-server-daemon/bin/app-server", "/srv/Agent Home/packages/app-server-daemon/bin/app-server --listen unix://", true, true},
		{"ordinary TUI", "/usr/bin/codex", "/usr/bin/codex resume", true, false},
		{"ordinary TUI under app-server path", "/opt/app-server/bin/codex", "/opt/app-server/bin/codex resume 01b0", true, false},
		{"ordinary launcher TUI under app-server path", "/usr/bin/node", "/usr/bin/node /opt/app-server/tools/codex.js resume 01b0", false, false},
		{"ordinary TUI under managed-daemon path", "/opt/--managed-daemon/bin/codex", "/opt/--managed-daemon/bin/codex resume 01b0", true, false},
		{"ordinary TUI with spaced home", "/Users/First Middle Last/tools/codex", "/Users/First Middle Last/tools/codex resume", true, false},
		{"daemon executable recovered by comm", "/Users/First Middle Last/tools/codex", "/Users/First Middle Last/tools/codex app-server", false, false},
		{"other process", "/usr/bin/sh", "/usr/bin/sh -c read", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared, err := codexProcessPSKind(tc.comm, tc.args)
			if tc.name == "ordinary launcher TUI under app-server path" || tc.name == "daemon executable recovered by comm" {
				require.ErrorContains(t, err, "incomplete ps launcher arguments", "comm cannot recover script or daemon-command boundaries")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.codex, codex)
			require.Equal(t, tc.shared, shared)
		})
	}
}

func TestCodexProcessKindFromPSRefusesAmbiguousLauncher(t *testing.T) {
	for _, tc := range []struct {
		name, comm, args string
	}{
		{"ordinary spaced script", "/usr/bin/node", "/usr/bin/node /Users/First Middle Last/tools/codex.js resume"},
		{"unquoted script", "/usr/bin/node", "/usr/bin/node /Users/First Middle Last/tools/codex.js app-server"},
		{"quoted script", "/usr/bin/node", `/usr/bin/node "/Users/First Middle Last/tools/codex.js" app-server`},
		{"managed daemon flag", "/usr/bin/node", "/usr/bin/node /Users/First Middle Last/tools/codex.js --managed-daemon"},
		{"managed daemon value", "/usr/bin/node", "/usr/bin/node /Users/First Middle Last/tools/codex.js --managed-daemon=1"},
		{"missing comm", "", "/usr/bin/node /Users/First Middle Last/tools/codex.js app-server"},
		{"launcher script path with spaces", "/usr/bin/node", `/usr/bin/node "/Users/First Middle Last/.codex/packages/app-server-daemon/bin/server.js"`},
		{"launcher with custom non-codex home", "/usr/bin/node", "/usr/bin/node /srv/Agent Home/packages/app-server-daemon/bin/server.js --listen unix://"},
		{"package marker without comm", "", "node /srv/Agent Home/packages/app-server-daemon/bin/server.js"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared, err := codexProcessPSKind(tc.comm, tc.args)
			require.EqualError(t, err, "codex process probe: incomplete ps launcher arguments")
			require.False(t, codex, "an incomplete probe must not admit pane-owned files")
			require.False(t, shared, "lossy text must not manufacture a confirmed daemon identity")
		})
	}
}

func TestCodexProcessArgvKindPreservesIntactLauncher(t *testing.T) {
	for _, tc := range []struct {
		name          string
		argv          []string
		codex, shared bool
	}{
		{"daemon", []string{"/usr/bin/node", "/Users/First Middle Last/tools/codex.js", "app-server"}, true, true},
		{"managed daemon", []string{"/usr/bin/node", "/Users/First Middle Last/tools/codex.js", "--managed-daemon=1"}, true, true},
		{"ordinary launcher TUI", []string{"/usr/bin/node", "/Users/First Middle Last/tools/codex.js", "resume"}, true, false},
		{"other process", []string{"/usr/bin/node", "/Users/First Middle Last/tools/helper.js"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared := codexProcessArgvKind(tc.argv)
			require.Equal(t, tc.codex, codex)
			require.Equal(t, tc.shared, shared)
		})
	}
}

func TestCodexSharedDaemon_AmbiguousPSLauncherCannotAdoptRider(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)
	f.rollout(t, host)
	f.inst.CodexSessionID = host
	riderFiles := []string{f.rollout(t, rider), f.lock(rider)}
	stubCodexPaneProcesses(t, nil, map[int][]string{101: riderFiles})
	stubCodexPaneProcessPIDs(t, nil, errors.New("synthetic incomplete process discovery"))
	codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
		codex, shared, err := codexProcessPSKind("/usr/bin/node", "/usr/bin/node /Users/First Middle Last/tools/codex.js app-server")
		if err != nil {
			return nil, err
		}
		if !codex {
			return nil, nil
		}
		return []codexPaneProcess{{pid: 101, shared: shared}}, nil
	}
	fileReads := 0
	codexProcessOpenFiles = func(pid int) ([]string, error) {
		fileReads++
		require.Equal(t, 101, pid)
		return riderFiles, nil
	}

	paths, err := f.inst.openCodexProcessPaths()
	require.ErrorContains(t, err, "incomplete ps launcher arguments")
	require.Empty(t, paths)
	id, err := resolveCurrentCodexIdentity(f.inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id, "an incomplete live probe cannot certify the cached binding")
	require.Empty(t, f.inst.LiveCodexThreadID())
	require.Empty(t, codexProcessHome(f.inst))
	id, err = f.inst.queryCodexSessionFromHostProcFD()
	require.ErrorContains(t, err, "incomplete ps launcher arguments")
	require.Empty(t, id)
	require.Zero(t, fileReads, "uncertain process files are not ownership evidence")
	require.Equal(t, host, f.inst.CodexSessionID)
}

func TestCodexSharedDaemon_LatePackageMarkerCannotAdoptRider(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)
	f.rollout(t, host)
	f.inst.CodexSessionID = host
	riderFiles := []string{f.rollout(t, rider), f.lock(rider)}
	stubCodexPaneProcesses(t, nil, map[int][]string{101: riderFiles})
	stubCodexPaneProcessPIDs(t, []int{101}, nil)
	codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
		codex, shared := codexProcessArgvKind([]string{
			"node", "--enable-source-maps", "/home/u/.codex/packages/app-server-daemon/bin/server.js", "app-server",
		})
		require.True(t, codex, "the late package marker must identify a Codex process")
		require.True(t, shared, "the late package marker must retain shared provenance")
		if !codex {
			return nil, nil
		}
		return []codexPaneProcess{{pid: 101, shared: shared}}, nil
	}

	paths, err := f.inst.openCodexProcessPaths()
	require.NoError(t, err)
	require.Empty(t, paths, "a late package marker must not turn shared rider files into pane-owned evidence")
	id, err := resolveCurrentCodexIdentity(f.inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id)
	require.Empty(t, f.inst.LiveCodexThreadID())
	require.Equal(t, host, f.inst.CodexSessionID)
}

func TestCodexSharedDaemon_ResolvedPSExecutableKeepsOwnEvidence(t *testing.T) {
	f := newSharedDaemonFixture(t)
	old, current := uniqueSID(t), uniqueSID(t)
	f.rollout(t, old)
	f.inst.CodexSessionID = old
	// Both rollouts predate the launch window; only actual process ownership
	// may select current rather than retaining the cached old binding.
	currentFiles := []string{f.rollout(t, current), f.lock(current)}
	stubCodexPaneProcesses(t, nil, map[int][]string{101: currentFiles})
	codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
		codex, shared, err := codexProcessPSKind("/opt/app-server/bin/codex", "/opt/app-server/bin/codex resume "+current)
		if err != nil {
			return nil, err
		}
		if !codex {
			return nil, nil
		}
		return []codexPaneProcess{{pid: 101, shared: shared}}, nil
	}

	paths, err := f.inst.openCodexProcessPaths()
	require.NoError(t, err)
	require.Equal(t, currentFiles, paths)
	id, err := resolveCurrentCodexIdentity(f.inst, nil)
	require.NoError(t, err)
	require.Equal(t, current, id, "a resolved TUI's install directory must not hide its own conversation")
	require.Equal(t, current, f.inst.LiveCodexThreadID())
	require.Equal(t, old, f.inst.CodexSessionID, "identity observation must not mutate the stored binding")
}

func TestCodexProcessIntactArgvRefusesUnresolvedDaemonMarkers(t *testing.T) {
	for _, marker := range []string{"app-server", "--managed-daemon", "--managed-daemon=1"} {
		t.Run(marker, func(t *testing.T) {
			codex, shared, err := codexProcessIntactArgvKind([]string{
				"node", "--enable-source-maps", "/opt/tools/codex.js", marker,
			})
			require.EqualError(t, err, "codex process probe: incomplete argv launcher identity")
			require.False(t, codex, "unresolved launcher files must not be admitted as pane-owned")
			require.False(t, shared, "an incomplete probe must not invent a confirmed daemon identity")
		})
	}
}

func TestCodexProcessIntactArgvPreservesResolvedKinds(t *testing.T) {
	for _, tc := range []struct {
		name          string
		argv          []string
		codex, shared bool
	}{
		{"ordinary launcher after options", []string{"node", "--enable-source-maps", "/opt/tools/codex.js", "resume"}, true, false},
		{"ordinary executable under app-server path", []string{"/opt/app-server/bin/codex", "resume"}, true, false},
		{"ordinary script under app-server path", []string{"node", "--enable-source-maps", "/opt/app-server/tools/codex.js", "resume"}, true, false},
		{"ordinary script under managed-daemon path", []string{"node", "--enable-source-maps", "/opt/--managed-daemon/tools/codex.js", "resume"}, true, false},
		{"intact spaced daemon script", []string{"node", "/Users/First Middle Last/tools/codex.js", "app-server"}, true, true},
		{"late package daemon", []string{"node", "--enable-source-maps", "/srv/packages/app-server-daemon/bin/server.js", "app-server"}, true, true},
		{"other process", []string{"node", "--enable-source-maps", "/opt/tools/helper.js", "app-server"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared, err := codexProcessIntactArgvKind(tc.argv)
			require.NoError(t, err)
			require.Equal(t, tc.codex, codex)
			require.Equal(t, tc.shared, shared)
		})
	}
}

func TestCodexSharedDaemon_UnresolvedIntactLauncherCannotAdoptRider(t *testing.T) {
	f := newSharedDaemonFixture(t)
	host, rider := uniqueSID(t), uniqueSID(t)
	f.rollout(t, host)
	f.inst.CodexSessionID = host
	riderFiles := []string{f.rollout(t, rider), f.lock(rider)}
	stubCodexPaneProcesses(t, nil, map[int][]string{101: riderFiles})
	stubCodexPaneProcessPIDs(t, nil, errors.New("synthetic incomplete process discovery"))
	codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
		codex, shared, err := codexProcessIntactArgvKind([]string{
			"node", "--enable-source-maps", "/opt/tools/codex.js", "app-server",
		})
		if err != nil {
			return nil, err
		}
		if !codex {
			return nil, nil
		}
		return []codexPaneProcess{{pid: 101, shared: shared}}, nil
	}
	fileReads := 0
	codexProcessOpenFiles = func(pid int) ([]string, error) {
		fileReads++
		require.Equal(t, 101, pid)
		return riderFiles, nil
	}

	paths, err := f.inst.openCodexProcessPaths()
	require.EqualError(t, err, "codex process probe: incomplete argv launcher identity")
	require.Empty(t, paths)
	id, err := resolveCurrentCodexIdentity(f.inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id, "an incomplete live probe cannot certify the cached binding")
	require.Empty(t, f.inst.LiveCodexThreadID())
	require.Empty(t, codexProcessHome(f.inst))
	id, err = f.inst.queryCodexSessionFromHostProcFD()
	require.EqualError(t, err, "codex process probe: incomplete argv launcher identity")
	require.Empty(t, id)
	require.Zero(t, fileReads, "an incomplete intact-argv probe must not read process files")
	require.Equal(t, host, f.inst.CodexSessionID)
}

// CI-only: this package also contains process fixtures; do not run it on the host.
func TestCodexProcessArgvKindRequiresExecutableIdentity(t *testing.T) {
	for _, tc := range []struct {
		name          string
		argv          []string
		codex, shared bool
	}{
		{"tail rollout", []string{"tail", "-f", "/home/u/.codex/sessions/rollout.jsonl"}, false, false},
		{"cat codex basename", []string{"cat", "/tmp/codex.js"}, false, false},
		{"grep codex argument", []string{"grep", "codex", "/tmp/output"}, false, false},
		{"print codex argument", []string{"printf", "codex"}, false, false},
		{"shell codex text", []string{"sh", "-c", "tail -f /home/u/.codex/rollout.jsonl"}, false, false},
		{"unrelated script argument", []string{"node", "/opt/helper.js", "codex"}, false, false},
		{"codex directory only", []string{"/home/u/.codex/tools/tail", "file"}, false, false},
		{"codex-like tool name", []string{"codex-log-reader", "file"}, false, false},
		{"empty", nil, false, false},
		{"native executable", []string{"/opt/bin/codex", "resume"}, true, false},
		{"native executable with spaces", []string{"/Users/First Last/bin/codex", "resume"}, true, false},
		{"Windows executable", []string{"codex.exe", "resume"}, true, false},
		{"Node script", []string{"node", "/opt/codex.js", "resume"}, true, false},
		{"Node script with spaces", []string{"node", "/Users/First Last/tools/codex.js", "resume"}, true, false},
		{"NodeJS script", []string{"nodejs", "/opt/codex.js", "resume"}, true, false},
		{"recognized Node option", []string{"node", "--enable-source-maps", "/opt/codex.js", "resume"}, true, false},
		{"shared daemon", []string{"/srv/packages/app-server-daemon/bin/server", "--listen", "unix://"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared := codexProcessArgvKind(tc.argv)
			require.Equal(t, tc.codex, codex)
			require.Equal(t, tc.shared, shared)
		})
	}
}

func TestCodexSharedDaemon_ToolOpenedRolloutCannotOverrideHost(t *testing.T) {
	for _, probe := range []string{"intact", "ps"} {
		t.Run(probe, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				argv []string
				own  bool
			}{
				{"tail", []string{"tail", "-f"}, false},
				{"cat", []string{"cat"}, false},
				{"grep", []string{"grep", "codex"}, false},
				{"shell", []string{"sh", "-c", "cat"}, false},
				{"actual Codex", []string{"/opt/bin/codex", "resume"}, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := newSharedDaemonFixture(t)
					host, rider := uniqueSID(t), uniqueSID(t)
					f.inst.CodexSessionID = host
					hostFiles := []string{f.rollout(t, host), f.lock(host)}
					riderFiles := []string{f.rollout(t, rider), f.lock(rider)}
					argv := append(append([]string(nil), tc.argv...), riderFiles[0])
					stubCodexPaneProcesses(t, nil, map[int][]string{100: riderFiles, 101: hostFiles})
					stubCodexPaneProcessPIDs(t, []int{100, 101}, nil)
					codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
						var codex, shared bool
						var err error
						if probe == "intact" {
							codex, shared, err = codexProcessIntactArgvKind(argv)
						} else {
							codex, shared, err = codexProcessPSKind(argv[0], strings.Join(argv, " "))
						}
						if err != nil {
							return nil, err
						}
						procs := []codexPaneProcess{{pid: 101, shared: true}}
						if codex {
							procs = append(procs, codexPaneProcess{pid: 100, shared: shared})
						}
						return procs, nil
					}
					toolReads := 0
					codexProcessOpenFiles = func(pid int) ([]string, error) {
						if pid == 100 {
							toolReads++
							return riderFiles, nil
						}
						require.Equal(t, 101, pid)
						return hostFiles, nil
					}
					want, wantFiles := host, hostFiles
					if tc.own {
						want, wantFiles = rider, riderFiles
					}
					paths, err := f.inst.openCodexProcessPaths()
					require.NoError(t, err)
					require.Equal(t, wantFiles, paths)
					require.Equal(t, want, f.inst.LiveCodexThreadID())
					id, err := resolveCurrentCodexIdentity(f.inst, nil)
					if tc.own {
						require.NoError(t, err)
						require.Equal(t, want, id)
					} else {
						require.ErrorContains(t, err, "uncertain Codex session ID")
						require.Empty(t, id, "shared confirmation cannot authorize an active switch")
					}
					require.Equal(t, host, f.inst.CodexSessionID, "observation must not mutate the stored binding")
					if tc.own {
						require.Positive(t, toolReads, "the positive control must actually consult owned descriptors")
					} else {
						require.Zero(t, toolReads, "tool descriptors must never enter the ownership set")
					}
				})
			}
		})
	}
}

// CI-only: all production entry points below are exercised through controlled
// directory, process-observation, or writer seams; no live session is a fixture.
func TestCodexFDScanRetainsReadlinkUncertainty(t *testing.T) {
	for _, failure := range []struct {
		name string
		err  error
	}{
		{"disappeared", os.ErrNotExist},
		{"denied", os.ErrPermission},
	} {
		t.Run(failure.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"3", "4"} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
			}
			var seen []string
			targets, err := procFDLinkTargetsIn(dir, func(path string) (string, error) {
				seen = append(seen, filepath.Base(path))
				if filepath.Base(path) == "3" {
					return "", failure.err
				}
				return "/dev/null", nil
			})
			require.ErrorIs(t, err, failure.err)
			require.Equal(t, []string{"3", "4"}, seen, "one missing descriptor must not truncate the remaining scan")
			require.Equal(t, []string{"/dev/null"}, targets)
		})
	}
	targets, err := procFDLinkTargetsIn(t.TempDir(), func(string) (string, error) {
		t.Fatal("an empty directory must not read a descriptor")
		return "", nil
	})
	require.NoError(t, err)
	require.Empty(t, targets, "complete empty evidence remains distinct from a lost descriptor")
}

func TestCodexSharedDaemon_IncompleteOwnFDScanCannotBootstrap(t *testing.T) {
	for _, incomplete := range []bool{false, true} {
		t.Run(fmt.Sprintf("incomplete=%t", incomplete), func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			rider := uniqueSID(t)
			shared := []string{f.rollout(t, rider), f.lock(rider)}
			seedCodexClaims(t, f.inst, nil)
			f.pane(t, nil, shared)
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "3"), nil, 0o600))
			codexProcessOpenFiles = func(pid int) ([]string, error) {
				if pid == 101 {
					return shared, nil
				}
				require.Equal(t, 100, pid)
				return procFDLinkTargetsIn(dir, func(string) (string, error) {
					if incomplete {
						return "", os.ErrNotExist
					}
					return "/dev/null", nil
				})
			}
			paths, err := f.inst.openCodexProcessPaths()
			if incomplete {
				require.ErrorIs(t, err, os.ErrNotExist)
				require.Empty(t, paths, "shared paths must not be promoted after the own scan loses a descriptor")
				require.Empty(t, f.inst.LiveCodexThreadID())
				id, live := f.inst.liveCodexBootstrapEvidence()
				require.Empty(t, id)
				require.True(t, live, "uncertainty must not enable disk bootstrap")
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{"/dev/null"}, paths)
				require.Empty(t, f.inst.LiveCodexThreadID(), "a complete empty own snapshot is not authority to bootstrap from the daemon")
			}
			require.Empty(t, f.inst.CodexSessionID, "observation never writes a binding")

			f.inst.CodexSessionID = rider
			paths, err = f.inst.openCodexProcessPaths()
			if incomplete {
				require.ErrorIs(t, err, os.ErrNotExist)
				require.Empty(t, paths)
				require.Empty(t, f.inst.LiveCodexThreadID(), "a binding does not override incomplete own evidence")
			} else {
				require.NoError(t, err)
				require.Equal(t, append([]string{"/dev/null"}, shared...), paths)
				require.Equal(t, rider, f.inst.LiveCodexThreadID(), "complete evidence may confirm the same existing binding")
			}
			require.Equal(t, rider, f.inst.CodexSessionID)
		})
	}
}

func TestCodexSharedDaemon_UnrelatedNodeDataKeepsOwnEvidence(t *testing.T) {
	for _, option := range []bool{false, true} {
		t.Run(fmt.Sprintf("source-maps=%t", option), func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			host := uniqueSID(t)
			files := []string{f.rollout(t, host), f.lock(host)}
			argv := []string{"node"}
			if option {
				argv = append(argv, "--enable-source-maps")
			}
			argv = append(argv, "/opt/helper.js", "/home/u/.codex/config.toml", "app-server")
			codex, shared, err := codexProcessIntactArgvKind(argv)
			require.NoError(t, err)
			require.False(t, codex)
			require.False(t, shared)
			stubCodexPaneProcesses(t, nil, nil)
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
				c, s, err := codexProcessIntactArgvKind(argv)
				if err != nil {
					return nil, err
				}
				procs := []codexPaneProcess{{pid: 100}}
				if c {
					procs = append(procs, codexPaneProcess{pid: 101, shared: s})
				}
				return procs, nil
			}
			reads := 0
			codexProcessOpenFiles = func(pid int) ([]string, error) {
				reads++
				require.Equal(t, 100, pid, "the unrelated helper's descriptors must not be inspected")
				return files, nil
			}
			require.Equal(t, host, f.inst.LiveCodexThreadID())
			require.Positive(t, reads)
			c, s, err := codexProcessPSKind("node", "node /Users/First Middle Last/tools/codex.js resume")
			require.ErrorContains(t, err, "incomplete ps launcher arguments")
			require.False(t, c)
			require.False(t, s, "lossy script boundaries remain unresolved")
		})
	}
}

func TestCodexSharedDaemon_PackageDataCannotBootstrapUnboundPane(t *testing.T) {
	for _, probe := range []string{"intact", "ps"} {
		t.Run(probe, func(t *testing.T) {
			for _, argv := range [][]string{
				{"cat", "/srv/packages/app-server-daemon/data/rollout.jsonl"},
				{"node", "/opt/helper.js", "/srv/packages/app-server-daemon/data/rollout.jsonl"},
				{"codex", "resume", "/srv/packages/app-server-daemon/data/rollout.jsonl"},
			} {
				t.Run(argv[0], func(t *testing.T) {
					f := newSharedDaemonFixture(t)
					rider := uniqueSID(t)
					files := []string{f.rollout(t, rider), f.lock(rider)}
					seedCodexClaims(t, f.inst, nil)
					require.Empty(t, f.inst.codexSharedDaemonEvidence(nil, files), "a sole shared thread must not bootstrap an unbound pane")
					require.False(t, IsCodexAppServerArgv(argv), "notify routing must not treat data as a daemon executable")
					require.True(t, codexArgvHasPackageMarker(argv), "the separate conservative ownership exclusion remains intact")
					classify := func() (bool, bool, error) {
						if probe == "intact" {
							return codexProcessIntactArgvKind(argv)
						}
						return codexProcessPSKind(argv[0], strings.Join(argv, " "))
					}
					c, s, err := classify()
					require.Error(t, err)
					require.False(t, c)
					require.False(t, s, "a package data argument must never manufacture confirmed shared identity")
					stubCodexPaneProcesses(t, nil, nil)
					codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
						c, s, err := classify()
						if err != nil || !c {
							return nil, err
						}
						return []codexPaneProcess{{pid: 101, shared: s}}, nil
					}
					codexPaneProcessPIDs = func(*Instance) ([]int, error) {
						_, _, err := classify()
						return nil, err
					}
					codexProcessOpenFiles = func(int) ([]string, error) {
						t.Fatal("unconfirmed daemon files must not be read")
						return files, nil
					}
					paths, err := f.inst.openCodexProcessPaths()
					require.Error(t, err)
					require.Empty(t, paths)
					require.Empty(t, f.inst.LiveCodexThreadID())
					id, live := f.inst.liveCodexBootstrapEvidence()
					require.Empty(t, id)
					require.True(t, live)
					require.Empty(t, f.inst.CodexSessionID)
				})
			}
		})
	}
}

func TestCodexProcessPSProbeRecoversOrdinarySpacedExecutable(t *testing.T) {
	for _, tc := range []struct {
		name, args, comm string
		readErr          error
		wantComm         bool
		codex, shared    bool
		wantErr          bool
	}{
		{"ordinary spaced executable", "/Users/First Middle Last/tools/codex resume", "/Users/First Middle Last/tools/codex", nil, true, true, false, false},
		{"spaced package executable", "/srv/Agent Home/packages/app-server-daemon/bin/server --listen unix://", "/srv/Agent Home/packages/app-server-daemon/bin/server", nil, true, true, true, false},
		{"confirmed ordinary comm", "/opt/bin/codex resume", "/opt/bin/codex", nil, true, true, false, false},
		{"confirmed daemon comm", "/opt/bin/codex app-server", "/opt/bin/codex", nil, true, false, false, true},
		{"unrelated fast path", "/bin/sh -c read", "/bin/sh", nil, true, false, false, false},
		{"comm denied", "/Users/First Last/tools/codex resume", "", os.ErrPermission, true, false, false, true},
		{"comm empty", "/Users/First Last/tools/codex resume", "", nil, true, false, false, true},
		{"spaced script remains unresolved", "node /Users/First Middle Last/tools/codex.js resume", "node", nil, true, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			c, s, err := codexProcessPSProbe(tc.args, func() ([]byte, error) {
				reads++
				return []byte(tc.comm), tc.readErr
			})
			require.Equal(t, tc.wantComm, reads == 1)
			require.LessOrEqual(t, reads, 1)
			require.Equal(t, tc.wantErr, err != nil)
			require.Equal(t, tc.codex, c)
			require.Equal(t, tc.shared, s)
		})
	}
}

func TestCodexPSExecutableEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, comm, args string
		codex, shared    bool
		uncertain        bool
	}{
		{"unsupported_app_server", "/opt/bin/codex-real", "/opt/bin/codex-real app-server", false, false, true},
		{"unsupported_resume", "/opt/Agent Tools/codex-real", "/opt/Agent Tools/codex-real resume", false, false, true},
		{"unsupported_no_arguments", "/opt/bin/codex-real", "/opt/bin/codex-real", false, false, true},
		{"native_owner", "/opt/bin/codex", "/opt/bin/codex resume", true, false, false},
		{"native_exe_owner", "/opt/bin/codex.exe", "/opt/bin/codex.exe resume", true, false, false},
		{"package_daemon", "/opt/app-server-daemon/bin/codex-real", "/opt/app-server-daemon/bin/codex-real app-server", true, true, false},
		{"package_basename", "/srv/packages/app-server-daemon/bin/app-server", "app-server --listen unix://", true, true, false},
		{"package_overwritten_argv", "/srv/packages/app-server-daemon/bin/app-server", "worker --listen unix://", true, true, false},
		{"unrelated_data", "/usr/bin/less", "/usr/bin/less /tmp/codex-real app-server", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			codex, shared, err := codexProcessPSProbe(tc.args, func() ([]byte, error) {
				reads++
				return []byte(tc.comm), nil
			})
			require.Equal(t, 1, reads, "Codex-like ps text requires one kernel executable observation")
			require.Equal(t, tc.codex, codex)
			require.Equal(t, tc.shared, shared)
			argv, argvErr := CodexArgvFromPS(tc.comm, tc.args)
			if tc.uncertain {
				require.ErrorContains(t, err, "incomplete ps executable identity")
				require.ErrorIs(t, argvErr, ErrCodexPSArgvUncertain)
				require.Nil(t, argv)
			} else {
				require.NoError(t, err)
				require.NoError(t, argvErr)
				require.Equal(t, ArgvFromPS(tc.comm, tc.args), argv)
			}
		})
	}
}

func TestCodexPSCommNotCold(t *testing.T) {
	for _, tc := range []struct {
		name, args, comm string
		readErr          error
		cold             bool
	}{
		{"package_basename", "app-server --listen unix://", "/srv/packages/app-server-daemon/bin/app-server", nil, false},
		{"unreadable_basename", "worker --listen unix://", "", os.ErrPermission, false},
		{"empty_comm", "worker --listen unix://", "", nil, false},
		{"confirmed_unrelated", "worker --listen unix://", "/usr/bin/worker", nil, true},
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
					return []byte(tc.comm), tc.readErr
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
			if tc.cold {
				require.NoError(t, err)
				require.Equal(t, id, got, "completed unrelated observations retain safe cold recovery")
			} else {
				require.Error(t, err)
				require.Empty(t, got, "a daemon or unread kernel identity cannot certify a cold cached binding")
			}
			require.Positive(t, commReads)
			require.Zero(t, fileReads, "the shared process cannot supply own descriptors")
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

func TestCodexPSUnsupportedIsNotCold(t *testing.T) {
	for _, mode := range []string{"cached", "disk_candidate"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			rollout := writeRollout(t, f.home, id, f.inst.ProjectPath, "", "", time.Now())
			// The shared writer intentionally uses a historical header. This
			// case needs a conversation started inside this launch, so the
			// unsupported-process refusal is reached after disk admission.
			started := time.Now().UTC()
			header, err := os.ReadFile(rollout)
			require.NoError(t, err)
			const oldTimestamp = `"timestamp":"2026-09-23T07:59:36.742Z"`
			require.Equal(t, 1, strings.Count(string(header), oldTimestamp))
			header = []byte(strings.Replace(string(header), oldTimestamp,
				fmt.Sprintf(`"timestamp":%q`, started.Format(time.RFC3339Nano)), 1))
			require.NoError(t, os.WriteFile(rollout, header, 0o644))
			require.Equal(t, started, codexRolloutStartedAt(rollout))
			require.False(t, started.Before(f.inst.LastStartedAt))
			candidates := codexUserRolloutsForCwd(f.home, f.inst.ProjectPath, f.inst.LastStartedAt, nil)
			require.Len(t, candidates, 1, "fixture must reach the exact same-project disk candidate")
			require.Equal(t, id, candidates[0].id)
			require.Equal(t, rollout, candidates[0].path)
			if mode == "cached" {
				f.inst.CodexSessionID = id
			}
			beforeID, beforeHome := f.inst.CodexSessionID, f.inst.runtimeCodexHome
			before, err := os.ReadFile(rollout)
			require.NoError(t, err)
			beforeInfo, err := os.Stat(rollout)
			require.NoError(t, err)
			stubCodexPaneProcesses(t, nil, nil)
			oldExists := codexPaneExists
			t.Cleanup(func() { codexPaneExists = oldExists })
			codexPaneExists = func(*Instance) bool { return true }
			probeCalls, pidProbeCalls, fileReads := 0, 0, 0
			probe := func() ([]codexPaneProcess, error) {
				probeCalls++
				codex, shared, err := codexProcessPSProbe("/opt/bin/codex-real app-server", func() ([]byte, error) {
					return []byte("/opt/bin/codex-real"), nil
				})
				if !codex {
					return nil, err
				}
				return []codexPaneProcess{{pid: 101, shared: shared}}, err
			}
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) { return probe() }
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				pidProbeCalls++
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
			require.ErrorContains(t, err, "uncertain Codex session ID")
			require.Empty(t, got, "unsupported images cannot authorize cached or disk-only identity")
			require.Equal(t, 1, pidProbeCalls, "refusal must consult incomplete PID evidence after disk or cached admission")
			require.Empty(t, f.inst.LiveCodexThreadID())
			require.Positive(t, probeCalls)
			require.Zero(t, fileReads, "unsupported process descriptors must not be read")
			require.Equal(t, beforeID, f.inst.CodexSessionID)
			require.Equal(t, beforeHome, f.inst.runtimeCodexHome)
			after, err := os.ReadFile(rollout)
			require.NoError(t, err)
			afterInfo, err := os.Stat(rollout)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.True(t, os.SameFile(beforeInfo, afterInfo), "refusal must not replace the rollout")
		})
	}
}

func TestCodexDiskMoveRefusalRetriesFailedLifecycleWrite(t *testing.T) {
	inst := &Instance{ID: t.Name(), Tool: "codex", CodexSessionID: "old"}
	codexDiskMovesRefused.Delete(inst.ID)
	t.Cleanup(func() { codexDiskMovesRefused.Delete(inst.ID) })
	calls := 0
	write := func(event SessionIDLifecycleEvent) error {
		calls++
		require.Equal(t, inst.ID, event.InstanceID)
		require.Equal(t, "codex", event.Tool)
		require.Equal(t, "reject", event.Action)
		require.Equal(t, "disk_scan", event.Source)
		require.Equal(t, "old", event.OldID)
		require.Equal(t, "live_pane_disk_move", event.Reason)
		if calls == 1 {
			require.Equal(t, "candidate", event.Candidate)
			return errors.New("synthetic writer unavailable")
		}
		return nil
	}
	noteCodexDiskMoveRefusedWith(inst, "candidate", write)
	_, cached := codexDiskMovesRefused.Load(inst.ID)
	require.False(t, cached, "a failed write must remain retryable")
	noteCodexDiskMoveRefusedWith(inst, "candidate", write)
	require.Equal(t, 2, calls)
	value, cached := codexDiskMovesRefused.Load(inst.ID)
	require.True(t, cached)
	require.Equal(t, "candidate", value)
	noteCodexDiskMoveRefusedWith(inst, "candidate", write)
	require.Equal(t, 2, calls, "a successful write remains deduplicated")
	noteCodexDiskMoveRefusedWith(inst, "next", write)
	require.Equal(t, 3, calls, "a different refusal must still be recorded")
	require.Equal(t, "old", inst.CodexSessionID)
}

func TestCodexDaemonMarkersRespectCommandPosition(t *testing.T) {
	for _, tc := range []struct {
		name   string
		argv   []string
		shared bool
	}{
		{"native app-server", []string{"codex", "app-server"}, true},
		{"native managed serve", []string{"codex", "serve", "--managed-daemon=1"}, true},
		{"native managed flag", []string{"codex", "--managed-daemon"}, true},
		{"config before command", []string{"codex", "-c", "model=x", "app-server"}, true},
		{"config value is data", []string{"codex", "--config", "app-server", "resume", "thread"}, false},
		{"resume prompt app-server", []string{"codex", "resume", "thread", "app-server"}, false},
		{"resume prompt managed flag", []string{"codex", "resume", "thread", "--managed-daemon"}, false},
		{"resume prompt managed value", []string{"codex", "resume", "thread", "--managed-daemon=1"}, false},
		{"exec prompt app-server", []string{"codex", "exec", "app-server"}, false},
		{"explicit prompt separator", []string{"codex", "--", "app-server"}, false},
		{"Node app-server", []string{"node", "/opt/codex.js", "app-server"}, true},
		{"Node resume prompt", []string{"node", "/opt/codex.js", "resume", "thread", "app-server"}, false},
		{"Node managed prompt", []string{"node", "/opt/codex.js", "resume", "thread", "--managed-daemon=1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.shared, IsCodexAppServerArgv(tc.argv))
			codex, shared, err := codexProcessIntactArgvKind(tc.argv)
			require.NoError(t, err)
			require.True(t, codex)
			require.Equal(t, tc.shared, shared)
		})
	}
	for _, argv := range [][]string{
		{"codex", "resume", "thread", "/srv/packages/app-server-daemon/bin/server"},
		{"node", "/opt/helper.js", "/srv/packages/app-server-daemon/bin/server"},
	} {
		require.False(t, IsCodexAppServerArgv(argv), "package data is not a notify routing identity")
	}
}

func TestCodexNodeUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name              string
		argv              []string
		daemon, uncertain bool
	}{
		{"unsupported_codex_option", []string{"node", "--no-warnings", "/opt/bin/codex.js", "app-server"}, false, true},
		{"unsupported_package_option", []string{"node", "--no-warnings", "/srv/app-server-daemon/bin/server", "app-server"}, false, true},
		{"confirmed_codex_daemon", []string{"node", "/opt/bin/codex.js", "app-server"}, true, false},
		{"confirmed_package_daemon", []string{"node", "/srv/app-server-daemon/bin/server", "app-server"}, true, false},
		{"known_script_data", []string{"node", "/opt/worker.js", "codex", "/srv/app-server-daemon/bin/server"}, false, false},
		{"known_extensionless_data", []string{"node", "/opt/worker", "codex", "/srv/app-server-daemon/bin/server"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			daemon, uncertain := CodexAppServerArgvKind(tc.argv)
			require.Equal(t, tc.daemon, daemon)
			require.Equal(t, tc.uncertain, uncertain)
		})
	}
}

func TestCodexPSNodeScriptBoundariesRefuseOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, args string
	}{
		{"ordinary Node launch", "node /opt/tools/codex.js resume"},
		{"spaced script prefix", "node /opt/tools/codex.js helpers/read-rollout.js"},
		{"Node daemon launch", "node /opt/tools/codex.js app-server"},
		{"package script", "node /srv/packages/app-server-daemon/bin/server.js"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			codex, shared, err := codexProcessPSProbe(tc.args, func() ([]byte, error) {
				reads++
				return []byte("/usr/bin/node"), nil
			})
			require.EqualError(t, err, "codex process probe: incomplete ps launcher arguments")
			require.Equal(t, 1, reads)
			require.False(t, codex)
			require.False(t, shared)
		})
	}
}

func TestCodexPSNativeDaemonMarkersRemainUncertain(t *testing.T) {
	const executable = "/Users/First Last/bin/codex"
	for _, tc := range []struct {
		name         string
		args         []string
		intactShared bool
	}{
		{"app-server prompt", []string{"app-server --listen unix://"}, false},
		{"managed flag prompt", []string{"--managed-daemon --listen unix://"}, false},
		{"native daemon command", []string{"app-server", "--listen", "unix://"}, true},
		{"native managed serve", []string{"serve", "--managed-daemon=1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv := append([]string{executable}, tc.args...)
			codex, shared, err := codexProcessProcKind([]byte(strings.Join(argv, "\x00")+"\x00"), func() (string, error) {
				return executable, nil
			})
			require.NoError(t, err, "intact argv retains the command/prompt distinction")
			require.True(t, codex)
			require.Equal(t, tc.intactShared, shared)

			reads := 0
			codex, shared, err = codexProcessPSProbe(strings.Join(argv, " "), func() ([]byte, error) {
				reads++
				return []byte(executable), nil
			})
			require.EqualError(t, err, "codex process probe: incomplete ps launcher arguments")
			require.Equal(t, 1, reads, "the native image is confirmed, but the argument boundary is not")
			require.False(t, codex)
			require.False(t, shared)
		})
	}
}

func TestCodexSharedDaemon_PSLostScriptBoundaryCannotReadFiles(t *testing.T) {
	f := newSharedDaemonFixture(t)
	rider := uniqueSID(t)
	files := []string{f.rollout(t, rider), f.lock(rider)}
	seedCodexClaims(t, f.inst, nil)
	require.Empty(t, f.inst.codexSharedDaemonEvidence(nil, files))
	stubCodexPaneProcesses(t, nil, nil)
	classify := func() (bool, bool, error) {
		return codexProcessPSKind("node", "node /opt/tools/codex.js helpers/read-rollout.js")
	}
	codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) {
		codex, shared, err := classify()
		if err != nil || !codex {
			return nil, err
		}
		return []codexPaneProcess{{pid: 101, shared: shared}}, nil
	}
	codexPaneProcessPIDs = func(*Instance) ([]int, error) {
		_, _, err := classify()
		return nil, err
	}
	reads := 0
	codexProcessOpenFiles = func(int) ([]string, error) {
		reads++
		return files, nil
	}
	paths, err := f.inst.openCodexProcessPaths()
	require.ErrorContains(t, err, "incomplete ps launcher arguments")
	require.Empty(t, paths)
	require.Empty(t, f.inst.LiveCodexThreadID())
	id, live := f.inst.liveCodexBootstrapEvidence()
	require.Empty(t, id)
	require.True(t, live, "uncertainty must not become proof of absence")
	require.Zero(t, reads)
	require.Empty(t, f.inst.CodexSessionID)
}

func TestCodexProcessProcKindRequiresKernelImage(t *testing.T) {
	for _, tc := range []struct {
		name          string
		argv          []string
		executable    string
		readErr       error
		codex, shared bool
		wantErr       bool
	}{
		{"native image", []string{"codex", "resume"}, "/opt/bin/codex", nil, true, false, false},
		{"spaced native image", []string{"/Users/First Last/bin/codex", "resume"}, "/Users/First Last/bin/codex", nil, true, false, false},
		{"Node runtime and intact script", []string{"node", "/opt/codex.js", "resume"}, "/usr/bin/node", nil, true, false, false},
		{"Node spaced intact script", []string{"node", "/opt/First Last/codex.js", "resume"}, "/usr/bin/node", nil, true, false, false},
		{"package Node runtime", []string{"node", "/srv/packages/app-server-daemon/bin/server.js"}, "/usr/bin/node", nil, true, true, false},
		{"spoofed native argv", []string{"codex", "resume"}, "/bin/sleep", nil, false, false, true},
		{"spoofed Node runtime", []string{"node", "/opt/codex.js", "resume"}, "/bin/sh", nil, false, false, true},
		{"spoofed package executable", []string{"/srv/packages/app-server-daemon/bin/server"}, "/bin/sh", nil, false, false, true},
		{"concealed native image", []string{"sh", "-c", "read"}, "/opt/bin/codex", nil, false, false, true},
		{"unreadable image", []string{"codex"}, "", os.ErrPermission, false, false, true},
		{"deleted image", []string{"codex"}, "/opt/bin/codex (deleted)", nil, false, false, true},
		{"relative image", []string{"codex"}, "codex", nil, false, false, true},
		{"unrelated image", []string{"sh", "-c", "read"}, "/bin/sh", nil, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			codex, shared, err := codexProcessProcKind([]byte(strings.Join(tc.argv, "\x00")+"\x00"), func() (string, error) {
				reads++
				return tc.executable, tc.readErr
			})
			if tc.wantErr {
				require.EqualError(t, err, "codex process probe: incomplete executable identity")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.codex, codex)
			require.Equal(t, tc.shared, shared)
			require.Equal(t, 1, reads)
		})
	}
}

func TestCodexPSValueBoundariesCannotHideDaemon(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"short_config", []string{"codex", "-c", "model = \"gpt-5.2\"", "app-server"}},
		{"long_config", []string{"codex", "--config", "model = \"gpt-5.2\"", "--managed-daemon"}},
		{"inline_config", []string{"codex", "--config=model = \"gpt-5.2\"", "app-server"}},
		{"model_value", []string{"codex", "--model", "custom model", "app-server"}},
		{"spaced_executable", []string{"/Users/First Last/bin/codex", "--config", "model = custom", "app-server"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared, err := codexProcessIntactArgvKind(tc.argv)
			if err != nil || !codex || !shared {
				t.Fatalf("intact daemon control = (%v, %v, %v)", codex, shared, err)
			}
			codex, shared, err = codexProcessPSKind(tc.argv[0], strings.Join(tc.argv, " "))
			if err == nil || codex || shared {
				t.Fatalf("lossy option value granted ownership: (%v, %v, %v)", codex, shared, err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		argv   []string
		shared bool
	}{
		{"ordinary_resume", []string{"codex", "resume", "thread", "app-server"}, false},
		{"config_without_marker", []string{"codex", "-c", "model = custom", "resume", "thread"}, false},
		{"package_executable", []string{"/srv/packages/app-server-daemon/bin/codex", "-c", "model = custom", "app-server"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codex, shared, err := codexProcessPSKind(tc.argv[0], strings.Join(tc.argv, " "))
			if err != nil || !codex || shared != tc.shared {
				t.Fatalf("unambiguous control = (%v, %v, %v), want shared=%v", codex, shared, err, tc.shared)
			}
		})
	}
}
