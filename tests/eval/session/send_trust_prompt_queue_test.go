//go:build eval_smoke

package session_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These evals guard a send that would be queued, `--queue` or an asynchronous
// `--json`, to a Claude session waiting at its folder-trust prompt. Only a
// person can answer that prompt. Such a send used to be queued anyway, and its
// worker retried into the prompt until the retry budget ran out; it must be
// refused at once, as a plain send is, and logged once.
//
// Unit tests cover the look at the pane and how a worker reads its child's
// result. They cannot see the exit code, message and JSON of a handler that
// ends in os.Exit, nor that nothing reached the queue or the pane.

// startTrustPromptSession adds a Claude session titled "trust", starts it, and
// waits until the stand-in reads its pane. It returns the session ID.
func startTrustPromptSession(t *testing.T, sb *trustPromptSandbox) string {
	t.Helper()
	out, code := sb.run("add", "-c", "claude", "-t", "trust", "-g", "evalgrp", "--json", filepath.Join(sb.Home, "project"))
	if code != 0 {
		t.Fatalf("add: exit %d\n%s", code, out)
	}
	id, _ := sb.json(out)["id"].(string)
	if id == "" {
		t.Fatalf("add --json gave no session ID:\n%s", out)
	}
	if out, code := sb.run("session", "start", "trust", "--no-wait"); code != 0 {
		t.Fatalf("session start: exit %d\n%s", code, out)
	}
	keys := filepath.Join(sb.Home, "keys")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(keys); err == nil {
			return id
		}
		if time.Now().After(deadline) {
			sessions, _ := sb.TmuxTry("list-sessions")
			t.Fatalf("the stand-in claude never drew its screen.\ntmux list-sessions: %s", sessions)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// queuedSendFiles lists the queued-send records under home.
func queuedSendFiles(t *testing.T, home string) []string {
	t.Helper()
	var records []string
	err := filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Base(filepath.Dir(path)) != "sendqueue" || !strings.HasSuffix(entry.Name(), ".json") {
			return nil
		}
		records = append(records, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func TestEval_Session_QueuedSendRefusesAtClaudeTrustPrompt(t *testing.T) {
	t.Parallel()
	sb := newTrustPromptSandbox(t, "", "")
	id := startTrustPromptSession(t, sb)

	// refused runs a send that must be refused: exit 1, the prompt named,
	// nothing typed, nothing queued, and journal more trust-prompt lines in the
	// session's event journal.
	refused := func(journal int, args ...string) string {
		t.Helper()
		before := trustPromptLogLines(t, sb.Home)
		out, code := sb.run(args...)
		if code != 1 {
			t.Errorf("agent-deck %v: exit %d, want 1\n%s", args, code, out)
		}
		for _, want := range []string{"folder-trust prompt", "a person has to answer it", "nothing was sent"} {
			if !strings.Contains(out, want) {
				t.Errorf("agent-deck %v does not say %q:\n%s", args, want, out)
			}
		}
		time.Sleep(300 * time.Millisecond)
		if keys := sb.keys(); keys != "" {
			t.Fatalf("agent-deck %v sent %q to the prompt", args, keys)
		}
		if records := queuedSendFiles(t, sb.Home); len(records) != 0 {
			t.Errorf("agent-deck %v queued the send: %v", args, records)
		}
		if got := trustPromptLogLines(t, sb.Home) - before; got != journal {
			t.Errorf("agent-deck %v added %d trust-prompt lines to the journal, want %d", args, got, journal)
		}
		return out
	}
	// refusedJSON checks the --json answer of a refused send. It is the answer
	// of a plain send refused at the prompt: no send ID, nothing to poll.
	refusedJSON := func(out string, args ...string) {
		t.Helper()
		got := sb.json(out)
		text, _ := got["error"].(string)
		if got["success"] != false || got["code"] != "DELIVERY_FAILED" || got["delivery"] != "dialog_blocked" ||
			got["reason_code"] != "trust_prompt" || got["submitted"] != false || got["session_id"] != id ||
			got["session_title"] != "trust" || !strings.HasPrefix(text, "message not delivered to 'trust': ") {
			t.Errorf("agent-deck %v answered %v, want DELIVERY_FAILED, dialog_blocked / trust_prompt for session %s", args, got, id)
		}
		for _, key := range []string{"send_id", "state", "verdict"} {
			if _, ok := got[key]; ok {
				t.Errorf("agent-deck %v answered with %s, as if the send were queued: %v", args, key, got)
			}
		}
	}

	// An asynchronous --json send would be queued. It is refused at once.
	args := []string{"session", "send", "trust", "run the tests", "--json"}
	refusedJSON(refused(1, args...), args...)
	args = []string{"session", "send", "trust", "run the tests", "--json", "--queue"}
	refusedJSON(refused(1, args...), args...)
	if out := refused(1, "session", "send", "trust", "run the tests", "--queue"); !strings.Contains(out, "message not delivered to 'trust'") {
		t.Errorf("send --queue does not say the message was not delivered:\n%s", out)
	}

	// The send a queue worker starts is refused too, whether its readiness
	// wait or the pane itself finds the prompt. It logs nothing: the worker
	// logs the refusal once, when it ends the queued send.
	args = []string{"session", "send", "trust", "run the tests", "--json", "--queue-worker", "--timeout", "8s"}
	refusedJSON(refused(0, args...), args...)
	args = []string{"session", "send", "trust", "run the tests", "--json", "--queue-worker", "--no-wait"}
	if got := sb.json(refused(0, args...)); got["delivery"] != "dialog_blocked" || got["reason_code"] != "trust_prompt" {
		t.Errorf("agent-deck %v answered %v, want dialog_blocked / trust_prompt", args, got)
	}
}

// TestEval_Session_SendReadinessTimeoutIsNotSent guards the answer of a send
// whose target never became ready. Nothing was typed, so a caller may send it
// again, and a queue worker does; the answer has to say so.
func TestEval_Session_SendReadinessTimeoutIsNotSent(t *testing.T) {
	t.Parallel()
	// The stand-in shows an input box and the trust prompt only after 14
	// bytes: no prompt is up while nothing was typed.
	sb := newTrustPromptSandbox(t, "", takeMessageFirst)
	id := startTrustPromptSession(t, sb)

	args := []string{"session", "send", "trust", "hello", "--wait", "--json", "--timeout", "1s"}
	out, code := sb.run(args...)
	got := sb.json(out)
	if code != 1 || got["success"] != false || got["code"] != "INVALID_OPERATION" ||
		got["error"] != "timeout waiting for agent: agent not ready after 1s" ||
		got["delivery"] != "not_ready" || got["reason_code"] != "readiness_timeout" ||
		got["submitted"] != false || got["confirmation"] != "failed" ||
		got["session_id"] != id || got["session_title"] != "trust" {
		t.Errorf("agent-deck %v: exit %d, answered %v; want exit 1, not_ready / readiness_timeout, nothing submitted", args, code, got)
	}
	if out, code := sb.run("session", "send", "trust", "hello", "--wait", "--timeout", "1s"); code != 1 ||
		!strings.Contains(out, "timeout waiting for agent: agent not ready after 1s") {
		t.Errorf("send --wait without --json: exit %d, want 1 and the timeout named:\n%s", code, out)
	}
	time.Sleep(300 * time.Millisecond)
	if keys := sb.keys(); keys != "" {
		t.Errorf("a send that timed out waiting typed %q", keys)
	}
}
