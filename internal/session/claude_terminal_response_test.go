package session

import "testing"

func TestClaudeTerminalResponseExcludesTaskFooter(t *testing.T) {
	const border = "────────────"
	const footer = "\n" + border + "\nModel | project\n( ) background review 6m"
	for _, prompt := range []string{"❯", ">"} {
		pane := "❯ Previous\n⏺ Older\n❯ Question\n\x1b[32m⏺ Choose one\x1b[0m\n  or two\n\n✻ Worked for 5s · done\n" + border + " session ─\n" + prompt + footer
		got, err := parseClaudeTerminalResponse(pane, "claude")
		if err != nil || got.Content != "Choose one\n  or two" || got.Role != "assistant" {
			t.Fatalf("%q: %+v, %v", prompt, got, err)
		}
	}
	for _, body := range []string{"⏺ Older\n❯ New question", "⏺ Web Search(query)", "⏺ service - tool (MCP)(query)", "⏺ Read(file)", "⏺ Read(file)\n  ⎿ result", "❯ Question\n  ⏺ pasted", "unmarked", "⏺ Older\n" + border + "\n❯ draft"} {
		if got, err := parseClaudeTerminalResponse(body+"\n"+border+"\n❯"+footer, "claude"); err == nil || got != nil {
			t.Errorf("unexpected recovery for %q: %+v", body, got)
		}
	}
	if got, err := parseClaudeTerminalResponse("⏺ Older\n"+border+"\nAllow this action?\n1. Yes"+footer, "claude"); err == nil || got != nil {
		t.Errorf("returned menu: %+v", got)
	}
	if got, err := parseClaudeTerminalResponse("⏺ Older\n"+border+"\n❯ draft"+footer, "claude"); err == nil || got != nil {
		t.Errorf("returned draft: %+v", got)
	}
	got, err := parseClaudeTerminalResponse(">\nplain text", "claude")
	if err != nil || got.Content != "plain text" {
		t.Errorf("plain terminal: %+v %v", got, err)
	}
}
