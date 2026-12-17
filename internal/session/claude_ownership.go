package session

import (
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ClaudeOwnershipDialog recognizes a live menu, never a bare mention in history.
// This is advisory only. The account and the choice to copy belong to the user.
func ClaudeOwnershipDialog(raw string) bool {
	_, choice := ownershipChoice(raw)
	return choice != 0
}

func ownershipChoice(raw string) (string, int) {
	const title = "This session belongs to another account"
	// A preview may include the entire pane history. Bound work before stripping ANSI.
	const maxTail = 16 * 1024
	if len(raw) > maxTail {
		raw = raw[len(raw)-maxTail:]
	}
	if !strings.Contains(raw, "another account") {
		return "", 0
	}
	lines := strings.Split(strings.TrimSpace(tmux.StripANSI(raw)), "\n")
	if len(lines) > 18 {
		lines = lines[len(lines)-18:]
	}
	var rows []string
	for _, line := range lines {
		if text := strings.TrimSpace(line); text != "" {
			rows = append(rows, text)
		}
	}
	if len(rows) < 7 {
		return "", 0
	}
	rows = rows[len(rows)-7:]
	if rows[0] != title || !strings.HasPrefix(rows[1], "Started as ") || !strings.HasPrefix(rows[2], "Logged in as ") || rows[6] != "Enter to confirm · Esc to exit" {
		return "", 0
	}
	selected := 0
	for i := 3; i <= 5; i++ {
		if strings.HasPrefix(rows[i], "> ") || strings.HasPrefix(rows[i], "❯ ") {
			if selected != 0 {
				return "", 0
			}
			selected = i - 2
			_, rows[i], _ = strings.Cut(rows[i], " ")
			rows[i] = strings.TrimSpace(rows[i])
		}
	}
	login := strings.TrimSpace(strings.TrimPrefix(rows[2], "Logged in as "))
	if selected == 0 || login == "" || rows[3] != "Exit Claude Code" || rows[4] != "Change login" || rows[5] != "Copy to "+login+" and continue" {
		return "", 0
	}
	return login, selected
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
