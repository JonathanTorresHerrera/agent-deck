package tmux

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// TrustDialog is a first-run folder-trust prompt drawn by Claude Code or Codex.
// Captured renderings (WO-DECK-WORKTREE-TRUST-01, 2026-09-29):
//
//	Claude:  Accessing workspace:
//	         <path>
//	         Quick safety check: Is this a project you created or one you trust? ...
//	         ❯ No, exit
//	           Yes, I trust this folder
//	         Enter to confirm · Esc to cancel
//
//	Codex:   Folder access
//	         <path>
//	         Trust this folder? Codex can read, edit, and run files here, ...
//	         › 1. Trust and continue
//	           2. Back to Agent Command Center
//	         enter continue · esc back
//
// Claude's cursor starts on "No, exit", so accepting is never a bare Enter.
type TrustDialog struct {
	Tool string
	// Path is the folder the dialog names, "" when it shows none.
	Path string
	// AcceptLabel is the option that trusts the folder.
	AcceptLabel string
	// CursorOnAccept reports whether the selection cursor is on AcceptLabel.
	CursorOnAccept bool
}

type trustDialogShape struct {
	tool        string
	question    []string // any one must be on screen
	acceptLabel string
	pathHeader  string // the line above the path
	cursors     string // glyphs that mark the selected option
}

var trustDialogShapes = []trustDialogShape{
	{tool: "claude", question: []string{"one you trust?", "Do you trust the files in this folder?"},
		acceptLabel: "Yes, I trust this folder", pathHeader: "Accessing workspace:", cursors: "❯>"},
	{tool: "codex", question: []string{"Trust this folder?", "Do you trust the contents of this directory"},
		acceptLabel: "Trust and continue", pathHeader: "Folder access", cursors: "›❯>"},
}

// DetectTrustDialog reports the folder-trust dialog in the last 40 rows of
// content, if one is on screen. Both the question and the accept option must
// be present, so prose that merely quotes one of them does not match.
func DetectTrustDialog(content string) (TrustDialog, bool) {
	var lines []string
	for _, l := range lastNLines(StripANSI(content), 40) {
		if t := strings.TrimSpace(l); t != "" {
			lines = append(lines, t)
		}
	}
	for _, shape := range trustDialogShapes {
		if !containsAnyLine(lines, shape.question) {
			continue
		}
		accept := -1
		for i, l := range lines {
			if strings.Contains(l, shape.acceptLabel) {
				accept = i
			}
		}
		if accept < 0 {
			continue
		}
		d := TrustDialog{Tool: shape.tool, AcceptLabel: shape.acceptLabel}
		first, _ := firstRune(lines[accept])
		d.CursorOnAccept = strings.ContainsRune(shape.cursors, first)
		for i, l := range lines {
			if l == shape.pathHeader && i+1 < len(lines) {
				d.Path = lines[i+1]
			}
		}
		return d, true
	}
	return TrustDialog{}, false
}

func containsAnyLine(lines, subs []string) bool {
	for _, l := range lines {
		if containsAny(l, subs) {
			return true
		}
	}
	return false
}

func firstRune(s string) (rune, bool) {
	for _, r := range s {
		return r, true
	}
	return 0, false
}

// ErrClaudeTrustPrompt refuses a send while Claude's folder-trust prompt is on
// screen. Enter or a typed key can answer it, which a send must never do.
var ErrClaudeTrustPrompt = errors.New("the session is waiting at Claude's folder-trust prompt: a person has to answer it, and nothing was sent")

// ErrClaudeTrustPromptAfterText is for a prompt that came up after a send
// started typing. It is kept apart from ErrClaudeTrustPrompt because the text
// may have been typed, so the send must not be reported as safe to repeat.
var ErrClaudeTrustPromptAfterText = errors.New("the session reached Claude's folder-trust prompt while the message was being sent: its text may have been typed, but it was not delivered, and a person has to answer the prompt")

// StoppedAtClaudeTrustPrompt reports whether err is about a send that Claude's
// folder-trust prompt stopped, before or after its text.
func StoppedAtClaudeTrustPrompt(err error) bool {
	return errors.Is(err, ErrClaudeTrustPrompt) || errors.Is(err, ErrClaudeTrustPromptAfterText)
}

// The end of the prompt's screen with all whitespace removed, so that neither
// word wrapping nor tmux's reflow can hide it. The "$" in the key hint is what
// tells a waiting prompt from a quoted or answered one, which has an input
// box, a status line or a shell prompt below it.
//
// When Claude drops a key or ignores text, a message covers the hint's last
// row. If the hint has more rows, they stay above it (the first ".{0,30}"). If
// the pane is too narrow for the message, its end is cut off with "…". Claude
// writes such hints with a capital or without one.
const (
	claudeTrustNo      = `(?:\d[.)])?No,(?:exit|continuewithoutthesepermissions)`
	claudeTrustYes     = `(?:\d[.)])?Yes,Itrustthisfolder`
	claudeTrustCovered = `.{0,30}Notanswered(?:yet·(?:waitasecond,thenpressagain|↓afterasecond)|.{0,30}…)`
	claudeTrustHint    = `(?i:Entertoconfirm·Esctocancel|Press.{1,16}againtoexit|` + claudeTrustCovered + `)$`
)

var claudeTrustPromptRE = regexp.MustCompile(`(?:` +
	`[❯>]` + claudeTrustNo + claudeTrustYes + `|` + claudeTrustNo + `[❯>]` + claudeTrustYes + `|` +
	`[❯>]` + claudeTrustYes + claudeTrustNo + `|` + claudeTrustYes + `[❯>]` + claudeTrustNo +
	`)` + claudeTrustHint)

// ClaudeTrustPromptOpen reports whether screen, a capture of the visible pane,
// shows Claude's folder-trust prompt waiting for an answer: both options in
// either order with a selection marker on one, then the key hint, or the
// message that covers it, as the last text on screen. DetectTrustDialog also
// matches a prompt quoted above an input box, so a send must not be refused on
// it.
func ClaudeTrustPromptOpen(screen string) bool {
	return claudeTrustPromptRE.MatchString(strings.Join(strings.Fields(StripANSI(screen)), ""))
}

// SetClaudeTrustGuard makes this session's text sends (SendKeysAndEnter and its
// variants, SendKeysChunked) return ErrClaudeTrustPrompt at the prompt, and
// ErrClaudeMenu at one of Claude's menus, instead of typing, and makes those
// that press Enter check for both again first. It also
// keeps every such send on Claude's pane, the first pane of the first window
// (or of the window SendKeysAndEnterToWindow names), and refuses it with
// ErrAgentPaneUnconfirmed when tmux can't confirm that pane (see PinForSend).
// The session layer turns it on for Claude-compatible tools. Raw keys are never
// guarded: a person answers the prompt with them.
func (s *Session) SetClaudeTrustGuard(on bool) {
	s.claudeTrustGuard.Store(on)
}

// refuseAtClaudeDialog is the guard's check on target, the pane about to be
// typed into. Claude's menus refuse a send too, with ErrClaudeMenu, unless it
// answers one on purpose. The account dialog and its second question refuse even
// that: an answer is a "1" or an Enter meant for another menu, and there Enter
// ends the session or goes back to where it does.
//
// Any dialog can be behind a screen that can't be read, so that refuses too, with
// ErrClaudeScreenUnread, and with ErrCaptureGone as well if the pane is gone.
// typed says that the text of the send is in the session already. afterText then
// turns the error into one that doesn't say the send is safe to repeat.
func (s *Session) refuseAtClaudeDialog(target string, answersMenu, typed bool) error {
	if !s.claudeTrustGuard.Load() {
		return nil
	}
	out, err := s.readClaudeScreen(target, typed)
	if captureGoneFromErr(err) {
		return fmt.Errorf("%w: %s: %w", ErrClaudeScreenUnread, tmuxErrorText(err), ErrCaptureGone)
	}
	if err != nil {
		return fmt.Errorf("%w: %s", ErrClaudeScreenUnread, tmuxErrorText(err))
	}
	screen := string(out)
	if ClaudeTrustPromptOpen(screen) {
		return ErrClaudeTrustPrompt
	}
	if _, open := DetectClaudeAccountDialog(screen); open || (!answersMenu && ClaudeMenuOpen(screen)) {
		return ErrClaudeMenu
	}
	return nil
}

// How often the guard reads a screen that it can't read at first, and how long it
// waits in between. Text without its Enter stays in the input box, so more is
// tried for it.
const (
	claudeScreenReads          = 2
	claudeScreenReadsAfterText = 5
	claudeScreenReadWait       = 150 * time.Millisecond
)

// readClaudeScreen reads the visible screen of target for the guard. A pane that
// is gone isn't read again. More than claudeScreenReads are only made while they
// fail fast: one that hangs takes tmuxPollTimeout.
func (s *Session) readClaudeScreen(target string, typed bool) ([]byte, error) {
	started := time.Now()
	for read := 1; ; read++ {
		out, err := s.runBoundedOutput("capture-pane", "-t", target, "-p")
		again := read < claudeScreenReads ||
			(typed && read < claudeScreenReadsAfterText && time.Since(started) < tmuxPollTimeout)
		if err == nil || captureGoneFromErr(err) || !again {
			return out, err
		}
		time.Sleep(claudeScreenReadWait)
	}
}

// ErrClaudeScreenUnread refuses a send because Claude's screen can't be read. As
// ErrAgentPaneUnconfirmed, which it wraps, it says that this send typed nothing.
var ErrClaudeScreenUnread = fmt.Errorf("%w: its screen could not be read", ErrAgentPaneUnconfirmed)

// ErrClaudeScreenUnreadAfterText is for a send whose text was typed before
// Claude's screen could no longer be read. The text is there, so the send must
// not be reported as safe to repeat.
var ErrClaudeScreenUnreadAfterText = errors.New("the session's screen could not be read while the message was being sent: Enter was not pressed, and the text may be in the session")

// StoppedAtUnconfirmedPane reports whether err is about a send that stopped
// because the session's Claude pane could not be confirmed, or its screen could
// not be read, before or after its text.
func StoppedAtUnconfirmedPane(err error) bool {
	return errors.Is(err, ErrAgentPaneUnconfirmed) || errors.Is(err, ErrClaudeScreenUnreadAfterText)
}

// afterText is refuseAtClaudeDialog's error for a send that had already begun
// to type.
func afterText(refused error) error {
	switch {
	case errors.Is(refused, ErrClaudeTrustPrompt):
		return ErrClaudeTrustPromptAfterText
	case errors.Is(refused, ErrClaudeMenu):
		return ErrClaudeMenuAfterText
	case errors.Is(refused, ErrCaptureGone):
		return fmt.Errorf("%w: %w", ErrClaudeScreenUnreadAfterText, ErrCaptureGone)
	case refused != nil:
		return ErrClaudeScreenUnreadAfterText
	}
	return nil
}
