package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// In a folder it does not trust yet, Claude draws a full-screen prompt instead
// of its input box, with "No, exit" selected. A send that types and presses
// Enter there makes Claude quit. Every send must refuse before the first key,
// and a session that only shows the prompt's words must still take messages.

const trustPromptIntro = " Accessing workspace:\n\n" +
	" /work/project\n\n" +
	" Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open\n" +
	" source project, or work from your team). If not, take a moment to review what's in this folder first.\n\n" +
	" Claude Code'll be able to read, edit, and execute files here.\n\n" +
	" Security guide\n\n"

const trustPromptHint = "\n Enter to confirm · Esc to cancel\n"

// trustPromptScreen is the whole prompt around the given option rows.
func trustPromptScreen(options string) string {
	return trustPromptIntro + options + trustPromptHint
}

// liveTrustPrompts are screens on which the prompt is waiting for an answer.
// tmux pads a capture with blank rows below the last line drawn.
func liveTrustPrompts() map[string]string {
	border := strings.Repeat("─", 40)
	screens := map[string]string{
		"> on No, No first":     trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n"),
		"❯ on No, No first":     trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n"),
		"> on Yes, No first":    trustPromptScreen("   No, exit\n > Yes, I trust this folder\n"),
		"❯ on Yes, No first":    trustPromptScreen("   No, exit\n ❯ Yes, I trust this folder\n"),
		"> on Yes, Yes first":   trustPromptScreen(" > Yes, I trust this folder\n   No, exit\n"),
		"❯ on Yes, Yes first":   trustPromptScreen(" ❯ Yes, I trust this folder\n   No, exit\n"),
		"> on No, Yes first":    trustPromptScreen("   Yes, I trust this folder\n > No, exit\n"),
		"❯ on No, Yes first":    trustPromptScreen("   Yes, I trust this folder\n ❯ No, exit\n"),
		"numbered, Yes first":   trustPromptScreen(" ❯ 1. Yes, I trust this folder\n   2. No, exit\n"),
		"numbered, marker last": trustPromptScreen("   1. Yes, I trust this folder\n > 2. No, exit\n"),
		"no-break space":        trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n"),
		"No keeps running without permissions": trustPromptScreen(
			" > No, continue without these permissions\n   Yes, I trust this folder\n"),
		"exit key pressed once": trustPromptIntro +
			" > No, exit\n   Yes, I trust this folder\n\n Press Ctrl-C again to exit\n",
		"wrapped between words": " > No, continue\n   without these\n   permissions\n   Yes, I trust\n   this folder\n\n" +
			" Enter to confirm\n · Esc to cancel\n",
		"reflowed inside words": " > No, ex\nit\n   Yes, I \ntrust thi\ns folder\n\n Enter to\n confirm \n· Esc to \ncancel\n",
		"short pane":            " > No, exit\n   Yes, I trust this folder\n" + trustPromptHint,
		"tall pane":             trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n") + strings.Repeat("\n", 60),
		"coloured capture": strings.Replace(trustPromptIntro, "Security guide",
			"\x1b[2m\x1b]8;;https://example.com/security\x1b\\Security guide\x1b]8;;\x1b\\\x1b[0m", 1) +
			" \x1b[38;5;153m>\x1b[39m \x1b[38;5;153mNo, exit\x1b[39m\n   Yes, I trust this folder\n\n" +
			" \x1b[2mEnter to confirm · Esc to cancel\x1b[0m\n",
		"input box of an earlier run above": claudeComposer("") +
			trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n"),
		"input box and status line above": border + "\n❯ \n" + border + "\n  status line\n" +
			trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n"),
	}
	for name, screen := range screens {
		screens[name] = screen + strings.Repeat("\n", 12)
	}
	return screens
}

// screensThatTakeMessages show the prompt's words, or nothing like them, but
// no prompt is waiting for an answer.
func screensThatTakeMessages() map[string]string {
	border := strings.Repeat("─", 40)
	unicodeQuote := trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n")
	asciiQuote := trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n")
	return map[string]string{
		"input box":                         claudeComposer(""),
		"input box with the > marker":       "● Done.\n" + border + " my-session ─\n> \n" + border + "\n  status line\n",
		"whole prompt quoted above it":      "● You will see this:\n" + unicodeQuote + claudeComposer(""),
		"whole prompt quoted, > markers":    "● You will see this:\n" + asciiQuote + border + "\n> \n" + border + "\n  status line\n",
		"quoted with nothing below the box": unicodeQuote + border + "\n❯ \n" + border + "\n",
		"quoted as a block quote":           "> " + strings.ReplaceAll(strings.TrimSpace(asciiQuote), "\n", "\n> ") + "\n" + claudeComposer(""),
		"answered prompt above the session": unicodeQuote + " ▐▛███▜▌   Claude Code\n" + claudeComposer(""),
		"shell prompt after Claude quit":    asciiQuote + "user@host:/work/project$ \n",
		"more text after the key hint":      asciiQuote + " Goodbye!\n",
		"options with no marker":            trustPromptScreen("   No, exit\n   Yes, I trust this folder\n"),
		"options without the key hint":      trustPromptIntro + " > No, exit\n   Yes, I trust this folder\n",
		"only one of the options":           trustPromptScreen(" > Yes, I trust this folder\n"),
		"words between the options": trustPromptScreen(
			" > No, exit\n   (quits Claude)\n   Yes, I trust this folder\n"),
	}
}

func keystrokes(m *mockSendRetryTarget) int32 {
	return atomic.LoadInt32(&m.sendKeysCalls) + atomic.LoadInt32(&m.sendEnterCalls) +
		atomic.LoadInt32(&m.sendCtrlCCalls) + atomic.LoadInt32(&m.sendChunkedCalls)
}

func TestExecuteSend_RefusesAtClaudeTrustPrompt(t *testing.T) {
	for name, screen := range liveTrustPrompts() {
		for _, noWait := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/noWait=%v", name, noWait), func(t *testing.T) {
				mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{screen}}
				res, err := executeSend(mock, "claude", "run the tests", noWait,
					testGuardTuning(sendRetryOptions{maxRetries: 3, verifyDelivery: true}))
				if got := keystrokes(mock); got != 0 {
					t.Errorf("sent %d keystroke call(s) to the trust prompt", got)
				}
				if err == nil {
					t.Fatal("the send was not refused")
				}
				for _, want := range []string{"folder-trust prompt", "a person has to answer it", "nothing was sent"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not say %q", err, want)
					}
				}
				// The pair callers already know as "nothing typed, answer it first".
				if res.delivery != deliveryDialogBlocked || res.reasonCode != "trust_prompt" {
					t.Errorf("delivery=%q reason_code=%q, want %q and %q", res.delivery, res.reasonCode, deliveryDialogBlocked, "trust_prompt")
				}
				// A queued send ends here at once: only a person can answer
				// the prompt, so retrying can't get the message through.
				fields := res.jsonFields()
				fields["success"] = false
				if outcome, _ := classifyChild(fields, 1); outcome != childRefused {
					t.Errorf("a queued send would not end at this refusal: %v", fields)
				}
				// One look for --no-wait's preflight and one for the guard.
				if looks := mock.paneIdx.Load(); looks > 2 {
					t.Errorf("read the screen %d times before refusing, want no waiting", looks)
				}
			})
		}
	}
}

// The prompt can come up between the guard's look and the first key. The
// typing layer then refuses with the same error the readiness wait returns,
// and the send must report it the same way.
func TestExecuteSend_PromptThatAppearsJustBeforeTyping(t *testing.T) {
	atPrompt := &mockSendRetryTarget{
		statuses: []string{"starting"},
		panes:    []string{trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n")},
	}
	refusal := send.WaitForAgentReady(atPrompt, "claude", time.Second, send.PromptGates{ClaudeComposer: true})
	mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("")}, sendKeysErr: refusal}
	res, err := executeSend(mock, "claude", "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 3}))
	if err == nil || !strings.Contains(err.Error(), "folder-trust prompt") {
		t.Errorf("err = %v, want a refusal that names the folder-trust prompt", err)
	}
	if res.delivery != deliveryDialogBlocked || res.reasonCode != "trust_prompt" {
		t.Errorf("delivery=%q reason_code=%q, want %q and %q", res.delivery, res.reasonCode, deliveryDialogBlocked, "trust_prompt")
	}
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
		t.Errorf("pressed Enter %d time(s) after the refusal", got)
	}
}

func TestExecuteSend_StillSendsWhenNoTrustPromptIsWaiting(t *testing.T) {
	for name, screen := range screensThatTakeMessages() {
		for _, noWait := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/noWait=%v", name, noWait), func(t *testing.T) {
				mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{screen}}
				res, err := executeSend(mock, "claude", "run the tests", noWait,
					testGuardTuning(sendRetryOptions{maxRetries: 1}))
				if err != nil {
					t.Fatalf("refused: delivery=%q err=%v", res.delivery, err)
				}
				if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
					t.Fatalf("SendKeysAndEnter calls = %d, want 1", got)
				}
			})
		}
	}
}

// Text waiting in the input box is still reported as the operator's draft,
// even when that text is the prompt.
func TestExecuteSend_DraftQuotingTrustPromptIsADraft(t *testing.T) {
	border := strings.Repeat("─", 40)
	mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{
		border + "\n❯ what is this?\n  ❯ No, exit\n    Yes, I trust this folder\n  Enter to confirm · Esc to cancel\n" + border + "\n  status line\n",
	}}
	res, err := executeSend(mock, "claude", "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 1}))
	if err == nil || res.delivery != deliveryComposerBlocked || keystrokes(mock) != 0 {
		t.Fatalf("delivery=%q err=%v keystrokes=%d, want %q and nothing typed", res.delivery, err, keystrokes(mock), deliveryComposerBlocked)
	}
}

func TestExecuteSend_TrustPromptStopsOnlyClaude(t *testing.T) {
	for _, tool := range []string{"shell", "codex", "gemini", "pi"} {
		for _, noWait := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/noWait=%v", tool, noWait), func(t *testing.T) {
				mock := &mockSendRetryTarget{
					statuses: []string{"waiting"},
					panes:    []string{trustPromptScreen(" > No, exit\n   Yes, I trust this folder\n")},
				}
				res, _ := executeSend(mock, tool, "run the tests", noWait, testGuardTuning(sendRetryOptions{maxRetries: 1}))
				if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 || res.reasonCode != "" {
					t.Fatalf("SendKeysAndEnter calls = %d, reason_code = %q; want the send to go ahead", got, res.reasonCode)
				}
			})
		}
	}
}

// An unreadable screen is not a trust prompt: Claude sends keep the composer
// guard's refusal and other tools keep typing.
func TestExecuteSend_UnreadableScreenIsUnchanged(t *testing.T) {
	for tool, wantKeys := range map[string]int32{"claude": 0, "shell": 1} {
		t.Run(tool, func(t *testing.T) {
			mock := &mockSendRetryTarget{
				statuses: []string{"waiting"}, panes: []string{""}, paneErrs: []error{errors.New("capture failed")},
			}
			res, _ := executeSend(mock, tool, "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 1}))
			if got := atomic.LoadInt32(&mock.sendKeysCalls); got != wantKeys {
				t.Errorf("SendKeysAndEnter calls = %d, want %d", got, wantKeys)
			}
			if tool == "claude" && res.delivery != deliveryComposerBlocked {
				t.Errorf("delivery = %q, want %q", res.delivery, deliveryComposerBlocked)
			}
			if res.reasonCode != "" {
				t.Errorf("reason_code = %q for a screen nobody could read", res.reasonCode)
			}
		})
	}
}

// The prompt can come up after the text was typed. Neither the Enter retries
// nor the launch retry may answer it.
func TestSendRetries_PressNothingOnceTrustPromptIsUp(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		screen := trustPromptScreen(" " + marker + " No, exit\n   Yes, I trust this folder\n")
		t.Run(marker+" Enter retries", func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{screen}}
			_, _ = sendWithRetryTarget(mock, "run the tests", false, sendRetryOptions{maxRetries: 6})
			if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
				t.Fatalf("pressed Enter %d time(s) at the trust prompt", got)
			}
		})
		t.Run(marker+" launch retry", func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{screen}}
			var warn bytes.Buffer
			verifyPromptConsumedAfterLaunch(mock, "run the tests", 5*time.Millisecond, time.Millisecond, &warn)
			if got := keystrokes(mock); got != 0 {
				t.Fatalf("the launch retry sent %d keystroke call(s) to the trust prompt", got)
			}
			if warn.Len() == 0 {
				t.Fatal("the withheld retry was not reported")
			}
		})
	}
}

// unconfirmedPane is a pane that a send can't be pinned to: the session's
// Claude pane can't be confirmed.
type unconfirmedPane struct{ *mockSendRetryTarget }

func (unconfirmedPane) PinForSend() (*tmux.PinnedPane, error) {
	return nil, fmt.Errorf("%w: no live first pane", tmux.ErrAgentPaneUnconfirmed)
}

// A Claude send is pinned to the session's Claude pane. If that pane can't be
// confirmed, the send reads nothing and types nothing, and reports a refusal
// that a queue retries.
func TestExecuteSend_RefusesWhenTheClaudePaneCantBeConfirmed(t *testing.T) {
	for _, noWait := range []bool{false, true} {
		t.Run(fmt.Sprintf("noWait=%v", noWait), func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("")}}
			res, err := executeSend(unconfirmedPane{mock}, "claude", "run the tests", noWait,
				testGuardTuning(sendRetryOptions{maxRetries: 3, verifyDelivery: true}))
			if !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
				t.Fatalf("err = %v, want the pane refusal", err)
			}
			if got := keystrokes(mock); got != 0 {
				t.Errorf("sent %d keystroke call(s) to a pane that wasn't confirmed", got)
			}
			if looks := mock.paneIdx.Load(); looks != 0 {
				t.Errorf("read the screen %d time(s) before refusing", looks)
			}
			if res.delivery != deliveryComposerBlocked || res.reasonCode != send.AgentPaneUnconfirmed {
				t.Errorf("delivery=%q reason_code=%q, want %q and %q", res.delivery, res.reasonCode, deliveryComposerBlocked, send.AgentPaneUnconfirmed)
			}
			fields := res.jsonFields()
			fields["success"] = false
			if outcome, _ := classifyChild(fields, 1); outcome != childNotSent {
				t.Errorf("a queued send would not be retried after this refusal: %v", fields)
			}
			if detail := sendEventDetail(res, err, time.Now()); detail["stopped_by"] != send.AgentPaneUnconfirmed {
				t.Errorf("journal stopped_by = %v, want %q", detail["stopped_by"], send.AgentPaneUnconfirmed)
			}
		})
	}
	// Only Claude sends are pinned.
	t.Run("shell", func(t *testing.T) {
		mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{"$ "}}
		_, err := executeSend(unconfirmedPane{mock}, "shell", "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 1}))
		if errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
			t.Fatalf("err = %v for a shell send", err)
		}
		if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
			t.Errorf("SendKeysAndEnter calls = %d, want 1", got)
		}
	})
}

// A guarded send that can't confirm the Claude pane typed nothing. That is a
// refusal a queue can retry, not a failed send.
func TestSendWithRetry_UnconfirmedPaneIsComposerBlocked(t *testing.T) {
	refusal := fmt.Errorf("%w: the pane is dead", tmux.ErrAgentPaneUnconfirmed)
	mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("")}, sendKeysErr: refusal}
	delivery, err := sendWithRetryTarget(mock, "run the tests", false, sendRetryOptions{maxRetries: 3, verifyDelivery: true, tool: "claude"})
	if delivery != deliveryComposerBlocked || !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
		t.Fatalf("delivery=%q err=%v, want %q and the pane refusal", delivery, err, deliveryComposerBlocked)
	}
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
		t.Errorf("pressed Enter %d time(s) after the refusal", got)
	}

	mock = &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("")}, sendKeysErr: refusal}
	res, err := executeSend(mock, "claude", "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 3}))
	if res.delivery != deliveryComposerBlocked || res.reasonCode != send.AgentPaneUnconfirmed || !errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
		t.Errorf("delivery=%q reason_code=%q err=%v, want %q, %q and the pane refusal",
			res.delivery, res.reasonCode, err, deliveryComposerBlocked, send.AgentPaneUnconfirmed)
	}
}

// The trust prompt can come up after the text was typed and Enter pressed.
// Nothing more is pressed, and the send fails with the prompt's reason: the
// text may have been typed, so a retry isn't known to be safe. Any other menu
// is reported as before.
func TestExecuteSend_TrustPromptAfterEnterIsNamed(t *testing.T) {
	menu := "Which approach should I take?\n" + "❯ 1. Option A\n" + "  2. Option B\n" + "\n" +
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel\n"
	for name, tc := range map[string]struct {
		screen           string
		delivery, reason string
		stoppedBy        any
	}{
		"trust prompt": {trustPromptScreen(" ❯ No, exit\n   Yes, I trust this folder\n"), deliverySendFailed, reasonTrustPrompt, reasonTrustPrompt},
		"another menu": {menu, deliveryMenuOpen, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			// The guard's look finds the input box; every later look finds the screen.
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer(""), tc.screen}}
			res, err := executeSend(mock, "claude", "please re-run the integration suite against staging", false,
				testGuardTuning(sendRetryOptions{maxRetries: 3, verifyDelivery: true}))
			if err == nil {
				t.Fatal("the send was not reported as failed")
			}
			if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
				t.Fatalf("typed %d time(s), want once", got)
			}
			if res.delivery != tc.delivery || res.reasonCode != tc.reason {
				t.Errorf("delivery=%q reason_code=%q, want %q and %q", res.delivery, res.reasonCode, tc.delivery, tc.reason)
			}
			if named := errors.Is(err, tmux.ErrClaudeTrustPromptAfterText); named != (tc.reason != "") {
				t.Errorf("err = %v; names the prompt after the text: %v", err, named)
			}
			if tc.reason != "" {
				if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
					t.Errorf("pressed Enter %d time(s) at the trust prompt", got)
				}
				fields := res.jsonFields()
				fields["success"] = false
				// Neither retried nor failed: a client that resends a failed
				// send would double a message that may have been typed.
				if outcome, _ := classifyChild(fields, 1); outcome != childUnknown {
					t.Errorf("a queued send would be retried or failed, though its text may have been typed: %v", fields)
				}
			}
			if detail := sendEventDetail(res, err, time.Now()); detail["stopped_by"] != tc.stoppedBy {
				t.Errorf("journal stopped_by = %v, want %v", detail["stopped_by"], tc.stoppedBy)
			}
		})
	}
}
