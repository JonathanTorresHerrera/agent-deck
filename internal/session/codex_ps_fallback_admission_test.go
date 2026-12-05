package session

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/stretchr/testify/require"
)

// Synthetic CI controls of production admission. The identical ordinary and
// same-PID rows demonstrate indistinguishable text, not a native exec observer.
func TestCodexPSFallbackAdmission(t *testing.T) {
	for _, tc := range []struct{ name, args, comm string }{
		{"ordinary_native", "/opt/bin/codex resume", "/opt/bin/codex"},
		{"same_pid_exec", "/opt/bin/codex resume", "/opt/bin/codex"},
		{"spaced_native", "/opt/Agent Tools/codex resume", "/opt/Agent Tools/codex"},
		{"package_daemon", "/srv/app-server-daemon/bin/server --listen", "/srv/app-server-daemon/bin/server"},
		{"unrelated", "/usr/bin/python3 worker.py", "/usr/bin/python3"},
		{"blank_args", "", "/opt/bin/codex"},
		{"truncated_native", "/opt/bin/codex-real resume", "/opt/bin/codex-real"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			codex, shared, err := codexProcessPSFallback(func(field string) ([]byte, error) {
				reads++
				switch field {
				case "args=":
					return []byte(tc.args), nil
				case "comm=":
					return []byte(tc.comm), nil
				default:
					t.Fatalf("unexpected PS field: %q", field)
					return nil, os.ErrInvalid
				}
			})
			require.ErrorIs(t, err, ErrCodexPSArgvUncertain)
			require.False(t, codex)
			require.False(t, shared)
			require.Zero(t, reads, "unsupported production fallback must not read incoherent columns")
		})
	}
}

func TestCodexPSFallbackPreservesIdentity(t *testing.T) {
	for _, mode := range []string{"unbound", "bound"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			cached, foreign := uniqueSID(t), uniqueSID(t)
			if mode == "bound" {
				f.inst.CodexSessionID = cached
			}
			beforeID, beforeProject := f.inst.CodexSessionID, f.inst.ProjectPath
			f.inst.runtimeCodexHome = f.home
			beforeAccount, beforeCommand := f.inst.Account, f.inst.Command
			cachedPath, foreignPath := f.rollout(t, cached), f.rollout(t, foreign)
			beforeBytes := map[string][]byte{}
			beforeInfo := map[string]os.FileInfo{}
			for _, path := range []string{cachedPath, foreignPath} {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				info, err := os.Stat(path)
				require.NoError(t, err)
				beforeBytes[path], beforeInfo[path] = body, info
			}
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{f.inst}))
			stubCodexPaneProcesses(t, nil, nil)
			stubCodexPaneOpenPaths(t, nil, nil)
			codexPaneOpenPaths = (*Instance).openCodexProcessPaths
			codexPaneOwnPaths = (*Instance).openCodexOwnProcessPaths
			previousExists := codexPaneExists
			t.Cleanup(func() { codexPaneExists = previousExists })
			codexPaneExists = func(*Instance) bool { return true }
			psReads, fileReads := 0, 0
			observe := func() ([]codexPaneProcess, error) {
				codex, shared, err := codexProcessPSFallback(func(field string) ([]byte, error) {
					psReads++
					if field == "args=" {
						return []byte("/opt/bin/codex resume"), nil
					}
					return []byte("/opt/bin/codex"), nil
				})
				if !codex {
					return nil, err
				}
				return []codexPaneProcess{{pid: 101, shared: shared}}, err
			}
			codexPaneProcesses = func(*Instance) ([]codexPaneProcess, error) { return observe() }
			codexPaneProcessPIDs = func(*Instance) ([]int, error) {
				procs, err := observe()
				var pids []int
				for _, proc := range procs {
					pids = append(pids, proc.pid)
				}
				return pids, err
			}
			codexProcessOpenFiles = func(int) ([]string, error) {
				fileReads++
				return []string{foreignPath, f.lock(foreign)}, nil
			}
			got, err := resolveCurrentCodexIdentity(f.inst, nil)
			if mode == "bound" {
				require.ErrorIs(t, err, ErrCodexPSArgvUncertain)
			} else {
				// With no cached ID or post-launch candidate, the resolver's
				// existing contract is a generic refusal, not a wrapped probe error.
				require.Error(t, err)
			}
			require.Empty(t, got)
			require.Empty(t, f.inst.LiveCodexThreadID())
			require.True(t, codexPaneMayRunCodex(f.inst), "unsupported is not proof of a cold pane")
			require.ErrorIs(t, reconcileCodexSwitchBinding(f.inst, storage), ErrCodexPSArgvUncertain)
			require.Zero(t, psReads)
			require.Zero(t, fileReads, "unconfirmed process must contribute no foreign descriptors")
			require.Equal(t, beforeID, f.inst.CodexSessionID)
			require.Equal(t, beforeProject, f.inst.ProjectPath)
			require.Equal(t, f.home, f.inst.runtimeCodexHome)
			require.Equal(t, beforeAccount, f.inst.Account)
			require.Equal(t, beforeCommand, f.inst.Command)
			require.NoError(t, storage.Close())
			db, err := statedb.Open(storage.dbPath)
			require.NoError(t, err)
			reopened := &Storage{db: db, dbPath: storage.dbPath, profile: storage.profile}
			t.Cleanup(func() { _ = reopened.Close() })
			rows, _, err := reopened.LoadLite()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, f.inst.ID, rows[0].ID)
			require.Equal(t, beforeID, rows[0].CodexSessionID)
			require.Equal(t, beforeProject, rows[0].ProjectPath)
			require.Equal(t, beforeAccount, rows[0].Account)
			require.Equal(t, beforeCommand, rows[0].Command)
			for path, body := range beforeBytes {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				info, err := os.Stat(path)
				require.NoError(t, err)
				require.Equal(t, body, after)
				require.True(t, os.SameFile(beforeInfo[path], info))
			}
		})
	}
}
