package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// waitingPane always reports "waiting", so that a send keeps retrying Enter.
type waitingPane struct{ *tmux.Session }

func (waitingPane) GetStatus() (string, error) { return "waiting", nil }

// paneThatOpensAnother shows "screen" and logs every byte it is sent. After 14
// bytes, the first one opens a second window, which becomes the active one.
const paneThatOpensAnother = `cd "$1" && clear && cat screen && stty raw -echo && : > "keys-$2"
if [ "$2" = first ]; then
  dd bs=1 count=14 >> keys-first 2>/dev/null
  tmux new-window "sh '$1/pane.sh' '$1' second"
fi
exec cat >> "keys-$2"
`

func readKeyLog(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		keys, err := os.ReadFile(path)
		if err == nil {
			return string(keys)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pane never started logging keys: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The active window can change during a send. Its Enter retries must still go
// to the pane that got its text.
func TestExecuteSend_RetriesStayOnTheirPane(t *testing.T) {
	skipIfNoTmuxBinaryCLI(t)
	dir := t.TempDir()
	for name, content := range map[string]string{"pane.sh": paneThatOpensAnother, "screen": claudeComposer("")} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sess := session.NewInstanceWithTool("pane-pin", dir, "claude").GetTmuxSession()
	sess.SetClaudeTrustGuard(true)
	if err := sess.Start("sh " + filepath.Join(dir, "pane.sh") + " " + dir + " first"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = sess.Kill() })
	readKeyLog(t, filepath.Join(dir, "keys-first"))

	_, _ = executeSend(waitingPane{sess}, "claude", "run the tests", false,
		testGuardTuning(sendRetryOptions{maxRetries: 6, checkDelay: 150 * time.Millisecond}))

	time.Sleep(300 * time.Millisecond)
	second := readKeyLog(t, filepath.Join(dir, "keys-second"))
	if second != "" {
		t.Errorf("the window that was opened during the send was sent %q", second)
	}
	// The second Enter is a retry. Without one, this shows nothing about where
	// retries go.
	if first := readKeyLog(t, filepath.Join(dir, "keys-first")); !strings.HasPrefix(first, "run the tests\r\r") {
		t.Errorf("the pane the send started on was sent %q, want the text, Enter and a retry", first)
	}
}

// The launch check must say that the prompt stopped it, whenever the prompt
// comes up, in its result as well as in the warning. It must not wait for an
// input box that only a person's answer can bring up.
func TestLaunchRetry_SaysTheTrustPromptStoppedIt(t *testing.T) {
	prompt := trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n")
	typed := claudeComposer("run the tests")
	for name, tc := range map[string]struct {
		panes     []string
		wait      time.Duration
		keystroke int32
	}{
		"already open, >":  {[]string{prompt}, 3 * time.Second, 0},
		"already open, ❯":  {[]string{trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n")}, 3 * time.Second, 0},
		"before the retry": {[]string{typed, prompt}, 0, 0},
		"after the retry":  {[]string{typed, typed, prompt}, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: tc.panes}
			var warn bytes.Buffer
			start := time.Now()
			err := verifyPromptConsumedAfterLaunch(mock, "run the tests", tc.wait, 10*time.Millisecond, &warn)
			if !errors.Is(err, tmux.ErrClaudeTrustPromptAfterText) {
				t.Errorf("err = %v, want the error for a prompt that came up after the text", err)
			}
			if got := keystrokes(mock); got != tc.keystroke {
				t.Errorf("sent keys %d time(s), want %d", got, tc.keystroke)
			}
			if got := warn.String(); !strings.Contains(got, "folder-trust prompt") || strings.Count(got, "\n") != 1 {
				t.Errorf("warning %q, want one line that names the folder-trust prompt", got)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("took %v, so it waited for an input box", elapsed)
			}
		})
	}
}

// Only a stopped message makes the launch check fail: the trust prompt, or a
// retry that was refused. A message Claude took is no error, and an outcome it
// can't confirm stays a warning, as before.
func TestLaunchRetry_OnlyTheTrustPromptStopsIt(t *testing.T) {
	for name, pane := range map[string]string{
		"taken":           paneConsumed,
		"never confirmed": paneUnsent("run the tests"),
	} {
		t.Run(name, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{pane}}
			if err := verifyPromptConsumedAfterLaunch(mock, "run the tests", 10*time.Millisecond, time.Millisecond, &bytes.Buffer{}); err != nil {
				t.Errorf("err = %v, want none", err)
			}
		})
	}
}

// A --no-wait launch checks that Claude took its message. If that check finds
// the trust prompt, the message was stopped, even when the prompt is gone by
// the time the launch looks for it again.
func TestLaunchMessage_KeepsATrustPromptTheCheckSaw(t *testing.T) {
	composer := claudeComposer("")
	// A launch with no prompt counts the looks: the check's is the next to
	// last, and the last is the launch's own look for the prompt.
	clean := &mockSendRetryTarget{statuses: []string{"active"}, panes: []string{composer}}
	if err := sendLaunchMessage(clean, "claude", "run the tests"); err != nil {
		t.Fatalf("a message Claude took was reported as stopped: %v", err)
	}
	looks := int(clean.paneIdx.Load())
	if looks < 3 {
		t.Fatalf("the launch looked at its pane %d time(s); want the send's, the check's and its own", looks)
	}
	panes := make([]string, looks)
	for i := range panes {
		panes[i] = composer
	}
	panes[looks-2] = trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n")
	mock := &mockSendRetryTarget{statuses: []string{"active"}, panes: panes}
	err := sendLaunchMessage(mock, "claude", "run the tests")
	if !errors.Is(err, tmux.ErrClaudeTrustPromptAfterText) {
		t.Fatalf("err = %v, want the trust prompt that the check saw", err)
	}
}

// promptAfterLooks is a Claude that is ready until a given look at its pane,
// which finds the trust prompt. Zero means never.
type promptAfterLooks struct {
	fakeContextLiveSession
	looks, promptAt int
	wasActive       bool
}

func (p *promptAfterLooks) GetStatus() (string, error) {
	if !p.wasActive {
		p.wasActive = true
		return "active", nil
	}
	return "waiting", nil
}

func (p *promptAfterLooks) CapturePaneFresh() (string, error) {
	p.looks++
	if p.promptAt > 0 && p.looks >= p.promptAt {
		return trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n"), nil
	}
	return claudeComposer(""), nil
}

// SendKeysAndEnter takes a look of its own first, as a real session does.
func (p *promptAfterLooks) SendKeysAndEnter(keys string) error {
	if screen, _ := p.CapturePaneFresh(); tmux.ClaudeTrustPromptOpen(screen) {
		return tmux.ErrClaudeTrustPrompt
	}
	return p.fakeContextLiveSession.SendKeysAndEnter(keys)
}

// "session context --verify" types a command too. It must name the prompt,
// rather than say that the session is busy, and go no further.
func TestContextVerify_SaysTheTrustPromptStoppedIt(t *testing.T) {
	ready := &promptAfterLooks{}
	if _, err := awaitContextVerifySendable(ready, "claude", 5*time.Second); err != nil {
		t.Fatalf("a ready session was refused: %v", err)
	}
	// The composer guard takes the last look.
	for name, look := range map[string]int{"first look": 1, "last look": ready.looks} {
		t.Run(name, func(t *testing.T) {
			pane := &promptAfterLooks{promptAt: look}
			_, err := awaitContextVerifySendable(pane, "claude", 5*time.Second)
			if !errors.Is(err, tmux.ErrClaudeTrustPrompt) {
				t.Fatalf("err = %v, want the trust prompt error", err)
			}
			if strings.Contains(err.Error(), "still working") {
				t.Errorf("error %q says that the session is busy", err)
			}
			if pane.sentEnter != "" || pane.chunked != "" || pane.ctrlC != 0 {
				t.Errorf("keys were sent to the trust prompt: %+v", pane.fakeContextLiveSession)
			}
		})
	}
}
