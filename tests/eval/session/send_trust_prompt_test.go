//go:build eval_smoke

package session_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// TestEval_Session_SendRefusesAtClaudeTrustPrompt guards what a user sees when
// they send to a Claude session that is waiting at its folder-trust prompt.
// `session send` used to type into the prompt and press Enter, which picked
// the preselected "No, exit" and made Claude quit, or it waited out its
// timeout without saying why.
//
// Unit tests cover the detector and the typing layer. They cannot see the exit
// code, message and JSON, which come from a handler that ends in os.Exit, or
// prove that a session loaded by a fresh process is guarded. This eval runs
// the real binary against a stand-in claude that draws the prompt and logs
// every byte its pane is sent.
func TestEval_Session_SendRefusesAtClaudeTrustPrompt(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sb := harness.NewSandbox(t)
	sb.InstallTmuxShim(t)

	keyLog := filepath.Join(sb.Home, "keys")
	claude := filepath.Join(sb.ShimDir, "claude")
	script := `#!/usr/bin/env bash
clear
cat <<'SCREEN'
 Accessing workspace:

 /work/project

 Quick safety check: Is this a project you created or one you trust?

 > No, exit
   Yes, I trust this folder

 Enter to confirm · Esc to cancel
SCREEN
stty raw -echo
exec cat > '` + keyLog + `'
`
	if err := os.WriteFile(claude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(sb.Home, ".agent-deck")
	mustMkdir(t, cfgDir)
	cfg := "[tmux]\nlaunch_in_user_scope = false\n\n[claude]\ncommand = \"" + claude + "\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(sb.Home, "project")
	mustMkdir(t, workDir)
	runBin(t, sb, "add", "-c", "claude", "-t", "trust", "-g", "evalgrp", workDir)
	runBin(t, sb, "session", "start", "trust", "--no-wait")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(keyLog); err == nil {
			break
		}
		if time.Now().After(deadline) {
			out, _ := sb.TmuxTry("list-sessions")
			t.Fatalf("the stand-in claude never drew its prompt.\ntmux list-sessions: %s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}

	refused := func(args ...string) string {
		t.Helper()
		out, err := runBinTry(sb, args...)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Errorf("agent-deck %v: err = %v, want exit code 1\n%s", args, err, out)
		}
		for _, want := range []string{"folder-trust prompt", "a person has to answer it", "nothing was sent"} {
			if !strings.Contains(out, want) {
				t.Errorf("agent-deck %v does not say %q:\n%s", args, want, out)
			}
		}
		time.Sleep(300 * time.Millisecond)
		if keys, err := os.ReadFile(keyLog); err != nil || len(keys) != 0 {
			t.Fatalf("agent-deck %v sent %q to the prompt (read error: %v)", args, keys, err)
		}
		return out
	}

	refused("session", "send", "trust", "run the tests", "--no-wait")

	// The default wait has to end at the prompt too, long before its timeout.
	out := refused("session", "send", "trust", "run the tests", "--wait", "--json", "--timeout", "8s")
	var result struct {
		Success    bool   `json:"success"`
		Submitted  bool   `json:"submitted"`
		Delivery   string `json:"delivery"`
		ReasonCode string `json:"reason_code"`
		SessionID  string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("--json did not print one JSON object: %v\n%s", err, out)
	}
	if result.Success || result.Submitted || result.Delivery != "dialog_blocked" ||
		result.ReasonCode != "trust_prompt" || result.SessionID == "" {
		t.Errorf("--json result = %+v, want dialog_blocked / trust_prompt for this session", result)
	}

	// Both refusals must be logged too. The send a queue worker starts is not:
	// the worker logs the refusal once, when it ends the queued send.
	refused("session", "send", "trust", "run the tests", "--json", "--queue-worker", "--timeout", "8s")
	if got := trustPromptLogLines(t, sb.Home); got != 2 {
		t.Errorf("the journal has %d refusals, want the first 2", got)
	}
}
