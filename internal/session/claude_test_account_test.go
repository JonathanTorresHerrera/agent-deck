package session

import (
	"fmt"
	"testing"
)

// recordClaudeTestAccount gives inst a recorded account whose Claude
// config_dir is configDir, in a config private to this test.
//
// Since WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01 an exact Claude source is taken
// from the account the session record holds; a blank account is refused
// instead of being resolved from the reading process's CLAUDE_CONFIG_DIR.
// Tests that exercise export/handoff mechanics therefore record the account
// their fixture transcript lives under.
func recordClaudeTestAccount(t *testing.T, inst *Instance, configDir string) {
	t.Helper()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	writeConfig(t, xdg, fmt.Sprintf("[profiles.test-account.claude]\nconfig_dir = %q\n", configDir))
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	inst.Account = "test-account"
}
