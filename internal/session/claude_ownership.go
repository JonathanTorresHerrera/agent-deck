package session

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ClaudeOwnershipDialog recognizes a live menu, never a bare mention in history.
// This is advisory only. The account and the choice to copy belong to the user.
func ClaudeOwnershipDialog(raw string) bool {
	const title = "This session belongs to another account"
	// A preview may include the entire pane history. Bound work before stripping ANSI.
	const maxTail = 16 * 1024
	if len(raw) > maxTail {
		raw = raw[len(raw)-maxTail:]
	}
	if !strings.Contains(raw, "another account") {
		return false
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
		return false
	}
	rows = rows[len(rows)-7:]
	if rows[0] != title || !strings.HasPrefix(rows[1], "Started as ") || !strings.HasPrefix(rows[2], "Logged in as ") || rows[6] != "Enter to confirm · Esc to exit" {
		return false
	}
	selected := 0
	for i := 3; i <= 5; i++ {
		if strings.HasPrefix(rows[i], "> ") || strings.HasPrefix(rows[i], "❯ ") {
			selected++
			_, rows[i], _ = strings.Cut(rows[i], " ")
			rows[i] = strings.TrimSpace(rows[i])
		}
	}
	return selected == 1 && rows[3] == "Exit Claude Code" && rows[4] == "Change login" && strings.HasPrefix(rows[5], "Copy to ") && strings.HasSuffix(rows[5], " and continue")
}
