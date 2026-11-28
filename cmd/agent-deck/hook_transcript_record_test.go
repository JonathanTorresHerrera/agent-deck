package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01 item 4: the hook handler records where
// Claude itself says it writes this session's transcript (and the cwd that
// transcript is keyed to), so the exact-source resolver and a restart can find
// a session that moved.
func TestApplyClaudeHookRecords_RecordsClaudesTranscriptLocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "hook_transcript_record")
	acct := filepath.Join(home, "accounts", "Aida2")
	if err := os.MkdirAll(filepath.Join(home, ".agent-deck"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".agent-deck", "config.toml"),
		[]byte(fmt.Sprintf("[profiles.Aida2.claude]\nconfig_dir = %q\n", acct)), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	project := filepath.Join(home, "repos", "hub")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	const sid = "a32e4c58-e70d-4bac-8c5f-9a7a168b8f5c"
	transcript := filepath.Join(acct, "projects", session.ConvertToClaudeDirName(project), sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"sessionId":"`+sid+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	storage := seedCwdSyncInstance(t, "hook_transcript_record", &session.Instance{
		ID: "inst-hook-record", Title: "hook record", Tool: "claude", ProjectPath: project,
		Command: "claude", Account: "Aida2", ClaudeSessionID: sid,
	})

	applyClaudeHookRecords("inst-hook-record", sid, project, transcript)

	got := loadCwdSyncInstance(t, storage, "inst-hook-record")
	if got.ClaudeTranscriptPath != transcript || got.ClaudeTranscriptCwd != project {
		t.Fatalf("recorded transcript %q cwd %q; want %s and %s", got.ClaudeTranscriptPath, got.ClaudeTranscriptCwd, transcript, project)
	}
	if got.ProjectPath != project {
		t.Fatalf("ProjectPath changed to %q", got.ProjectPath)
	}
}
