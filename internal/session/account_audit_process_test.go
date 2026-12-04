package session

import (
	"encoding/json"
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
// session exported, so it cannot prove a mismatch.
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
	if len(rows) != 1 || !hasIssue(rows[0].Issues, AuditProcessAccountUnknown) || hasIssue(rows[0].Issues, AuditProcessAccountMismatch) ||
		rows[0].ProcessAccount == nil || rows[0].ProcessAccount.Known || rows[0].ProcessAccount.Reason != ProcessAccountExpectedFromEnv {
		t.Fatalf("rows = %+v; want %s (%s), not a mismatch", rows, AuditProcessAccountUnknown, ProcessAccountExpectedFromEnv)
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
