package ui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A test home must not read a config from an XDG directory an earlier test left
// in the environment: the helper's own accounts have to be the ones loaded.
func TestUIProcessAccountHome_IgnoresAnInheritedXDGConfig(t *testing.T) {
	xdg := t.TempDir()
	if err := os.MkdirAll(filepath.Join(xdg, "agent-deck"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "agent-deck", "config.toml"), []byte("# no profiles\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)

	uiProcessAccountHome(t)

	if err := session.ValidateAccountSlot("work", "claude"); err != nil {
		t.Fatalf("the helper's account config was not the one loaded: %v", err)
	}
}
