//go:build eval_smoke

package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// These evals guard what happens when Claude's folder-trust prompt stops a
// message that belongs to a launch, a start or a restart. The session is fine,
// so it must be saved with its Claude session ID and kept, and the command must
// say that the message was not sent.
//
// Unit tests cannot see this. The commands end in os.Exit, the saved row is
// read back by another process, and "launch" must not undo what it started.

// oldResumePicker is picker text that agent-deck once matched anywhere on the
// screen to close Claude's resume picker with Enter. It now answers the picker
// only when the picker ends the screen. Left above the trust prompt, this text
// must not get that Enter after a message was refused.
const oldResumePicker = " Resume from summary\n Resume full session\n\n"

// What the stand-in claude can do instead of showing the trust prompt at once.
const (
	showInputBox = `line=$(printf '─%.0s' $(seq 40)); printf '%s\n❯ \n%s\n  status line\n' "$line" "$line"
stty raw -echo
`
	// Show an input box, and the prompt only after a 13-character message and
	// Enter. "launch" needs --no-assert-done for that: it adds to the message.
	takeMessageFirst = showInputBox + `dd bs=1 count=14 >> "$keys" 2>/dev/null; stty opost onlcr; clear
`
)

// trustPromptSandbox is a sandbox whose claude is a stand-in. It logs how it is
// started, does what before says, shows the trust prompt below the text in
// above, and logs every byte it is sent.
type trustPromptSandbox struct {
	*harness.Sandbox
	t   *testing.T
	env []string
}

func newTrustPromptSandbox(t *testing.T, above, before string, env ...string) *trustPromptSandbox {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sb := harness.NewSandbox(t)
	sb.InstallTmuxShim(t)
	claude := filepath.Join(sb.ShimDir, "claude")
	script := `#!/usr/bin/env bash
keys='` + sb.Home + `/keys'
echo "$*" >> '` + sb.Home + `/starts'
clear
` + before + `cat <<'SCREEN'
` + above + ` Accessing workspace:

 /work/project

 Quick safety check: Is this a project you created or one you trust?

 > No, exit
   Yes, I trust this folder

 Enter to confirm · Esc to cancel
SCREEN
stty raw -echo
exec cat >> "$keys"
`
	config := "[tmux]\nlaunch_in_user_scope = false\n\n[claude]\ncommand = \"" + claude + "\"\n\n[mcps.notes]\ncommand = \"true\"\n"
	mustMkdir(t, filepath.Join(sb.Home, ".agent-deck"))
	mustMkdir(t, filepath.Join(sb.Home, "project"))
	if err := os.WriteFile(claude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sb.Home, ".agent-deck", "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return &trustPromptSandbox{Sandbox: sb, t: t, env: env}
}

// run returns what agent-deck printed and its exit code.
// runDeadline bounds one agent-deck command. A message stopped at the trust
// prompt must fail fast: waiting there means waiting for an input box that
// only a person's answer can bring up, and the readiness wait allows ten
// minutes.
const runDeadline = 45 * time.Second

func (sb *trustPromptSandbox) run(args ...string) (string, int) {
	sb.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, sb.BinPath, args...)
	cmd.Env = append(sb.Env(), sb.env...)
	cmd.Dir = sb.Home
	// A tmux server that the command started may still hold its output open.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		sb.t.Fatalf("agent-deck %v did not finish within %s:\n%s", args, runDeadline, out)
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	}
	sb.t.Fatalf("agent-deck %v: %v", args, err)
	return "", -1
}

// launch is a launch of the stand-in with its initial message.
func (sb *trustPromptSandbox) launch(title string, flags ...string) []string {
	return append([]string{"launch", filepath.Join(sb.Home, "project"), "-c", "claude", "-t", title,
		"-g", "evalgrp", "--no-parent", "-m", "first message"}, flags...)
}

func (sb *trustPromptSandbox) json(out string) map[string]any {
	sb.t.Helper()
	var got map[string]any
	start, end := strings.Index(out, "{"), strings.LastIndex(out, "}")
	if start < 0 || end < start || json.Unmarshal([]byte(out[start:end+1]), &got) != nil {
		sb.t.Fatalf("no JSON object in:\n%s", out)
	}
	return got
}

// messageNotSent runs a --json command that must start the session, fail
// because of its message, and say so.
func (sb *trustPromptSandbox) messageNotSent(args ...string) map[string]any {
	sb.t.Helper()
	out, code := sb.run(args...)
	got := sb.json(out)
	text, _ := got["error"].(string)
	if code != 1 || got["success"] != false || got["started"] != true || got["message_sent"] != false ||
		!strings.Contains(text, "started, message not sent") || !strings.Contains(text, "folder-trust prompt") {
		sb.t.Fatalf("agent-deck %v: exit %d, want exit 1 and \"started, message not sent\":\n%s", args, code, out)
	}
	return got
}

// startedWith returns the session ID claude was started with, and how often it
// was started.
func (sb *trustPromptSandbox) startedWith() (string, int) {
	sb.t.Helper()
	starts, err := os.ReadFile(filepath.Join(sb.Home, "starts"))
	if err != nil {
		sb.t.Fatalf("claude was never started: %v", err)
	}
	id := regexp.MustCompile(`--session-id (\S+)`).FindStringSubmatch(string(starts))
	if id == nil {
		sb.t.Fatalf("claude was started without a session ID: %s", starts)
	}
	return id[1], strings.Count(string(starts), "\n")
}

// requireKept checks that the session is still running and that the Claude
// session ID it was started with was saved. It kills the session in between,
// because agent-deck can also read the ID of a running session from tmux.
func (sb *trustPromptSandbox) requireKept(title string) {
	sb.t.Helper()
	sessions, err := sb.TmuxTry("list-sessions", "-F", "#{session_name}")
	name := regexp.MustCompile(`(?m)^agentdeck_` + title + `_\S+`).FindString(sessions)
	if err != nil || name == "" {
		sb.t.Fatalf("the session is not running: %v\n%s", err, sessions)
	}
	if out, err := sb.TmuxTry("kill-session", "-t", name); err != nil {
		sb.t.Fatalf("tmux kill-session: %v\n%s", err, out)
	}
	out, code := sb.run("session", "show", title, "--json")
	if code != 0 {
		sb.t.Fatalf("the session was not saved: exit %d\n%s", code, out)
	}
	want, _ := sb.startedWith()
	if got := sb.json(out)["claude_session_id"]; got != want {
		sb.t.Errorf("the saved Claude session ID is %v, want %s", got, want)
	}
}

func (sb *trustPromptSandbox) keys() string {
	keys, _ := os.ReadFile(filepath.Join(sb.Home, "keys"))
	return string(keys)
}

// trustPromptLogLines counts the sends that the session event journal says the
// trust prompt stopped. CLI commands never open the debug log.
func trustPromptLogLines(t *testing.T, home string) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasPrefix(entry.Name(), "sessions-") || !strings.HasSuffix(entry.Name(), ".jsonl") {
			return nil
		}
		log, err := os.ReadFile(path)
		count += strings.Count(string(log), `"stopped_by":"trust_prompt"`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestEval_Session_LaunchKeepsASessionItsMessageCouldNotReach(t *testing.T) {
	t.Parallel()
	t.Run("and says why", func(t *testing.T) {
		t.Parallel()
		sb := newTrustPromptSandbox(t, oldResumePicker, "")
		got := sb.messageNotSent(sb.launch("blocked", "--json")...)
		id, starts := sb.startedWith()
		if got["claude_session_id"] != id || got["delivery"] != "dialog_blocked" || got["reason_code"] != "trust_prompt" {
			t.Errorf("launch = %v, want dialog_blocked / trust_prompt for Claude session %s", got, id)
		}
		if starts != 1 {
			t.Errorf("claude was started %d times, want once", starts)
		}
		if keys := sb.keys(); keys != "" {
			t.Errorf("the trust prompt was sent %q", keys)
		}
		if got := trustPromptLogLines(t, sb.Home); got != 1 {
			t.Errorf("the journal has %d stopped messages, want the launch's one", got)
		}
		sb.requireKept("blocked")
	})

	t.Run("and a startup query does not undo it", func(t *testing.T) {
		t.Parallel()
		sb := newTrustPromptSandbox(t, oldResumePicker, "")
		out, code := sb.run(sb.launch("query", "--startup-query", "hello")...)
		if code != 1 || !strings.Contains(out, "started, message not sent") || strings.Contains(out, "rolled back") {
			t.Errorf("exit %d, want 1, \"started, message not sent\" and no rollback:\n%s", code, out)
		}
		sb.requireKept("query")
		if keys := sb.keys(); keys != "" {
			t.Errorf("the trust prompt was sent %q", keys)
		}
	})

	t.Run("with --no-wait", func(t *testing.T) {
		t.Parallel()
		sb := newTrustPromptSandbox(t, "", "")
		got := sb.messageNotSent(sb.launch("nowait", "--no-wait", "--startup-query", "hello", "--json")...)
		if got["message_pending"] != false {
			t.Errorf("message_pending = %v, but nothing will send the message", got["message_pending"])
		}
		sb.requireKept("nowait")
		if keys := sb.keys(); keys != "" {
			t.Errorf("the trust prompt was sent %q", keys)
		}
	})

	t.Run("when the prompt comes up after Enter", func(t *testing.T) {
		t.Parallel()
		sb := newTrustPromptSandbox(t, "", takeMessageFirst)
		// This is about the check after Enter. If the prompt came up any sooner,
		// the check before Enter would stop the message instead.
		defer func() {
			if keys := sb.keys(); !strings.HasPrefix(keys, "first message\r") {
				t.Errorf("claude got %q, want the whole message and Enter before its prompt", keys)
			}
		}()
		got := sb.messageNotSent(sb.launch("late", "--no-wait", "--no-assert-done", "--startup-query", "hello", "--json")...)
		if text, _ := got["error"].(string); got["delivery"] != "send_failed" || strings.Contains(text, "nothing was sent") {
			t.Errorf("launch = %v, want send_failed and no claim that nothing was sent", got)
		}
		sb.requireKept("late")
		if got := trustPromptLogLines(t, sb.Home); got != 1 {
			t.Errorf("the journal has %d stopped messages, want 1", got)
		}
	})

	// agent-deck-mcp retries a launch with the same idempotency key. That retry
	// must fail as the launch did, name the same session, and send nothing.
	t.Run("and a keyed retry fails too", func(t *testing.T) {
		t.Parallel()
		for name, flags := range map[string][]string{
			"waited":         {"--idempotency-key", "eval-launch-1"},
			"with --no-wait": {"--no-wait", "--idempotency-key", "eval-launch-2"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				sb := newTrustPromptSandbox(t, "", "")
				launch := sb.launch("keyed", flags...)
				first := sb.messageNotSent(append(launch, "--json")...)
				retry := sb.messageNotSent(append(launch, "--json")...)
				id, _ := sb.startedWith()
				if retry["replayed"] != true || retry["code"] != first["code"] || retry["session_id"] != first["session_id"] ||
					retry["claude_session_id"] != id {
					t.Errorf("retry = %v, want a failed replay of %v (Claude session %s) with code %v", retry, first["session_id"], id, first["code"])
				}
				if out, code := sb.run(launch...); code != 1 || !strings.Contains(out, "started, message not sent") {
					t.Errorf("text retry: exit %d, want 1 and \"started, message not sent\":\n%s", code, out)
				}
				if _, starts := sb.startedWith(); starts != 1 {
					t.Errorf("claude was started %d times, want once", starts)
				}
				if keys := sb.keys(); keys != "" {
					t.Errorf("the trust prompt was sent %q", keys)
				}
				if got := trustPromptLogLines(t, sb.Home); got != 1 {
					t.Errorf("the journal has %d stopped messages, want the launch's one", got)
				}
				sb.requireKept("keyed")
			})
		}
	})
}

// session start runs through the command registry, or through the older
// handler if AGENT_DECK_CORE_REGISTRY is 0. Both must answer the same way.
func TestEval_Session_StartKeepsASessionItsMessageCouldNotReach(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	fields := map[string]string{}
	t.Run("both handlers", func(t *testing.T) {
		for name, registry := range map[string]string{"registry": "1", "older handler": "0"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				sb := newTrustPromptSandbox(t, oldResumePicker, "", "AGENT_DECK_CORE_REGISTRY="+registry)
				if out, code := sb.run("add", "-c", "claude", "-t", "start", "-g", "evalgrp", filepath.Join(sb.Home, "project")); code != 0 {
					t.Fatalf("add: exit %d\n%s", code, out)
				}
				got := sb.messageNotSent("session", "start", "start", "-m", "first message", "--json")
				sb.requireKept("start")
				if keys := sb.keys(); keys != "" {
					t.Errorf("the trust prompt was sent %q", keys)
				}
				if got := trustPromptLogLines(t, sb.Home); got != 1 {
					t.Errorf("the journal has %d stopped messages, want 1", got)
				}
				var names []string
				for field := range got {
					names = append(names, field)
				}
				sort.Strings(names)
				mu.Lock()
				defer mu.Unlock()
				fields[name] = strings.Join(names, " ")
			})
		}
	})
	if fields["registry"] != fields["older handler"] {
		t.Errorf("the handlers print different fields:\nregistry:      %s\nolder handler: %s", fields["registry"], fields["older handler"])
	}

	// --no-wait must not skip saving the Claude session ID.
	t.Run("response envelope, --no-wait", func(t *testing.T) {
		sb := newTrustPromptSandbox(t, "", "")
		if out, code := sb.run("add", "-c", "claude", "-t", "start", "-g", "evalgrp", filepath.Join(sb.Home, "project")); code != 0 {
			t.Fatalf("add: exit %d\n%s", code, out)
		}
		out, code := sb.run("session", "start", "start", "-m", "first message", "--no-wait", "--json=envelope")
		got := sb.json(out)
		failure, _ := got["error"].(map[string]any)
		data, _ := failure["data"].(map[string]any)
		text, _ := failure["message"].(string)
		id, _ := sb.startedWith()
		if code != 1 || got["ok"] != false || failure["code"] != "MESSAGE_NOT_SENT" || !strings.Contains(text, "started, message not sent") ||
			data["started"] != true || data["message_sent"] != false || data["claude_session_id"] != id || data["delivery"] != "dialog_blocked" {
			t.Errorf("exit %d, want MESSAGE_NOT_SENT for a started session:\n%s", code, out)
		}
		sb.requireKept("start")
		if got := trustPromptLogLines(t, sb.Home); got != 1 {
			t.Errorf("the journal has %d stopped messages, want 1", got)
		}
	})
}

// After a restart that loads an MCP or a skill, agent-deck types "continue".
// The restart worked, so the command still succeeds, but it must say that
// "continue" was refused, even with -q.
func TestEval_Session_RestartSaysThatContinueWasRefused(t *testing.T) {
	t.Parallel()
	sb := newTrustPromptSandbox(t, "", "")
	skills := filepath.Join(sb.Home, "eval-skills")
	mustMkdir(t, filepath.Join(skills, "tidy"))
	if err := os.WriteFile(filepath.Join(skills, "tidy", "SKILL.md"), []byte("---\nname: tidy\ndescription: Tidy up.\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "-c", "claude", "-t", "restart", "-g", "evalgrp", filepath.Join(sb.Home, "project")},
		{"skill", "source", "add", "evals", skills},
		{"session", "start", "restart"},
	} {
		if out, code := sb.run(args...); code != 0 {
			t.Fatalf("agent-deck %v: exit %d\n%s", args, code, out)
		}
	}
	out, code := sb.run("mcp", "attach", "restart", "notes", "--restart", "--json")
	got := sb.json(out)
	text, _ := got["continue_error"].(string)
	if code != 0 || got["restarted"] != true || got["continue_sent"] != false || !strings.Contains(text, "folder-trust prompt") {
		t.Errorf("mcp attach: exit %d, want a restart that says \"continue\" was refused:\n%s", code, out)
	}
	for _, args := range [][]string{
		{"mcp", "detach", "restart", "notes", "--restart", "-q"},
		{"skill", "attach", "restart", "tidy", "--source", "evals", "--restart", "-q"},
	} {
		if out, code := sb.run(args...); code != 0 || !strings.Contains(out, "folder-trust prompt") {
			t.Errorf("agent-deck %v: exit %d, want 0 and a warning that names the prompt:\n%s", args, code, out)
		}
	}
	if keys := sb.keys(); keys != "" {
		t.Errorf("the trust prompt was sent %q", keys)
	}
	if got := trustPromptLogLines(t, sb.Home); got != 3 {
		t.Errorf("the journal has %d stopped messages, want 3", got)
	}
}
