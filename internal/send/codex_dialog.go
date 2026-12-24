package send

import (
	"regexp"
	"strings"
)

// Codex modal detection (WO-DECK-CODEX-DELIVERY-01).
//
// A Codex modal owns the keyboard: typed text answers it and the submitting
// Enter picks its highlighted option. The startup update prompt is the
// dangerous one: its default is "› 1. Update now (runs `npm install -g
// @openai/codex`)", and because it uses the composer's own "›" glyph the
// generic Codex prompt detector reads it as a ready composer. So every Codex
// send checks for a modal immediately before typing and types nothing while
// one is up.

// Codex modal kinds.
const (
	CodexDialogUpdatePrompt = "codex_update_prompt"
	CodexDialogApproval     = "codex_approval_prompt"
	CodexDialogTrust        = "trust_prompt"
	CodexDialogMenu         = "dialog"
)

// CodexDialog is one Codex modal found on the pane. It carries only Codex's
// own UI text, never operator or agent content.
type CodexDialog struct {
	Kind string
	// Line is the Codex UI line that identified the modal.
	Line string
	// From and To are the versions an update prompt offers.
	From, To string
}

var (
	codexUpdateAvailableRE = regexp.MustCompile(`Update available\s*[·•-]\s*v?([0-9][0-9A-Za-z.+-]*)\s*(?:→|->)\s*v?([0-9][0-9A-Za-z.+-]*)`)
	// A highlighted numbered option: "› 1. Update now", "❯ 2) Skip".
	codexSelectedOptionRE = regexp.MustCompile(`^\s*[›❯>]\s*\d+[.)]\s+\S`)
	// An unhighlighted numbered option under it: "  2. Skip".
	codexOtherOptionRE = regexp.MustCompile(`^\s{2,}\d+[.)]\s+\S`)
)

var codexTrustMarkers = []string{
	"do you trust the contents of this directory",
	"do you trust this folder",
	"trust this folder?",
	"allow codex to work in this folder",
}

var codexMenuFooters = []string{
	"press enter to confirm or esc to go back",
	"enter continue · esc skip",
	"enter to continue · esc to skip",
	// A question that takes a typed answer. Its answer row looks like the input
	// box, so a message would be submitted as the answer.
	"enter to submit answer",
	"enter to submit all",
	"enter to submit |",
}

// codexSubmitHintRE is the footer of an MCP server's question when "enter to
// submit" is the last hint that fits on its row. Codex then leaves out the "|".
var codexSubmitHintRE = regexp.MustCompile(`enter to submit \S+(?: / \S+)? (?:to cancel|to decline|change field)`)

// codexKeyHintRE matches the last row of a Codex screen that takes the keys
// itself: the hooks screen, where "t" trusts a hook, a list where Enter picks
// the highlighted entry, a settings popup. The input box has other hints there.
var codexKeyHintRE = regexp.MustCompile(`^\s*(?:t trust(?: all)? ·|space(?:/\S+)? toggle ·|managed \(always on\) ·|enter details ·|enter submit\s|\? help ·)|(?:^\s*|· )esc (?:back|close|cancel|clear)(?:\s|$)`)

// codexComposerHints are last rows that name such a key too, while the input box
// still holds the text: the file list under an "@", and a message that Codex
// submits itself once it has started.
var codexComposerHints = []string{" insert ·", "waiting for startup"}

func codexTailLines(content string, n int) []string {
	lines := strings.Split(content, "\n")
	var tail []string
	for i := len(lines) - 1; i >= 0 && len(tail) < n; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			tail = append(tail, strings.TrimRight(lines[i], " \t"))
		}
	}
	for i, j := 0, len(tail)-1; i < j; i, j = i+1, j-1 {
		tail[i], tail[j] = tail[j], tail[i]
	}
	return tail
}

// DetectCodexDialog reports a Codex modal in the bottom of a pane capture
// with ANSI stripped. It errs toward reporting a modal: a false positive
// only makes a send wait or refuse with nothing typed.
func DetectCodexDialog(content string) (CodexDialog, bool) {
	tail := codexTailLines(content, 20)
	// A narrow pane wraps these texts, so they are looked for without the line breaks.
	text := strings.Join(strings.Fields(strings.Join(tail, " ")), " ")
	joined := strings.ToLower(text)

	if m := codexUpdateAvailableRE.FindStringSubmatch(text); m != nil {
		if strings.Contains(joined, "update now") || strings.Contains(joined, "skip until next version") || strings.Contains(joined, "esc skip") {
			return CodexDialog{Kind: CodexDialogUpdatePrompt, Line: m[0], From: m[1], To: m[2]}, true
		}
	}
	for _, marker := range codexTrustMarkers {
		if strings.Contains(joined, marker) {
			return CodexDialog{Kind: CodexDialogTrust, Line: marker}, true
		}
	}
	if prompt := detectCodexApprovalPrompt(strings.Join(tail, "\n")); prompt != nil {
		return CodexDialog{Kind: CodexDialogApproval, Line: "approval options"}, true
	}
	selected := -1
	for i, line := range tail {
		if codexSelectedOptionRE.MatchString(line) {
			selected = i
		}
	}
	if selected >= 0 {
		for i := max(0, selected-6); i < min(len(tail), selected+7); i++ {
			if i != selected && codexOtherOptionRE.MatchString(tail[i]) {
				return CodexDialog{Kind: CodexDialogMenu, Line: "numbered selection menu"}, true
			}
		}
	}
	for _, footer := range codexMenuFooters {
		if strings.Contains(joined, footer) {
			return CodexDialog{Kind: CodexDialogMenu, Line: footer}, true
		}
	}
	if hint := codexSubmitHintRE.FindString(joined); hint != "" {
		return CodexDialog{Kind: CodexDialogMenu, Line: hint}, true
	}
	if len(tail) > 0 {
		last := strings.ToLower(tail[len(tail)-1])
		ownKeys := codexKeyHintRE.MatchString(last)
		for _, hint := range codexComposerHints {
			ownKeys = ownKeys && !strings.Contains(last, hint)
		}
		if ownKeys {
			return CodexDialog{Kind: CodexDialogMenu, Line: strings.TrimSpace(last)}, true
		}
	}
	return CodexDialog{}, false
}

// CodexDialogOverMessage reports a Codex modal on a pane that message was just
// typed into, before Enter. content has its ANSI stripped.
//
// DetectCodexDialog can't be asked directly there. The input box now holds the
// message, and a numbered list ("› 1. fix it", "  2. test it") or a quoted
// trust question reads as a modal, which would leave a good message unsent. So
// the rows that are part of the message are masked first. They are compared
// without whitespace, because the input box wraps and indents them. A masked
// row still counts as a row, so the detector looks no further up the screen
// than it did before the text was typed.
func CodexDialogOverMessage(content, message string) (CodexDialog, bool) {
	typed := strings.Join(strings.Fields(message), "")
	rows := strings.Split(content, "\n")
	for i, row := range rows {
		own := strings.Join(strings.Fields(strings.TrimPrefix(row, codexPromptGlyph)), "")
		if own != "" && strings.Contains(typed, own) {
			rows[i] = "(message)"
		}
	}
	return DetectCodexDialog(strings.Join(rows, "\n"))
}

// IsCodexUpdatePrompt reports the startup update prompt only when every part
// of it is on screen: the "Update available · A → B" header, an option list
// that offers a skip, and Codex's own "esc skip" hint. Only then is Escape a
// known "Skip" and never "Update now".
func IsCodexUpdatePrompt(content string) (CodexDialog, bool) {
	dialog, ok := DetectCodexDialog(content)
	if !ok || dialog.Kind != CodexDialogUpdatePrompt {
		return CodexDialog{}, false
	}
	lower := strings.ToLower(strings.Join(codexTailLines(content, 20), "\n"))
	if !strings.Contains(lower, "esc skip") && !strings.Contains(lower, "esc to skip") {
		return CodexDialog{}, false
	}
	if !strings.Contains(lower, "skip") {
		return CodexDialog{}, false
	}
	return dialog, true
}
