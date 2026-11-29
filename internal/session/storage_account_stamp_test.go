package session

import (
	"path/filepath"
	"strings"
	"testing"
)

// WO-DECK-STAMP-ON-SAVE-01: every path that creates a Claude session persists it through Storage.saveWithGroups,
// so the account is recorded there, once. Before, only `launch` and `add` stamped it (WO-DECK-ACCOUNT-RECORD-
// PREFLIGHT-01). The TUI dialog's "inherit", the TUI's global-search create, the web mutator, conductor setup and `try`
// wrote a blank row that every later reader resolved for itself: the TUI and the rotator to [claude].config_dir,
// the creator to its own CLAUDE_CONFIG_DIR.

func stampTestInstance(id, tool, account string) *Instance {
	return &Instance{ID: id, Title: id, ProjectPath: "/p", GroupPath: "g", Tool: tool, Command: tool, Status: StatusIdle, Account: account}
}

func persistedAccount(t *testing.T, s *Storage, id string) string {
	t.Helper()
	rows, err := s.db.LoadInstances()
	if err != nil {
		t.Fatalf("load rows: %v", err)
	}
	for _, r := range rows {
		if r.ID == id {
			return r.Account
		}
	}
	t.Fatalf("no row %s", id)
	return ""
}

// The creator's environment names the seat (a conductor or `try` run from a Claude session): the new row records it.
func TestStorageSave_StampsANewClaudeRowWithItsResolvedAccount(t *testing.T) {
	aida2, _ := accountStampConfig(t)
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)
	s := newTestStorage(t)
	inst := stampTestInstance("new-1", "claude", "")
	if err := s.SaveWithGroups([]*Instance{inst}, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	if inst.Account != "Aida2" {
		t.Fatalf("in-memory account = %q, want Aida2", inst.Account)
	}
	if got := persistedAccount(t, s, "new-1"); got != "Aida2" {
		t.Fatalf("persisted account = %q, want Aida2", got)
	}
}

// No override (the TUI dialog's "inherit"): the global default home is claude-2's, so the row records claude-2.
func TestStorageSave_GlobalDefaultHomeNamesItsAccount(t *testing.T) {
	accountStampConfig(t)
	s := newTestStorage(t)
	inst := stampTestInstance("new-2", "claude", "")
	if err := s.SaveWithGroups([]*Instance{inst}, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	if got := persistedAccount(t, s, "new-2"); got != "claude-2" {
		t.Fatalf("persisted account = %q, want claude-2", got)
	}
}

// A row this Storage already saved or loaded is history: re-saving it must never invent an account from today's
// environment (audit-accounts reports a blank instead).
func TestStorageSave_NeverRewritesARowItAlreadyHolds(t *testing.T) {
	aida2, _ := accountStampConfig(t)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "no-account-home"))
	s := newTestStorage(t)
	inst := stampTestInstance("old-1", "claude", "")
	if err := s.SaveWithGroups([]*Instance{inst}, nil); err != nil {
		t.Fatalf("first save: %v", err)
	}
	if inst.Account != "" {
		t.Fatalf("a dir that is no account's home stamped %q", inst.Account)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)
	ClearUserConfigCache()
	inst.Title = "renamed"
	if err := s.SaveWithGroups([]*Instance{inst}, nil); err != nil {
		t.Fatalf("second save: %v", err)
	}
	if got := persistedAccount(t, s, "old-1"); got != "" {
		t.Fatalf("re-saved row got account %q, want it left blank", got)
	}

	// The same through a load: a loaded row carries this Storage's snapshot.
	loaded, _, err := s.LoadWithGroups()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := s.SaveWithGroups(loaded, nil); err != nil {
		t.Fatalf("save loaded: %v", err)
	}
	if got := persistedAccount(t, s, "old-1"); got != "" {
		t.Fatalf("loaded and re-saved row got account %q, want it left blank", got)
	}
}

// An Instance rebuilt without this Storage's snapshot is not new when the database already has its id (another
// process created the row). The merge refuses that blind insert; either way the stamp must not touch the instance
// or the row.
func TestStorageSave_ARowAlreadyInTheDatabaseIsNotStamped(t *testing.T) {
	aida2, _ := accountStampConfig(t)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "no-account-home"))
	s := newTestStorage(t)
	if err := s.SaveWithGroups([]*Instance{stampTestInstance("other-1", "claude", "")}, nil); err != nil {
		t.Fatalf("first save: %v", err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)
	ClearUserConfigCache()
	rebuilt := stampTestInstance("other-1", "claude", "")
	if err := s.SaveWithGroups([]*Instance{rebuilt}, nil); err != nil && !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("save rebuilt: unexpected error %v", err)
	}
	if rebuilt.Account != "" {
		t.Fatalf("rebuilt instance stamped %q, want blank", rebuilt.Account)
	}
	if got := persistedAccount(t, s, "other-1"); got != "" {
		t.Fatalf("existing row got account %q, want blank", got)
	}
}

// An account the creator named is kept, and a non-Claude session records none.
func TestStorageSave_LeavesExplicitAndNonClaudeAccountsAlone(t *testing.T) {
	aida2, _ := accountStampConfig(t)
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)
	s := newTestStorage(t)
	explicit := stampTestInstance("explicit-1", "claude", "claude-2")
	codex := stampTestInstance("codex-1", "codex", "")
	if err := s.SaveWithGroups([]*Instance{explicit, codex}, nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	if got := persistedAccount(t, s, "explicit-1"); got != "claude-2" {
		t.Fatalf("explicit account = %q, want claude-2", got)
	}
	if got := persistedAccount(t, s, "codex-1"); got != "" {
		t.Fatalf("codex row got account %q, want none", got)
	}
}
