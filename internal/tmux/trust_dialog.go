package tmux

import (
	"errors"
	"strings"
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

// ClaudeTrustPromptOpen reports whether screen shows Claude's folder-trust
// prompt waiting for an answer. Stub until the send guard lands: it never
// does, so nothing is refused.
func ClaudeTrustPromptOpen(screen string) bool {
	return false
}

// SetClaudeTrustGuard turns the send guard on for a Claude-compatible tool.
// Stub until the send guard lands: sends are not guarded.
func (s *Session) SetClaudeTrustGuard(on bool) {}
