package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// An SSH-backed session runs ssh in a local tmux pane, and that pane shows what
// the remote Claude draws, its folder-trust prompt included. `session send`
// always reaches such a session through that pane, never through a local
// Claude socket (see chooseSendTransport). Loading the session turns the
// trust-prompt guard on by its tool alone, so the guard covers it as it covers
// a local Claude: the send reads Claude's pane, the first pane of the first
// window, and types nothing at the prompt, even while another window is the
// active one.

// sshClientPane stands in for such a pane. The first window shows screen-first
// and opens a second window, which becomes the active one and shows
// screen-second. Each logs every byte it is sent.
const sshClientPane = `cd "$1" && clear && cat "screen-$2" && stty raw -echo && : > "keys-$2"
if [ "$2" = first ]; then
  tmux new-window "sh '$1/pane.sh' '$1' second"
fi
exec cat >> "keys-$2"
`

func TestSessionSend_SSHBackedClaudeRefusesAtTrustPrompt(t *testing.T) {
	skipIfNoTmuxBinaryCLI(t)
	dir := t.TempDir()
	for name, content := range map[string]string{
		"pane.sh":       sshClientPane,
		"screen-first":  trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n"),
		"screen-second": claudeComposer(""),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	prev := statedb.GetGlobal()
	statedb.SetGlobal(nil)
	t.Cleanup(func() { statedb.SetGlobal(prev) })
	storage, err := session.NewStorageWithProfile("_test_ssh_trust_prompt")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })

	inst := session.NewInstanceWithTool("ssh-trust-send", dir, "claude")
	// Never dialed: the pane above stands in for the ssh client.
	inst.SSHHost = "nobody@ssh-host.invalid"
	inst.Status = session.StatusRunning
	inst.GroupPath = session.DefaultGroupPath
	sess := inst.GetTmuxSession()
	if err := sess.Start("sh " + filepath.Join(dir, "pane.sh") + " " + dir + " first"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = sess.Kill() })
	readKeyLog(t, filepath.Join(dir, "keys-first"))
	readKeyLog(t, filepath.Join(dir, "keys-second"))
	if err := saveSessionData(storage, []*session.Instance{inst}, nil); err != nil {
		t.Fatalf("save: %v", err)
	}

	// `session send` loads its target from storage, and loading sets the guard.
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatalf("LoadWithGroups: %v", err)
	}
	var loaded *session.Instance
	for _, candidate := range instances {
		if candidate.ID == inst.ID {
			loaded = candidate
		}
	}
	if loaded == nil || !loaded.IsSSH() || loaded.GetTmuxSession() == nil {
		t.Fatal("the session did not load as an SSH-backed session with a tmux session")
	}
	claudePane, _, _ := strings.Cut(tmuxOutput(t, sess, "list-panes", "-t", sess.Name+":^", "-F", "#{pane_id}"), "\n")
	if active := tmuxOutput(t, sess, "display-message", "-p", "-t", sess.Name, "#{pane_id}"); active == claudePane {
		t.Fatal("Claude's pane is still the active one, so this shows nothing about where the send looks")
	}

	// What a send that would be queued does with it: one look at Claude's pane.
	if !trustPromptWaiting(loaded.GetTmuxSession()) {
		t.Error("the look before queueing missed the prompt on Claude's pane")
	}

	// What `session send --no-wait` does with it: pin the send, then send.
	pane, err := pinForSend(loaded.GetTmuxSession())
	if err != nil {
		t.Fatalf("pinForSend: %v", err)
	}
	res, err := performSend(loaded, pane, "run the tests", true,
		testGuardTuning(sendRetryOptions{maxRetries: 2, checkDelay: 50 * time.Millisecond}),
		"auto", false, nil, nil, nil)
	time.Sleep(300 * time.Millisecond)

	if keys := readKeyLog(t, filepath.Join(dir, "keys-second")); keys != "" {
		t.Errorf("the active window was sent %q", keys)
	}
	if keys := readKeyLog(t, filepath.Join(dir, "keys-first")); keys != "" {
		t.Errorf("Claude's pane was sent %q at the trust prompt", keys)
	}
	if res.transport != "tmux" || res.delivery != deliveryDialogBlocked || res.reasonCode != reasonTrustPrompt {
		t.Errorf("transport %q, delivery %q, reason %q; want tmux, %q, %q",
			res.transport, res.delivery, res.reasonCode, deliveryDialogBlocked, reasonTrustPrompt)
	}
	if !errors.Is(err, tmux.ErrClaudeTrustPrompt) {
		t.Errorf("err = %v, want the trust prompt error", err)
	}
}

// tmuxOutput asks the session's tmux server one question.
func tmuxOutput(t *testing.T, sess *tmux.Session, args ...string) string {
	t.Helper()
	out, err := tmux.Exec(sess.SocketName, args...).Output()
	if err != nil {
		t.Fatalf("tmux %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}
