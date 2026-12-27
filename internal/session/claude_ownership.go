package session

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ClaudeOwnershipDialog recognizes a live menu, the account dialog or its second
// question, never a bare mention in history.
// This is advisory only. The account and the choice to copy belong to the user.
func ClaudeOwnershipDialog(raw string) bool {
	_, open := tmux.DetectClaudeAccountDialog(raw)
	return open
}

// ownershipChoice returns the login the dialog names and its marked option, 1
// to 3 from the top, or 0 if the option to copy names another login, the
// dialog's top isn't on screen, or its second question is up.
func ownershipChoice(raw string) (string, int) {
	dialog, open := tmux.DetectClaudeAccountDialog(raw)
	if !open || dialog.CopyQuestion || dialog.CopyTo != dialog.LoggedInAs {
		return "", 0
	}
	return dialog.LoggedInAs, dialog.Selected
}

type ownershipPane interface {
	CapturePaneFresh() (string, error)
	MoveOwnershipDown() error
}

// HighlightClaudeCopy changes only the default selection. Never submit a choice
// or change a selection that was already moved off Exit.
func HighlightClaudeCopy(p ownershipPane) {
	raw, err := p.CapturePaneFresh()
	if err != nil {
		return
	}
	login, choice := ownershipChoice(raw)
	if choice != 1 || p.MoveOwnershipDown() != nil {
		return
	}
	// Wait briefly for the menu to repaint. A stale frame is not permission
	// to send another key, and a different account or menu ends the attempt.
	for range 4 {
		time.Sleep(25 * time.Millisecond)
		raw, err = p.CapturePaneFresh()
		if err != nil {
			return
		}
		current, selected := ownershipChoice(raw)
		if current != login || selected == 3 {
			return
		}
		if selected == 2 {
			_ = p.MoveOwnershipDown()
			return
		}
	}
}
