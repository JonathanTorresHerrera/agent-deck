package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A Codex modal can come up while a message is being sent: after the gate's
// look at the pane, or between the text and Enter. These modals start on an
// option that says yes, so the Enter that submits the message would accept it.

// The folder-trust prompt of Codex 0.179.
const midSendTrustPane = `Folder access
/tmp/scratch

Trust this folder? Codex can read, edit, and run files here, subject to your permission settings.

› 1. Trust and continue
  2. Back to Agent Command Center

  enter continue · esc back
`

const midSendApprovalPane = `• Would you like to run the following command?

  $ synthetic-command --flag

› 1. Yes, proceed (y)
  2. Yes, and don't ask again for this command (a)
  3. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to go back
`

var midSendDialogs = []struct{ name, pane, reason string }{
	{"trust prompt", midSendTrustPane, send.CodexDialogTrust},
	{"update prompt", gateUpdatePromptPane, send.CodexDialogUpdatePrompt},
	{"approval prompt", midSendApprovalPane, send.CodexDialogApproval},
}

// codexScreen is a Codex pane whose screen follows what happens to it rather
// than how often it is read. It shows first, one screen per look, then its
// input box, with the text typed so far, until a modal opens.
type codexScreen struct {
	first      []string
	dialog     string // the modal on screen
	unreadable bool
	typed      string
	enters     int
	swallow    int                // Enters that Codex drops
	onStatus   func(*codexScreen) // the status read between the gate and the text
	onText     func(*codexScreen) // the text has just been typed
}

func (c *codexScreen) CapturePaneFresh() (string, error) {
	switch {
	case c.unreadable:
		return "", errors.New("capture-pane failed")
	case len(c.first) > 0:
		screen := c.first[0]
		c.first = c.first[1:]
		return screen, nil
	case c.dialog != "":
		return c.dialog, nil
	case c.typed == "" || c.enters > 0:
		return gateIdlePane, nil
	}
	draft := strings.ReplaceAll(c.typed, "\n", "\n  ")
	if n := utf8.RuneCountInString(c.typed); n > 1000 {
		draft = fmt.Sprintf("[Pasted Content %d chars]", n)
	}
	return "• Done.\n\n› " + draft + "\n\n  gpt-5.5 high · ~/scratch\n", nil
}

func (c *codexScreen) GetStatus() (string, error) {
	if c.enters > 0 {
		return "active", nil
	}
	if c.onStatus != nil {
		c.onStatus(c)
	}
	return "waiting", nil
}

func (c *codexScreen) text(keys string) {
	c.typed += keys
	if c.onText != nil {
		c.onText(c)
	}
}

func (c *codexScreen) SendKeysAndEnter(keys string) error {
	c.text(keys)
	return c.SendEnter()
}

func (c *codexScreen) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	c.text(keys)
	if ok, err := check(capture()); !ok {
		return err
	}
	return c.SendEnter()
}

func (c *codexScreen) SendEnter() error {
	if c.swallow > 0 {
		c.swallow--
	} else {
		c.enters++
	}
	return nil
}

func (c *codexScreen) SendCtrlC() error                  { return nil }
func (c *codexScreen) SendKeysChunked(keys string) error { c.text(keys); return nil }

func sendToCodexScreen(screen *codexScreen, message string) (sendDeliveryResult, error) {
	tun := noWaitSendTuning()
	tun.codexLastMoment = true
	tun.retry.maxRetries, tun.retry.checkDelay = 2, time.Millisecond
	return executeSend(screen, "codex", message, true, tun)
}

func TestCodexSendTypesNothingIntoADialogThatOpensAfterItsGate(t *testing.T) {
	for _, tc := range midSendDialogs {
		t.Run(tc.name, func(t *testing.T) {
			screen := &codexScreen{onStatus: func(c *codexScreen) { c.dialog = tc.pane }}
			res, err := sendToCodexScreen(screen, "synthetic message")
			if screen.typed != "" || screen.enters != 0 {
				t.Errorf("typed %q and pressed Enter %d times into the dialog", screen.typed, screen.enters)
			}
			if err == nil || res.delivery != deliveryDialogBlocked || res.reasonCode != tc.reason {
				t.Errorf("res=%+v err=%v, want %s/%s", res, err, deliveryDialogBlocked, tc.reason)
			}
		})
	}
}

func TestCodexSendWithholdsEnterFromADialogThatOpensAfterTheText(t *testing.T) {
	for _, tc := range midSendDialogs {
		t.Run(tc.name, func(t *testing.T) {
			screen := &codexScreen{onText: func(c *codexScreen) { c.dialog = tc.pane }}
			res, err := sendToCodexScreen(screen, "synthetic message")
			if screen.enters != 0 {
				t.Errorf("pressed Enter %d times: it accepts the dialog's default", screen.enters)
			}
			if err == nil || res.delivery != deliverySendFailed || res.reasonCode != tc.reason {
				t.Fatalf("res=%+v err=%v, want %s/%s", res, err, deliverySendFailed, tc.reason)
			}
			// The text may have been typed, so the queue must not send it again.
			result := res.jsonFields()
			result["success"], result["error"] = false, err.Error()
			if outcome, reason := classifyChild(result, 1); outcome != childUnknown {
				t.Errorf("the queue reads this as %v (%s), want childUnknown", outcome, reason)
			}
		})
	}
}

func TestCodexSendWithholdsEnterWhenThePaneCannotBeReadAfterTheText(t *testing.T) {
	screen := &codexScreen{onText: func(c *codexScreen) { c.unreadable = true }}
	res, err := sendToCodexScreen(screen, "synthetic message")
	if screen.enters != 0 {
		t.Errorf("pressed Enter %d times on a pane it could not read", screen.enters)
	}
	if err == nil || res.delivery != deliverySendFailed || res.reasonCode != reasonPaneUnreadable {
		t.Errorf("res=%+v err=%v, want %s/%s", res, err, deliverySendFailed, reasonPaneUnreadable)
	}
}

// The message is in the input box when the pane is read before Enter. One that
// looks like a dialog is still only a message.
func TestCodexSendSubmitsAMessageThatLooksLikeADialog(t *testing.T) {
	for name, message := range map[string]string{
		"numbered list":         "1. fix the parser\n2. run the linter\n3. push",
		"list with yes and no":  "1. Yes, keep the first option\n2. No, drop the second",
		"quotes a trust prompt": "Codex asked: Trust this folder? What should I answer?",
		"quotes a menu's hint":  "The last row says: enter continue · esc skip",
		"quotes an update":      "It shows Update available · 0.161.0 → 0.171.0 with Update now on top",
	} {
		t.Run(name, func(t *testing.T) {
			screen := &codexScreen{}
			res, err := sendToCodexScreen(screen, message)
			if err != nil || screen.enters != 1 || res.delivery != deliverySubmitted {
				t.Errorf("res=%+v err=%v enters=%d, want it submitted with one Enter", res, err, screen.enters)
			}
		})
	}
}
