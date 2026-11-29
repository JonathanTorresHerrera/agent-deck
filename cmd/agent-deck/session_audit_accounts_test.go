package main

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01 item 6: `session audit-accounts` lists
// every live Claude session with a blank account or a transcript that is not
// under its recorded account, and never writes the registry.
func TestSessionAuditAccountsListsBlankAndMismatchedSessionsReadOnly(t *testing.T) {
	home, aida2 := launchAccountFixture(t)
	const blankSID = "a32e4c58-e70d-4bac-8c5f-9a7a168b8f5c"
	const okSID = "0861555d-ae53-45d5-80cc-3bafd0a81c05"
	for sid, project := range map[string]string{blankSID: "/mnt/d/Dev_Projects/hub", okSID: "/mnt/d/Dev_Projects/hub"} {
		path := filepath.Join(aida2, "projects", session.ConvertToClaudeDirName(project), sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"sessionId":"`+sid+`"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	storage, err := session.NewStorageWithProfile("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	seed := []*session.Instance{
		{ID: "blank-1", Title: "blank seat", Tool: "claude", ProjectPath: "/mnt/d/Dev_Projects/hub", GroupPath: "Aida", ClaudeSessionID: blankSID, Status: session.StatusWaiting, CreatedAt: now},
		{ID: "ok-1", Title: "recorded seat", Tool: "claude", ProjectPath: "/mnt/d/Dev_Projects/hub", GroupPath: "Aida", Account: "Aida2", ClaudeSessionID: okSID, Status: session.StatusWaiting, CreatedAt: now},
	}
	// blank-1 is a row written before WO-DECK-STAMP-ON-SAVE-01, when a save recorded no account. A save now stamps
	// the account its config dir resolves to, so the legacy row is seeded while that dir is no account's home; the
	// audit then runs with no ambient config dir, whatever the shell running the tests carries.
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "pre-stamp-home"))
	session.ClearUserConfigCache()
	if err := storage.SaveWithGroups(seed, nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	session.ClearUserConfigCache()
	dir, err := session.GetProfileDir("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	_ = storage.Close()
	dbPath := filepath.Join(dir, "state.db")
	before := fileSHA256(t, dbPath)

	stdout, stderr, code := runAgentDeck(t, home, "session", "audit-accounts", "--json")
	if code != 0 {
		t.Fatalf("audit exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	var got struct {
		Checked  int                       `json:"checked"`
		Flagged  int                       `json:"flagged"`
		Sessions []session.AccountAuditRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("audit JSON: %v\n%s", err, stdout)
	}
	if got.Checked != 2 || got.Flagged != 1 || len(got.Sessions) != 1 {
		t.Fatalf("audit = checked %d flagged %d listed %d; want 2/1/1\n%s", got.Checked, got.Flagged, len(got.Sessions), stdout)
	}
	row := got.Sessions[0]
	if row.ID != "blank-1" || len(row.Issues) != 1 || row.Issues[0] != session.AuditBlankAccount || len(row.FoundUnder) != 1 {
		t.Fatalf("flagged row = %+v", row)
	}
	if after := fileSHA256(t, dbPath); after != before {
		t.Fatal("audit-accounts modified state.db")
	}

	// --all also lists the healthy session.
	stdout, _, code = runAgentDeck(t, home, "session", "audit-accounts", "--json", "--all")
	if code != 0 {
		t.Fatalf("audit --all exit %d", code)
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil || len(got.Sessions) != 2 {
		t.Fatalf("audit --all listed %d sessions (%v)", len(got.Sessions), err)
	}
}

func fileSHA256(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}
