package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The executor writes its own receipt line before the TUI saves the switched
// session. When that save fails, the last line for the attempt must say so.
func TestAccountSwitchSaveFailureAppendsFailedReceiptLine(t *testing.T) {
	home := isolateSwitchReceipts(t)
	t.Setenv("AGENTDECK_SEAT_USAGE_REFRESH", "off")
	h := NewHome()
	h.storage = nil // the save then fails with "storage is unavailable"
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	source.Account = "personal"
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.instancesMu.Unlock()

	attempt := session.NewSwitchAttempt(source, session.SwitchPreviewTarget{Harness: "claude", Account: "work"}, "tui")
	if err := attempt.Finish("success", "verifying", nil); err != nil {
		t.Fatalf("write executor receipt: %v", err)
	}

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account,
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "claude", account: "work", committed: true,
		nativeResult: &session.HarnessSwitchResult{AttemptID: attempt.ID, OldAccount: "personal", NewAccount: "work", AccountCommitted: true},
	})

	data, err := os.ReadFile(filepath.Join(home, ".agent-deck", "switch-attempts.jsonl"))
	if err != nil {
		t.Fatalf("read receipt log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("receipt log has %d lines, want 2:\n%s", len(lines), data)
	}
	var last session.SwitchAttempt
	if err := json.Unmarshal([]byte(lines[1]), &last); err != nil {
		t.Fatalf("parse last line: %v", err)
	}
	if last.ID != attempt.ID || last.Outcome != "failed" || !last.AccountCommitted || !strings.Contains(last.Error, "storage is unavailable") {
		t.Fatalf("last line = %+v, want a failed line for %s with the save error and account_committed", last, attempt.ID)
	}
}
