package send

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Pane shapes captured from live Codex panes (v0.158-0.161); no operator or
// agent content.
const codexUpdateModalPane = `>_ OpenAI Codex (v0.161.0)

  Update available · 0.161.0 → 0.171.0
  Release notes: https://github.com/openai/codex/releases/latest

› 1. Update now (runs ` + "`npm install -g @openai/codex`" + `)
  2. Skip
  3. Skip until next version

  enter continue · esc skip
`

const codexIdleComposerPane = `>_ OpenAI Codex (v0.161.0)
     ~/scratch
  permissions: YOLO mode

• Done.

› Ask Codex to do anything

  gpt-5.5 high · ~/scratch
  ← for agents · ? for shortcuts
`

const codexBusyPane = `>_ OpenAI Codex (v0.161.0)

• Running the synthetic task.

• Working (12s • esc to interrupt)

› Ask Codex to do anything

  gpt-5.5 high · ~/scratch
`

const codexDraftListPane = `• Done.

› 1. fix the parser

  gpt-5.5 high · ~/scratch
  ← for agents · ? for shortcuts
`

const codexApprovalPane = `• Would you like to run the following command?

  $ synthetic-command --flag

› 1. Yes, proceed (y)
  2. Yes, and don't ask again for this command (a)
  3. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to go back
`

const codexTrustPane = `> You are running Codex in /tmp/scratch

  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection.

› 1. Yes, continue
  2. No, quit

  Press enter to continue
`

// codexUpdateSmallPane is Codex's own v0.179.0 snapshot of its update prompt in
// a pane of 28x12, where the versions and the footer wrap.
const codexUpdateSmallPane = `  Update available · 0.0.0
  → 9.9.9
  Release notes:
  https://github.com/opena
  i/codex/releases/latest
↑
› 3. Skip until next version

  enter continue · esc
  skip
`

// codexQuestionPane is Codex asking for a typed answer, in the shape of its own
// v0.179.0 screen snapshots. The answer's row looks like the input box, and
// there are no numbered options.
func codexQuestionPane(footer string) string {
	return "• Working (12s • esc to interrupt)\n\n" +
		"  Question 1/1 (1 unanswered)\n  Share details.\n\n  › Type your answer (optional)\n\n\n\n  " + footer + "\n"
}

// codexHooksPane is Codex's own v0.179.0 snapshot of its hooks screen, with a
// hook that waits for review. There "t" trusts every such hook.
func codexHooksPane(footer string) string {
	return "  Hooks\n  Lifecycle hooks from config and enabled plugins.\n\n  ⚠ 1 hook needs review before it can run.\n\n" +
		"  Event                 Installed   Active      Review\n\n› PreToolUse            1           0           1\n" +
		"  UserPromptSubmit      0           0           0\n↓\n\n  " + footer + "\n"
}

// codexDeniedPane is Codex's own v0.179.0 snapshot of the actions its automatic
// review refused. Enter approves the selected one.
const codexDeniedPane = `  Auto-review Denials
  Select a denied action to approve.

  Action                    Rationale
› curl -sS --data-binary @… Would send a
                            local source
                            file to an
                            external
                            endpoint.

  enter select · esc back
`

func TestDetectCodexDialog(t *testing.T) {
	cases := []struct {
		name string
		pane string
		kind string
	}{
		{"update prompt", codexUpdateModalPane, CodexDialogUpdatePrompt},
		{"approval", codexApprovalPane, CodexDialogApproval},
		{"trust", codexTrustPane, CodexDialogTrust},
		{"typed answer", codexQuestionPane("enter to submit answer | esc to interrupt"), CodexDialogMenu},
		{"last typed answer", codexQuestionPane("enter to submit all | ⌃p / ⌃n change question | esc to interrupt"), CodexDialogMenu},
		{"typed answer for an MCP server", codexQuestionPane("enter to submit | esc to cancel"), CodexDialogMenu},
		{"typed answer for an MCP server, wrapped footer", codexQuestionPane("enter to submit\n  esc to cancel"), CodexDialogMenu},
		{"typed answer for an MCP server, after an error", codexQuestionPane("Enter a value of at most 9. | enter to submit\n  ⌃p / ⌃n change field | f6 to decline | esc to cancel"), CodexDialogMenu},
		{"update prompt, 28x12", codexUpdateSmallPane, CodexDialogUpdatePrompt},
		{"hooks list", codexHooksPane("t trust all · enter review · esc close"), CodexDialogMenu},
		{"hooks list, cut off in a narrow pane", codexHooksPane("t trust all · enter review"), CodexDialogMenu},
		{"hook that waits for review", codexHooksPane("t trust · esc back"), CodexDialogMenu},
		{"trusted hook", codexHooksPane("space/enter toggle · esc back"), CodexDialogMenu},
		{"managed hook", codexHooksPane("Managed (always on) · esc back"), CodexDialogMenu},
		{"no hooks", codexHooksPane("esc back"), CodexDialogMenu},
		{"denied actions", codexDeniedPane, CodexDialogMenu},
		{"settings", "  Notifications\n\n› [x] Notify when a turn ends\n\n  left/right group · / search · enter toggle · esc clear search/close\n", CodexDialogMenu},
		{"question beside a running turn", "• Queued follow-up inputs\n\n  1 of 2\n  Which way?\n\n  Type your answer\n\n  enter submit   ⌃] skip   ⇧→ main prompt\n", CodexDialogMenu},
		{"idle composer", codexIdleComposerPane, ""},
		{"idle composer under a reply about the hooks screen", "• Press t there:\n\n  t trust all · enter review · esc close\n\n" + codexIdleComposerPane, ""},
		{"message that waits for Codex to start", "› hi\n\n  Waiting for startup  · esc cancel\n", ""},
		{"composer over a status line with a title", "• Done.\n\n› Ask Codex to do anything\n\n  Fix details · gpt-5.5 high · ~/scratch\n", ""},
		{"composer with the shortcut help", "• Done.\n\n› Ask Codex to do anything\n\n  / for commands    @ for file paths\n  ? / esc close\n", ""},
		{"composer with the file list", "• Done.\n\n› look at @src\n\n  src/main.rs\n\n  enter/tab insert · esc close · ↑/↓ select · ←/→ filter\n", ""},
		{"idle composer under a reply about a form", "• Fill in the form and press enter to submit\n  the answers.\n\n" + codexIdleComposerPane, ""},
		{"busy turn", codexBusyPane, ""},
		{"a draft that starts with a number", codexDraftListPane, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dialog, ok := DetectCodexDialog(tc.pane)
			if tc.kind == "" {
				if ok {
					t.Fatalf("dialog %+v reported on a pane without one", dialog)
				}
				return
			}
			if !ok || dialog.Kind != tc.kind {
				t.Fatalf("dialog = %+v (ok=%v), want kind %q", dialog, ok, tc.kind)
			}
		})
	}
}

func TestCodexUpdatePromptIsRecognizedWithItsVersions(t *testing.T) {
	dialog, ok := IsCodexUpdatePrompt(codexUpdateModalPane)
	if !ok || dialog.From != "0.161.0" || dialog.To != "0.171.0" {
		t.Fatalf("dialog = %+v ok=%v", dialog, ok)
	}
	// Without Codex's own "esc skip" hint, Escape is not a known skip.
	noHint := strings.Replace(codexUpdateModalPane, "enter continue · esc skip", "", 1)
	if _, ok := IsCodexUpdatePrompt(noHint); ok {
		t.Fatal("update prompt without its esc hint was treated as safely skippable")
	}
	if _, ok := DetectCodexDialog(noHint); !ok {
		t.Fatal("update prompt without its hint must still block typing")
	}
}

// The hazard this file exists for: the generic Codex prompt detector reads
// the update prompt's "› 1. Update now" row as a ready composer, so a send
// that trusted it would press Enter on "Update now".
func TestGenericCodexPromptDetectorMistakesTheUpdatePromptForAComposer(t *testing.T) {
	if !tmux.NewPromptDetector("codex").HasPrompt(codexUpdateModalPane) {
		t.Skip("the generic detector no longer mistakes the update prompt; the dialog gate stays as defense in depth")
	}
	if _, ok := DetectCodexDialog(codexUpdateModalPane); !ok {
		t.Fatal("dialog gate missed the update prompt the prompt detector accepts")
	}
}

func TestCodexDialogOverMessage(t *testing.T) {
	const list = "1. fix the parser and keep its error text the same\n2. run the linter"
	// The input box wraps the first item and indents what follows it.
	const listPane = "• Done.\n\n› 1. fix the parser and keep its\n  error text the same\n  2. run the linter\n\n  gpt-5.5 high · ~/scratch\n"
	if _, ok := DetectCodexDialog(listPane); !ok {
		t.Fatal("DetectCodexDialog no longer reads a typed list as a menu, so this test proves nothing")
	}
	// An earlier list scrolled just out of the detector's reach must stay out
	// of it when the message's own rows are masked.
	older := "› 1. an older list\n  2. with two items\n" + strings.Repeat("• row\n", 16)
	for _, tc := range []struct{ name, pane, message, kind string }{
		{"the message is a list", listPane, list, ""},
		{"an older list above it", older + listPane, list, ""},
		{"trust prompt", codexTrustPane, list, CodexDialogTrust},
		{"update prompt", codexUpdateModalPane, list, CodexDialogUpdatePrompt},
		{"approval prompt", codexApprovalPane, list, CodexDialogApproval},
		{"approval prompt, short message", codexApprovalPane, "Yes", CodexDialogApproval},
		{"idle input box", codexIdleComposerPane, list, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialog, ok := CodexDialogOverMessage(tc.pane, tc.message)
			if ok != (tc.kind != "") || dialog.Kind != tc.kind {
				t.Fatalf("dialog = %+v (ok=%v), want kind %q", dialog, ok, tc.kind)
			}
		})
	}
}
