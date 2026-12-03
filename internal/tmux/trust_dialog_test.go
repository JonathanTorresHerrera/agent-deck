package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Real pane captures, 2026-09-29 (WO-DECK-WORKTREE-TRUST-01, agent-deck-mcp
// test/prompts.test.ts), trimmed.
const claudeTrustCapture = ` Accessing workspace:
 D:\Dev_Projects\agent-deck-mcp\.worktrees\wo-deck-worktree-trust-01
 Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from your team). If not,
 take a moment to review what's in this folder first.
 Claude Code'll be able to read, edit, and execute files here.
 Security guide
 ❯ No, exit
   Yes, I trust this folder
 Enter to confirm · Esc to cancel`

const codexTrustCapture = `  Folder access
  /mnt/d/Dev_Projects/agent-deck-mcp/.worktrees/trust-probe-win
  Trust this folder? Codex can read, edit, and run files here, subject to your permission settings.
› 1. Trust and continue
  2. Back to Agent Command Center
  enter continue · esc back`

func TestDetectTrustDialog_Claude(t *testing.T) {
	d, ok := DetectTrustDialog(claudeTrustCapture)
	if !ok {
		t.Fatal("Claude trust dialog not detected")
	}
	want := TrustDialog{Tool: "claude", Path: `D:\Dev_Projects\agent-deck-mcp\.worktrees\wo-deck-worktree-trust-01`, AcceptLabel: "Yes, I trust this folder"}
	if d != want {
		t.Fatalf("got %+v\nwant %+v", d, want)
	}
	if d.CursorOnAccept {
		t.Fatal("Claude's cursor starts on No, exit")
	}
}

func TestDetectTrustDialog_ClaudeCursorMovedToYes(t *testing.T) {
	moved := " Accessing workspace:\n /home/u/p\n Quick safety check: Is this a project you created or one you trust?\n   No, exit\n ❯ Yes, I trust this folder\n Enter to confirm · Esc to cancel"
	d, ok := DetectTrustDialog(moved)
	if !ok || !d.CursorOnAccept || d.Path != "/home/u/p" {
		t.Fatalf("got %+v ok=%v", d, ok)
	}
}

func TestDetectTrustDialog_CorpusClaudeCapture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "status_corpus", "claude-local-tets_8d1c8e35.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := DetectTrustDialog(string(data)); !ok || d.Tool != "claude" || d.CursorOnAccept {
		t.Fatalf("corpus trust frame: %+v ok=%v", d, ok)
	}
}

// Captures of real panes: both Claude trust prompts are open, and the Codex one
// is not Claude's.
//
// Three frames of the pane corpus show Claude's trust prompt waiting for an
// answer: claude-local-tets_8d1c8e35, claude-local-fork-eval_de8f6582 and
// claude-local-fork-submodule_cd203d56 (rows 14-17 of each). The corpus masks
// ordinary words, and "No, exit" reads "xx, xxxx" in all three, so as stored
// none of them is a prompt the detector can recognise. The tets frame is
// unmasked here and counted as the prompt. The other two stay masked, and they
// are expected not to match only because of that. No other frame may be taken
// for a prompt.
func TestClaudeTrustPromptOpen_RealCaptures(t *testing.T) {
	for name, screen := range map[string]string{"first capture": claudeTrustCapture, "audit capture": auditTrustFolderPane} {
		if !ClaudeTrustPromptOpen(screen) {
			t.Errorf("%s: the waiting trust prompt was not recognised", name)
		}
	}
	if ClaudeTrustPromptOpen(codexTrustCapture) {
		t.Error("Codex's trust prompt was taken for Claude's")
	}
	files, err := filepath.Glob(filepath.Join("testdata", "status_corpus", "*.txt"))
	if err != nil || len(files) < 100 {
		t.Fatalf("found %d corpus frames, err %v", len(files), err)
	}
	prompts := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		screen := string(data)
		isPrompt := strings.Contains(file, "claude-local-tets_8d1c8e35")
		if isPrompt {
			prompts++
			// The corpus masks ordinary words, "No, exit" among them.
			screen = strings.Replace(screen, "❯ xx, xxxx", "❯ No, exit", 1)
		}
		if got := ClaudeTrustPromptOpen(screen); got != isPrompt {
			why := ""
			if strings.Contains(file, "claude-local-fork-eval_de8f6582") || strings.Contains(file, "claude-local-fork-submodule_cd203d56") {
				why = ` (this frame is Claude's trust prompt with "No, exit" masked; if it is no longer masked, count it as a prompt)`
			}
			t.Errorf("%s: ClaudeTrustPromptOpen = %v, want %v%s", filepath.Base(file), got, isPrompt, why)
		}
	}
	if prompts != 1 {
		t.Errorf("checked %d corpus frames of the prompt, want 1: was its file renamed?", prompts)
	}
}

// The prompt is open only if its key hint, or what Claude shows instead, is the
// last text on screen. When Claude drops a key or ignores text, a message covers
// the hint's last row, and it is cut off if the pane is too narrow. Those
// layouts come from Claude's code (2.1.331), not from real captures.
func TestClaudeTrustPromptOpen_LastText(t *testing.T) {
	const (
		options = " > No, exit\n   Yes, I trust this folder\n\n"
		hint    = " Enter to confirm · Esc to cancel\n"
		again   = " Not answered yet · wait a second, then press again\n"
		arrow   = " Not answered yet · ↓ after a second\n"
	)
	border := strings.Repeat("─", 40)
	for name, tc := range map[string]struct {
		screen string
		open   bool
	}{
		"hint":                          {options + hint, true},
		"exit key pressed once":         {options + " Press Ctrl-C again to exit\n", true},
		"message, press again":          {options + again, true},
		"message, arrow first":          {options + arrow, true},
		"message cut off at 40 columns": {options + " Not answered yet · wait a second, then…\n", true},
		"hint's last row covered at 24 columns": {" > No, exit\n   Yes, I trust this\n   folder\n\n" +
			" Enter to confirm · Esc\n Not answered yet · ↓ a…\n", true},

		"nothing":                            {options, false},
		"message quoted above an input box":  {options + again + border + "\n❯ \n" + border + "\n", false},
		"message, then a shell prompt":       {options + arrow + "user@host:~$ \n", false},
		"message, then more text":            {options + arrow + " Goodbye!\n", false},
		"message on a question further down": {options + hint + "\n Another question that Claude asks\n\n" + again, false},
		"message on another dialog":          {" Another question that Claude asks\n\n" + again, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ClaudeTrustPromptOpen(tc.screen); got != tc.open {
				t.Errorf("ClaudeTrustPromptOpen = %v, want %v", got, tc.open)
			}
		})
	}
}

func TestDetectTrustDialog_Codex(t *testing.T) {
	d, ok := DetectTrustDialog(codexTrustCapture)
	if !ok {
		t.Fatal("Codex trust dialog not detected")
	}
	want := TrustDialog{Tool: "codex", Path: "/mnt/d/Dev_Projects/agent-deck-mcp/.worktrees/trust-probe-win", AcceptLabel: "Trust and continue", CursorOnAccept: true}
	if d != want {
		t.Fatalf("got %+v\nwant %+v", d, want)
	}
}

func TestDetectTrustDialog_NotADialog(t *testing.T) {
	cases := map[string]string{
		"idle codex splash":               readCodexLaunchFixture(t, "splash-idle.txt"),
		"prose quoting the option only":   "• Pick Yes, I trust this folder when Claude asks.\n› Ask Codex to do anything\n",
		"prose quoting the question only": "• Codex will ask: Trust this folder? Answer it.\n› Ask Codex to do anything\n",
		"empty":                           "",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if d, ok := DetectTrustDialog(content); ok {
				t.Fatalf("detected %+v", d)
			}
		})
	}
}
