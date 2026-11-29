package session

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// accountStampConfig mirrors the live deck that lost a session's account
// (WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01): two Claude accounts, and the global
// [claude].config_dir pointing at claude-2's home.
func accountStampConfig(t *testing.T) (aida2Dir, claude2Dir string) {
	t.Helper()
	home := withTempHome(t)
	aida2Dir = filepath.Join(home, "accounts", "Aida2")
	claude2Dir = filepath.Join(home, "accounts", "claude-2")
	writeConfig(t, home, fmt.Sprintf(`[claude]
config_dir = %q

[profiles.Aida2.claude]
config_dir = %q

[profiles.claude-2.claude]
config_dir = %q
`, claude2Dir, aida2Dir, claude2Dir))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	return aida2Dir, claude2Dir
}

// The incident: the deck daemon's environment carried CLAUDE_CONFIG_DIR for
// Aida2, a launch named no account, and the row was written with a blank
// account while Claude ran (and wrote its transcript) under Aida2. The account the
// config dir resolves to must be stamped on the new row.
func TestStampResolvedClaudeAccount_AmbientConfigDirNamesItsAccount(t *testing.T) {
	aida2, _ := accountStampConfig(t)
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)

	inst := &Instance{ID: "new", Tool: "claude", Title: "t", ProjectPath: "/p", GroupPath: "Aida"}
	stamp, err := StampResolvedClaudeAccount(inst)
	if err != nil {
		t.Fatalf("stamp: %v", err)
	}
	if inst.Account != "Aida2" || stamp.Account != "Aida2" {
		t.Fatalf("account = %q (stamp %q), want Aida2", inst.Account, stamp.Account)
	}
	if stamp.Source != "resolved:env" || stamp.ConfigDir != aida2 {
		t.Fatalf("stamp = %+v, want source resolved:env and config dir %s", stamp, aida2)
	}
	if err := inst.ValidateAccount(); err != nil {
		t.Fatalf("stamped account must validate: %v", err)
	}
}

// With no ambient override the global default home is used; it is claude-2's
// config_dir, so the row records claude-2 instead of a blank that every later
// reader resolves for itself.
func TestStampResolvedClaudeAccount_GlobalConfigDirNamesItsAccount(t *testing.T) {
	_, claude2 := accountStampConfig(t)

	inst := &Instance{ID: "new", Tool: "claude", Title: "t", ProjectPath: "/p", GroupPath: "Aida"}
	stamp, err := StampResolvedClaudeAccount(inst)
	if err != nil {
		t.Fatalf("stamp: %v", err)
	}
	if inst.Account != "claude-2" || stamp.Source != "resolved:global" || stamp.ConfigDir != claude2 {
		t.Fatalf("account %q stamp %+v, want claude-2 via resolved:global (%s)", inst.Account, stamp, claude2)
	}
}

func TestStampResolvedClaudeAccount_ExplicitAccountIsKept(t *testing.T) {
	aida2, _ := accountStampConfig(t)
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)

	inst := &Instance{ID: "new", Tool: "claude", Title: "t", ProjectPath: "/p", Account: "claude-2"}
	stamp, err := StampResolvedClaudeAccount(inst)
	if err != nil {
		t.Fatalf("stamp: %v", err)
	}
	if inst.Account != "claude-2" || stamp.Account != "claude-2" || stamp.Source != "explicit" {
		t.Fatalf("explicit account changed: account %q stamp %+v", inst.Account, stamp)
	}
}

// A config dir that is no configured account's home (an unmanaged ~/.claude)
// names no account: nothing is invented, the row stays blank.
func TestStampResolvedClaudeAccount_UnmanagedConfigDirStaysBlank(t *testing.T) {
	accountStampConfig(t)
	unmanaged := filepath.Join(t.TempDir(), "elsewhere")
	t.Setenv("CLAUDE_CONFIG_DIR", unmanaged)

	inst := &Instance{ID: "new", Tool: "claude", Title: "t", ProjectPath: "/p"}
	stamp, err := StampResolvedClaudeAccount(inst)
	if err != nil {
		t.Fatalf("stamp: %v", err)
	}
	if inst.Account != "" || stamp.Account != "" || stamp.Source != "" || stamp.ConfigDir != unmanaged {
		t.Fatalf("unmanaged dir must stay blank: account %q stamp %+v", inst.Account, stamp)
	}
}

// Two accounts sharing one home cannot be told apart: nothing is guessed, and
// the launch is not blocked either (review finding): the row stays blank with
// a warning that names the candidates and how to choose.
func TestStampResolvedClaudeAccount_SharedConfigDirIsNotGuessed(t *testing.T) {
	home := withTempHome(t)
	shared := filepath.Join(home, "accounts", "shared")
	writeConfig(t, home, fmt.Sprintf(`[profiles.alpha.claude]
config_dir = %q

[profiles.beta.claude]
config_dir = %q
`, shared, shared))
	ClearUserConfigCache()
	t.Setenv("CLAUDE_CONFIG_DIR", shared)

	inst := &Instance{ID: "new", Tool: "claude", Title: "t", ProjectPath: "/p"}
	stamp, err := StampResolvedClaudeAccount(inst)
	if err != nil {
		t.Fatalf("a shared config dir must not block the launch: %v", err)
	}
	for _, want := range []string{"alpha", "beta", shared, "--account"} {
		if !strings.Contains(stamp.Warning, want) {
			t.Errorf("warning %q does not mention %q", stamp.Warning, want)
		}
	}
	if inst.Account != "" || stamp.Account != "" {
		t.Fatalf("an ambiguous dir must not be stamped, got %q", inst.Account)
	}
}

// A config.toml that fails to parse never blocked a launch before; stamping
// must not start doing so (review finding). Nothing is stamped.
func TestStampResolvedClaudeAccount_UnreadableConfigDoesNotBlockTheLaunch(t *testing.T) {
	home := withTempHome(t)
	writeConfig(t, home, "this is = = not toml [[[\n")
	ClearUserConfigCache()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "somewhere"))

	inst := &Instance{ID: "new", Tool: "claude", Title: "t", ProjectPath: "/p"}
	stamp, err := StampResolvedClaudeAccount(inst)
	if err != nil {
		t.Fatalf("an unreadable config must not block the launch: %v", err)
	}
	if inst.Account != "" || stamp.Warning == "" {
		t.Fatalf("unreadable config: account %q, warning %q; want blank with a warning", inst.Account, stamp.Warning)
	}
}

func TestStampResolvedClaudeAccount_NonClaudeToolIsUntouched(t *testing.T) {
	aida2, _ := accountStampConfig(t)
	t.Setenv("CLAUDE_CONFIG_DIR", aida2)

	inst := &Instance{ID: "new", Tool: "shell", Title: "t", ProjectPath: "/p"}
	stamp, err := StampResolvedClaudeAccount(inst)
	if err != nil {
		t.Fatalf("stamp: %v", err)
	}
	if inst.Account != "" || stamp.Account != "" || stamp.Source != "" {
		t.Fatalf("non-Claude tool must not be stamped: account %q stamp %+v", inst.Account, stamp)
	}
}
