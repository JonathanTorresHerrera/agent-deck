package tmux

import (
	"regexp"
	"strings"
)

// ClaudeAccountDialog is what Claude shows instead of its input box when it
// resumes a conversation that another login started:
//
//	This session belongs to another account
//	Started as    another account
//	Logged in as  someone@example.com
//	> Exit Claude Code
//	  Change login
//	  Copy to someone@example.com and continue
//	enter to confirm · esc to exit
//
// "Exit Claude Code" is selected first, so any Enter ends the session. Where
// the conversation goes is a person's choice, so nothing here may answer it.
type ClaudeAccountDialog struct {
	// LoggedInAs is the login the dialog names, and CopyTo the one in its last
	// option. Both are in lower case and without spaces. They are for comparing
	// only: a login never goes into a message, a log or a record.
	LoggedInAs, CopyTo string
	// Selected is the marked option, 1 to 3 from the top.
	Selected int
}

// maxAccountDialogTail bounds the work on a capture with the pane's history.
const maxAccountDialogTail = 16 * 1024

const claudeAccountTitle = "thissessionbelongstoanotheraccount"

// The dialog from its title to the end of the screen, as squeezeScreen returns
// it, so that no wrapping, blank row or capital can hide it. The "$" tells an
// open dialog from a quoted one, which has the input box, a status line or a
// shell prompt below it. After Ctrl+C, a message covers the key hint.
var claudeAccountDialogRE = regexp.MustCompile(`^` + claudeAccountTitle + `startedas.+?loggedinas(.+?)` +
	`([❯>]?)(?:\d[.)])?exitclaudecode` +
	`([❯>]?)(?:\d[.)])?changelogin` +
	`([❯>]?)(?:\d[.)])?copyto(.+?)andcontinue` +
	`(?:entertoconfirm·esctoexit|press.{1,16}againtoexit)$`)

// DetectClaudeAccountDialog reads the dialog from a screen that ends in it,
// with one of its options marked.
func DetectClaudeAccountDialog(screen string) (ClaudeAccountDialog, bool) {
	if len(screen) > maxAccountDialogTail {
		screen = screen[len(screen)-maxAccountDialogTail:]
	}
	text := squeezeScreen(screen)
	title := strings.LastIndex(text, claudeAccountTitle)
	if title < 0 {
		return ClaudeAccountDialog{}, false
	}
	m := claudeAccountDialogRE.FindStringSubmatch(text[title:])
	if m == nil {
		return ClaudeAccountDialog{}, false
	}
	d := ClaudeAccountDialog{LoggedInAs: m[1], CopyTo: m[5]}
	for i, marker := range m[2:5] {
		if marker == "" {
			continue
		}
		if d.Selected != 0 {
			return ClaudeAccountDialog{}, false
		}
		d.Selected = i + 1
	}
	return d, d.Selected != 0
}

// squeezeScreen is a screen's text in lower case with all whitespace removed.
// Claude writes some of its key hints with a capital and some without, and a
// narrow pane wraps them.
func squeezeScreen(screen string) string {
	return strings.ToLower(strings.Join(strings.Fields(StripANSI(screen)), ""))
}
