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

// claudeResumePickerScreen is Claude's resume picker waiting for an answer,
// with its first option, "Resume from summary", selected: what Claude shows
// when it resumes a long conversation. Enter in that pane answers it.
const claudeResumePickerScreen = "  This session is 3d 4h old and 312.4k tokens.\n\n" +
	"  Resuming the full session uses a lot of your usage limits. Resuming from a summary uses less.\n\n" +
	"  ❯ 1. Resume from summary (instant, recommended)\n" +
	"    2. Resume full session as-is\n" +
	"    3. Don't ask again\n\n" +
	"  Enter to confirm · Esc to cancel\n"

// resumePickerLaunchArgsEnv carries the launch arguments of
// TestResumePickerLaunchHelperProcess, joined by \x1f.
const resumePickerLaunchArgsEnv = "AGENT_DECK_RESUME_PICKER_LAUNCH_ARGS"

// resumePickerLaunchMatchEnv, set to 1, makes the probe of
// TestResumePickerLaunchHelperProcess answer that the new Claude runs on the
// account the session was launched with.
const resumePickerLaunchMatchEnv = "AGENT_DECK_RESUME_PICKER_LAUNCH_MATCH"

// resumePickerLaunchFixture is processAccountLaunchFixture with a tmux whose
// new session shows Claude's resume picker: it names %1 as the live first pane
// of the session's first window, and every capture prints the picker, so a
// launch that answers the picker presses Enter in %1. Every tmux call is still
// logged to tmuxLog, and tmux is started directly, never through systemd-run.
func resumePickerLaunchFixture(t *testing.T) (home, project, tmuxLog string) {
	t.Helper()
	home, project, tmuxLog = processAccountLaunchFixture(t)
	config, err := os.OpenFile(filepath.Join(home, ".config", "agent-deck", "config.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = config.WriteString("\n[tmux]\nlaunch_as = \"direct\"\n")
	if closeErr := config.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	screen := filepath.Join(home, "resume-picker-screen")
	if err := os.WriteFile(screen, []byte(claudeResumePickerScreen), 0o600); err != nil {
		t.Fatal(err)
	}
	// Only the format that confirms Claude's pane gets a pane: every other
	// list-panes keeps the empty answer the other launch tests get.
	binDir := t.TempDir()
	fakeTmux := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncase \" $* \" in\n"+
		"  *' has-session '*) [ -f %q ] && exit 0; exit 1 ;;\n"+
		"  *' list-panes '*'#{pane_id}|#{pane_dead}'*) echo '%%1|0' ;;\n"+
		"  *' capture-pane '*) cat %q ;;\n"+
		"esac\nexit 0\n", tmuxLog, filepath.Join(home, ".fake-tmux-alive"), screen)
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return home, project, tmuxLog
}

// runResumePickerLaunch runs `agent-deck launch args...` in its own process,
// as runProcessAccountLaunch does. The probe answers that the new Claude runs
// on the account it was launched with when match is set, and on another one
// otherwise. It returns the launch's JSON and its exit code.
func runResumePickerLaunch(t *testing.T, home string, match bool, args ...string) (map[string]any, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestResumePickerLaunchHelperProcess$")
	env := append(agentDeckTestEnv(home, nil),
		// TestMain keeps this HOME and XDG instead of making new ones.
		"AGENT_DECK_TASK6_HELPER_PROCESS=1",
		resumePickerLaunchArgsEnv+"="+strings.Join(args, "\x1f"))
	if match {
		env = append(env, resumePickerLaunchMatchEnv+"=1")
	}
	cmd.Env = env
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

// TestResumePickerLaunchHelperProcess is the launch of runResumePickerLaunch.
// The session is launched with the work account; its new Claude runs under
// personal, or under work when resumePickerLaunchMatchEnv is set.
func TestResumePickerLaunchHelperProcess(t *testing.T) {
	args := os.Getenv(resumePickerLaunchArgsEnv)
	if args == "" {
		return
	}
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	home := os.Getenv("HOME")
	work, personal := filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	effective, accounts := personal, []string{"personal"}
	if os.Getenv(resumePickerLaunchMatchEnv) == "1" {
		effective, accounts = work, []string{"work"}
	}
	restore := session.SetProcessAccountProbeForTest(func(*session.Instance, time.Duration) session.ProcessAccountVerdict {
		return session.ProcessAccountVerdict{Known: true, Match: effective == work, PID: 4242,
			ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
			EffectiveConfigDir: effective, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: accounts}
	})
	defer restore()
	handleLaunch("ch_support_test", strings.Split(args, "\x1f"))
}

// A launch whose new Claude runs on another account presses nothing in the
// session, not even the Enter that answers Claude's resume picker, with or
// without a message and whether or not it waits. A launch whose Claude runs
// on its own account still answers the picker, which shows that the stand-in
// draws a picker the launch would answer.
func TestLaunchAnswersNoResumePickerOnAProcessAccountMismatch(t *testing.T) {
	const marker = "picker-message-4d2e"
	base := func(project string) []string {
		return []string{project, "-t", "picker launch", "-c", "claude", "--account", "work", "--no-parent", "--json"}
	}
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{"no message", nil},
		{"no-wait message", []string{"--no-wait", "-m", marker}},
		{"message", []string{"-m", marker}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, project, tmuxLog := resumePickerLaunchFixture(t)

			out, exit := runResumePickerLaunch(t, home, false, append(base(project), tc.extra...)...)

			requireRunningLaunch(t, tc.name, home, out, exit)
			requireLaunchKeptTheSession(t, out)
			requireNothingTyped(t, tc.name, tmuxLog, marker)
		})
	}

	t.Run("matched account", func(t *testing.T) {
		home, project, tmuxLog := resumePickerLaunchFixture(t)

		out, exit := runResumePickerLaunch(t, home, true, base(project)...)

		if exit != 0 || out["success"] != true {
			t.Fatalf("exit %d, output %v; want a launch that succeeds", exit, out)
		}
		calls, _ := os.ReadFile(tmuxLog)
		if !strings.Contains(string(calls), "send-keys -t %1 Enter") {
			t.Fatalf("the launch did not answer the stand-in's resume picker with Enter in %%1:\n%s", calls)
		}
	})
}
