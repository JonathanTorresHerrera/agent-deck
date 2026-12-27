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
// "Exit Claude Code" is selected first, so any Enter ends the session. Once a
// person has chosen to copy, Claude asks a second question:
//
//	Copy this session to someone@example.com?
//	Continuing this conversation in a new account shares its history, …
//	  Continue
//	> Go Back
//	enter to confirm · esc to cancel
//
// "Go Back" is selected first and leads back to the dialog, so there two Enters
// end the session. Where the conversation goes is a person's choice, so nothing
// here may answer either of them.
type ClaudeAccountDialog struct {
	// CopyQuestion says that the second question is on screen. It is up only
	// because somebody is answering the dialog. Its logins are not read.
	CopyQuestion bool
	// CopyTitled says that the second question is there with its title or its
	// whole text, or that all there is above its options is the end of its text,
	// because the pane is too low for more. Another menu can have the same two
	// options. Keys are kept away from that one too, but it says nothing about the
	// conversation.
	CopyTitled bool
	// LoggedInAs is the login the dialog names, and CopyTo the one in its last
	// option. Both are in lower case and without spaces. They are for comparing
	// only: a login never goes into a message, a log or a record. LoggedInAs is
	// "" if the top of the dialog, from its title to that login, isn't on
	// screen. Without it, the options are enough to keep keys away, but not to
	// act on what the dialog says.
	LoggedInAs, CopyTo string
	// Ruled says that Claude's own line is right above the title: a row of "▔"
	// that starts in the pane's first column. A dialog that is only quoted in a
	// reply is indented, so it has no such line. Whoever stops a session because
	// of the dialog needs it. Keys are kept away without it.
	Ruled bool
	// Selected is the marked option, 1 to 3 from the top, or 1 to 2 in the
	// second question.
	Selected int
}

// maxAccountDialogTail bounds the work on a capture with the pane's history.
const maxAccountDialogTail = 16 * 1024

const (
	claudeAccountTitle = "thissessionbelongstoanotheraccount"
	claudeAccountExit  = "exitclaudecode" // the first option

	// The second question's title up to the login, and the text below it.
	claudeCopyTitle = "copythissessionto"
	claudeCopyText  = "continuingthisconversationinanewaccountsharesitshistory,includingthefilesthatclauderead,withthataccount."

	// The key hint has other forms. After Ctrl+C or a key that Claude dropped, a
	// message covers it, as at the folder-trust prompt (claudeTrustCovered), and
	// a narrow pane cuts it off with "…".
	claudeAccountHint = `(?:entertoconfirm·escto(?:exit|cancel)|press.{1,16}againtoexit|(?i:` + claudeTrustCovered + `)|(?:enter|press).{0,20}…)$`
)

// The dialog as squeezeScreen returns it, so that no wrapping, blank row or
// capital can hide it: what is above the first option, the marker on that
// option, and the rest up to the end of the screen. The "$" tells an open
// dialog from a quoted one, which has the input box, a status line or a shell
// prompt below it. The second question is known by its two options alone: they
// are enough to keep keys away, and its title can be off screen.
var (
	claudeAccountTopRE    = regexp.MustCompile(`^` + claudeAccountTitle + `startedas.+?loggedinas(.+?)[❯>]?(?:\d[.)])?$`)
	claudeAccountMarkerRE = regexp.MustCompile(`[❯>](?:\d[.)])?$`)
	claudeAccountRestRE   = regexp.MustCompile(`^` + claudeAccountExit +
		`([❯>]?)(?:\d[.)])?changelogin` +
		`([❯>]?)(?:\d[.)])?copyto(.+?)andcontinue` + claudeAccountHint)
	claudeCopyQuestionRE = regexp.MustCompile(`^(.*?)([❯>]?)(?:\d[.)])?continue([❯>]?)(?:\d[.)])?goback` + claudeAccountHint)

	// claudeAccountRuleRE is the line above the dialog, on the unsqueezed screen.
	claudeAccountRuleRE = regexp.MustCompile(`^▔+\s*$`)
)

// DetectClaudeAccountDialog reads the dialog, or its second question, from a
// screen that ends in it, with one of its options marked. All its options must
// be on screen, but not what is above them: a low pane doesn't show it.
func DetectClaudeAccountDialog(screen string) (ClaudeAccountDialog, bool) {
	if len(screen) > maxAccountDialogTail {
		screen = screen[len(screen)-maxAccountDialogTail:]
	}
	text := squeezeScreen(screen)
	if question := claudeCopyQuestionRE.FindStringSubmatch(text); question != nil {
		above, first, second := question[1], question[2] != "", question[3] != ""
		if first == second {
			return ClaudeAccountDialog{}, false
		}
		d := ClaudeAccountDialog{CopyQuestion: true, Selected: 1,
			CopyTitled: strings.Contains(above, claudeCopyTitle) || strings.HasSuffix(above, claudeCopyText) || strings.HasSuffix(claudeCopyText, above)}
		if second {
			d.Selected = 2
		}
		return d, true
	}
	options := strings.LastIndex(text, claudeAccountExit)
	if options < 0 {
		return ClaudeAccountDialog{}, false
	}
	above := text[:options]
	rest := claudeAccountRestRE.FindStringSubmatch(text[options:])
	if rest == nil {
		return ClaudeAccountDialog{}, false
	}
	d := ClaudeAccountDialog{CopyTo: rest[3]}
	for i, marked := range []bool{claudeAccountMarkerRE.MatchString(above), rest[1] != "", rest[2] != ""} {
		if !marked {
			continue
		}
		if d.Selected != 0 {
			return ClaudeAccountDialog{}, false
		}
		d.Selected = i + 1
	}
	if d.Selected == 0 {
		return ClaudeAccountDialog{}, false
	}
	// A title above another first option belongs to a dialog quoted before
	// this one.
	if title := strings.LastIndex(above, claudeAccountTitle); title > strings.LastIndex(above, claudeAccountExit) {
		if top := claudeAccountTopRE.FindStringSubmatch(above[title:]); top != nil {
			d.LoggedInAs, d.Ruled = top[1], claudeAccountRuled(screen)
		}
	}
	return d, true
}

// claudeAccountRuled reports whether Claude's line is right above the last title
// on screen. A blank row between them doesn't matter.
func claudeAccountRuled(screen string) bool {
	rows := strings.Split(StripANSI(screen), "\n")
	line := lastRow(rows, claudeAccountRuleRE)
	return line >= 0 && strings.LastIndex(squeezeScreen(strings.Join(rows[line+1:], "\n")), claudeAccountTitle) == 0
}

// squeezeScreen is a screen's text in lower case with all whitespace removed.
// Claude writes some of its key hints with a capital and some without, and a
// narrow pane wraps them.
func squeezeScreen(screen string) string {
	return strings.ToLower(strings.Join(strings.Fields(StripANSI(screen)), ""))
}
