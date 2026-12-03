package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A Claude session at its folder-trust prompt takes no message until a person
// answers it. A send that would be queued looks at Claude's pane once and is
// refused at once, as a plain send is. A queued send that the prompt stops at
// delivery ends at once with one journal line, instead of retrying until its
// budget runs out. A send that gave up waiting before it typed anything is
// reported as not sent, never as possibly typed.

// trustRefusalResult is what a `session send --json` child prints when the
// prompt stopped it before the first key.
const trustRefusalResult = `{"success":false,"error":"message not delivered to 'proj': the session is waiting at Claude's folder-trust prompt: a person has to answer it, and nothing was sent","code":"DELIVERY_FAILED","delivery":"dialog_blocked","reason_code":"trust_prompt","submitted":false,"confirmation":"failed","session_id":"target-3","session_title":"proj"}`

func TestTrustPromptWaiting_SeesTheLivePrompt(t *testing.T) {
	for name, screen := range liveTrustPrompts() {
		t.Run(name, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{screen}}
			if !trustPromptWaiting(mock) {
				t.Error("the look before queueing missed the prompt")
			}
			if got := keystrokes(mock); got != 0 {
				t.Errorf("sent %d keystroke call(s)", got)
			}
			if looks := mock.paneIdx.Load(); looks != 1 {
				t.Errorf("read the screen %d time(s), want one look", looks)
			}
			if polls := mock.statusIdx.Load(); polls != 0 {
				t.Errorf("read the status %d time(s), want no waiting", polls)
			}
		})
	}
}

func TestTrustPromptWaiting_QueuesWhenNoPromptWaits(t *testing.T) {
	for name, screen := range screensThatTakeMessages() {
		t.Run(name, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{screen}}
			if trustPromptWaiting(mock) {
				t.Error("a session that takes messages would be refused")
			}
		})
	}
}

// A screen that can't be read, or a Claude pane that can't be confirmed, is not
// a prompt: the send is queued as before, and the worker's own send pins the
// pane again when it delivers.
func TestTrustPromptWaiting_QueuesWhenItCantLook(t *testing.T) {
	unreadable := &mockSendRetryTarget{
		statuses: []string{"waiting"}, panes: []string{""}, paneErrs: []error{errors.New("capture failed")},
	}
	if trustPromptWaiting(unreadable) {
		t.Error("an unreadable screen would be refused")
	}
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting"}, panes: []string{trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n")},
	}
	if trustPromptWaiting(unconfirmedPane{mock}) {
		t.Error("a pane that can't be confirmed would be refused")
	}
	if looks := mock.paneIdx.Load(); looks != 0 {
		t.Errorf("read a pane that wasn't confirmed %d time(s)", looks)
	}
	if got := keystrokes(unreadable) + keystrokes(mock); got != 0 {
		t.Errorf("sent %d keystroke call(s)", got)
	}
}

// The refusal of a send that would be queued is the plain send's, field for
// field: callers already handle that answer.
func TestTrustPromptRefusal_IsThePlainSendsAnswer(t *testing.T) {
	msg, fields := trustPromptRefusal("id-1", "proj", tmux.ErrClaudeTrustPrompt)
	if want := "message not delivered to 'proj': " + tmux.ErrClaudeTrustPrompt.Error(); msg != want {
		t.Errorf("message = %q, want %q", msg, want)
	}
	want := map[string]interface{}{
		"delivery": "dialog_blocked", "reason_code": "trust_prompt", "submitted": false,
		"confirmation": "failed", "session_id": "id-1", "session_title": "proj",
	}
	if !reflect.DeepEqual(fields, want) {
		t.Errorf("fields = %v, want %v", fields, want)
	}
}

// A send that gave up waiting for its session before typing anything says so,
// and a queue tries it again.
func TestNotReadyFields_NothingWasTyped(t *testing.T) {
	inst := session.NewInstanceWithTool("proj", t.TempDir(), "claude")
	for reasonCode, want := range map[string]string{
		reasonReadinessTimeout:   "readiness_timeout",
		reasonSlashNotRegistered: "slash_not_registered",
	} {
		fields := notReadyFields(inst, reasonCode)
		wantFields := map[string]interface{}{
			"delivery": "not_ready", "reason_code": want, "submitted": false, "confirmation": "failed",
			"session_id": inst.ID, "session_title": inst.Title,
		}
		if !reflect.DeepEqual(fields, wantFields) {
			t.Errorf("fields = %v, want %v", fields, wantFields)
		}
		fields["success"] = false
		fields["error"] = "timeout waiting for agent: agent not ready after 10m0s"
		if outcome, delivery := classifyChild(fields, 1); outcome != childNotSent || delivery != "not_ready" {
			t.Errorf("%s: outcome %d (%q), want a retry", want, outcome, delivery)
		}
	}
}

// queuedRecord saves a queued send to target-3.
func queuedRecord(t *testing.T, dir, tool string) *sendqueue.Record {
	t.Helper()
	now := time.Now()
	rec := &sendqueue.Record{
		SendID: sendqueue.NewID(now), State: sendqueue.StateQueued, Verdict: "queued",
		SessionID: "target-3", SessionTitle: "proj", Tool: tool, Message: "run the tests",
		CreatedAt: now.UTC().Format(time.RFC3339Nano), UpdatedAt: now.UTC().Format(time.RFC3339Nano),
		Deadline: now.Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}
	if err := sendqueue.Save(dir, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// recordSetter updates the record on disk and in memory, as the worker does.
func recordSetter(dir string, rec *sendqueue.Record) func(func(*sendqueue.Record)) error {
	return func(fn func(*sendqueue.Record)) error {
		r, err := sendqueue.Update(dir, rec.SendID, time.Now(), fn)
		if err == nil {
			*rec = *r
		}
		return err
	}
}

// childAnswers makes every `session send` child print result and exit with
// code. It returns how many children were started.
func childAnswers(t *testing.T, result string, code int) *int {
	t.Helper()
	starts := 0
	prev := sendChild
	t.Cleanup(func() { sendChild = prev })
	sendChild = func(profile, id, message, resultPath string) (int, func() int, error) {
		starts++
		if err := os.WriteFile(resultPath, []byte(result), 0o600); err != nil {
			t.Error(err)
		}
		return 4242, func() int { return code }, nil
	}
	return &starts
}

// journalLines collects what the send journal is given.
func journalLines(t *testing.T) *[]string {
	t.Helper()
	var logged []string
	prev := sendJournalWriter
	sendJournalWriter = func(_, sessionID string, detail map[string]any) {
		logged = append(logged, fmt.Sprint(sessionID, " ", detail["delivery"], " ", detail["stopped_by"]))
	}
	t.Cleanup(func() { sendJournalWriter = prev })
	return &logged
}

// A readiness timeout that typed nothing is tried again, not settled as
// possibly typed.
func TestTypeQueued_RequeuesAReadinessTimeout(t *testing.T) {
	dir := t.TempDir()
	rec := queuedRecord(t, dir, "claude")
	childAnswers(t, `{"success":false,"error":"timeout waiting for agent: agent not ready after 10m0s","code":"INVALID_OPERATION","delivery":"not_ready","reason_code":"readiness_timeout","submitted":false,"confirmation":"failed"}`, 1)
	if !typeQueued("", dir, rec, "waiting", "", 0, recordSetter(dir, rec)) {
		t.Fatal("typeQueued reported a failed write")
	}
	if rec.State != sendqueue.StateQueued || rec.Reason != "retrying: not_ready" || rec.Verdict != "queued" ||
		rec.Attempts != 1 || rec.ChildPID != 0 {
		t.Fatalf("record = %+v, want queued again to retry", rec)
	}
}

// A queued Claude send that the prompt stops at delivery fails at once, with
// one journal line, and is not tried again.
func TestTypeQueued_EndsAtTheTrustPrompt(t *testing.T) {
	dir := t.TempDir()
	logged := journalLines(t)
	rec := queuedRecord(t, dir, "claude")
	starts := childAnswers(t, trustRefusalResult, 1)
	if !typeQueued("", dir, rec, "waiting", "", 0, recordSetter(dir, rec)) {
		t.Fatal("typeQueued reported a failed write")
	}
	onDisk, err := sendqueue.Load(dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.State != sendqueue.StateFailed || !onDisk.Final() || onDisk.Attempts != 1 ||
		!strings.Contains(onDisk.Reason, "folder-trust prompt") {
		t.Fatalf("record = %+v, want failed at once, naming the prompt", onDisk)
	}
	if want := []string{"target-3 dialog_blocked trust_prompt"}; !reflect.DeepEqual(*logged, want) {
		t.Errorf("journal = %q, want %q", *logged, want)
	}
	if next := nextPending(dir, "target-3"); next != nil {
		t.Errorf("the failed send is still pending: %+v", next)
	}
	if *starts != 1 {
		t.Errorf("%d child send(s), want 1", *starts)
	}
}

// Codex reports its own trust dialog with the same pair, and an old record may
// not name its tool. Those keep today's retry, with no journal line.
func TestTypeQueued_OtherToolsKeepRetryingATrustDialog(t *testing.T) {
	for _, tool := range []string{"codex", ""} {
		t.Run("tool="+tool, func(t *testing.T) {
			dir := t.TempDir()
			logged := journalLines(t)
			rec := queuedRecord(t, dir, tool)
			childAnswers(t, trustRefusalResult, 1)
			if !typeQueued("", dir, rec, "waiting", "", 0, recordSetter(dir, rec)) {
				t.Fatal("typeQueued reported a failed write")
			}
			if rec.State != sendqueue.StateQueued || rec.Reason != "retrying: dialog_blocked" {
				t.Errorf("record = %+v, want queued again to retry", rec)
			}
			if len(*logged) != 0 {
				t.Errorf("journal = %q, want nothing", *logged)
			}
		})
	}
}

// A worker that died while its child was being refused at the prompt: the next
// worker reads the child's result, ends the send, and logs it once.
func TestDeliverQueued_RestartedWorkerEndsAtTheTrustPrompt(t *testing.T) {
	logged := journalLines(t)
	calls := forbidSendChild(t)
	dir := t.TempDir()
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	rec := seedTyping(t, dir, "claude", "", dead.Process.Pid, time.Now())
	if err := os.WriteFile(sendqueue.ResultPath(dir, rec.SendID), []byte(trustRefusalResult), 0o600); err != nil {
		t.Fatal(err)
	}

	deliverQueued("", dir, rec)

	got, err := sendqueue.Load(dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != sendqueue.StateFailed || got.Attempts != 1 || !strings.Contains(got.Reason, "folder-trust prompt") {
		t.Fatalf("record = %+v, want failed at the prompt", got)
	}
	if *calls != 0 {
		t.Errorf("typed again: %d child send(s)", *calls)
	}
	if want := []string{"target-1 dialog_blocked trust_prompt"}; !reflect.DeepEqual(*logged, want) {
		t.Errorf("journal = %q, want %q", *logged, want)
	}
}

// A queue worker's child leaves a refusal at the prompt to the worker, which
// logs it once when the send ends. Every other result is logged as before.
func TestChildLeavesJournalToWorker(t *testing.T) {
	for name, tc := range map[string]struct {
		worker bool
		err    error
		want   bool
	}{
		"worker, prompt":                {true, tmux.ErrClaudeTrustPrompt, true},
		"worker, wrapped prompt":        {true, fmt.Errorf("send: %w", tmux.ErrClaudeTrustPrompt), true},
		"worker, prompt after the text": {true, tmux.ErrClaudeTrustPromptAfterText, false},
		"worker, pane unconfirmed":      {true, fmt.Errorf("%w: no live first pane", tmux.ErrAgentPaneUnconfirmed), false},
		"worker, another error":         {true, errors.New("tmux failed"), false},
		"worker, no error":              {true, nil, false},
		"plain send, prompt":            {false, tmux.ErrClaudeTrustPrompt, false},
	} {
		if got := childLeavesJournalToWorker(tc.worker, tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
