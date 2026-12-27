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

	// claudeMenuHints are what the rows under the options start with only in a
	// menu, as squeezeScreen returns it (see claudeMenuHintIn).
	claudeMenuHints = []string{
		"entertoselect",
		"entertoconfirm",
		"no,andtellclaudewhattododifferently",
	}
)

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
	return slices.ContainsFunc(below, claudeOptionRowRe.MatchString) || claudeMenuHintIn(below)
}

// claudeMenuHintIn reports whether one of claudeMenuHints is in rows. A hint
// starts a row, or follows a "·" in it, and can have "Press" before it. Without
// that, "each data center to select" would hold one. A narrow pane wraps a hint
// anywhere, so the rows below are added for as long as they go on with it.
func claudeMenuHintIn(rows []string) bool {
	texts := make([]string, len(rows))
	for i, row := range rows {
		texts[i] = strings.Trim(squeezeScreen(row), "│")
	}
	for i, row := range texts {
		parts := strings.Split(row, "·")
		for _, part := range parts[:len(parts)-1] {
			if startsClaudeMenuHint(part, nil) {
				return true
			}
		}
		if startsClaudeMenuHint(parts[len(parts)-1], texts[i+1:]) {
			return true
		}
	}
	return false
}

// startsClaudeMenuHint reports whether text starts with one of claudeMenuHints,
// or does with the rows below it.
func startsClaudeMenuHint(text string, below []string) bool {
	text = strings.TrimPrefix(text, "press")
	return slices.ContainsFunc(claudeMenuHints, func(hint string) bool {
		joined := text
		for _, row := range below {
			if joined == "" || row == "" || !strings.HasPrefix(hint, joined) {
				break
			}
			joined += row
		}
		return strings.HasPrefix(joined, hint)
	})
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
