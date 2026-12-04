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

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// processAccountLaunchArgsEnv carries the launch arguments of
// TestProcessAccountLaunchHelperProcess, joined by \x1f.
const processAccountLaunchArgsEnv = "AGENT_DECK_PROCESS_ACCOUNT_LAUNCH_ARGS"

// processAccountLaunchFixture is launchAccountFixture with the accounts work
// and personal, and a fake tmux that also logs every call, so a test can see
// that nothing was typed into the session. It returns the project to launch
// in and the log of tmux calls.
func processAccountLaunchFixture(t *testing.T) (home, project, tmuxLog string) {
	t.Helper()
	home, _ = launchAccountFixture(t)
	work, personal := filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	project = filepath.Join(home, "proj")
	for _, dir := range []string{work, personal, project} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n\n[profiles.personal.claude]\nconfig_dir = %q\n", work, personal)
	if err := os.WriteFile(filepath.Join(home, ".config", "agent-deck", "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	tmuxLog = filepath.Join(home, "tmux-calls.log")
	binDir := t.TempDir()
	fakeTmux := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncase \" $* \" in\n  *' has-session '*) [ -f %q ] && exit 0; exit 1 ;;\nesac\nexit 0\n",
		tmuxLog, filepath.Join(home, ".fake-tmux-alive"))
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return home, project, tmuxLog
}

// runProcessAccountLaunch runs `agent-deck launch args...` in its own process,
// because a launch that reports a mismatch ends with os.Exit. It returns the
// launch's JSON and its exit code.
func runProcessAccountLaunch(t *testing.T, home string, args ...string) (map[string]any, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProcessAccountLaunchHelperProcess$")
	cmd.Env = append(agentDeckTestEnv(home, nil),
		// TestMain keeps this HOME and XDG instead of making new ones.
		"AGENT_DECK_TASK6_HELPER_PROCESS=1",
		processAccountLaunchArgsEnv+"="+strings.Join(args, "\x1f"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run the launch: %v\nstderr: %s", err, stderr.String())
		}
		exit = exitErr.ExitCode()
	}
	// The JSON comes first; a helper that returns adds the test binary's PASS.
	text := stdout.String()
	start := strings.Index(text, "{")
	var out map[string]any
	if start < 0 || json.NewDecoder(strings.NewReader(text[start:])).Decode(&out) != nil {
		t.Fatalf("launch exit %d printed no JSON\nstdout: %s\nstderr: %s", exit, text, stderr.String())
	}
	return out, exit
}

// TestProcessAccountLaunchHelperProcess is the launch of
// runProcessAccountLaunch. The probe answers that the new Claude runs under
// the personal account although the session was launched with work.
func TestProcessAccountLaunchHelperProcess(t *testing.T) {
	args := os.Getenv(processAccountLaunchArgsEnv)
	if args == "" {
		return
	}
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	home := os.Getenv("HOME")
	work, personal := filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	restore := session.SetProcessAccountProbeForTest(func(*session.Instance, time.Duration) session.ProcessAccountVerdict {
		return session.ProcessAccountVerdict{Known: true, PID: 4242,
			ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
			EffectiveConfigDir: personal, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"}}
	})
	defer restore()
	handleLaunch("ch_support_test", strings.Split(args, "\x1f"))
}

// requireLaunchKeptTheSession checks that the launch saved its one session and
// named it, instead of rolling it back.
func requireLaunchKeptTheSession(t *testing.T, out map[string]any) {
	t.Helper()
	sessions := launchedSessions(t)
	if len(sessions) != 1 || out["session_id"] != sessions[0].ID || sessions[0].Account != "work" {
		t.Fatalf("rows %d, launch named %v; want the one saved session on work, kept, not rolled back", len(sessions), out["session_id"])
	}
}

// requireRunningLaunch checks a launch's answer for a session it left running
// on another account: exit 1, PROCESS_ACCOUNT_MISMATCH, the session's id under
// both keys, that it started and is running, its recorded account, the
// verdict, and the text. It returns the session's id.
func requireRunningLaunch(t *testing.T, label, home string, out map[string]any, exit int) string {
	t.Helper()
	if exit != 1 || out["success"] != false || out["code"] != ErrCodeProcessAccountMismatch || out["started"] != true || out["running"] != true {
		t.Fatalf("%s: exit %d, output %v; want exit 1, code %s, started and running", label, exit, out, ErrCodeProcessAccountMismatch)
	}
	id, _ := out["session_id"].(string)
	if id == "" || out["id"] != id || out["account"] != "work" {
		t.Errorf("%s: id %v, session_id %v, account %v; want the session's id under both keys and account work", label, out["id"], out["session_id"], out["account"])
	}
	work, personal := filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	verdict, _ := out["process_account"].(map[string]any)
	if verdict == nil || verdict["known"] != true || verdict["match"] != false || verdict["effective_config_dir"] != personal {
		t.Errorf("%s: process_account = %v; want the mismatched verdict", label, out["process_account"])
	}
	text, _ := out["error"].(string)
	requireRunningMismatchText(t, label, text, id, work, personal)
	return id
}

// A launch whose new Claude runs on another account than the one it was
// launched with fails with PROCESS_ACCOUNT_MISMATCH. The session started: it
// is saved and left running, never rolled back, and the output says so, with
// both dirs and the remedy.
func TestLaunchReportsAProcessAccountMismatch(t *testing.T) {
	home, project, _ := processAccountLaunchFixture(t)

	out, exit := runProcessAccountLaunch(t, home, project, "-t", "pm launch", "-c", "claude", "--account", "work",
		"--no-parent", "--no-wait", "--json")

	requireRunningLaunch(t, "launch", home, out, exit)
	requireLaunchKeptTheSession(t, out)
}

// With a message, launch types nothing into a session whose Claude runs on
// another account, whether it sends the message itself (--no-wait) or the
// start does. It reports the RUNNING session with PROCESS_ACCOUNT_MISMATCH,
// says that the message was not sent and why, keeps the session, and
// journals the held message.
func TestLaunchTypesNoMessageIntoAProcessAccountMismatch(t *testing.T) {
	const marker = "pm-probe-message-7f3a"
	for _, tc := range []struct {
		name string
		wait []string
	}{
		{"no-wait", []string{"--no-wait"}},
		{"wait", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, project, tmuxLog := processAccountLaunchFixture(t)
			args := append([]string{project, "-t", "pm launch message", "-c", "claude", "--account", "work", "--no-parent"}, tc.wait...)

			out, exit := runProcessAccountLaunch(t, home, append(args, "-m", marker, "--json")...)

			id := requireRunningLaunch(t, "launch -m", home, out, exit)
			if out["message_sent"] != false || out["delivery"] != "composer_blocked" || out["reason_code"] != "process_account_mismatch" {
				t.Errorf("message_sent %v, delivery %v, reason_code %v; want false, composer_blocked, process_account_mismatch",
					out["message_sent"], out["delivery"], out["reason_code"])
			}
			if text, _ := out["error"].(string); !strings.Contains(text, "message was not sent") {
				t.Errorf("error %q does not say that the message was not sent", text)
			}
			requireLaunchKeptTheSession(t, out)
			requireNothingTyped(t, "launch -m", tmuxLog, marker)
			requireHeldMessageJournaled(t, "launch -m", id)
		})
	}
}
