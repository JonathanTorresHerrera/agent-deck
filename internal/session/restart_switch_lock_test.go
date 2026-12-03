package session

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Start, StartWithMessage, Restart(WithEnv) and RestartFresh take the
// session's switch source lock with a bounded wait, and re-check the stored
// record once they hold it (instance_switch_lock.go).
//
// Nothing here reaches tmux or a process. Every test replaces the spawn lock
// with one that refuses (errSwitchLockSpawnStop) and counts its calls, and
// nothing these entry points run before the spawn lock touches tmux. A call
// that returns errSwitchLockSpawnStop got past every switch-lock check.

var errSwitchLockSpawnStop = errors.New("test: stopped at the spawn lock")

const switchLockTestSID = "61616161-2222-3333-4444-555555555555"

type switchLockEntry struct {
	name string
	call func(*Instance) error
}

var (
	switchLockStart            = switchLockEntry{"Start", (*Instance).Start}
	switchLockStartWithMessage = switchLockEntry{"StartWithMessage", func(i *Instance) error { return i.StartWithMessage("x") }}
	switchLockRestart          = switchLockEntry{"Restart", (*Instance).Restart}
	switchLockRestartWithEnv   = switchLockEntry{"RestartWithEnv", func(i *Instance) error {
		return i.RestartWithEnv(map[string]string{"SWITCH_LOCK_TEST": "1"})
	}}
	switchLockRestartFresh = switchLockEntry{"RestartFresh", (*Instance).RestartFresh}

	// switchLockEntries are all the public entry points that must take the lock.
	switchLockEntries = []switchLockEntry{
		switchLockStart, switchLockStartWithMessage, switchLockRestart, switchLockRestartWithEnv, switchLockRestartFresh,
	}
)

// isolateSwitchLockTest gives the test a private HOME that configures the
// accounts work and personal, keeps the switch lock, spawn lock and spawn
// stamp files inside it, and stubs the seams (see stubSwitchLockSeams).
func isolateSwitchLockTest(t *testing.T, wait time.Duration) *atomic.Int32 {
	t.Helper()
	home := withTempAgentDeckHome(t, twoAccountConfig)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	withTempLockDir(t)
	return stubSwitchLockSeams(t, wait)
}

// stubSwitchLockSeams sets the switch-lock wait and replaces the spawn lock
// with one that refuses. It returns the number of spawn-lock calls.
func stubSwitchLockSeams(t *testing.T, wait time.Duration) *atomic.Int32 {
	t.Helper()
	prevWait, prevAcquire := spawnSwitchLockWait, instanceSpawnLockAcquireFn
	t.Cleanup(func() { spawnSwitchLockWait, instanceSpawnLockAcquireFn = prevWait, prevAcquire })
	spawnSwitchLockWait = wait
	calls := new(atomic.Int32)
	instanceSpawnLockAcquireFn = func(string) (func(), error) {
		calls.Add(1)
		return nil, errSwitchLockSpawnStop
	}
	return calls
}

func switchLockInstance(t *testing.T, id string) *Instance {
	t.Helper()
	return &Instance{ID: id, Title: id, Tool: "claude", Command: "claude", Account: "work",
		ProjectPath: t.TempDir(), ClaudeSessionID: switchLockTestSID, Status: StatusStopped, CreatedAt: time.Now()}
}

// storedSwitchLockInstance saves a session and returns the copy a long-lived
// process holds: loaded from storage, so it knows the database it came from.
func storedSwitchLockInstance(t *testing.T, storage *Storage, id string) *Instance {
	t.Helper()
	require.NoError(t, storage.Save([]*Instance{switchLockInstance(t, id)}))
	loaded, err := storage.Load()
	require.NoError(t, err)
	for _, inst := range loaded {
		if inst.ID == id {
			require.NotNil(t, inst.restartDB.Load(), "a loaded copy must know its database")
			require.Equal(t, "work", inst.Account)
			return inst
		}
	}
	t.Fatalf("session %s was not stored", id)
	return nil
}

// holdSwitchLock holds the session's switch source lock the way a switch in
// this process does (ExecuteHarnessSwitch). The returned release is idempotent.
func holdSwitchLock(t *testing.T, id string) func() {
	t.Helper()
	lock, err := acquireHarnessSwitchSourceLock(id)
	require.NoError(t, err)
	var once sync.Once
	release := func() { once.Do(lock.Release) }
	t.Cleanup(release)
	return release
}

// holdSwitchLockFile holds only the lock file's flock, the way a switch in
// another agent-deck process does: this process's mutex stays free, so the
// wait ends in the flock loop. flock(2) locks belong to the open file
// description, so a second descriptor in this process conflicts like another
// process would.
func holdSwitchLockFile(t *testing.T, id string) func() {
	t.Helper()
	path, err := harnessSwitchSourceLockPath(id)
	require.NoError(t, err)
	_, lockPath, err := resolveConfigLockPath(path)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(lockPath), 0o700))
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
			_ = file.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// switchLockWaitStarted returns a channel that closes when a start or restart
// begins waiting for the switch lock. The entry points read the spawn
// generation before that, so whatever the test does after the channel closes
// happens while the call waits.
func switchLockWaitStarted(t *testing.T) <-chan struct{} {
	t.Helper()
	prev := acquireSpawnSwitchLockFn
	t.Cleanup(func() { acquireSpawnSwitchLockFn = prev })
	started := make(chan struct{})
	var once sync.Once
	acquireSpawnSwitchLockFn = func(id string, wait time.Duration) (*ConfigFileLock, error) {
		once.Do(func() { close(started) })
		return prev(id, wait)
	}
	return started
}

func awaitSwitchLockWait(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the call never began waiting for the switch lock")
	}
}

// switchLockCall is a start or restart running in a goroutine.
type switchLockCall struct {
	finished chan struct{}
	err      error
}

// goSwitchLockCall runs call in a goroutine. Its cleanup releases the switch
// lock and joins the goroutine; cleanups run last-in first-out, so that happens
// before the seams are restored, even when the test fails early.
func goSwitchLockCall(t *testing.T, release func(), call func() error) *switchLockCall {
	t.Helper()
	c := &switchLockCall{finished: make(chan struct{})}
	go func() {
		defer close(c.finished)
		c.err = call()
	}()
	t.Cleanup(func() {
		release()
		<-c.finished
	})
	return c
}

func (c *switchLockCall) result(t *testing.T) error {
	t.Helper()
	select {
	case <-c.finished:
		return c.err
	case <-time.After(30 * time.Second):
		t.Fatal("the call did not return")
		return nil
	}
}

// B1. While a switch holds the session, every entry point refuses with
// ErrSwitchInProgress, and nothing is started, stopped or cleared.
func TestRestartSwitchLock_RefusesWhileASwitchHoldsTheLock(t *testing.T) {
	holders := []struct {
		name string
		hold func(*testing.T, string) func()
	}{
		{"switch in this process", holdSwitchLock},
		{"switch in another process", holdSwitchLockFile},
	}
	for _, holder := range holders {
		for _, entry := range switchLockEntries {
			t.Run(holder.name+"/"+entry.name, func(t *testing.T) {
				spawnCalls := isolateSwitchLockTest(t, 50*time.Millisecond)
				inst := switchLockInstance(t, "held-"+entry.name)
				holder.hold(t, inst.ID)
				generation := spawnGenerationSnapshot(inst.ID)

				err := entry.call(inst)

				require.ErrorIs(t, err, ErrSwitchInProgress)
				require.ErrorIs(t, err, ErrSwitchBusy)
				require.ErrorIs(t, err, ErrConfigLockBusy)
				require.Zero(t, spawnCalls.Load(), "nothing may reach the spawn lock")
				require.Equal(t, generation, spawnGenerationSnapshot(inst.ID), "nothing may record a spawn")
				require.Equal(t, switchLockTestSID, inst.ClaudeSessionID, "no session binding may be cleared")
				require.Equal(t, "work", inst.Account)
				require.Equal(t, StatusStopped, inst.Status, "a refusal is not a failed session")
			})
		}
	}
}

// B2. A start or restart that waits for a switch goes on once the switch
// releases the session, and not before.
func TestRestartSwitchLock_ProceedsAfterTheSwitchReleases(t *testing.T) {
	for _, entry := range []switchLockEntry{switchLockStart, switchLockStartWithMessage, switchLockRestart, switchLockRestartWithEnv} {
		t.Run(entry.name, func(t *testing.T) {
			isolateSwitchLockTest(t, 10*time.Second)
			inst := switchLockInstance(t, "released-"+entry.name)
			release := holdSwitchLock(t, inst.ID)
			waiting := switchLockWaitStarted(t)
			// held says whether the switch still holds the session. It turns
			// false in the same critical section as the release, so the spawn
			// seam never sees the lock free while held is still true, or the
			// reverse.
			var mu sync.Mutex
			held := true
			var spawnedEarly atomic.Bool
			instanceSpawnLockAcquireFn = func(string) (func(), error) {
				mu.Lock()
				early := held
				mu.Unlock()
				if early {
					spawnedEarly.Store(true)
				}
				return nil, errSwitchLockSpawnStop
			}

			call := goSwitchLockCall(t, release, func() error { return entry.call(inst) })
			awaitSwitchLockWait(t, waiting)
			// A call that does not wait for the lock reaches the spawn lock
			// in this time, while the switch still holds the session.
			time.Sleep(200 * time.Millisecond)
			mu.Lock()
			release()
			held = false
			mu.Unlock()

			require.ErrorIs(t, call.result(t), errSwitchLockSpawnStop, "the call must go on to the spawn lock")
			require.False(t, spawnedEarly.Load(), "the call reached the spawn lock before the switch released the session")
		})
	}
}

// B3. A switch that starts the session while a start or restart waits has
// already done the job: the waiting call returns nil and spawns nothing, as a
// concurrent start does (#1040). A one-shot environment is explicit intent, so
// RestartWithEnv still restarts.
func TestRestartSwitchLock_ASpawnByTheSwitchWhileWaitingIsAlreadyStarted(t *testing.T) {
	for _, tc := range []struct {
		entry         switchLockEntry
		wantRestarted bool
	}{
		{switchLockStart, false},
		{switchLockStartWithMessage, false},
		{switchLockRestart, false},
		{switchLockRestartWithEnv, true},
	} {
		t.Run(tc.entry.name, func(t *testing.T) {
			spawnCalls := isolateSwitchLockTest(t, 10*time.Second)
			inst := switchLockInstance(t, "spawned-"+tc.entry.name)
			release := holdSwitchLock(t, inst.ID)
			waiting := switchLockWaitStarted(t)

			call := goSwitchLockCall(t, release, func() error { return tc.entry.call(inst) })
			awaitSwitchLockWait(t, waiting)
			recordInstanceSpawn(inst.ID) // the switch starts the session ...
			release()                    // ... and finishes

			err := call.result(t)
			if tc.wantRestarted {
				require.ErrorIs(t, err, errSwitchLockSpawnStop)
				require.EqualValues(t, 1, spawnCalls.Load())
				return
			}
			require.NoError(t, err, "a session the switch started is already started")
			require.Zero(t, spawnCalls.Load(), "nothing may spawn a second time")
		})
	}
}

// RestartFresh does not stop at a spawn made while it waited: a fresh restart
// asks for a new conversation, and that spawn is what it replaces. (Start's
// early return there would leave the session killed and not restarted.) The
// shell tool keeps the fresh-restart steps free of MCP and binding writes.
func TestRestartSwitchLock_RestartFreshStillReplacesASpawnMadeWhileItWaited(t *testing.T) {
	spawnCalls := isolateSwitchLockTest(t, 10*time.Second)
	inst := switchLockInstance(t, "fresh-after-spawn")
	inst.Tool, inst.Command, inst.Account, inst.ClaudeSessionID = "shell", "", "", ""
	release := holdSwitchLock(t, inst.ID)
	waiting := switchLockWaitStarted(t)

	call := goSwitchLockCall(t, release, inst.RestartFresh)
	awaitSwitchLockWait(t, waiting)
	recordInstanceSpawn(inst.ID)
	release()

	require.ErrorIs(t, call.result(t), errSwitchLockSpawnStop, "a fresh restart must go on to start")
	require.EqualValues(t, 1, spawnCalls.Load())
}

// B4. A copy loaded before another process switched the session is refused
// under the lock, before anything is stopped, cleared or started, and the
// lock is let go.
func TestRestartSwitchLock_AStaleInMemoryAccountIsRefused(t *testing.T) {
	for _, entry := range switchLockEntries {
		t.Run(entry.name, func(t *testing.T) {
			spawnCalls := isolateSwitchLockTest(t, 2*time.Second)
			storage := newTestStorage(t)
			inst := storedSwitchLockInstance(t, storage, "stale-"+entry.name)
			status := inst.Status
			// Another process switches the session to personal. Raw SQL: the
			// storage writers have guards of their own for account changes,
			// which this test must not depend on.
			_, err := storage.db.DB().Exec("UPDATE instances SET account = ? WHERE id = ?", "personal", inst.ID)
			require.NoError(t, err)

			err = entry.call(inst)

			require.ErrorIs(t, err, ErrStaleSessionRecord)
			require.NotErrorIs(t, err, ErrSwitchInProgress)
			require.Contains(t, err.Error(), `"personal"`, "the error names the stored account")
			require.Zero(t, spawnCalls.Load(), "nothing may reach the spawn lock")
			require.Equal(t, "work", inst.Account)
			require.Equal(t, switchLockTestSID, inst.ClaudeSessionID, "no session binding may be cleared")
			require.Equal(t, status, inst.Status)
			lock, err := acquireSpawnSwitchLockFn(inst.ID, time.Second)
			require.NoError(t, err, "a refused call must let go of the switch lock")
			lock.Release()
		})
	}
}

// The record check compares only the account and the runtime a switch
// rewrites. Native IDs (hooks change them), a tool that status polling
// promoted from "shell", and a row removed meanwhile are not stale records.
func TestRestartSwitchLock_TheRecordCheckComparesOnlyAccountAndRuntime(t *testing.T) {
	cases := []struct {
		name      string
		change    func(t *testing.T, storage *Storage, inst *Instance)
		wantStale bool
	}{
		{"unchanged", func(*testing.T, *Storage, *Instance) {}, false},
		{"account switched", func(t *testing.T, s *Storage, inst *Instance) {
			_, err := s.db.DB().Exec("UPDATE instances SET account = ? WHERE id = ?", "personal", inst.ID)
			require.NoError(t, err)
		}, true},
		{"account switched to none", func(t *testing.T, s *Storage, inst *Instance) {
			_, err := s.db.DB().Exec("UPDATE instances SET account = '' WHERE id = ?", inst.ID)
			require.NoError(t, err)
		}, true},
		{"runtime switched", func(t *testing.T, s *Storage, inst *Instance) {
			_, err := s.db.DB().Exec("UPDATE instances SET tool = ? WHERE id = ?", "codex", inst.ID)
			require.NoError(t, err)
		}, true},
		{"tool promoted from shell in memory", func(t *testing.T, s *Storage, inst *Instance) {
			_, err := s.db.DB().Exec("UPDATE instances SET tool = ? WHERE id = ?", "shell", inst.ID)
			require.NoError(t, err)
		}, false},
		{"native ID changed in memory", func(_ *testing.T, _ *Storage, inst *Instance) {
			inst.ClaudeSessionID = "71717171-2222-3333-4444-555555555555"
		}, false},
		{"row removed", func(t *testing.T, s *Storage, inst *Instance) {
			require.NoError(t, s.db.DeleteInstance(inst.ID))
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spawnCalls := isolateSwitchLockTest(t, 2*time.Second)
			storage := newTestStorage(t)
			inst := storedSwitchLockInstance(t, storage, "record-check")
			tc.change(t, storage, inst)

			err := inst.Restart()

			if tc.wantStale {
				require.ErrorIs(t, err, ErrStaleSessionRecord)
				require.Zero(t, spawnCalls.Load())
				return
			}
			require.ErrorIs(t, err, errSwitchLockSpawnStop, "the restart must get past the record check")
			require.EqualValues(t, 1, spawnCalls.Load())
		})
	}
}

// An instance never loaded from or saved to a Storage has no record to be
// stale. The check must not fall back to another profile's global handle.
func TestRestartSwitchLock_AnUnsavedInstanceSkipsTheRecordCheck(t *testing.T) {
	spawnCalls := isolateSwitchLockTest(t, 2*time.Second)
	inst := switchLockInstance(t, "never-saved")
	require.Nil(t, inst.restartDB.Load())
	require.NoError(t, inst.checkStoredRecordUnchanged())
	require.ErrorIs(t, inst.Start(), errSwitchLockSpawnStop)
	require.EqualValues(t, 1, spawnCalls.Load())
}

// B5. Switch code already holds the lock, so it must start through the
// lock-held variants. Through the public entry points it would wait for its
// own lock and fail the target start and the rollback with ErrSwitchInProgress.
func TestRestartSwitchLock_SwitchInternalsNeverTakeTheLockAgain(t *testing.T) {
	productionStart := nativeSwitchStart // before any fixture stubs it

	t.Run("the lock-held starts run under the held lock", func(t *testing.T) {
		spawnCalls := isolateSwitchLockTest(t, 3*time.Second)
		inst := switchLockInstance(t, "internal-variants")
		holdSwitchLock(t, inst.ID)
		prev := nativeSwitchStart
		t.Cleanup(func() { nativeSwitchStart = prev })
		nativeSwitchStart = productionStart

		for _, start := range []struct {
			name string
			call func() error
		}{
			{"startNativeSwitchInstance", func() error { return startNativeSwitchInstance(inst) }},
			{"startUnderSwitchLock", inst.startUnderSwitchLock},
			{"startWithMessageUnderSwitchLock", func() error { return inst.startWithMessageUnderSwitchLock("x") }},
		} {
			err := start.call()
			require.ErrorIs(t, err, errSwitchLockSpawnStop, start.name)
			require.NotErrorIs(t, err, ErrSwitchInProgress, start.name)
		}
		require.EqualValues(t, 3, spawnCalls.Load())
	})

	t.Run("a switch that restarts its source does not wait for itself", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		nativeSwitchStart = productionStart // the fixture's cleanup restores it
		t.Setenv("CODEX_HOME", filepath.Join(f.home, "codex"))
		withTempLockDir(t)
		spawnCalls := stubSwitchLockSeams(t, 3*time.Second)
		f.running = true
		f.transcript(t, "work", f.project)
		inst := f.claude("internal-switch", "work")

		call := goSwitchLockCall(t, func() {}, func() error {
			_, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "personal"}})
			return err
		})

		err := call.result(t)
		require.ErrorIs(t, err, errSwitchLockSpawnStop, "the target start must reach the spawn lock")
		require.NotErrorIs(t, err, ErrSwitchInProgress, "a switch must never wait for its own lock")
		require.GreaterOrEqual(t, spawnCalls.Load(), int32(1))
	})

	t.Run("switch code calls only the lock-held variants", func(t *testing.T) {
		public := map[string]bool{"Start": true, "StartWithMessage": true, "Restart": true, "RestartWithEnv": true, "RestartFresh": true}
		for _, file := range []string{"harness_switch.go", "harness_switch_progress.go", "codex_recovery.go", "switch_graceful.go"} {
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, file, nil, 0)
			require.NoError(t, err)
			ast.Inspect(parsed, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && public[sel.Sel.Name] {
					t.Errorf("%s calls .%s, which waits for the switch lock its caller holds; use startUnderSwitchLock or startWithMessageUnderSwitchLock",
						fset.Position(call.Pos()), sel.Sel.Name)
				}
				return true
			})
		}
	})
}
