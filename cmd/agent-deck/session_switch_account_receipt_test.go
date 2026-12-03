package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// WO-DECK-RESUME-STALE-01, item 3: the JSON of `session switch-account` and
// its receipt say what the attempt really did, and name each other.
func TestCLISwitchAccountReceiptRecordsWhatTheSwitchDid(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	workDir := filepath.Join(home, ".claude-work")
	personalDir := filepath.Join(home, ".claude-personal")
	adDir := filepath.Join(home, ".agent-deck")
	for _, dir := range []string{workDir, personalDir, adDir} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	cfg := fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n\n[profiles.personal.claude]\nconfig_dir = %q\n", workDir, personalDir)
	require.NoError(t, os.WriteFile(filepath.Join(adDir, "config.toml"), []byte(cfg), 0o644))

	project := filepath.Join(home, "src", "project")
	id := sessionMoveAddSession(t, home, project, "receipt", "--account", "work")
	const sid = "11111111-2222-3333-4444-555555555555"
	stdout, stderr, code := runAgentDeck(t, home, "session", "set", id, "claude-session-id", sid)
	require.Zero(t, code, "stdout=%s stderr=%s", stdout, stderr)
	key := session.ConvertToClaudeDirName(project)
	source := filepath.Join(workDir, "projects", key, sid+".jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0o700))
	conversation := `{"sessionId":"` + sid + `","type":"user","timestamp":"2026-12-01T03:00:00.000Z","message":"context"}` + "\n"
	require.NoError(t, os.WriteFile(source, []byte(conversation), 0o600))

	// An account that is not configured: refused, nothing committed.
	stdout, stderr, code = runAgentDeck(t, home, "session", "switch-account", id, "nobody", "--no-restart", "--json")
	require.NotZero(t, code, "stdout=%s stderr=%s", stdout, stderr)
	var refused map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &refused), "stdout=%s stderr=%s", stdout, stderr)
	require.Equal(t, false, refused["account_committed"])
	refusedID, ok := refused["attempt_id"].(string)
	require.True(t, ok)
	require.NotEmpty(t, refusedID, "the refusal names its receipt")

	// A stopped session: the conversation is copied, then the account moves.
	stdout, stderr, code = runAgentDeck(t, home, "session", "switch-account", id, "personal", "--no-restart", "--json")
	require.Zero(t, code, "stdout=%s stderr=%s", stdout, stderr)
	var switched map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &switched), "stdout=%s stderr=%s", stdout, stderr)
	destination := filepath.Join(personalDir, "projects", key, sid+".jsonl")
	require.Equal(t, true, switched["transcript_installed"])
	require.Equal(t, false, switched["record_only"])
	require.Equal(t, true, switched["account_committed"])
	require.Equal(t, destination, switched["migrated_path"])
	require.NotEmpty(t, switched["operation_id"])
	switchedID, ok := switched["attempt_id"].(string)
	require.True(t, ok)
	require.NotEmpty(t, switchedID, "the switch names its receipt")
	copied, err := os.ReadFile(destination)
	require.NoError(t, err)
	require.Equal(t, conversation, string(copied))

	// Each JSON names its receipt, and the receipt says the same.
	data, err := os.ReadFile(filepath.Join(home, ".agent-deck", "switch-attempts.jsonl"))
	require.NoError(t, err)
	receipts := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &row))
		attempt, _ := row["attempt_id"].(string)
		require.NotEmpty(t, attempt, "every receipt names its attempt: %s", line)
		receipts[attempt] = row
	}
	require.Contains(t, receipts, refusedID)
	require.Equal(t, "failed", receipts[refusedID]["outcome"])
	require.Equal(t, false, receipts[refusedID]["account_committed"])
	require.Contains(t, receipts, switchedID)
	row := receipts[switchedID]
	require.Equal(t, true, row["transcript_installed"])
	require.Equal(t, true, row["account_committed"])
	require.Equal(t, false, row["record_only"])
	require.Equal(t, switched["operation_id"], row["operation_id"])
	require.Equal(t, "switching_account", row["step"], "a --no-restart switch stops at the commit")
}
