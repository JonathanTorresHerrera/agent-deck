package session

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

// observedVerdict is what a look at a session's Claude process finds in these
// tests: the process runs on /srv/claude/personal, although agent-deck
// launched it with /srv/claude/work, a dir that came from expectedSource.
func observedVerdict(expectedSource string) ProcessAccountVerdict {
	return ProcessAccountVerdict{Known: true, PID: 4242,
		ExpectedConfigDir: "/srv/claude/work", ExpectedSource: expectedSource, ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: "/srv/claude/personal", EffectiveSource: ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"}}
}

// observeFinds makes every look at a session's process find verdict. It
// returns how long each look was allowed to wait.
func observeFinds(t *testing.T, verdict ProcessAccountVerdict) func() []time.Duration {
	t.Helper()
	var waits []time.Duration
	t.Cleanup(SetProcessAccountProbeForTest(func(_ *Instance, wait time.Duration) ProcessAccountVerdict {
		waits = append(waits, wait)
		return verdict
	}))
	return func() []time.Duration { return waits }
}

// ObserveProcessAccount looks once, without waiting, and keeps on the session
// the verdict it returns. A process found on another account than the dir it
// was launched with is then the session's mismatch, which the start, restart
// and launch reports read.
func TestObserveProcessAccount_KeepsAMismatchForTheReports(t *testing.T) {
	inst := &Instance{ID: "s-observe-1", Title: "observed", Tool: "claude", Account: "work"}
	waits := observeFinds(t, observedVerdict("account"))

	got := ObserveProcessAccount(inst)
	if !got.Mismatch() {
		t.Fatalf("verdict %+v; want the mismatch found", got)
	}
	if kept := inst.ProcessAccount(); kept == nil || !reflect.DeepEqual(*kept, got) {
		t.Errorf("kept %+v; want the verdict returned, %+v", kept, got)
	}
	var mismatch *ProcessAccountMismatchError
	if err := inst.ProcessAccountMismatch(); !errors.As(err, &mismatch) || !reflect.DeepEqual(mismatch.Verdict, got) {
		t.Errorf("ProcessAccountMismatch() = %v; want the mismatch observed", err)
	}
	if !reflect.DeepEqual(waits(), []time.Duration{0}) {
		t.Errorf("looked with waits %v; want one look without waiting", waits())
	}
}

// A verdict whose expected dir came from this process's own CLAUDE_CONFIG_DIR
// is kept as unknown, as in the account audit: that dir says nothing about
// what the process that started the session exported. The session then has no
// mismatch to report.
func TestObserveProcessAccount_KeepsAnExpectationFromTheEnvAsUnknown(t *testing.T) {
	inst := &Instance{ID: "s-observe-2", Title: "observed", Tool: "claude", Account: "work"}
	observeFinds(t, observedVerdict("env"))

	got := ObserveProcessAccount(inst)
	if got.Known || got.Match || got.Reason != ProcessAccountExpectedFromEnv {
		t.Errorf("verdict %+v; want unknown, with reason %s", got, ProcessAccountExpectedFromEnv)
	}
	if kept := inst.ProcessAccount(); kept == nil || !reflect.DeepEqual(*kept, got) {
		t.Errorf("kept %+v; want the verdict returned, %+v", kept, got)
	}
	if err := inst.ProcessAccountMismatch(); err != nil {
		t.Errorf("ProcessAccountMismatch() = %v; want nil", err)
	}
}

// The same holds for a worker scratch whose account dir came from this
// process's own CLAUDE_CONFIG_DIR: ObserveProcessAccount applies the rule
// every observer does (ObservedProcessAccount). The scratch's verdict is kept
// as unknown, and the session has no mismatch to report.
func TestObserveProcessAccount_KeepsAScratchAccountFromTheEnvAsUnknown(t *testing.T) {
	inst := &Instance{ID: "s-observe-3", Title: "observed", Tool: "claude", Account: "work"}
	found := observedVerdict(ClaudeConfigSourceWorkerScratch)
	found.ExpectedAccountSource = "env"
	observeFinds(t, found)

	got := ObserveProcessAccount(inst)
	if got.Known || got.Match || got.Reason != ProcessAccountExpectedFromEnv {
		t.Errorf("verdict %+v; want unknown, with reason %s", got, ProcessAccountExpectedFromEnv)
	}
	if kept := inst.ProcessAccount(); kept == nil || !reflect.DeepEqual(*kept, got) {
		t.Errorf("kept %+v; want the verdict returned, %+v", kept, got)
	}
	if err := inst.ProcessAccountMismatch(); err != nil {
		t.Errorf("ProcessAccountMismatch() = %v; want nil", err)
	}
}
