package session

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Tool calls share the assistant bullet, even before any result is drawn.
var claudeTerminalToolCall = regexp.MustCompile(`^⏺ (?:[[:alnum:]_.:-]+|Web Search|.+ \(MCP\))\(`)

// parseClaudeTerminalResponse is only used after transcript lookup fails.
// In a framed Claude composer everything below the input is status chrome.
// Restrict recovery to the latest marked reply and its indented continuation.
func parseClaudeTerminalResponse(content, tool string) (*ResponseOutput, error) {
	lines := strings.Split(strings.TrimRight(tmux.StripANSI(content), " \t\r\n"), "\n")
	top, bottom := send.ComposerBounds(lines)
	if top < 0 || bottom-top < 2 || len(lines)-bottom > 20 {
		return parseGenericOutput(content, tool)
	}
	prompt := strings.TrimSpace(lines[top+1])
	// A permission menu or other replacement input inside the frame is
	// not an assistant response. Never fall through to the task footer.
	missing := fmt.Errorf("no marked Claude response above composer")
	if prompt != "❯" && prompt != ">" {
		return nil, missing
	}
	for _, line := range lines[top+2 : bottom] {
		if strings.TrimSpace(line) != "" {
			return nil, missing
		}
	}
	end := top
	for i := top - 1; i >= 0 && top-i <= 500; i-- {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if tmux.IsClaudeCompletedTurnLine(trimmed) {
			if strings.TrimSpace(strings.Join(lines[i+1:end], "\n")) != "" {
				return nil, missing
			}
			end = i
			continue
		}
		if strings.HasPrefix(line, "⏺ ") {
			if claudeTerminalToolCall.MatchString(line) {
				return nil, missing
			}
			reply := strings.TrimSpace(strings.TrimPrefix(strings.Join(lines[i:end], "\n"), "⏺ "))
			if reply == "" {
				return nil, missing
			}
			return &ResponseOutput{Tool: tool, Role: "assistant", Content: reply}, nil
		}
		if !strings.HasPrefix(line, "  ") || strings.HasPrefix(trimmed, "⎿") || strings.HasPrefix(trimmed, "❯") || strings.HasPrefix(trimmed, ">") {
			break
		}
	}
	return nil, missing
}
