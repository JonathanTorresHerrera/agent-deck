package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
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
	testutil.SetPathWithoutClaude(t, home)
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

// inputBoxKeyLog writes Claude's input box to dir and returns shell lines that
// show it and then log every byte the pane is sent to keyLog. It is the screen
// agent-deck waits for before it types a message, so a message it types
// reaches the log. The last line keeps the shell from exec'ing the logger.
func inputBoxKeyLog(t *testing.T, dir string) (lines, keyLog string) {
	t.Helper()
	screen := filepath.Join(dir, "screen")
	keyLog = filepath.Join(dir, "keys")
	if err := os.WriteFile(screen, []byte(claudeInputBoxText()), 0o600); err != nil {
		t.Fatal(err)
	}
	lines = "printf '\\033[H\\033[2J'\ncat " + shellQuoteForTest(screen) + "\nstty raw -echo\ncat > " + shellQuoteForTest(keyLog) + "\nexit 0\n"
	return lines, keyLog
}

// readKeyLog returns what inst's pane was sent before the call. Once the
// stand-in logs keys, it sends a control the way agent-deck types a message
// and waits until the control reaches the log: anything sent to the pane
// before it is in the log by then.
func readKeyLog(t *testing.T, inst *Instance, keyLog string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(keyLog); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stand-in never started logging keys")
		}
		time.Sleep(50 * time.Millisecond)
	}
	const control = "key-log-barrier-2d8c"
	if err := inst.GetTmuxSession().SendKeysAndEnter(control); err != nil {
		t.Fatalf("SendKeysAndEnter: %v", err)
	}
	var keys string
	assertKeysArrive(t, func() string {
		data, _ := os.ReadFile(keyLog)
		keys = string(data)
		return keys
	}, control+"\r")
	before, _, _ := strings.Cut(keys, control)
	return before
}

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
// the sentinel, the session, and a text that says the session is running,
// where it runs, what its record says, and how to fix it.
func requireProcessAccountMismatch(t *testing.T, err error, inst *Instance, work, personal string) {
	t.Helper()
	if !errors.Is(err, ErrProcessAccountMismatch) {
		t.Fatalf("err = %v; want ErrProcessAccountMismatch", err)
	}
	var mm *ProcessAccountMismatchError
	if !errors.As(err, &mm) || mm.SessionID != inst.ID || !mm.Verdict.Mismatch() {
		t.Fatalf("err = %#v; want a *ProcessAccountMismatchError for %s carrying the verdict", err, inst.ID)
	}
	for _, want := range []string{
		"session " + inst.ID + " ",
		"is running on " + personal + " (account personal)",
		"its record says account work",
		work,
		"stop it and start it again",
		"agent-deck session switch-account " + inst.ID + " personal",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not contain %q", err.Error(), want)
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
// nothing to hold back, so it succeeds and only records the mismatch. The
// stand-in shows Claude's input box, so without the check the message would
// be typed into it.
func TestProcessAccountSpawn_StartWithMessageTypesNothingIntoAMismatchedSession(t *testing.T) {
	const marker = "held-message-7f3a"
	for _, tc := range []struct {
		name    string
		message string
	}{
		{"with a message", marker},
		{"without a message", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, keyLog := inputBoxKeyLog(t, t.TempDir())
			inst, work, personal := processAccountSpawnFixture(t, "#!/bin/sh\n"+lines)
			waits := stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict { return spawnMismatchVerdict(work, personal) })

			err := inst.StartWithMessage(tc.message)

			if typed := readKeyLog(t, inst, keyLog); strings.Contains(typed, marker) {
				t.Errorf("the message was typed into the session: %q", typed)
			}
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
// A switch is a spawn path too, so they check the process they spawned, but
// only record a mismatch: what a switch reports is decided by its own checks,
// and a mismatch never fails it.
func TestProcessAccountSpawn_SwitchStartsRecordTheProcessAccount(t *testing.T) {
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
				t.Fatalf("%s = %v; a mismatch must not fail a switch start", tc.name, err)
			}
			requireStableLivePane(t, inst, time.Second)
			if len(*waits) != 1 || (*waits)[0] != processAccountSpawnWait {
				t.Fatalf("probe waits = %v; want one probe that waits %v for the new process", *waits, processAccountSpawnWait)
			}
			requireProcessAccountMismatch(t, inst.ProcessAccountMismatch(), inst, work, personal)
			if n := len(processAccountEvents(t, inst.ID)); n != 1 {
				t.Fatalf("lifecycle events = %d; want 1", n)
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

// A start or restart refused before it spawns replaces no process, so the
// verdict kept for the process that runs stays. The refusals are those of
// spawn_refusal_review_test.go, with its fixtures: the resume-source
// reconcile finds diverged copies, or a restart with an install pending will
// not kill a pane that may still run. The bodies are called directly, with a
// spawn lock that is always free.
func TestProcessAccountSpawn_ARefusedSpawnKeepsTheVerdict(t *testing.T) {
	refusedStart := func(t *testing.T, f *crsFixture) {
		refusalPaneMayStillRun(t, false)
		f.inst.tmuxSession = tmux.NewSession(f.inst.Title, f.project)
		refusalDivergedCopies(t, f)
	}
	restart := func(i *Instance, before uint64) error { return i.restartSpawnLocked(nil, before) }
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *crsFixture)
		call  func(*Instance, uint64) error
	}{
		{"a start its reconcile refuses", refusedStart, (*Instance).startSpawnLocked},
		{"a start with a message its reconcile refuses", refusedStart,
			func(i *Instance, before uint64) error { return i.startWithMessageSpawnLocked("x", before, true) }},
		{"a restart its reconcile refuses", refusalDivergedCopies, restart},
		{"a restart refused while the pane may still run", func(t *testing.T, f *crsFixture) {
			refusalNoOwnershipProbes(t)
			refusalPaneMayStillRun(t, true)
			f.inst.tmuxSession = tmux.NewSession(f.inst.Title, f.project)
			crsWrite(t, f.path("acct-a"), crsConv("u1", "u2"))
			crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4"))
		}, restart},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCRSFixture(t)
			refusalSpawnLock(t)
			tc.setup(t, f)
			kept := spawnMismatchVerdict("/srv/claude/work", "/srv/claude/personal")
			f.inst.processAccount.Store(&kept)
			before := spawnGenerationSnapshot(f.inst.ID)

			if err := tc.call(f.inst, before); err == nil {
				t.Fatal("the call was not refused")
			}
			if spawnGenerationSnapshot(f.inst.ID) != before {
				t.Fatal("the refused call recorded a spawn")
			}
			if got := f.inst.ProcessAccount(); got == nil || !reflect.DeepEqual(*got, kept) {
				t.Fatalf("ProcessAccount() = %+v; want the kept verdict %+v: a refused call replaced no process", got, kept)
			}
		})
	}
}

// A cross-harness switch starts its Claude target from an immutable plan
// (InstanceCrossHarnessLifecycle.StartTarget). A target bound to an account
// gets that account's dir from the plan, the dir the check expects, so it is
// checked like any start and a mismatch is only recorded: StartTarget still
// returns nil. A target with no account gets no dir the check could hold its
// process to, so it is not checked, and the verdict kept for the process its
// start replaced is dropped all the same.
func TestProcessAccountSpawn_ACrossHarnessTargetOnAnAccountIsChecked(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account string
		probes  int
	}{
		{"bound to an account", "work", 1},
		{"with no account", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, work, personal := processAccountSpawnFixture(t, standInThatStaysUp)
			inst.Account = tc.account
			waits := stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict { return spawnMismatchVerdict(work, personal) })
			stale := spawnMatchVerdict(work) // kept for a process before this start
			inst.processAccount.Store(&stale)

			if err := (InstanceCrossHarnessLifecycle{}).StartTarget(context.Background(), inst, crossHarnessTargetPlan(t, inst, work)); err != nil {
				t.Fatalf("StartTarget = %v; a mismatch must not fail a target start", err)
			}
			requireStableLivePane(t, inst, time.Second)
			if len(*waits) != tc.probes {
				t.Fatalf("probe waits = %v; want %d probe(s)", *waits, tc.probes)
			}
			if tc.probes == 0 {
				if v := inst.ProcessAccount(); v != nil {
					t.Fatalf("ProcessAccount() = %+v; want none: the start replaced the process that verdict was for, and a target with no account is not checked", v)
				}
				return
			}
			if (*waits)[0] != processAccountSpawnWait {
				t.Fatalf("probe waits = %v; want one probe that waits %v", *waits, processAccountSpawnWait)
			}
			requireProcessAccountMismatch(t, inst.ProcessAccountMismatch(), inst, work, personal)
			if n := len(processAccountEvents(t, inst.ID)); n != 1 {
				t.Fatalf("lifecycle events = %d; want 1", n)
			}
		})
	}
}

// crossHarnessTargetPlan is the plan a cross-harness switch would start inst
// from as its Claude target: bound to inst's identity and account, exporting
// home as the account's dir when inst has an account, with a staged private
// payload. The payload dir is resolved so no part of its path is a symlink.
func crossHarnessTargetPlan(t *testing.T, inst *Instance, home string) *FreshTargetLaunchPlan {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("pm-cross-harness-context")
	path := filepath.Join(dir, "handoff")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	const sessionID = "0f8fad5b-d9cb-469f-a165-70867728950e"
	plan := &FreshTargetLaunchPlan{
		Target: FreshTargetIdentity{InstanceID: inst.ID, Tool: "claude", SessionID: sessionID, Account: inst.Account,
			ProjectPath: inst.ProjectPath, Title: inst.Title, GroupPath: inst.GroupPath},
		NativeCommand: "claude",
		NativeArgs:    []string{"--session-id", sessionID},
		PayloadPath:   path,
		PayloadSHA256: hex.EncodeToString(sum[:]),
	}
	if inst.Account != "" {
		plan.TargetHome = home
		plan.Environment = map[string]string{"CLAUDE_CONFIG_DIR": home}
	}
	return plan
}

// The mismatch error says that the session is running, on which config dir,
// what its record says, and both ways out, with the session's full id. A
// record with no account is said so, never shown as an empty account. A
// process with no CLAUDE_CONFIG_DIR runs on no seat: on Linux the message
// names Claude's default dir and says why it is used; for a Windows process
// it names no dir, since the Windows side's own setting cannot be seen.
func TestProcessAccountMismatchError_SaysTheSessionRunsAndHowToFixIt(t *testing.T) {
	const (
		work     = "/srv/claude/work"
		personal = "/srv/claude/personal"
		spare    = "/srv/claude/spare"
	)
	onEnv := func(dir string, accounts ...string) ProcessAccountVerdict {
		return ProcessAccountVerdict{Known: true, PID: 7,
			ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
			EffectiveConfigDir: dir, EffectiveSource: ProcessAccountEffectiveFromEnv, EffectiveAccounts: accounts}
	}
	onDefault := onEnv("/srv/user/.claude")
	onDefault.EffectiveSource = ProcessAccountEffectiveDefault
	onAnAccountsDefault := onEnv("/srv/user/.claude", "personal")
	onAnAccountsDefault.EffectiveSource = ProcessAccountEffectiveDefault
	onWindows := onEnv("")
	onWindows.EffectiveSource = ProcessAccountEffectiveWindowsDefault
	noAccount := onEnv(personal, "personal")
	noAccount.ExpectedSource = "config"

	for _, tc := range []struct {
		name    string
		account string
		verdict ProcessAccountVerdict
		want    []string
	}{
		{"another account's dir", "work", onEnv(personal, "personal"), []string{
			`session s-0001 ("pm-text") is running on /srv/claude/personal (account personal), but its record says account work (agent-deck launched it with /srv/claude/work)`,
			"switch it to the account it runs on (agent-deck session switch-account s-0001 personal)",
		}},
		{"Claude's default dir", "work", onDefault, []string{
			"is running on /srv/user/.claude, Claude's default for its home (no CLAUDE_CONFIG_DIR, and no configured account uses that dir), but its record says account work (agent-deck launched it with /srv/claude/work)",
			"switch it to another account (agent-deck session switch-account s-0001 <account>)",
		}},
		{"Claude's default dir that an account uses", "work", onAnAccountsDefault, []string{
			"is running on /srv/user/.claude, Claude's default for its home (no CLAUDE_CONFIG_DIR, and account personal uses that dir), but its record says account work",
			"switch it to the account it runs on (agent-deck session switch-account s-0001 personal)",
		}},
		{"no config dir passed to a Windows process", "work", onWindows, []string{
			"is running with no config dir passed (no CLAUDE_CONFIG_DIR reached its Windows process, so it uses Claude's Windows default or a Windows-side setting), but its record says account work (agent-deck launched it with /srv/claude/work)",
			"agent-deck session switch-account s-0001 <account>",
		}},
		{"a dir two accounts share", "work", onEnv(spare, "personal", "spare"), []string{
			"is running on /srv/claude/spare (accounts personal, spare)",
			"agent-deck session switch-account s-0001 <account>",
		}},
		{"a record with no account", "", noAccount, []string{
			"is running on /srv/claude/personal (account personal), but its record names no account and agent-deck launched it with /srv/claude/work (account work)",
			"agent-deck session switch-account s-0001 personal",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &Instance{ID: "s-0001", Title: "pm-text", Account: tc.account}
			v := tc.verdict
			inst.processAccount.Store(&v)

			err := inst.ProcessAccountMismatch()
			if !errors.Is(err, ErrProcessAccountMismatch) {
				t.Fatalf("ProcessAccountMismatch() = %v; want ErrProcessAccountMismatch", err)
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, "process account mismatch: ") {
				t.Errorf("message %q does not start with the sentinel", msg)
			}
			want := append([]string{"stop it and start it again (agent-deck session stop s-0001, then agent-deck session start s-0001)"}, tc.want...)
			for _, piece := range want {
				if !strings.Contains(msg, piece) {
					t.Errorf("message %q does not contain %q", msg, piece)
				}
			}
			for _, empty := range []string{"''", "account ,", "account )", "account  "} {
				if strings.Contains(msg, empty) {
					t.Errorf("message %q names an empty account (%q)", msg, empty)
				}
			}
			if strings.Contains(msg, "seat") {
				t.Errorf("message %q calls a config dir a seat", msg)
			}
			if tc.verdict.EffectiveSource == ProcessAccountEffectiveWindowsDefault {
				i, j := strings.Index(msg, "is running"), strings.Index(msg, ", but ")
				if i < 0 || j < i {
					t.Fatalf("message %q says nothing of where the process runs", msg)
				}
				if runs := msg[i:j]; strings.ContainsAny(runs, `/\`) {
					t.Errorf("%q names a dir for a Windows process that was passed none", runs)
				}
			}
		})
	}
}

// Summary, the line of the lifecycle event and of the audit's text output,
// follows the same rule as the mismatch error.
func TestProcessAccountVerdictSummary_SaysWhereClaudeRuns(t *testing.T) {
	const work, personal = "/srv/claude/work", "/srv/claude/personal"
	launched := func(dir, source string, accounts ...string) ProcessAccountVerdict {
		return ProcessAccountVerdict{Known: true, PID: 7, ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
			EffectiveConfigDir: dir, EffectiveSource: source, EffectiveAccounts: accounts}
	}
	asLaunched := launched(work, ProcessAccountEffectiveFromEnv, "work")
	asLaunched.Match = true
	for _, tc := range []struct {
		name string
		v    ProcessAccountVerdict
		want string
	}{
		{"as launched", asLaunched, "Claude (pid 7) runs on /srv/claude/work (account work), as launched"},
		{"another account's dir", launched(personal, ProcessAccountEffectiveFromEnv, "personal"),
			"Claude (pid 7) runs on /srv/claude/personal (account personal), but agent-deck launched it with /srv/claude/work (account work)"},
		{"Claude's default dir", launched("/srv/user/.claude", ProcessAccountEffectiveDefault),
			"Claude (pid 7) runs on /srv/user/.claude, Claude's default for its home (no CLAUDE_CONFIG_DIR, and no configured account uses that dir), " +
				"but agent-deck launched it with /srv/claude/work (account work)"},
		{"no config dir passed to a Windows process", launched("", ProcessAccountEffectiveWindowsDefault),
			"Claude (pid 7) runs with no config dir passed (no CLAUDE_CONFIG_DIR reached its Windows process, so it uses Claude's Windows default or a Windows-side setting), " +
				"but agent-deck launched it with /srv/claude/work (account work)"},
		{"not compared", ProcessAccountVerdict{Reason: ProcessAccountNoPane}, "not compared: " + ProcessAccountNoPane},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.v.Summary(); got != tc.want {
				t.Fatalf("Summary() = %q\nwant        %q", got, tc.want)
			}
		})
	}
}

// A view reads the kept verdict on its own goroutine (a TUI render, a web
// handler) while a title sync (SetTitleThreadSafe) or an account switch
// (setAccountThreadSafe) writes the session on another, so
// ProcessAccountMismatch reads the title and the account under the session's
// lock. Only -race can fail this test.
func TestProcessAccountMismatch_ReadsTitleAndAccountUnderTheLock(t *testing.T) {
	inst := &Instance{ID: "s-0002", Title: "pm-race", Account: "work"}
	v := spawnMismatchVerdict("/srv/claude/work", "/srv/claude/personal")
	inst.processAccount.Store(&v)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for n := 0; n < 100; n++ {
			inst.SetTitleThreadSafe("pm-race")
			inst.setAccountThreadSafe("work")
		}
	}()
	for n := 0; n < 100; n++ {
		if !errors.Is(inst.ProcessAccountMismatch(), ErrProcessAccountMismatch) {
			t.Fatal("ProcessAccountMismatch() = nil; want the kept mismatch")
		}
	}
	<-done
}
