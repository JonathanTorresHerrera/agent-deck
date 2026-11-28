package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01: `session set <id> account <name>` copies
// the conversation out of the OLD account's config dir. For a blank account
// that "old dir" is whatever this process resolves (here the global default
// seat), and the migration falls back to the newest file in that project dir —
// so recording the seat a blank-account session really runs under could copy
// a neighbouring conversation. A blank account has no source dir: record only.
func TestAccountMigrationSourceDir_BlankAccountHasNone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	claude2 := filepath.Join(home, "accounts", "claude-2")
	aida2 := filepath.Join(home, "accounts", "Aida2")
	cfgDir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(fmt.Sprintf(
		"[claude]\nconfig_dir = %q\n\n[profiles.Aida2.claude]\nconfig_dir = %q\n\n[profiles.claude-2.claude]\nconfig_dir = %q\n",
		claude2, aida2, claude2)), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	if dir := accountMigrationSourceDir(&session.Instance{Tool: "claude"}); dir != "" {
		t.Fatalf("blank account: migration source %q, want none (never the ambient default seat)", dir)
	}
	if dir := accountMigrationSourceDir(&session.Instance{Tool: "claude", Account: "Aida2"}); dir != aida2 {
		t.Fatalf("recorded account: migration source %q, want %s", dir, aida2)
	}
	if dir := accountMigrationSourceDir(&session.Instance{Tool: "codex", Account: "Aida2"}); dir != "" {
		t.Fatalf("non-Claude tool: migration source %q, want none", dir)
	}
}
