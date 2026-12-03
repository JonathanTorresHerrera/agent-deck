//go:build eval_smoke && eval_full

package session_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
)

// TestEval_Session_QueuedSendEndsAtClaudeTrustPrompt guards a queued send whose
// worker finds Claude's folder-trust prompt: the prompt came up after the send
// was queued. Retrying can't get past a prompt only a person can answer, so the
// send must end failed after one attempt, with one journal line, instead of
// retrying until its budget runs out.
//
// The send is written to the queue directly: a send queued while the prompt is
// up is refused before it reaches the queue.
func TestEval_Session_QueuedSendEndsAtClaudeTrustPrompt(t *testing.T) {
	t.Parallel()
	sb := newTrustPromptSandbox(t, "", "", "AGENTDECK_SEND_WORKER_POLL=200ms")
	id := startTrustPromptSession(t, sb)

	var dbs []string
	_ = filepath.WalkDir(sb.Home, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == "state.db" {
			dbs = append(dbs, path)
		}
		return nil
	})
	if len(dbs) != 1 {
		t.Fatalf("want the one profile's state.db under the sandbox, found %v", dbs)
	}
	dir := sendqueue.Dir(filepath.Dir(dbs[0]))
	now := time.Now()
	sendID, err := sendqueue.NextID(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	// The budget is far longer than one attempt takes, so a send that is
	// retried until it runs out shows in the time the worker takes.
	const budget = 20 * time.Second
	stamp := now.UTC().Format(time.RFC3339Nano)
	if err := sendqueue.Save(dir, &sendqueue.Record{
		SendID: sendID, State: sendqueue.StateQueued, Verdict: "queued", TargetStatus: "unknown",
		SessionID: id, SessionTitle: "trust", Tool: "claude", Message: "run the tests",
		CreatedAt: stamp, UpdatedAt: stamp, Deadline: now.Add(budget).UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}

	before := trustPromptLogLines(t, sb.Home)
	started := time.Now()
	workerOut, workerCode := sb.run("session", "send-worker", "--target", id)
	took := time.Since(started)

	out, code := sb.run("session", "send-status", sendID, "--json")
	if code != 0 {
		t.Fatalf("send-status: exit %d\n%s", code, out)
	}
	got := sb.json(out)
	reason, _ := got["reason"].(string)
	if got["state"] != "failed" || !strings.Contains(reason, "folder-trust prompt") || got["attempts"] != float64(1) {
		t.Errorf("the queued send ended as %v, want failed at the folder-trust prompt after one attempt.\nworker: exit %d after %s\n%s",
			got, workerCode, took.Round(time.Millisecond), workerOut)
	}
	// One attempt takes a few seconds: the readiness wait looks for the
	// prompt once the pane has been quiet for about three.
	if took > budget/2 {
		t.Errorf("the worker took %s: the send was retried instead of ending at the prompt", took.Round(time.Millisecond))
	}
	if got := trustPromptLogLines(t, sb.Home) - before; got != 1 {
		t.Errorf("the worker added %d trust-prompt lines to the journal, want 1", got)
	}
	if keys := sb.keys(); keys != "" {
		t.Errorf("the worker sent %q to the prompt", keys)
	}
}
