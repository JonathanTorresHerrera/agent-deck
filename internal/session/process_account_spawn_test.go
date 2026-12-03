package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// After a spawn on the public start and restart paths, agent-deck asks the new
// Claude process which config dir it really got (ProbeProcessAccount). A
// definite mismatch is kept on the session, written to the lifecycle log, and
// returned as ErrProcessAccountMismatch by a start that still has a message to
// type, so nothing is typed into a session that runs on another account. The
// process is always left running. These tests start real tmux panes with a
// stand-in claude and replace the probe itself.

// spawnMismatchVerdict is what the probe reports for a session launched with
// the work account whose Claude runs under personal.
func spawnMismatchVerdict(work, personal string) ProcessAccountVerdict {
	return ProcessAccountVerdict{Known: true, PID: 4242,
		ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: personal, EffectiveSource: ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"}}
}

// spawnMatchVerdict is a clean verdict for the same session.
func spawnMatchVerdict(work string) ProcessAccountVerdict {
	return ProcessAccountVerdict{Known: true, Match: true, PID: 4243,
		ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: work, EffectiveSource: ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"work"}}
}

// processAccountSpawnFixture configures the accounts work and personal (see
// probeAccountsFixture), installs standIn as the only claude, in ~/.local/bin
// (the pattern of TestSpawnPath_FakeClaudeOnlyInLocalBin), and returns an
// unstarted Claude session on the work account.
func processAccountSpawnFixture(t *testing.T, standIn string) (inst *Instance, work, personal string) {
	t.Helper()
	skipIfNoTmuxBinary(t)
	home, work, personal := probeAccountsFixture(t, "")
	t.Setenv("AGENTDECK_ACCOUNT", "")
	var keep []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || strings.HasPrefix(dir, home) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "claude")); err == nil {
			continue
		}
		keep = append(keep, dir)
	}
	t.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localBin, "claude"), []byte(standIn), 0o755); err != nil {
		t.Fatal(err)
	}
	inst = NewInstanceWithTool("pm-spawn", t.TempDir(), "claude")
	inst.Account = "work"
	t.Cleanup(func() {
		_ = inst.Kill()
		inst.waitForFastDeathWatchers()
		clearSpawnFailureRecord(inst.ID)
	})
	return inst, work, personal
}

const standInThatStaysUp = "#!/bin/sh\nexec sleep 60\n"

// processAccountEvents returns the lifecycle events that record a process
// account mismatch for the session id.
func processAccountEvents(t *testing.T, id string) []SessionIDLifecycleEvent {
	t.Helper()
	var events []SessionIDLifecycleEvent
	for _, line := range strings.Split(readLifecycleLog(t), "\n") {
		var ev SessionIDLifecycleEvent
		if json.Unmarshal([]byte(line), &ev) != nil || ev.InstanceID != id || ev.Action != "process_account_mismatch" {
			continue
		}
		events = append(events, ev)
	}
	return events
}

// requireProcessAccountMismatch checks the error a mismatch is reported with:
// the sentinel, the session, and both dirs and accounts in its text.
func requireProcessAccountMismatch(t *testing.T, err error, inst *Instance, work, personal string) {
	t.Helper()
	if !errors.Is(err, ErrProcessAccountMismatch) {
		t.Fatalf("err = %v; want ErrProcessAccountMismatch", err)
	}
	var mm *ProcessAccountMismatchError
	if !errors.As(err, &mm) || mm.SessionID != inst.ID || !mm.Verdict.Mismatch() {
		t.Fatalf("err = %#v; want a *ProcessAccountMismatchError for %s carrying the verdict", err, inst.ID)
	}
	for _, want := range []string{work, personal, "account work", "account personal", "left running"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not name %q", err.Error(), want)
		}
	}
}

// A mismatch after Start: Start still succeeds and the process keeps running,
// the verdict is kept on the session, and one lifecycle event names both dirs.
// The callers that report it read ProcessAccountMismatch.
func TestProcessAccountSpawn_StartRecordsAMismatchAndLeavesTheProcessRunning(t *testing.T) {
	inst, work, personal := processAccountSpawnFixture(t, standInThatStaysUp)
	waits := stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict { return spawnMismatchVerdict(work, personal) })

	if err := inst.Start(); err != nil {
		t.Fatalf("Start = %v; a mismatch must not fail the start itself", err)
	}
	if len(*waits) != 1 || (*waits)[0] != processAccountSpawnWait {
		t.Fatalf("probe waits = %v; want one probe that waits %v for the new process", *waits, processAccountSpawnWait)
	}
	requireProcessAccountMismatch(t, inst.ProcessAccountMismatch(), inst, work, personal)
	if v := inst.ProcessAccount(); v == nil || !v.Mismatch() || v.EffectiveConfigDir != personal {
		t.Fatalf("ProcessAccount() = %+v; want the stored mismatch", v)
	}
	events := processAccountEvents(t, inst.ID)
	if len(events) != 1 || events[0].Tool != "claude" || !strings.Contains(events[0].Reason, work) || !strings.Contains(events[0].Reason, personal) {
		t.Fatalf("lifecycle events = %+v; want one process_account_mismatch event naming both dirs", events)
	}
	requireStableLivePane(t, inst, time.Second)
}

// An unknown verdict is never a failure: nothing is flagged and nothing is
// logged as a mismatch.
func TestProcessAccountSpawn_AnUnknownVerdictIsNotAMismatch(t *testing.T) {
	inst, work, _ := processAccountSpawnFixture(t, standInThatStaysUp)
	stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict {
		return ProcessAccountVerdict{Reason: ProcessAccountNoClaudeProcess, ExpectedConfigDir: work, ExpectedSource: "account"}
	})

	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	if err := inst.ProcessAccountMismatch(); err != nil {
		t.Fatalf("ProcessAccountMismatch() = %v; an unknown verdict is not a mismatch", err)
	}
	if v := inst.ProcessAccount(); v == nil || v.Known || v.Reason != ProcessAccountNoClaudeProcess {
		t.Fatalf("ProcessAccount() = %+v; want the stored unknown verdict", v)
	}
	if events := processAccountEvents(t, inst.ID); len(events) != 0 {
		t.Fatalf("lifecycle events = %+v; an unknown verdict logs no mismatch", events)
	}
}

// StartWithMessage probes before it types: on a mismatch it returns the error
// and types nothing, and the process keeps running. With no message there is
// nothing to hold back, so it succeeds and only records the mismatch.
func TestProcessAccountSpawn_StartWithMessageTypesNothingIntoAMismatchedSession(t *testing.T) {
	const marker = "pm-probe-message-7f3a"
	for _, tc := range []struct {
		name    string
		message string
	}{
		{"with a message", marker},
		{"without a message", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typed := filepath.Join(t.TempDir(), "typed")
			inst, work, personal := processAccountSpawnFixture(t, "#!/bin/sh\nexec cat > '"+typed+"'\n")
			waits := stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict { return spawnMismatchVerdict(work, personal) })

			err := inst.StartWithMessage(tc.message)

			if tc.message == "" {
				if err != nil {
					t.Fatalf("StartWithMessage(\"\") = %v; with no message a mismatch is only recorded", err)
				}
			} else {
				requireProcessAccountMismatch(t, err, inst, work, personal)
			}
			if len(*waits) != 1 || (*waits)[0] != processAccountSpawnWait {
				t.Fatalf("probe waits = %v; want one probe that waits %v", *waits, processAccountSpawnWait)
			}
			requireProcessAccountMismatch(t, inst.ProcessAccountMismatch(), inst, work, personal)
			if n := len(processAccountEvents(t, inst.ID)); n != 1 {
				t.Fatalf("lifecycle events = %d; want 1", n)
			}
			requireStableLivePane(t, inst, time.Second)
			if data, _ := os.ReadFile(typed); strings.Contains(string(data), marker) {
				t.Fatalf("the message was typed into the session: %q", data)
			}
		})
	}
}

// Restart, RestartWithEnv and RestartFresh each probe the process they
// spawned, once; a mismatch never fails them, and a clean respawn clears it.
func TestProcessAccountSpawn_RestartsProbeTheProcessTheySpawned(t *testing.T) {
	inst, work, personal := processAccountSpawnFixture(t, standInThatStaysUp)
	mismatch := true
	waits := stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict {
		if mismatch {
			return spawnMismatchVerdict(work, personal)
		}
		return spawnMatchVerdict(work)
	})
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		name string
		call func() error
	}{
		{"Restart", inst.Restart},
		{"RestartWithEnv", func() error { return inst.RestartWithEnv(map[string]string{"PM_PROBE_TEST": "1"}) }},
		{"RestartFresh", inst.RestartFresh},
	} {
		probed := len(*waits)
		if err := step.call(); err != nil {
			t.Fatalf("%s = %v; a mismatch must not fail it", step.name, err)
		}
		if got := len(*waits) - probed; got != 1 || (*waits)[len(*waits)-1] != processAccountSpawnWait {
			t.Fatalf("%s probed %d time(s) (waits %v); want one probe of its spawn", step.name, got, *waits)
		}
		requireProcessAccountMismatch(t, inst.ProcessAccountMismatch(), inst, work, personal)
		requireStableLivePane(t, inst, time.Second)
	}

	mismatch = false
	if err := inst.Restart(); err != nil {
		t.Fatal(err)
	}
	if err := inst.ProcessAccountMismatch(); err != nil {
		t.Fatalf("after a clean respawn ProcessAccountMismatch() = %v; want nil", err)
	}
	if v := inst.ProcessAccount(); v == nil || !v.Match {
		t.Fatalf("ProcessAccount() = %+v; want the clean verdict of the last spawn", v)
	}
	if n := len(processAccountEvents(t, inst.ID)); n != 4 {
		t.Fatalf("lifecycle events = %d; want one per mismatched spawn (4)", n)
	}
}

// A call whose body finds, under the spawn lock, a spawn it did not make
// started nothing (#1040), so it probes nothing: the process belongs to the
// call that spawned it.
func TestProcessAccountSpawn_ACallThatSpawnedNothingProbesNothing(t *testing.T) {
	for _, entry := range []switchLockEntry{switchLockStart, switchLockStartWithMessage, switchLockRestart} {
		t.Run(entry.name, func(t *testing.T) {
			isolateSwitchLockTest(t, time.Second)
			inst := switchLockInstance(t, "won-elsewhere-"+entry.name)
			instanceSpawnLockAcquireFn = func(id string) (func(), error) {
				recordInstanceSpawn(id) // another start held the spawn lock first and spawned
				return func() {}, nil
			}
			waits := stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict {
				return ProcessAccountVerdict{Known: true, ExpectedConfigDir: "/a", EffectiveConfigDir: "/b"}
			})

			if err := entry.call(inst); err != nil {
				t.Fatalf("%s = %v; a session another call started is already started", entry.name, err)
			}
			if len(*waits) != 0 || inst.ProcessAccount() != nil {
				t.Fatalf("probed %d time(s), stored %+v; a call that spawned nothing must not probe", len(*waits), inst.ProcessAccount())
			}
		})
	}
}

// The switch executors and their rollbacks start the session under the switch
// lock they already hold (startUnderSwitchLock, startWithMessageUnderSwitchLock).
// What a switch reports is decided by its own checks, so they never probe.
func TestProcessAccountSpawn_SwitchStartsDoNotProbe(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(*Instance) error
	}{
		{"startUnderSwitchLock", (*Instance).startUnderSwitchLock},
		{"startWithMessageUnderSwitchLock", func(i *Instance) error { return i.startWithMessageUnderSwitchLock("") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, work, personal := processAccountSpawnFixture(t, standInThatStaysUp)
			waits := stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict { return spawnMismatchVerdict(work, personal) })

			if err := tc.start(inst); err != nil {
				t.Fatal(err)
			}
			requireStableLivePane(t, inst, time.Second)
			if len(*waits) != 0 || inst.ProcessAccount() != nil {
				t.Fatalf("probed %d time(s), stored %+v; a switch start must not probe", len(*waits), inst.ProcessAccount())
			}
		})
	}
}

// A start that fails before it spawns has no process to probe. Nothing is
// started, so there is nothing to clean up.
func TestProcessAccountSpawn_AFailedStartProbesNothing(t *testing.T) {
	_, work, personal := probeAccountsFixture(t, "")
	t.Setenv("AGENTDECK_ACCOUNT", "")
	waits := stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict { return spawnMismatchVerdict(work, personal) })
	inst := NewInstanceWithTool("pm-no-tmux", t.TempDir(), "claude")
	inst.Account = "work"
	inst.SetTmuxSessionForTest(nil)

	if err := inst.Start(); err == nil {
		t.Fatal("Start with no tmux session succeeded")
	}
	if len(*waits) != 0 || inst.ProcessAccount() != nil {
		t.Fatalf("probed %d time(s); a failed start must not probe", len(*waits))
	}
}
