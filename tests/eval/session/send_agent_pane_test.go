//go:build eval_smoke

package session_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// TestEval_Session_SendTypesIntoAgentPaneNotAuxWindow guards where a Claude
// send lands when the session has a second window and that window is the one
// in focus. The agent lives in the first pane of the first window, so
// `session send` has to type there. It used to type into the session's ACTIVE
// window, which put the message, and the Enter after it, into a shell or editor
// the user had opened beside the agent.
//
// Unit tests cannot see which window a real tmux server gives the keys to.
// This eval runs the real binary against two stand-ins that each draw an empty
// Claude composer and log every byte they are sent: one as the agent, one as
// an auxiliary window opened afterwards (so it is the active one).
//
// Sabotage proof: on code that targets the session's active window the
// auxiliary log receives the message and the agent log stays empty, so both
// assertions below fail.
func TestEval_Session_SendTypesIntoAgentPaneNotAuxWindow(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	sb := harness.NewSandbox(t)
	sb.InstallTmuxShim(t)

	const message = "pane-pin-probe-7731"
	agentKeys := filepath.Join(sb.Home, "agent-keys")
	auxKeys := filepath.Join(sb.Home, "aux-keys")
	screenFile := filepath.Join(sb.Home, "screen.txt")
	auxScript := filepath.Join(sb.Home, "aux.sh")

	// An idle, empty Claude composer: a divider pair around a bare prompt row.
	border := strings.Repeat("─", 40)
	screen := border + "\n❯ \n" + border + "\n  status line\n"
	if err := os.WriteFile(screenFile, []byte(screen), 0o644); err != nil {
		t.Fatal(err)
	}

	claude := filepath.Join(sb.ShimDir, "claude")
	agent := `#!/usr/bin/env bash
clear
cat '` + screenFile + `'
stty raw -echo
exec cat > '` + agentKeys + `'
`
	if err := os.WriteFile(claude, []byte(agent), 0o755); err != nil {
		t.Fatal(err)
	}
	// The auxiliary window draws the same composer, so a send that lands here
	// passes every readiness and draft check and types into it.
	aux := `#!/usr/bin/env bash
clear
cat '` + screenFile + `'
stty raw -echo
exec cat > '` + auxKeys + `'
`
	if err := os.WriteFile(auxScript, []byte(aux), 0o755); err != nil {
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

	runBin(t, sb, "add", "-c", "claude", "-t", "panepin", "-g", "evalgrp", workDir)
	runBin(t, sb, "session", "start", "panepin", "--no-wait")
	waitForPaneKeyLog(t, sb, agentKeys, "the stand-in claude never drew its composer")

	// The isolated tmux server holds only this session.
	names := strings.Fields(sb.Tmux("list-sessions", "-F", "#{session_name}"))
	if len(names) != 1 {
		t.Fatalf("want exactly one tmux session, got %v", names)
	}
	// No -d: the new window becomes the session's active window.
	sb.Tmux("new-window", "-t", names[0], "-c", workDir, auxScript)
	waitForPaneKeyLog(t, sb, auxKeys, "the auxiliary window never drew its composer")

	out, sendErr := runBinTry(sb, "session", "send", "panepin", message, "--timeout", "15s")
	time.Sleep(500 * time.Millisecond)

	agentGot, _ := os.ReadFile(agentKeys)
	auxGot, _ := os.ReadFile(auxKeys)
	// Whether the send then reports success depends on what the stand-in
	// draws, so only where the keys went is checked.
	t.Logf("session send exit error: %v", sendErr)
	if !strings.Contains(string(agentGot), message+"\r") {
		t.Errorf("the agent pane did not receive the message and the Enter that submits it.\nagent keys: %q\naux keys: %q\nsend error: %v\nsend output:\n%s",
			agentGot, auxGot, sendErr, out)
	}
	if strings.Contains(string(auxGot), message) || len(auxGot) != 0 {
		t.Errorf("the auxiliary window was typed into; nothing may reach it.\naux keys: %q\nagent keys: %q\nsend error: %v\nsend output:\n%s",
			auxGot, agentGot, sendErr, out)
	}
}

// waitForPaneKeyLog waits for path to appear. A stand-in creates its key log
// only after it has drawn its screen, so the file marks "drawn".
func waitForPaneKeyLog(t *testing.T, sb *harness.Sandbox, path, failure string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			out, _ := sb.TmuxTry("list-windows", "-a")
			t.Fatalf("%s.\ntmux list-windows: %s", failure, out)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
