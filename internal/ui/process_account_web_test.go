package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// uiProcessAccountHome gives the test its own HOME that configures the
// accounts work and personal, and a stand-in claude that stays up as the only
// claude (in ~/.local/bin, which the spawn adds to PATH). It returns the two
// accounts' config dirs.
func uiProcessAccountHome(t *testing.T) (work, personal string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("AGENTDECK_ACCOUNT", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	work, personal = filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	for _, dir := range []string{work, personal, filepath.Join(home, ".agent-deck"), filepath.Join(home, ".local", "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n\n[profiles.personal.claude]\nconfig_dir = %q\n", work, personal)
	if err := os.WriteFile(filepath.Join(home, ".agent-deck", "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	var keep []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || strings.HasPrefix(dir, home) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "claude")); err == nil {
			continue
		}
		keep = append(keep, dir)
	}
	t.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
	if err := os.WriteFile(filepath.Join(home, ".local", "bin", "claude"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return work, personal
}

// Starting a Claude session from the web UI whose new process runs on another
// account than the one it was launched with still succeeds: the mismatch is
// kept on the live instance and written as one lifecycle event, and the
// process is left running.
func TestWebMutatorStartSessionToleratesProcessAccountMismatch(t *testing.T) {
	work, personal := uiProcessAccountHome(t)
	probes := 0
	restore := session.SetProcessAccountProbeForTest(func(*session.Instance, time.Duration) session.ProcessAccountVerdict {
		probes++
		return session.ProcessAccountVerdict{Known: true, PID: 4242,
			ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
			EffectiveConfigDir: personal, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"}}
	})
	t.Cleanup(restore)

	profile := fmt.Sprintf("_test_pm_web_%d", time.Now().UnixNano())
	h, storage := newHeadlessHomeForTest(t, profile)
	seeded := session.NewInstanceWithTool("pm-web", t.TempDir(), "claude")
	seeded.Account = "work"
	if err := storage.SaveWithGroups([]*session.Instance{seeded}, session.NewGroupTree([]*session.Instance{seeded})); err != nil {
		t.Fatalf("seed SaveWithGroups: %v", err)
	}
	id := seeded.ID

	// StartSession hydrates h.instanceByID from storage, so the instance it
	// starts is a fresh object, not seeded. Kill whatever the map holds at the
	// end, and seeded too in case hydration never ran.
	t.Cleanup(func() {
		h.instancesMu.RLock()
		live := h.instanceByID[id]
		h.instancesMu.RUnlock()
		if live != nil {
			_ = live.Kill()
		}
		_ = seeded.Kill()
	})

	m := NewWebMutator(h)
	if err := m.StartSession(id); err != nil {
		t.Fatalf("StartSession returned %v; a process account mismatch must not fail the start", err)
	}
	if probes != 1 {
		t.Fatalf("probed %d time(s); want 1", probes)
	}

	h.instancesMu.RLock()
	live := h.instanceByID[id]
	h.instancesMu.RUnlock()
	if live == nil {
		t.Fatalf("session %s is not in the Home's instance map after StartSession", id)
	}
	if live.ProcessAccountMismatch() == nil {
		t.Errorf("the started instance reports no process account mismatch; verdict = %+v", live.ProcessAccount())
	}

	events := 0
	data, err := os.ReadFile(session.GetSessionIDLifecycleLogPath())
	if err != nil {
		t.Fatalf("read lifecycle log: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev session.SessionIDLifecycleEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.InstanceID == id && ev.Action == "process_account_mismatch" {
			events++
		}
	}
	if events != 1 {
		t.Errorf("found %d process_account_mismatch events for %s; want 1", events, id)
	}

	time.Sleep(time.Second)
	tmuxSession := live.GetTmuxSession()
	if tmuxSession == nil || !tmuxSession.Exists() {
		t.Errorf("the session was not left running after the mismatch: tmux session = %+v", tmuxSession)
	}
}
