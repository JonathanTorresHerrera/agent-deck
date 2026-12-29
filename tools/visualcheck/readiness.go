package main

import (
	"fmt"
	"strings"
)

// forkSettled reports whether the screen shows the fork as it stays. Two parts
// of it can lag behind the preview's status:
//   - The fork's row in the list, which is the selected one, and the counts of
//     its group come from a copy of the statuses that is refreshed every few
//     seconds.
//   - The preview reads the fork's name from the running client. If it looks
//     before the client is up, it says "auto petname … after restart" and looks
//     again only 30 seconds later.
func forkSettled(pane string, width int) bool {
	if !strings.Contains(pane, "claude-waiting (fork)  ◐ waiting") ||
		!strings.Contains(pane, "▶└─ ◐ claude-wait") {
		return false
	}
	if width == 80 {
		// The 24-line preview has the name row but no client-output section.
		if !strings.Contains(pane, "Status:  clean") {
			return false
		}
	} else if !strings.Contains(pane, "Claude Code synthetic fixture") ||
		strings.Contains(pane, "Starting Claude session...") {
		return false
	}
	// Client output can arrive while the remote-name probe is still empty.
	// Keep waiting within the caller's existing deadline for the exact row
	// required by the golden, rather than capturing its auto-petname fallback.
	for _, line := range strings.Split(pane, "\n") {
		_, preview, ok := strings.Cut(line, "│")
		if ok && strings.TrimSpace(preview) == "Name:    claude-waiting (fork)" {
			return true
		}
	}
	return false
}

func groupViewCursorDiagnostic(pane string, captured bool) string {
	if !captured {
		return "scoped_capture=unavailable"
	}
	return fmt.Sprintf("scoped_capture=ok scoped_header=%t beta_present=%t alpha_preview=%t",
		strings.Contains(pane, "Agent Deck [alpha]"),
		strings.Contains(pane, "beta"),
		strings.Contains(pane, "📁 alpha"))
}
