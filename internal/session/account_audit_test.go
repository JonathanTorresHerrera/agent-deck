package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// lockDirForTest removes every permission from dir until the test ends.
func lockDirForTest(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// CodeRabbit on #31 (Minor): a malformed config.toml made LoadUserConfig fall
// back to defaults, so every configured account looked unconfigured and the
// audit "succeeded". The parse error must reach the caller.
func TestAuditClaudeSessionAccounts_ReportsAConfigError(t *testing.T) {
	home := withTempHome(t)
	writeConfig(t, home, "[profiles.Aida2.claude\nconfig_dir = \"x\"\n")
	ClearUserConfigCache()
	if _, err := AuditClaudeSessionAccounts([]*Instance{exactSourceInstance("Aida2")}); err == nil {
		t.Fatal("audit with a malformed config.toml succeeded; want the parse error")
	}
}

// CodeRabbit on #31 (Minors): an account whose projects dir could not be read
// was reported as if it had been searched. "transcript_missing" and
// "transcript_in_other_account" claim facts the audit never established.
func TestAuditClaudeSessionAccounts_UninspectableIsNotMissing(t *testing.T) {
	t.Run("the recorded account cannot be read", func(t *testing.T) {
		aida2, _, _ := exactSourceFixture(t)
		writeExactTranscript(t, aida2, "D--Dev-Projects-hub")
		lockDirForTest(t, filepath.Join(aida2, "projects"))
		rows, err := AuditClaudeSessionAccounts([]*Instance{exactSourceInstance("Aida2")})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || !reflect.DeepEqual(rows[0].Issues, []string{AuditTranscriptUnreadable}) || !strings.Contains(rows[0].Detail, "permission denied") {
			t.Fatalf("rows = %+v; want one %s row naming the error", rows, AuditTranscriptUnreadable)
		}
	})
	t.Run("another account that may hold it cannot be read", func(t *testing.T) {
		aida2, _, _ := exactSourceFixture(t)
		writeExactTranscript(t, aida2, "D--Dev-Projects-hub")
		lockDirForTest(t, filepath.Join(aida2, "projects"))
		rows, err := AuditClaudeSessionAccounts([]*Instance{exactSourceInstance("claude-5")})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || !reflect.DeepEqual(rows[0].Issues, []string{AuditTranscriptScanIncomplete}) || !strings.Contains(rows[0].Detail, filepath.Join(aida2, "projects")) {
			t.Fatalf("rows = %+v; want one %s row naming the unread dir", rows, AuditTranscriptScanIncomplete)
		}
	})
}

// WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01 item 6: list every live Claude session
// whose record cannot name its seat (blank account) or whose exact transcript
// lives under an account other than the recorded one — without writing.
func TestAuditClaudeSessionAccounts_FlagsBlankAndMismatchedAccounts(t *testing.T) {
	aida2, claude2, _ := exactSourceFixture(t)
	writeExactTranscript(t, aida2, "D--Dev-Projects-hub")

	blank := exactSourceInstance("")
	blank.ID = "blank-1"
	mismatched := exactSourceInstance("claude-5")
	mismatched.ID = "mismatch-1"
	healthy := exactSourceInstance("Aida2")
	healthy.ID = "healthy-1"
	moved := exactSourceInstance("Aida2")
	moved.ID, moved.ProjectPath = "moved-1", "/mnt/d/Dev_Projects/other"
	archived := exactSourceInstance("")
	archived.ID, archived.ArchivedAt = "archived-1", time.Now()
	shell := &Instance{ID: "shell-1", Tool: "shell", Title: "shell"}

	rows, err := AuditClaudeSessionAccounts([]*Instance{blank, mismatched, healthy, moved, archived, shell})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]AccountAuditRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	if _, ok := byID["archived-1"]; ok {
		t.Error("archived session audited")
	}
	if _, ok := byID["shell-1"]; ok {
		t.Error("non-Claude session audited")
	}

	if got := byID["blank-1"]; !reflect.DeepEqual(got.Issues, []string{AuditBlankAccount}) || got.AmbientConfigDir != claude2 || got.AmbientSource != "global" ||
		!reflect.DeepEqual(got.FoundUnder, []string{"account Aida2 (projects/D--Dev-Projects-hub)"}) {
		t.Errorf("blank row = %+v", got)
	}
	if got := byID["mismatch-1"]; !reflect.DeepEqual(got.Issues, []string{AuditTranscriptInOtherAccount}) || got.Detail == "" {
		t.Errorf("mismatched row = %+v", got)
	}
	if got := byID["healthy-1"]; len(got.Issues) != 0 || got.Transcript == "" {
		t.Errorf("healthy row = %+v", got)
	}
	// Found by exact ID inside the recorded account, but not under its recorded
	// path's key: the pre-fix preflight could not switch it.
	if got := byID["moved-1"]; !reflect.DeepEqual(got.Issues, []string{AuditTranscriptKeyedElsewhere}) {
		t.Errorf("moved row = %+v", got)
	}
}

// The audit reads rows through the read-only statedb API; the conversion keeps
// exactly what the checks need.
func TestAuditInstanceFromRow(t *testing.T) {
	toolData, _ := json.Marshal(map[string]any{
		"claude_session_id": exactSourceSID, "multi_repo_enabled": true, "multi_repo_temp_dir": "/tmp/mr",
		"claude_transcript_path": "/a/projects/x/" + exactSourceSID + ".jsonl", "ssh_host": "",
	})
	row := &statedb.InstanceRow{ID: "r1", Title: "t", ProjectPath: "/p", GroupPath: "g", Tool: "claude", Account: "Aida2", ToolData: toolData}
	inst := AuditInstanceFromRow(row)
	if inst.ID != "r1" || inst.Account != "Aida2" || inst.ClaudeSessionID != exactSourceSID || !inst.MultiRepoEnabled ||
		inst.MultiRepoTempDir != "/tmp/mr" || inst.EffectiveWorkingDir() != "/tmp/mr" || inst.ClaudeTranscriptPath == "" || inst.IsArchived() {
		t.Fatalf("converted = %+v", inst)
	}
}
