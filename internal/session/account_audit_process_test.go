package session

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// The fleet audit asks each live Claude session's running process which config
// dir it really got. It never waits for a process to appear (wait 0). These
// tests stub the probe itself.

func stubProcessAccountProbe(t *testing.T, fn func(*Instance) ProcessAccountVerdict) *[]time.Duration {
	t.Helper()
	prev := processAccountProbe
	t.Cleanup(func() { processAccountProbe = prev })
	waits := &[]time.Duration{}
	processAccountProbe = func(inst *Instance, wait time.Duration) ProcessAccountVerdict {
		*waits = append(*waits, wait)
		return fn(inst)
	}
	return waits
}

func hasIssue(issues []string, issue string) bool {
	for _, i := range issues {
		if i == issue {
			return true
		}
	}
	return false
}

func TestAuditClaudeSessionAccounts_ReportsTheProcessAccount(t *testing.T) {
	home, work, personal := probeAccountsFixture(t, "")
	waits := stubProcessAccountProbe(t, func(inst *Instance) ProcessAccountVerdict {
		switch inst.ID {
		case "mismatch-1":
			return ProcessAccountVerdict{Known: true, PID: 41, ExpectedConfigDir: work, ExpectedSource: "account",
				EffectiveConfigDir: personal, EffectiveSource: ProcessAccountEffectiveFromEnv}
		case "match-1":
			return ProcessAccountVerdict{Known: true, Match: true, PID: 42, ExpectedConfigDir: work, ExpectedSource: "account",
				EffectiveConfigDir: work, EffectiveSource: ProcessAccountEffectiveFromEnv}
		case "unknown-1":
			return ProcessAccountVerdict{Reason: ProcessAccountNoClaudeProcess, ExpectedConfigDir: work, ExpectedSource: "account"}
		default:
			return ProcessAccountVerdict{Reason: ProcessAccountNotRunning, ExpectedConfigDir: work, ExpectedSource: "account"}
		}
	})
	var instances []*Instance
	for _, id := range []string{"mismatch-1", "match-1", "unknown-1", "stopped-1"} {
		inst := probeInstance(home, "work")
		inst.ID = id
		instances = append(instances, inst)
	}
	archived := probeInstance(home, "work")
	archived.ID, archived.ArchivedAt = "archived-1", time.Now()
	shell := &Instance{ID: "shell-1", Tool: "shell", Title: "shell"}

	rows, err := AuditClaudeSessionAccounts(append(instances, archived, shell))
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]AccountAuditRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}

	if got := byID["mismatch-1"]; !reflect.DeepEqual(got.Issues, []string{AuditProcessAccountMismatch}) ||
		got.ProcessAccount == nil || got.ProcessAccount.EffectiveConfigDir != personal {
		t.Errorf("mismatch row = %+v", got)
	}
	if got := byID["unknown-1"]; !reflect.DeepEqual(got.Issues, []string{AuditProcessAccountUnknown}) ||
		got.ProcessAccount == nil || got.ProcessAccount.Reason != ProcessAccountNoClaudeProcess {
		t.Errorf("unknown row = %+v", got)
	}
	if got := byID["match-1"]; len(got.Issues) != 0 || got.ProcessAccount == nil || !got.ProcessAccount.Match {
		t.Errorf("match row = %+v", got)
	}
	// A stopped session has no process to ask: nothing to flag.
	if got := byID["stopped-1"]; len(got.Issues) != 0 || got.ProcessAccount == nil || got.ProcessAccount.Reason != ProcessAccountNotRunning {
		t.Errorf("stopped row = %+v", got)
	}
	if len(*waits) != 4 {
		t.Fatalf("probed %d sessions; want the 4 live Claude ones (not the archived or the shell session)", len(*waits))
	}
	for _, w := range *waits {
		if w != 0 {
			t.Fatalf("probe wait = %v; the audit must not wait for a process", w)
		}
	}
}

// The audit runs in a process of its own. An expectation that comes from ITS
// CLAUDE_CONFIG_DIR says nothing about what the process that started the
// session exported, so it cannot prove a mismatch. The verdict is unknown, and
// it is not flagged: the audit saw nothing wrong with the session.
func TestAuditClaudeSessionAccounts_AnExpectationFromItsOwnEnvironmentIsUnknown(t *testing.T) {
	home, work, personal := probeAccountsFixture(t, "")
	t.Setenv("CLAUDE_CONFIG_DIR", work)
	stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict {
		return ProcessAccountVerdict{Known: true, PID: 41, ExpectedConfigDir: work, ExpectedSource: "env",
			EffectiveConfigDir: personal, EffectiveSource: ProcessAccountEffectiveFromEnv}
	})
	rows, err := AuditClaudeSessionAccounts([]*Instance{probeInstance(home, "")})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || hasIssue(rows[0].Issues, AuditProcessAccountUnknown) || hasIssue(rows[0].Issues, AuditProcessAccountMismatch) ||
		rows[0].ProcessAccount == nil || rows[0].ProcessAccount.Known || rows[0].ProcessAccount.Reason != ProcessAccountExpectedFromEnv {
		t.Fatalf("rows = %+v; want process_account unknown (%s), flagged neither %s nor %s",
			rows, ProcessAccountExpectedFromEnv, AuditProcessAccountUnknown, AuditProcessAccountMismatch)
	}
}

// everyProcessAccountReason lists every reason a verdict can be unknown for.
var everyProcessAccountReason = []string{
	ProcessAccountNotClaude, ProcessAccountAmbient, ProcessAccountAliasCommand, ProcessAccountRemote,
	ProcessAccountSandboxed, ProcessAccountNoProcFS, ProcessAccountNotRunning, ProcessAccountNoPane,
	ProcessAccountLookTimedOut, ProcessAccountNoClaudeProcess, ProcessAccountEnvironUnreadable,
	ProcessAccountWindowsDefault, ProcessAccountScratchSourceUnknown, ProcessAccountNoHome,
	ProcessAccountWSLENVUntranslated, ProcessAccountWindowsFormConfigDir, ProcessAccountRelativeConfigDir,
	ProcessAccountNoExpectedDir, ProcessAccountExpectedFromEnv,
}

// unverifiedProcessAccountReasons are the reasons an observer flags: the
// session runs, but which config dir its Claude process got could not be
// verified.
var unverifiedProcessAccountReasons = map[string]bool{
	ProcessAccountNoPane: true, ProcessAccountLookTimedOut: true, ProcessAccountNoClaudeProcess: true,
	ProcessAccountEnvironUnreadable: true, ProcessAccountScratchSourceUnknown: true, ProcessAccountWSLENVUntranslated: true,
	ProcessAccountWindowsFormConfigDir: true, ProcessAccountRelativeConfigDir: true,
}

// The audit flags an unknown verdict only where the session runs and which
// config dir its Claude process got could not be verified: the probe could not
// read its pane, its Claude process or that process's environment, no look at
// its pane returned in time, or what the process got cannot be held to a dir
// from here (a worker scratch whose account cannot be told, a dir handed to a
// Windows Claude untranslated, one written the Windows way, or a relative one).
// Every other reason is by design, with nothing to compare or no way to compare
// from here, and adds no issue. Either way the row's process_account keeps the
// verdict.
func TestAuditClaudeSessionAccounts_FlagsOnlyAnUnverifiedProcessAccount(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	for _, reason := range everyProcessAccountReason {
		t.Run(reason, func(t *testing.T) {
			verdict := ProcessAccountVerdict{Reason: reason, ExpectedConfigDir: work, ExpectedSource: "account"}
			stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict { return verdict })
			rows, err := AuditClaudeSessionAccounts([]*Instance{probeInstance(home, "work")})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].ProcessAccount == nil || !reflect.DeepEqual(*rows[0].ProcessAccount, verdict) {
				t.Fatalf("rows = %+v; want one row whose process_account is the probe's verdict %+v", rows, verdict)
			}
			want := unverifiedProcessAccountReasons[reason]
			if got := hasIssue(rows[0].Issues, AuditProcessAccountUnknown); got != want {
				t.Errorf("issues %v: %s flagged = %v; want %v", rows[0].Issues, AuditProcessAccountUnknown, got, want)
			}
			if hasIssue(rows[0].Issues, AuditProcessAccountMismatch) {
				t.Errorf("issues %v: an unknown verdict is never a mismatch", rows[0].Issues)
			}
		})
	}
}

// The observer's rule reads the verdict alone, so the audit and the TUI apply
// the same one. An expected dir from the observer's own CLAUDE_CONFIG_DIR,
// directly or behind a worker scratch, cannot compare; any other verdict
// stands.
func TestObservedProcessAccount(t *testing.T) {
	work, personal := "/srv/claude/work", "/srv/claude/personal"
	scratch := "/srv/deck/worker-scratch/s-0001"
	compared := func(match bool, expected, source, accountSource string) ProcessAccountVerdict {
		effective := personal
		if match {
			effective = expected
		}
		return ProcessAccountVerdict{Known: true, Match: match, PID: 41, ExpectedConfigDir: expected, ExpectedSource: source,
			ExpectedAccountSource: accountSource, EffectiveConfigDir: effective, EffectiveSource: ProcessAccountEffectiveFromEnv}
	}
	for _, tc := range []struct {
		name       string
		in         ProcessAccountVerdict
		downgraded bool
	}{
		{"a mismatch against the observer's env", compared(false, work, "env", ""), true},
		{"a match against the observer's env", compared(true, work, "env", ""), true},
		{"a scratch the observer's env opened", compared(false, scratch, ClaudeConfigSourceWorkerScratch, "env"), true},
		{"a scratch the record's account opened", compared(false, scratch, ClaudeConfigSourceWorkerScratch, "account"), false},
		{"a mismatch against the record's account", compared(false, work, "account", ""), false},
		{"a match against a group dir", compared(true, work, "group", ""), false},
		{"an unknown verdict keeps its reason", ProcessAccountVerdict{Reason: ProcessAccountNoPane, ExpectedConfigDir: work, ExpectedSource: "env"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.in
			if tc.downgraded {
				want.Known, want.Match, want.Reason = false, false, ProcessAccountExpectedFromEnv
			}
			if got := ObservedProcessAccount(tc.in); !reflect.DeepEqual(got, want) {
				t.Fatalf("ObservedProcessAccount(%+v) = %+v; want %+v", tc.in, got, want)
			}
		})
	}
}

// Observers flag the same sessions through one predicate: an unknown verdict
// with one of the eight reasons that leave a running session's process account
// unverified. A compared verdict is never unverified, whatever its reason.
func TestProcessAccountUnverified(t *testing.T) {
	for _, reason := range everyProcessAccountReason {
		v := ProcessAccountVerdict{Reason: reason, ExpectedConfigDir: "/srv/claude/work", ExpectedSource: "account"}
		if got, want := ProcessAccountUnverified(v), unverifiedProcessAccountReasons[reason]; got != want {
			t.Errorf("ProcessAccountUnverified(unknown, %s) = %v; want %v", reason, got, want)
		}
	}
	for _, v := range []ProcessAccountVerdict{
		{},
		{Known: true, Match: true, PID: 41},
		{Known: true, PID: 41},
		{Known: true, Reason: ProcessAccountNoPane},
	} {
		if ProcessAccountUnverified(v) {
			t.Errorf("ProcessAccountUnverified(%+v) = true; want false", v)
		}
	}
}

// The same holds when a worker scratch exists for the session. With no
// account, conductor or group dir, only the audit's own CLAUDE_CONFIG_DIR opens
// the gate, so the scratch the probe expects, and the account dir behind it,
// come from the audit's environment: the process that started the session may
// have exported nothing at all. The real probe resolves the expectation here.
func TestAuditClaudeSessionAccounts_AScratchOpenedByItsOwnEnvironmentIsUnknown(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	t.Setenv("CLAUDE_CONFIG_DIR", work)
	inst := probeInstance(home, "")
	if err := os.MkdirAll(WorkerScratchConfigDirFor(inst.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	// The process got no CLAUDE_CONFIG_DIR, so it runs on Claude's default dir.
	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
		101: {argv: []string{"claude"}, env: environOf("HOME=" + home)},
	}})
	if v := ProbeProcessAccount(inst, 0); v.ExpectedSource != ClaudeConfigSourceWorkerScratch || !v.Mismatch() {
		t.Fatalf("probe = %+v; the case needs a worker-scratch expectation that the probe alone calls a mismatch", v)
	}

	rows, err := AuditClaudeSessionAccounts([]*Instance{inst})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v; want one", rows)
	}
	if got := rows[0]; hasIssue(got.Issues, AuditProcessAccountMismatch) || got.ProcessAccount == nil ||
		got.ProcessAccount.Known || got.ProcessAccount.Reason != ProcessAccountExpectedFromEnv {
		t.Fatalf("issues %v, process account %+v; want it unknown (%s), not a mismatch", got.Issues, got.ProcessAccount, ProcessAccountExpectedFromEnv)
	}
}

// The probe finds the pane through the row's tmux session and socket, and
// must know a sandboxed session to say it cannot look inside.
func TestAuditInstanceFromRowCarriesTheTmuxSessionAndSandbox(t *testing.T) {
	toolData, _ := json.Marshal(map[string]any{"sandbox": map[string]any{"enabled": true, "image": "img"}})
	row := &statedb.InstanceRow{ID: "r2", Title: "t", ProjectPath: "/p", Tool: "claude", Status: "waiting",
		TmuxSession: "agentdeck_t_1234", TmuxSocketName: "agent-deck", ToolData: toolData}
	inst := AuditInstanceFromRow(row)
	ts := inst.GetTmuxSession()
	if ts == nil || ts.Name != "agentdeck_t_1234" || ts.SocketName != "agent-deck" || inst.TmuxSocketName != "agent-deck" {
		t.Fatalf("tmux session missing or wrong: session %v, instance socket %q", ts != nil, inst.TmuxSocketName)
	}
	if !inst.IsSandboxed() {
		t.Fatal("the sandbox flag was not carried")
	}
	bare := AuditInstanceFromRow(&statedb.InstanceRow{ID: "r3", Tool: "claude"})
	if bare.GetTmuxSession() != nil || bare.IsSandboxed() {
		t.Fatal("a row with no tmux session and no sandbox gained one")
	}
}
