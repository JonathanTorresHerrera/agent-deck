package main

import (
	"fmt"
	"strings"
)

func forkPaneSettled(pane string, width int) bool {
	if !strings.Contains(pane, "claude-waiting (fork)  ◐ waiting") {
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
