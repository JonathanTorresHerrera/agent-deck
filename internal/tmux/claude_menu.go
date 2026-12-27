package tmux

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// ErrClaudeMenu refuses a send while one of Claude's menus is on screen: a
// permission prompt, a question or a plan prompt. The option that is selected
// first says yes, so Enter would accept it, and a digit picks an option without
// Enter.
var ErrClaudeMenu = errors.New("a Claude menu is open in the session: a person has to answer it, and nothing was sent")

// ErrClaudeMenuAfterText is for a menu that came up after a send started
// typing. The text may have been typed, so the send must not be reported as
// safe to repeat.
var ErrClaudeMenuAfterText = errors.New("a Claude menu came up in the session while the message was being sent: Enter was not pressed, the text may be in the session, and a person has to answer the menu")

// StoppedAtClaudeMenu reports whether err is about a send that one of Claude's
// menus stopped, before or after its text.
func StoppedAtClaudeMenu(err error) bool {
	return errors.Is(err, ErrClaudeMenu) || errors.Is(err, ErrClaudeMenuAfterText)
}

var (
	claudeMarkedRowRe = regexp.MustCompile(`^[\s│]*(?:❯|>(?:[\s\x{a0}]|$))`)
	claudeOptionRowRe = regexp.MustCompile(`^[\s│]*\d+\.[\s\x{a0}]`)
	claudeShellRowRe  = regexp.MustCompile(`^[\s│]*!(?:[\s\x{a0}]|$)`)
	claudeRuleRowRe   = regexp.MustCompile(`^\s*[╭╰├]?[─━]{3}`)
	claudeMenuHintRe  = claudeMenuHint("enter to select", "enter to confirm", "no, and tell claude what to do differently")
)

// claudeMenuHint matches texts that the rows under the options hold only in a
// menu. A hint starts a row, or follows a "·" in it, and can have "Press" before
// it. Without that, "each data center to select" would hold one. It also ends
// where its last word does: "Enter to selectAll()" is none. A narrow pane wraps
// a hint anywhere, also inside a word, but never leaves a blank row in it.
func claudeMenuHint(texts ...string) *regexp.Regexp {
	const blank = `[ \t\x{a0}│]*`
	const gap = blank + `(?:\n` + blank + `)?`
	hints := make([]string, len(texts))
	for i, text := range texts {
		letters := strings.Split(strings.ReplaceAll(text, " ", ""), "")
		hints[i] = strings.Join(letters, gap)
	}
	return regexp.MustCompile(`(?im)(?:^|·)` + blank + `(?:press` + gap + `)?(?:` + strings.Join(hints, "|") + `)(?:[^\pL\pN_]|$)`)
}

// ClaudeMenuOpen reports whether screen ends in one of Claude's menus, and not
// in the input box. Both mark a row with "❯" or ">". The box has a line right
// above that row and one below the text, so what is in the box is never taken
// for a menu. A menu has another option in the rows right above the marked row,
// or an option or a key hint below it. The account dialog is a menu too (see
// ClaudeAccountDialog).
//
// It is stricter than hasOpenInteractiveMenu, which only labels a session: that
// one also matches a reply that asks "Would you like me to push?", and a
// message must still get through there.
func ClaudeMenuOpen(screen string) bool {
	if _, open := DetectClaudeAccountDialog(screen); open {
		return true
	}
	rows := strings.Split(StripANSI(screen), "\n")
	marked := lastRow(rows, claudeMarkedRowRe)
	if marked < 0 {
		return false
	}
	below := rows[marked+1:]
	// In shell mode, for a command like "!ls", the box marks its row with "!".
	// A menu replaces the box, so a box below the last marked row means no menu.
	for i := 1; i < len(below); i++ {
		if claudeShellRowRe.MatchString(below[i]) && claudeRuleRowRe.MatchString(below[i-1]) && slices.ContainsFunc(below[i+1:], claudeRuleRowRe.MatchString) {
			return false
		}
	}
	// The marked row can also be a later line of the message, one that starts
	// with ">", so the box is looked for from its top line.
	top := lastRow(rows[:marked], claudeRuleRowRe)
	if top >= 0 && claudeMarkedRowRe.MatchString(rows[top+1]) && slices.ContainsFunc(below, claudeRuleRowRe.MatchString) {
		return false
	}
	// An option can take more than one row.
	for i := marked - 1; i > top && strings.Trim(rows[i], " │") != ""; i-- {
		if claudeOptionRowRe.MatchString(rows[i]) {
			return true
		}
	}
	return slices.ContainsFunc(below, claudeOptionRowRe.MatchString) || claudeMenuHintRe.MatchString(strings.Join(below, "\n"))
}

// lastRow returns the index of the last row that re matches, or -1.
func lastRow(rows []string, re *regexp.Regexp) int {
	for i := len(rows) - 1; i >= 0; i-- {
		if re.MatchString(rows[i]) {
			return i
		}
	}
	return -1
}
