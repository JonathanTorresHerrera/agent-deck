package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// coreProcessAccountHome gives the test its own HOME that configures the
// accounts work and personal, and a stand-in claude that stays up as the only
// claude (in ~/.local/bin, which the spawn adds to PATH). It returns the two
// accounts' config dirs.
func coreProcessAccountHome(t *testing.T) (work, personal string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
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

// A start or restart whose new Claude process runs on another account than
// the one it was launched with reports PROCESS_ACCOUNT_MISMATCH. The session
// itself started: it is saved and left running, and nothing is retried.
func TestSessionStartAndRestartReportAProcessAccountMismatch(t *testing.T) {
	work, personal := coreProcessAccountHome(t)
	probes := 0
	restore := session.SetProcessAccountProbeForTest(func(*session.Instance, time.Duration) session.ProcessAccountVerdict {
		probes++
		return session.ProcessAccountVerdict{Known: true, PID: 4242,
			ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
			EffectiveConfigDir: personal, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"}}
	})
	t.Cleanup(restore)

	profile := fmt.Sprintf("_core_pm_%d", time.Now().UnixNano())
	inst := session.NewInstanceWithTool("pm-core", t.TempDir(), "claude")
	inst.Account = "work"
	seedStore(t, profile, nil, inst)
	t.Cleanup(func() {
		for _, stored := range loadStore(t, profile) {
			_ = stored.Kill()
		}
	})
	reg := testRegistry(t, Deps{})

	for _, step := range []struct {
		verb string
		in   any
		id   string
	}{
		{"start", SessionStartIn{Profile: profile, Session: "pm-core", NoWait: true}, IDSessionStart},
		{"restart", SessionRestartIn{Profile: profile, Session: "pm-core", Force: true}, IDSessionRestart},
	} {
		probed := probes
		res := reg.Run(context.Background(), step.id, step.in)
		res.Finish()

		ce := AsError(res.Err)
		if ce == nil || ce.Code != CodeProcessAccountMismatch {
			t.Fatalf("%s: err = %v; want %s", step.verb, res.Err, CodeProcessAccountMismatch)
		}
		if !errors.Is(res.Err, session.ErrProcessAccountMismatch) {
			t.Fatalf("%s: err = %v; want it to wrap session.ErrProcessAccountMismatch", step.verb, res.Err)
		}
		for _, want := range []string{step.verb, work, personal, "account work", "account personal", "left running"} {
			if !strings.Contains(ce.Message, want) {
				t.Errorf("%s: message %q does not say %q", step.verb, ce.Message, want)
			}
		}
		data, ok := ce.Data.(*ProcessAccountMismatch)
		if !ok || data.ID != inst.ID || data.Title != "pm-core" || data.Verb != step.verb || data.Tmux == "" || !data.Verdict.Mismatch() {
			t.Fatalf("%s: data = %#v; want the session, its tmux session and the verdict", step.verb, ce.Data)
		}
		if probes-probed != 1 {
			t.Fatalf("%s: probed %d time(s); want 1 (no retry)", step.verb, probes-probed)
		}
		stored := findByTitle(loadStore(t, profile), "pm-core")
		if stored == nil || stored.GetTmuxSession() == nil || stored.GetTmuxSession().Name != data.Tmux || !stored.GetTmuxSession().Exists() {
			t.Fatalf("%s: the session was not saved or not left running: %+v", step.verb, stored)
		}
	}
}
