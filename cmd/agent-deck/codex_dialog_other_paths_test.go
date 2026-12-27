package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Deck types into a Codex session in more places than `session send`: the first
// message of a launch, "continue" after an MCP restart, and the /status of
// `session context --verify`. A modal can be open there too, or open while Deck
// types, and the Enter that submits the text would accept its default.

// assertLaunchStopped checks how a launch reports a message that a look at the
// Codex pane stopped: the session is kept, unless its pane is gone.
func assertLaunchStopped(t *testing.T, err error, delivery, reason string) {
	t.Helper()
	messageErr, startErr := splitLaunchSendStop(err, false)
	if messageErr == nil || startErr != nil {
		t.Errorf("message error %v, start error %v; want only a message error, or the launch removes a good session", messageErr, startErr)
		return
	}
	if res := trustPromptResult(messageErr); res.delivery != delivery || res.reasonCode != reason {
		t.Errorf("result = %q / %q, want %q / %q", res.delivery, res.reasonCode, delivery, reason)
	}
	if messageErr, startErr := splitLaunchSendStop(err, true); messageErr != nil || startErr == nil {
		t.Errorf("with the pane gone: message error %v, start error %v; want a failed start", messageErr, startErr)
	}
}

func TestCodexLaunchMessage_TypesNothingIntoADialog(t *testing.T) {
	for _, tc := range midSendDialogs {
		for name, first := range map[string][]string{
			"already open": nil,
			// Codex has drawn nothing yet. Text typed now waits in the terminal,
			// and the first thing to read it is the dialog.
			"opens on an empty screen": {"", "", "", ""},
		} {
			t.Run(tc.name+" "+name, func(t *testing.T) {
				t.Parallel()
				screen := &codexScreen{first: first, dialog: tc.pane}
				err := sendLaunchMessage(screen, "codex", "synthetic message")
				if screen.typed != "" || screen.enters != 0 {
					t.Errorf("typed %q and pressed Enter %d times into the dialog", screen.typed, screen.enters)
				}
				assertLaunchStopped(t, err, deliveryDialogBlocked, tc.reason)
			})
		}
	}
}

func TestCodexLaunchMessage_WithholdsEnterFromADialogThatOpensAfterTheText(t *testing.T) {
	for _, tc := range midSendDialogs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			screen := &codexScreen{onText: func(c *codexScreen) { c.dialog = tc.pane }}
			err := sendLaunchMessage(screen, "codex", "synthetic message")
			if screen.enters != 0 {
				t.Errorf("pressed Enter %d times: it accepts the dialog's default", screen.enters)
			}
			assertLaunchStopped(t, err, deliverySendFailed, tc.reason)
		})
	}
}

// escapableCodexScreen closes its dialog on Escape, as Codex's update prompt
// does.
type escapableCodexScreen struct {
	*codexScreen
	keys []string
}

func (c *escapableCodexScreen) SendNamedKey(key string) error {
	c.keys = append(c.keys, key)
	c.dialog = ""
	return nil
}

// `session send` skips the update prompt with Escape. A launch does the same,
// or every typed launch would fail while Codex has an update to offer.
func TestCodexLaunchMessage_SkipsTheUpdatePrompt(t *testing.T) {
	t.Parallel()
	screen := &escapableCodexScreen{codexScreen: &codexScreen{dialog: gateUpdatePromptPane}}
	err := sendLaunchMessage(screen, "codex", "synthetic message")
	if err != nil || screen.typed != "synthetic message" || screen.enters != 1 || fmt.Sprint(screen.keys) != "[Escape]" {
		t.Errorf("err=%v typed=%q enters=%d keys=%v, want one Escape, then the message once", err, screen.typed, screen.enters, screen.keys)
	}
}

func TestCodexLaunchMessage_IsTypedOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		message string
		screen  *codexScreen
	}{
		"plain":                          {"synthetic message", &codexScreen{}},
		"looks like a menu":              {"1. fix the parser\n2. run the linter\n3. push", &codexScreen{}},
		"Codex swallows the first Enter": {"synthetic message", &codexScreen{swallow: 1}},
		"swallowed after a long brief":   {strings.Repeat("- synthetic step of a long brief\n", 200), &codexScreen{swallow: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := sendLaunchMessage(tc.screen, "codex", tc.message); err != nil {
				t.Errorf("err = %v", err)
			}
			if tc.screen.typed != tc.message || tc.screen.enters != 1 {
				t.Errorf("typed %q and submitted it %d times, want the message once", tc.screen.typed, tc.screen.enters)
			}
		})
	}
}

// Text that stays in the input box is no failed start: the session is good, and
// the message is there to submit.
func TestCodexLaunchMessage_HeldInTheInputBox(t *testing.T) {
	for name, message := range map[string]string{
		"short": "synthetic message",
		"long":  strings.Repeat("- synthetic step of a long brief\n", 200),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			screen := &codexScreen{swallow: 99}
			assertLaunchStopped(t, sendLaunchMessage(screen, "codex", message), deliverySendFailed, "typed_not_submitted")
			if screen.typed != message || screen.swallow != 97 {
				t.Errorf("typed %d characters and pressed Enter %d times, want the message once and two Enters", len(screen.typed), 99-screen.swallow)
			}
		})
	}
}

// startCodexKeyLogPane opens a real pane that shows screen and logs every byte
// it is sent.
func startCodexKeyLogPane(t *testing.T, screen string) (*session.Instance, string) {
	t.Helper()
	return startToolKeyLogPane(t, "codex", screen)
}

func startToolKeyLogPane(t *testing.T, tool, screen string) (*session.Instance, string) {
	t.Helper()
	skipIfNoTmuxBinaryCLI(t)
	dir := t.TempDir()
	for name, content := range map[string]string{
		"screen":  screen,
		"pane.sh": `cd "$1" && clear && cat screen && stty raw -echo && exec cat > keys` + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inst := session.NewInstanceWithTool(tool+"-paths", dir, tool)
	sess := inst.GetTmuxSession()
	sess.SetClaudeTrustGuard(session.IsClaudeCompatible(tool))
	if err := sess.Start("sh " + filepath.Join(dir, "pane.sh") + " " + dir); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = sess.Kill() })
	keys := filepath.Join(dir, "keys")
	readKeyLog(t, keys)
	return inst, keys
}

func TestContinueAfterMCPRestart_Codex(t *testing.T) {
	for name, tc := range map[string]struct {
		screen, keys string
		reason       string
	}{
		"trust prompt":    {midSendTrustPane, "", "trust_prompt"},
		"approval prompt": {midSendApprovalPane, "", "codex_approval_prompt"},
		"input box":       {gateIdlePane, "continue\r", ""},
	} {
		t.Run(name, func(t *testing.T) {
			inst, keys := startCodexKeyLogPane(t, tc.screen)
			err := continueAfterMCPRestart(inst)
			time.Sleep(300 * time.Millisecond)
			if got := readKeyLog(t, keys); got != tc.keys {
				t.Errorf("the pane was sent %q, want %q", got, tc.keys)
			}
			if tc.reason == "" {
				if err != nil {
					t.Errorf("err = %v", err)
				}
				return
			}
			if res := trustPromptResult(err); err == nil || res.delivery != deliveryDialogBlocked || res.reasonCode != tc.reason {
				t.Errorf("err = %v reported as %q / %q, want %q / %q", err, res.delivery, res.reasonCode, deliveryDialogBlocked, tc.reason)
			}
		})
	}
}

// codexContextPane is a Codex session that `session context --verify` types
// into. onText runs once the text is typed, before Enter.
type codexContextPane struct {
	fakeContextLiveSession
	onText func(*codexContextPane)
	typed  string
}

func (p *codexContextPane) SendKeysAndEnter(keys string) error {
	return p.SendKeysAndEnterChecked(keys, p.CapturePaneFresh, func(string, error) (bool, error) { return true, nil })
}

func (p *codexContextPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.typed = keys
	if p.onText != nil {
		p.onText(p)
	}
	if ok, err := check(capture()); !ok {
		return err
	}
	p.sentEnter = keys
	return nil
}

func TestContextVerify_CodexDialog(t *testing.T) {
	for name, tc := range map[string]struct {
		pane   string
		onText func(*codexContextPane)
		typed  string
		enter  string
		logged []string
	}{
		"already open": {pane: midSendTrustPane, logged: []string{"deck-session dialog_blocked trust_prompt"}},
		"opens after the text": {
			pane: gateIdlePane, onText: func(p *codexContextPane) { p.pane = midSendTrustPane },
			typed: "/status", logged: []string{"deck-session send_failed trust_prompt"},
		},
		"none": {pane: gateIdlePane, typed: "/status", enter: "/status"},
	} {
		t.Run(name, func(t *testing.T) {
			var logged []string
			journal := sendJournalWriter
			sendJournalWriter = func(_, sessionID string, detail map[string]any) {
				logged = append(logged, fmt.Sprint(sessionID, " ", detail["delivery"], " ", detail["stopped_by"]))
			}
			t.Cleanup(func() { sendJournalWriter = journal })

			view := parityTestView()
			view.Tool, view.Report.Harness, view.Report.Adapter = "codex", "codex", "codex"
			pane := &codexContextPane{fakeContextLiveSession: fakeContextLiveSession{pane: tc.pane, status: "waiting"}, onText: tc.onText}
			code := runContextVerify(NewCLIOutput(false, true), view, pane,
				contextVerifyOptions{SessionID: "deck-session", Yes: true, ReadyWait: 10 * time.Second, Timeout: 300 * time.Millisecond}, false)
			if pane.typed != tc.typed || pane.sentEnter != tc.enter {
				t.Errorf("typed %q, submitted %q; want %q and %q", pane.typed, pane.sentEnter, tc.typed, tc.enter)
			}
			// The fake never shows a /status panel, so every case ends in an error.
			if code != contextExitError || !reflect.DeepEqual(logged, tc.logged) {
				t.Errorf("exit code %d, logged %q; want %d and %q", code, logged, contextExitError, tc.logged)
			}
		})
	}
}

// The dialogs above must be what the wait for a ready Codex accepts today, or
// these tests would pass for the wrong reason.
func TestCodexDialogs_ReadAsAReadyPrompt(t *testing.T) {
	for _, tc := range midSendDialogs {
		if !strings.Contains(tc.pane, "\n› 1. ") || !tmux.NewPromptDetector("codex").HasPrompt(tc.pane) {
			t.Errorf("%s: the prompt detector does not take it for an input box", tc.name)
		}
	}
}
