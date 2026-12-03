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

// WO-DECK-RESUME-STALE-01, item 5 (C4): `session set <id> account <name>` on
// a Claude session runs the real switch. A stopped session's conversation
// moves with its account; a move that fails changes nothing, and the old
// "account set, but conversation not migrated" warning is gone. Other tools
// keep the plain field.

const setAccountCLISID = "5e7ac0de-1111-4222-8333-944455556666"

// setAccountCLIHome is a temp HOME with the Claude accounts acct-a and acct-b.
func setAccountCLIHome(t *testing.T) (home, dirA, dirB string) {
	t.Helper()
	home = t.TempDir()
	dirA = filepath.Join(home, ".claude-acct-a")
	dirB = filepath.Join(home, ".claude-acct-b")
	adDir := filepath.Join(home, ".agent-deck")
	for _, dir := range []string{dirA, dirB, adDir} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	cfg := fmt.Sprintf("[profiles.acct-a.claude]\nconfig_dir = %q\n\n[profiles.acct-b.claude]\nconfig_dir = %q\n", dirA, dirB)
	require.NoError(t, os.WriteFile(filepath.Join(adDir, "config.toml"), []byte(cfg), 0o644))
	return home, dirA, dirB
}

// setAccountCLISession adds a stopped Claude session on acct-a, with its
// conversation, made of turns, in acct-a. It returns the session ID and the
// conversation's project key.
func setAccountCLISession(t *testing.T, home, dirA, title string, turns ...string) (string, string) {
	t.Helper()
	project := filepath.Join(home, "src", title)
	id := sessionMoveAddSession(t, home, project, title, "--account", "acct-a")
	stdout, stderr, code := runAgentDeck(t, home, "session", "set", id, "claude-session-id", setAccountCLISID)
	require.Zero(t, code, "stdout=%s stderr=%s", stdout, stderr)
	key := session.ConvertToClaudeDirName(project)
	setAccountCLIWrite(t, setAccountCLICopy(dirA, key), turns...)
	return id, key
}

// setAccountCLICopy is a config dir's copy of the conversation.
func setAccountCLICopy(configDir, key string) string {
	return filepath.Join(configDir, "projects", key, setAccountCLISID+".jsonl")
}

func setAccountCLIWrite(t *testing.T, path string, turns ...string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(turns, "")), 0o600))
}

// setAccountCLITurn is one line of the conversation, stamped at 2026-12-01Tclock.
func setAccountCLITurn(text, clock string) string {
	return `{"sessionId":"` + setAccountCLISID + `","type":"user","timestamp":"2026-12-01T` + clock + `.000Z","message":"` + text + `"}` + "\n"
}

func setAccountCLIRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// setAccountCLIJSON runs agent-deck with --json and decodes its one object.
func setAccountCLIJSON(t *testing.T, home string, args ...string) (map[string]any, string, int) {
	t.Helper()
	stdout, stderr, code := runAgentDeck(t, home, append(args, "--json")...)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &out), "stdout=%s stderr=%s", stdout, stderr)
	return out, stderr, code
}

// setAccountCLIShownAccount is the account `session show --json` reports.
func setAccountCLIShownAccount(t *testing.T, home, id string) string {
	t.Helper()
	row, stderr, code := setAccountCLIJSON(t, home, "session", "show", id)
	require.Zero(t, code, "stderr=%s", stderr)
	account, ok := row["account"].(string)
	require.True(t, ok, "session show --json reports an account: %v", row)
	return account
}

// setAccountCLIReceipts maps the switch receipts by attempt ID.
func setAccountCLIReceipts(t *testing.T, home string) map[string]map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".agent-deck", "switch-attempts.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	receipts := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &row))
		attempt, _ := row["attempt_id"].(string)
		receipts[attempt] = row
	}
	return receipts
}

func TestCLISessionSetAccountMovesAStoppedConversation(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home, dirA, dirB := setAccountCLIHome(t)
	conversation := setAccountCLITurn("first", "03:00:00") + setAccountCLITurn("second", "03:01:00")
	id, key := setAccountCLISession(t, home, dirA, "set-acct-move", conversation)

	got, stderr, code := setAccountCLIJSON(t, home, "session", "set", id, "account", "acct-b")

	require.Zero(t, code, "got=%v stderr=%s", got, stderr)
	destination := setAccountCLICopy(dirB, key)
	require.Equal(t, true, got["success"])
	require.Equal(t, id, got["id"])
	require.Equal(t, "account", got["field"])
	require.Equal(t, "acct-a", got["old_value"])
	require.Equal(t, "acct-b", got["new_value"])
	require.Equal(t, false, got["record_only"])
	require.Equal(t, true, got["transcript_installed"])
	require.Equal(t, true, got["account_committed"])
	require.Equal(t, destination, got["destination"])
	require.NotEmpty(t, got["operation_id"])
	attemptID, ok := got["attempt_id"].(string)
	require.True(t, ok)
	require.NotEmpty(t, attemptID)
	require.NotContains(t, stderr, "conversation not migrated")

	require.Equal(t, conversation, setAccountCLIRead(t, destination), "the target holds the conversation")
	require.Equal(t, conversation, setAccountCLIRead(t, setAccountCLICopy(dirA, key)), "the source is copied, not moved")
	require.Equal(t, "acct-b", setAccountCLIShownAccount(t, home, id))
	receipt := setAccountCLIReceipts(t, home)[attemptID]
	require.NotNil(t, receipt, "the JSON names its receipt")
	require.Equal(t, "session-set", receipt["trigger"])
	require.Equal(t, true, receipt["account_committed"])
	require.Equal(t, true, receipt["transcript_installed"])
	require.Equal(t, false, receipt["record_only"])
}

func TestCLISessionSetAccountFailedMoveChangesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home, dirA, dirB := setAccountCLIHome(t)
	source := setAccountCLITurn("first", "03:00:00") + setAccountCLITurn("only here", "03:05:00")
	id, key := setAccountCLISession(t, home, dirA, "set-acct-diverged", source)
	// The target holds a newer conversation the source does not have.
	diverged := setAccountCLITurn("first", "03:00:00") + setAccountCLITurn("only there", "03:10:00")
	destination := setAccountCLICopy(dirB, key)
	setAccountCLIWrite(t, destination, diverged)

	got, stderr, code := setAccountCLIJSON(t, home, "session", "set", id, "account", "acct-b")

	require.NotZero(t, code, "got=%v stderr=%s", got, stderr)
	require.Equal(t, false, got["success"])
	require.Equal(t, false, got["account_committed"])
	require.Equal(t, false, got["transcript_installed"])
	// The target's copy has a turn the source lacks: archiving it would drop
	// that turn from every later resume, so the refusal does not offer it.
	require.Contains(t, got["error"], "do not archive it")
	require.NotContains(t, got["error"], "re-run with --archive-destination")
	attemptID, ok := got["attempt_id"].(string)
	require.True(t, ok)
	require.NotEmpty(t, attemptID)
	require.NotContains(t, stderr, "conversation not migrated")
	require.Equal(t, "failed", setAccountCLIReceipts(t, home)[attemptID]["outcome"])

	// The same refusal without --json: an error, never the old warning.
	stdout, stderr, code := runAgentDeck(t, home, "session", "set", id, "account", "acct-b")
	require.NotZero(t, code, "stdout=%s stderr=%s", stdout, stderr)
	require.Contains(t, stderr, "Error:")
	require.NotContains(t, stderr, "account set, but conversation not migrated")
	require.NotContains(t, stdout, "Updated account")

	require.Equal(t, "acct-a", setAccountCLIShownAccount(t, home, id), "the account stays")
	require.Equal(t, source, setAccountCLIRead(t, setAccountCLICopy(dirA, key)))
	require.Equal(t, diverged, setAccountCLIRead(t, destination), "the target's copy is kept")

	// --archive-destination is refused for the same reason, and changes
	// nothing either.
	got, stderr, code = setAccountCLIJSON(t, home, "session", "set", id, "account", "acct-b", "--archive-destination")
	require.NotZero(t, code, "got=%v stderr=%s", got, stderr)
	require.Contains(t, got["error"], "refusing --archive-destination")
	require.Equal(t, false, got["account_committed"])
	require.Equal(t, "acct-a", setAccountCLIShownAccount(t, home, id), "the account stays")
	require.Equal(t, source, setAccountCLIRead(t, setAccountCLICopy(dirA, key)))
	require.Equal(t, diverged, setAccountCLIRead(t, destination), "the target's copy is kept, not archived")
}

func TestCLISessionSetAccountOtherToolsKeepThePlainField(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home, _, _ := setAccountCLIHome(t)
	project := filepath.Join(home, "src", "set-acct-other")
	require.NoError(t, os.MkdirAll(project, 0o755))
	stdout, stderr, code := runAgentDeck(t, home, "add", "-t", "set-acct-other", "-c", "shell", "--no-parent", "--json", project)
	require.Zero(t, code, "stdout=%s stderr=%s", stdout, stderr)
	var added map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &added), "stdout=%s stderr=%s", stdout, stderr)
	id, ok := added["id"].(string)
	require.True(t, ok, "add --json names the session: %v", added)

	got, stderr, code := setAccountCLIJSON(t, home, "session", "set", id, "account", "acct-a")

	require.Zero(t, code, "got=%v stderr=%s", got, stderr)
	require.Equal(t, true, got["success"])
	require.Equal(t, "account", got["field"])
	require.Equal(t, "acct-a", got["new_value"])
	_, switched := got["record_only"]
	require.False(t, switched, "a plain field set, not a switch: %v", got)
	require.Equal(t, "acct-a", setAccountCLIShownAccount(t, home, id), "the set is saved")
	for _, receipt := range setAccountCLIReceipts(t, home) {
		require.NotEqual(t, id, receipt["session_id"], "no switch ran")
	}
}
