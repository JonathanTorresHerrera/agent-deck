package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The restart helper process of runRestartAllHelper reads which handler to
// run, its arguments (joined by \x1f) and the parent test's tmux socket dir,
// whose server runs the sessions, from these variables.
const (
	restartAllHandlerEnv = "AGENT_DECK_RESTART_ALL_PA_HANDLER"
	restartAllArgsEnv    = "AGENT_DECK_RESTART_ALL_PA_ARGS"
	restartAllTmuxEnv    = "AGENT_DECK_RESTART_ALL_PA_TMUX_TMPDIR"
)

// restartAllMismatchTitle is the session whose new Claude process the helper's
// probe finds on personal, although it was launched for work.
const restartAllMismatchTitle = "pm-mismatch"

// restartAllVerdict is what the helper's probe finds for the session title,
// under home: the new Claude process of pm-mismatch on personal, although it
// was launched for work, and every other one on work.
func restartAllVerdict(home, title string) session.ProcessAccountVerdict {
	work, personal := filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	v := session.ProcessAccountVerdict{Known: true, Match: true, PID: 4242,
		ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: work, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"work"}}
	if title == restartAllMismatchTitle {
		v.Match, v.EffectiveConfigDir, v.EffectiveAccounts = false, personal, []string{"personal"}
	}
	return v
}

// restartAllAccountFixture gives the test its own HOME and XDG dirs that
// configure the accounts work and personal, a stand-in claude that stays up as
// the only claude, and two Claude sessions on work, pm-match and pm-mismatch,
// started on the test's tmux server. It returns the HOME.
func restartAllAccountFixture(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	t.Setenv("AGENTDECK_ACCOUNT", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	work, personal := filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	configDir, binDir := filepath.Join(home, ".config", "agent-deck"), filepath.Join(home, ".local", "bin")
	for _, dir := range []string{work, personal, configDir, binDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n\n[profiles.personal.claude]\nconfig_dir = %q\n", work, personal)
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(config), 0o600); err != nil {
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
	// In ~/.local/bin, which the spawn adds to PATH.
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var seeded []*session.Instance
	for i, title := range []string{"pm-match", restartAllMismatchTitle} {
		inst := session.NewInstanceWithTool(title, t.TempDir(), "claude")
		inst.Account = "work"
		// A Claude session id with no transcript: the spawn does not wait for
		// one to appear.
		inst.ClaudeSessionID = fmt.Sprintf("5b0c3a5e-6f1d-4c2b-9a7e-%012d", i+1)
		seeded = append(seeded, inst)
	}
	storage, err := session.NewStorageWithProfile("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	err = storage.SaveWithGroups(seeded, nil)
	_ = storage.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, inst := range launchedSessions(t) {
			_ = inst.Kill()
		}
	})
	// The starts are not under test: the probe does not look.
	restore := session.SetProcessAccountProbeForTest(func(*session.Instance, time.Duration) session.ProcessAccountVerdict {
		return session.ProcessAccountVerdict{Reason: session.ProcessAccountNotRunning}
	})
	defer restore()
	for _, inst := range seeded {
		res := runCore("ch_support_test", &jsonModeFlag{}, core.IDSessionStart,
			core.SessionStartIn{Profile: "ch_support_test", Session: inst.Title, NoWait: true}, nil)
		res.Finish()
		if res.Err != nil {
			t.Fatalf("start %s: %v", inst.Title, res.Err)
		}
	}
	return home
}

// runRestartAllHelper runs `session restart args...` through handler (legacy
// or registry) in its own process, because a restart that fails ends with
// os.Exit. It returns the JSON, the stderr and the exit code.
func runRestartAllHelper(t *testing.T, home, handler string, args ...string) (map[string]any, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRestartAllProcessAccountHelperProcess$")
	cmd.Env = append(agentDeckTestEnv(home, nil),
		// TestMain keeps this HOME and XDG instead of making new ones.
		"AGENT_DECK_TASK6_HELPER_PROCESS=1",
		restartAllHandlerEnv+"="+handler,
		restartAllArgsEnv+"="+strings.Join(args, "\x1f"),
		restartAllTmuxEnv+"="+os.Getenv("TMUX_TMPDIR"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run the restart: %v\nstderr: %s", err, stderr.String())
		}
		exit = exitErr.ExitCode()
	}
	// The JSON comes first; a helper that returns adds the test binary's PASS.
	text := stdout.String()
	start := strings.Index(text, "{")
	var out map[string]any
	if start < 0 || json.NewDecoder(strings.NewReader(text[start:])).Decode(&out) != nil {
		t.Fatalf("restart exit %d printed no JSON\nstdout: %s\nstderr: %s", exit, text, stderr.String())
	}
	return out, stderr.String(), exit
}

// TestRestartAllProcessAccountHelperProcess is the restart of
// runRestartAllHelper, on the parent test's tmux server. Its probe gives
// restartAllVerdict, and the legacy handler's sweep prints each boot it
// judges.
func TestRestartAllProcessAccountHelperProcess(t *testing.T) {
	handler := os.Getenv(restartAllHandlerEnv)
	if handler == "" {
		return
	}
	t.Setenv("TMUX_TMPDIR", os.Getenv(restartAllTmuxEnv))
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	home := os.Getenv("HOME")
	restore := session.SetProcessAccountProbeForTest(func(inst *session.Instance, _ time.Duration) session.ProcessAccountVerdict {
		return restartAllVerdict(home, inst.Title)
	})
	defer restore()
	prevSweep := newRestartAllSweep
	newRestartAllSweep = func() *session.BootSweep {
		sweep := prevSweep()
		sweep.Sleep = func(time.Duration) {}
		judge := sweep.AuthDeathAfterBoot
		sweep.AuthDeathAfterBoot = func(inst *session.Instance) bool {
			fmt.Fprintf(os.Stderr, "judged %s\n", inst.ID)
			return judge(inst)
		}
		return sweep
	}
	defer func() { newRestartAllSweep = prevSweep }()

	args := strings.Split(os.Getenv(restartAllArgsEnv), "\x1f")
	switch handler {
	case "legacy":
		handleSessionRestart("ch_support_test", args)
	case "registry":
		cliSessionRestart("ch_support_test", args)
	default:
		t.Fatalf("unknown handler %q", handler)
	}
}

// requireRestartAllLeftRunning checks that both sessions are still running.
func requireRestartAllLeftRunning(t *testing.T) {
	t.Helper()
	sessions := launchedSessions(t)
	if len(sessions) != 2 {
		t.Fatalf("rows = %d, want the 2 sessions", len(sessions))
	}
	for _, inst := range sessions {
		if ts := inst.GetTmuxSession(); ts == nil || !ts.Exists() {
			t.Errorf("%s is not running", inst.Title)
		}
	}
}

// restart --all, through either handler, restarts a session whose new Claude
// process runs on another account than the one it was launched with and leaves
// it running, but reports its row as failed, with the code and text of a
// single restart of that session, and exits 1 as for any failed row. The
// sweep still boots and judges both sessions.
func TestRestartAllReportsAProcessAccountMismatchAsAFailedRow(t *testing.T) {
	for _, handler := range []string{"legacy", "registry"} {
		t.Run(handler, func(t *testing.T) {
			home := restartAllAccountFixture(t)
			byTitle := map[string]*session.Instance{}
			for _, inst := range launchedSessions(t) {
				byTitle[inst.Title] = inst
			}
			match, mismatch := byTitle["pm-match"], byTitle[restartAllMismatchTitle]
			if match == nil || mismatch == nil {
				t.Fatalf("sessions = %v; want pm-match and %s", byTitle, restartAllMismatchTitle)
			}
			// The text of a single restart of pm-mismatch, built as that restart
			// builds it.
			wantText := core.ProcessAccountMismatchText("restart", mismatch.ID, mismatch.Title,
				&session.ProcessAccountMismatchError{SessionID: mismatch.ID, Verdict: restartAllVerdict(home, mismatch.Title)})

			out, stderr, exit := runRestartAllHelper(t, home, handler, "--all", "--json")
			if exit != 1 || out["success"] != false || out["total"] != float64(2) || out["restarted"] != float64(1) || out["failed"] != float64(1) {
				t.Errorf("exit %d, output %v; want exit 1, success false, total 2, restarted 1 and failed 1", exit, out)
			}
			rows := map[string]map[string]any{}
			list, _ := out["sessions"].([]any)
			for _, item := range list {
				if row, ok := item.(map[string]any); ok {
					id, _ := row["id"].(string)
					rows[id] = row
				}
			}
			if row := rows[match.ID]; row["success"] != true || row["error"] != nil {
				t.Errorf("row of %s = %v; want success", match.Title, row)
			}
			if row := rows[mismatch.ID]; row["success"] != false || row["code"] != ErrCodeProcessAccountMismatch || row["error"] != wantText {
				t.Errorf("row of %s = %v; want success false, code %s and the error %q", mismatch.Title, row, ErrCodeProcessAccountMismatch, wantText)
			}
			if handler == "legacy" {
				for _, inst := range []*session.Instance{match, mismatch} {
					if !strings.Contains(stderr, "judged "+inst.ID) {
						t.Errorf("the sweep did not judge %s:\n%s", inst.Title, stderr)
					}
				}
			}
			requireRestartAllLeftRunning(t)

			single, _, exit := runRestartAllHelper(t, home, handler, mismatch.Title, "--force", "--json")
			if exit != 1 || single["success"] != false || single["code"] != ErrCodeProcessAccountMismatch || single["error"] != wantText {
				t.Errorf("single restart of %s: exit %d, output %v; want exit 1, success false, code %s and the error %q",
					mismatch.Title, exit, single, ErrCodeProcessAccountMismatch, wantText)
			}
			requireRestartAllLeftRunning(t)
		})
	}
}
