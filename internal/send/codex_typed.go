package send

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Typing into Codex.
//
// Whatever types into a Codex pane goes through the looks in this file, because
// an Enter pressed in one of Codex's dialogs accepts its default: "Trust and
// continue", "Update now" or "Yes, proceed".

// PaneUnreadable is the reason code of a Codex send that couldn't read its
// pane: before typing (delivery composer_blocked), or before Enter, when the
// text may have been typed (delivery send_failed).
const PaneUnreadable = "pane_unreadable"

// CodexStop is a message that a look at the Codex pane stopped, with nothing
// wrong with the session. Delivery and ReasonCode are what `session send`
// reports for it. Only the delivery send_failed says that the text may have
// been typed.
type CodexStop struct {
	Delivery   string
	ReasonCode string
	Err        error
}

func (e *CodexStop) Error() string { return e.Err.Error() }
func (e *CodexStop) Unwrap() error { return e.Err }

const (
	// CodexInputWait is how long a new or restarted Codex gets to show its
	// input box.
	CodexInputWait = 30 * time.Second
	// CodexUpdateSkipVerify bounds the check that Escape closed the update
	// prompt.
	CodexUpdateSkipVerify = 3 * time.Second

	codexLookInterval = 200 * time.Millisecond
	// codexLooks is how many looks in a row have to agree before Codex counts
	// as ready, or as showing a dialog. A starting Codex repaints its screen.
	codexLooks = startupPromptConfirmations

	codexCaptureAttempts = 3
	codexCaptureRetry    = 100 * time.Millisecond
)

// CodexScreen is a Codex pane that can be read.
type CodexScreen interface {
	CapturePaneFresh() (string, error)
}

// CodexPane is a Codex pane that can be typed into.
type CodexPane interface {
	CodexScreen
	SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error
}

// CodexKeyPane is a Codex pane that can be sent a named key.
type CodexKeyPane interface {
	CodexScreen
	SendNamedKey(key string) error
}

// CodexPinner is a session whose active pane a Codex send can be pinned to.
type CodexPinner interface {
	PinActivePane() (*tmux.PinnedPane, error)
}

// PinCodexPane keeps a Codex send on one pane, so that the pane it checks is
// the pane it types into.
func PinCodexPane(session CodexPinner) (*tmux.PinnedPane, error) {
	pane, err := session.PinActivePane()
	if err != nil {
		return nil, &CodexStop{"composer_blocked", PaneUnreadable, fmt.Errorf(
			"the Codex pane could not be found right before typing; nothing was typed: %w", err)}
	}
	return pane, nil
}

// SendToCodex types message into a Codex session and presses Enter, once Codex
// shows its input box. onSkip is told about an update prompt that was skipped
// on the way; it can be nil.
func SendToCodex(session CodexPinner, message string, wait time.Duration, onSkip func(CodexDialog)) error {
	pane, err := PinCodexPane(session)
	if err != nil {
		return err
	}
	if err := AwaitCodexInput(pane, wait, onSkip); err != nil {
		return err
	}
	return TypeIntoCodex(pane, message)
}

// AwaitCodexInput waits until Codex shows its input box and no dialog, several
// looks in a row. An empty screen is not enough: text typed there waits in the
// terminal, and a dialog that opens first reads it. It skips the update prompt
// once, if the pane takes named keys, and types nothing else. Any other dialog
// needs a person, so it stops there. It takes its looks even if wait is zero.
func AwaitCodexInput(pane CodexScreen, wait time.Duration, onSkip func(CodexDialog)) error {
	deadline := time.Now().Add(wait)
	ready, blocked, skipTried := 0, 0, false
	for look := 1; ; look++ {
		raw, err := pane.CapturePaneFresh()
		dialog, open := CodexDialog{}, false
		if err == nil {
			dialog, open = DetectCodexDialog(tmux.StripANSI(raw))
		}
		switch {
		case errors.Is(err, tmux.ErrCaptureGone):
			return codexUnreadable(err)
		case err != nil:
			ready, blocked = 0, 0
		case open:
			ready, blocked = 0, blocked+1
		case codexInputVisible(raw):
			ready, blocked = ready+1, 0
		default:
			ready, blocked = 0, 0
		}
		if ready == codexLooks {
			return nil
		}
		if blocked == codexLooks {
			if keys, ok := pane.(CodexKeyPane); ok && dialog.Kind == CodexDialogUpdatePrompt && !skipTried {
				skipTried, blocked = true, 0
				if skipped, done, _ := SkipCodexUpdatePrompt(keys, CodexUpdateSkipVerify); done && onSkip != nil {
					onSkip(skipped)
				}
				continue
			}
			return codexDialogOpen(dialog)
		}
		if look >= codexLooks && !time.Now().Before(deadline) {
			switch {
			case err != nil:
				return codexUnreadable(err)
			case open:
				return codexDialogOpen(dialog)
			}
			return &CodexStop{"not_ready", "readiness_timeout", errors.New(
				"Codex did not show its input box in time; nothing was typed")}
		}
		time.Sleep(codexLookInterval)
	}
}

// TypeIntoCodex types message and presses Enter, with a look at the pane right
// before each. A running turn stops neither: Codex keeps the text for it.
func TypeIntoCodex(pane CodexPane, message string) error {
	_, err := typeIntoCodex(pane, message)
	return err
}

// typeIntoCodex also reports whether the input box was empty before the text.
func typeIntoCodex(pane CodexPane, message string) (wasEmpty bool, err error) {
	raw, err := pane.CapturePaneFresh()
	if raw, err = retryCapture(pane, raw, err); err != nil {
		return false, codexUnreadable(err)
	}
	if dialog, open := DetectCodexDialog(tmux.StripANSI(raw)); open {
		return false, codexDialogOpen(dialog)
	}
	draft, visible := CodexComposerDraft(raw, tmux.StripANSI)
	return visible && draft == "",
		pane.SendKeysAndEnterChecked(message, pane.CapturePaneFresh, CodexBeforeEnter(pane, message))
}

// CodexBeforeEnter is the look at a Codex pane between the text and Enter. A
// dialog that came up since the look before the text would take that Enter as
// its answer. It fails closed, and it presses nothing: by now the text may have
// been typed, so the send is not safe to repeat. A running turn is no reason to
// stop here, because Codex keeps the text for that turn.
func CodexBeforeEnter(pane CodexScreen, message string) tmux.PostPasteCheck {
	return func(raw string, err error) (bool, error) {
		if raw, err = retryCapture(pane, raw, err); err != nil {
			return false, &CodexStop{"send_failed", PaneUnreadable, fmt.Errorf(
				"the Codex pane could not be read before Enter; the text may have been typed, but it was not submitted: %w", err)}
		}
		if dialog, open := CodexDialogOverMessage(tmux.StripANSI(raw), message); open {
			return false, codexDialogAfterText(dialog)
		}
		return true, nil
	}
}

// SubmitToCodex is TypeIntoCodex for a Codex that may still be starting, which
// can drop the Enter. If the input box still holds the message after wait, it
// presses Enter once more; the message is typed only once. submitted needs
// evidence: an input box that is empty again, or a question from the new turn.
// A message that the box holds to the end is an error, and so is a dialog that
// Codex shows before it takes any input.
func SubmitToCodex(pane interface {
	CodexPane
	SendEnter() error
}, message string, wait time.Duration) (submitted bool, err error) {
	wasEmpty, err := typeIntoCodex(pane, message)
	if err != nil {
		return false, err
	}
	for pressed := false; ; pressed = true {
		box, err := watchCodexInput(pane, message, wasEmpty, wait)
		if err != nil || box != codexInputHolds {
			return box == codexInputEmpty, err
		}
		if pressed {
			return false, &CodexStop{"send_failed", "typed_not_submitted", errors.New(
				"Codex's input box still holds the message; press Enter in the session to submit it")}
		}
		if ok, err := CodexBeforeEnter(pane, message)(pane.CapturePaneFresh()); !ok {
			return false, err
		}
		if err := pane.SendEnter(); err != nil {
			return false, err
		}
	}
}

// codexInput is what Codex's input box says about a message after its Enter.
type codexInput int

const (
	codexInputUnknown codexInput = iota // no box, or one with other text
	codexInputHolds
	codexInputEmpty
)

// watchCodexInput looks at the input box until it is empty, several looks in a
// row, or wait is over. Codex can be slow to draw the text it was sent, so one
// look at an empty box says little.
func watchCodexInput(pane CodexScreen, message string, wasEmpty bool, wait time.Duration) (codexInput, error) {
	deadline := time.Now().Add(wait)
	for empty := 0; ; {
		box := codexInputUnknown
		raw, err := pane.CapturePaneFresh()
		if errors.Is(err, tmux.ErrCaptureGone) {
			return box, &CodexStop{"send_failed", PaneUnreadable, fmt.Errorf(
				"the Codex pane is gone; the message may not have been submitted: %w", err)}
		}
		if err == nil {
			dialog, open := CodexDialogOverMessage(tmux.StripANSI(raw), message)
			switch {
			case open && dialog.Kind == CodexDialogApproval:
				return codexInputEmpty, nil
			case open:
				if err := codexStartupDialog(dialog); err != nil {
					return box, err
				}
			default:
				box = readCodexInput(raw, message, wasEmpty)
			}
		}
		if box == codexInputEmpty {
			empty++
		} else {
			empty = 0
		}
		if empty == codexLooks || (empty == 0 && !time.Now().Before(deadline)) {
			return box, nil
		}
		time.Sleep(codexLookInterval)
	}
}

// codexPasteMarker is what Codex's input box shows in place of a paste of more
// than 1000 characters: "[Pasted Content 2048 chars]".
const codexPasteMarker = "[Pasted Content "

// readCodexInput reads the input box on a pane without a dialog. A paste marker
// stands for message only in a box that was empty before it was typed.
func readCodexInput(raw, message string, wasEmpty bool) codexInput {
	draft, visible := CodexComposerDraft(raw, tmux.StripANSI)
	switch {
	case !visible:
		return codexInputUnknown
	case draft == "":
		return codexInputEmpty
	case wasEmpty && strings.HasPrefix(draft, codexPasteMarker), HasUnsentComposerPrompt(tmux.StripANSI(raw), message):
		return codexInputHolds
	}
	return codexInputUnknown
}

// CodexStoppedAfterEnter looks at the pane once, after message was submitted,
// for a dialog that Codex shows before it takes any input.
func CodexStoppedAfterEnter(pane CodexScreen, message string) error {
	raw, err := pane.CapturePaneFresh()
	if err != nil {
		return nil
	}
	if dialog, open := CodexDialogOverMessage(tmux.StripANSI(raw), message); open {
		return codexStartupDialog(dialog)
	}
	return nil
}

// codexStartupDialog is the stop for a trust or update prompt that is open
// after Enter. Codex shows those before it takes any input. Any other dialog
// can belong to the turn that the message started.
func codexStartupDialog(dialog CodexDialog) error {
	if dialog.Kind != CodexDialogTrust && dialog.Kind != CodexDialogUpdatePrompt {
		return nil
	}
	return &CodexStop{"send_failed", dialog.Kind, fmt.Errorf(
		"a Codex dialog is open after the message was typed (%s); Codex may not have received it. Answer the dialog in the session", dialog.Line)}
}

// SkipCodexUpdatePrompt answers Codex's startup update prompt with Escape,
// which the prompt's own footer ("enter continue · esc skip") defines as
// Skip. It acts only on the complete prompt shape, verifies the prompt
// closed, and never sends Enter or a digit, so it can never choose "Update
// now". AGENTDECK_CODEX_UPDATE_SKIP=0 disables it; the send then refuses with
// dialog_blocked instead.
func SkipCodexUpdatePrompt(pane CodexKeyPane, verify time.Duration) (CodexDialog, bool, error) {
	if os.Getenv("AGENTDECK_CODEX_UPDATE_SKIP") == "0" {
		return CodexDialog{}, false, nil
	}
	raw, err := pane.CapturePaneFresh()
	if err != nil {
		return CodexDialog{}, false, err
	}
	dialog, ok := IsCodexUpdatePrompt(tmux.StripANSI(raw))
	if !ok {
		return CodexDialog{}, false, nil
	}
	if err := pane.SendNamedKey("Escape"); err != nil {
		return dialog, false, fmt.Errorf("send Escape to the Codex update prompt: %w", err)
	}
	deadline := time.Now().Add(verify)
	for {
		time.Sleep(200 * time.Millisecond)
		raw, err := pane.CapturePaneFresh()
		if err == nil {
			content := tmux.StripANSI(raw)
			if _, still := IsCodexUpdatePrompt(content); !still {
				if d, open := DetectCodexDialog(content); !open || d.Kind != CodexDialogUpdatePrompt {
					return dialog, true, nil
				}
			}
		}
		if !time.Now().Before(deadline) {
			return dialog, false, fmt.Errorf("the Codex update prompt (%s → %s) is still open after Escape", dialog.From, dialog.To)
		}
	}
}

// codexInputVisible reports Codex's input box on a pane that shows no dialog.
func codexInputVisible(raw string) bool {
	if _, visible := CodexComposerDraft(raw, tmux.StripANSI); visible {
		return true
	}
	return tmux.NewPromptDetector("codex").HasPrompt(tmux.StripANSI(raw))
}

// retryCapture reads the pane again, briefly, if the capture in raw and err
// failed.
func retryCapture(pane CodexScreen, raw string, err error) (string, error) {
	for attempt := 1; err != nil && attempt < codexCaptureAttempts; attempt++ {
		time.Sleep(codexCaptureRetry)
		raw, err = pane.CapturePaneFresh()
	}
	return raw, err
}

func codexUnreadable(err error) error {
	return &CodexStop{"composer_blocked", PaneUnreadable, fmt.Errorf(
		"the Codex pane could not be read right before typing; nothing was typed: %w", err)}
}

func codexDialogOpen(dialog CodexDialog) error {
	return &CodexStop{"dialog_blocked", dialog.Kind, fmt.Errorf(
		"a Codex dialog is open (%s); nothing was typed. Answer it in the session, then send again", dialog.Line)}
}

func codexDialogAfterText(dialog CodexDialog) error {
	return &CodexStop{"send_failed", dialog.Kind, fmt.Errorf(
		"a Codex dialog appeared while the message was being typed (%s); its text may have been typed, but Enter was not pressed. Answer the dialog in the session", dialog.Line)}
}
