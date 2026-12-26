package tmux

import (
	"strings"
	"testing"
)

// Fixtures captured live from a Claude Code pane (tmux capture-pane) in the
// three states that matter for the bg-work-after-Stop false-yellow bug:
//   - foreground turn ended with run_in_background shells still running
//   - foreground turn ended while awaiting a background agent
//   - foreground turn ended with nothing pending (the must-stay-waiting case)

const paneShellsStillRunning = `⏺ Decision noted: default-on for everyone.

✻ Churned for 6m 24s · 2 shells still running
                                                                           123608 tokens
─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
   Model: Opus 4.8  Ctx: 123.1k  ⎇ feat/context-budget-handoff  (+0,-0)  𖠰 main
  ⏵⏵ bypass permissions on · 2 shells · ← for agents`

const paneSingleShell = `  ⏺ I have a background task running.

✳ Meandering… (28s · ↓ 1.5k tokens)
  ⎿  Tip: Use /feedback to help us improve!
                                                                            90874 tokens
─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
   Model: Opus 4.8  Ctx: 90.9k  ⎇ feat/context-budget-handoff  (+0,-0)  𖠰 main
  ⏵⏵ bypass permissions on · 1 shell · ← for agents`

const paneAwaitingAgent = `⏺ Probe launched. Ending my turn.

✻ Waiting for 1 background agent to finish

⏺ main
  ◯ Explore  Long idle agent for probe                               15s · ↑ 13.9k tokens
─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
   Model: Opus 4.8  Ctx: 136.9k  ⎇ feat/context-budget-handoff  (+0,-0)  𖠰 main
  ⏵⏵ bypass permissions on · 1 shell · ← for agents`

const paneIdleNoBackground = `⏺ All done — your tests pass.

✻ Churned for 1m 2s
                                                                            42100 tokens
─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
   Model: Opus 4.8  Ctx: 42.1k  ⎇ feat/context-budget-handoff  (+0,-0)  𖠰 main
  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents`

// A completed (frozen) agent row plus a no-background footer must NOT count as
// pending: the row "◯ Explore ... 5s" persists after the agent finishes, so it
// is unreliable and we rely on the footer/completion line instead.
const paneCompletedAgentRowNoBackground = `⏺ Here are the results.

✻ Churned for 12s
                                                                            42100 tokens
─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
   Model: Opus 4.8  Ctx: 42.1k  ⎇ feat/context-budget-handoff  (+0,-0)  𖠰 main
  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents

  ⏺ main
  ◯ Explore  Idle probe agent                                         5s · ↓ 14.2k tokens`

func TestClaudeBackgroundWorkPending(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		// Background shells at the prompt are NOT pending work: the turn is
		// done and the operator can act (status-detection audit 2026-09-23).
		{"shells still running (plural)", paneShellsStillRunning, false},
		{"single shell footer", paneSingleShell, false},
		{"awaiting background agent", paneAwaitingAgent, true},
		{"idle, nothing pending", paneIdleNoBackground, false},
		{"completed agent row, no background", paneCompletedAgentRowNoBackground, false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := claudeBackgroundWorkPending(c.content); got != c.want {
				t.Fatalf("claudeBackgroundWorkPending(%s) = %v, want %v", c.name, got, c.want)
			}
		})
	}
}

// The input box and footer that Claude Code 2.x draws below the transcript.
const idleInputBox = "\n────────────────────────────────────────\n❯ \n────────────────────────────────────────\n" +
	"  Opus 5.6 │ my-project ████████░░ 84%\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← 10 agents\n"

// Claude leaves the "Waiting for…" line in the transcript. Once the turn went
// on below it, the line is history: idle sessions stayed running for hours
// because of it, and nothing sent to them arrived.
func TestClaudeBackgroundWorkPending_NewestSignOfTheTurnWins(t *testing.T) {
	const wait = "✻ Waiting for 1 background agent to finish\n\n"
	const report = "● Agent \"Review the parser\" finished · 26s\n\n  Ran 1 shell command\n\n● The reviewer found no defects.\n\n"
	const summary = "✻ Worked for 37m 3s · done 5:14 PM\n"
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{"agent reported back, turn finished", "● Asked a reviewer.\n\n" + wait + report + summary + idleInputBox, false},
		{"finished with shells left running", wait + report + "✻ Baked for 13s · done 2:02 PM · 1 shell still running\n" + idleInputBox, false},
		{"waited twice, then finished", wait + report + wait + report + summary + idleInputBox, false},
		{"new prompt after the wait, stopped by the operator", wait + "❯ stop that and look at the logs\n  ⎿  Interrupted by user\n" + idleInputBox, false},
		{"older prompt glyph", wait + "> stop that\n  ⎿  Interrupted by user\n" + strings.ReplaceAll(idleInputBox, "❯", ">"), false},

		{"still waiting", "● Asked a reviewer.\n\n" + wait + idleInputBox, true},
		{"earlier turn finished, this one waits", summary + "\n❯ now review it\n\n● Asked a reviewer.\n\n" + wait + idleInputBox, true},
		{"waits again after a first report", wait + report + wait + idleInputBox, true},
		{"typed but unsent text in the input box", wait + strings.ReplaceAll(idleInputBox, "❯ ", "❯ and then run the tests"), true},
		{"roster, tip and token counter below the wait", wait + "  ⎿  Tip: Use /feedback to help us improve!\n⏺ main\n  ◯ Explore  Probe  15s · ↑ 13.9k tokens\n          123608 tokens\n" + idleInputBox, true},
		{"zero-duration no-op line is not a finished turn", wait + "✻ Crunched for 0s\n" + idleInputBox, true},
		{"wait line wrapped in a narrow pane", "✻ Waiting for 1 background agent to\n  finish\n" + idleInputBox, true},
		{"wrapped wait line, then finished", "✻ Waiting for 1 background agent to\n  finish\n\n● Done.\n\n" + summary + idleInputBox, false},
		{"summary quoted in prose is not a finished turn", wait + "  it said Worked for 2s\n" + idleInputBox, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := claudeBackgroundWorkPending(c.content); got != c.want {
				t.Fatalf("claudeBackgroundWorkPending = %v, want %v for:\n%s", got, c.want, c.content)
			}
		})
	}
	finished := "● Asked a reviewer.\n\n" + wait + report + summary + idleInputBox
	if got := ClassifyPaneFrame("claude", finished); got != FrameWaiting {
		t.Errorf("finished turn below an old wait line = %s, want waiting", got)
	}
	if got := ClassifyPaneFrame("claude", wait+idleInputBox); got != FrameActive {
		t.Errorf("turn that still waits for an agent = %s, want active", got)
	}
}

// Prose far up the scrollback that merely mentions shells must not trip the
// detector — only the tail (completion line + footer) is authoritative.
func TestClaudeBackgroundWorkPending_IgnoresScrollbackProse(t *testing.T) {
	prose := "I launched 3 shells still running earlier in the session.\n"
	var content string
	for i := 0; i < 40; i++ {
		content += "line of unrelated transcript output here\n"
	}
	content = prose + content + `❯
   Model: Opus 4.8  Ctx: 42.1k
  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents`
	if claudeBackgroundWorkPending(content) {
		t.Fatal("scrollback prose mentioning shells must not be detected as pending background work")
	}
}

// Shells and monitors left alive at the prompt are reported as
// SubstateBackgroundWork, never as running: on the 2026-09-23 audit every
// remote row shown green on the controller was one of these, hours after the
// worker had printed its completion sentinel.
func TestClaudeBackgroundShellsPending(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{"shells still running (plural)", paneShellsStillRunning, true},
		{"single shell footer", paneSingleShell, true},
		{"monitor still running", "⏺ done\n✻ Baked for 13s · done 2:02 PM · 1 monitor still running\n───\n❯ plepa\n───\n  ⏵⏵ auto mode on · 1 monitor", true},
		{"awaiting background agent only", paneAwaitingAgent, true}, // footer still shows · 1 shell ·
		{"idle, nothing pending", paneIdleNoBackground, false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := claudeBackgroundShellsPending(c.content); got != c.want {
				t.Fatalf("claudeBackgroundShellsPending(%s) = %v, want %v", c.name, got, c.want)
			}
		})
	}
	if got := ClassifyPaneFrame("claude", paneShellsStillRunning); got != FrameWaiting {
		t.Errorf("frame with background shells at the prompt = %s, want waiting", got)
	}
	s := &Session{detectedTool: "claude"}
	if got := s.classifySubstate(paneShellsStillRunning); got != SubstateBackgroundWork {
		t.Errorf("substate = %q, want %q", got, SubstateBackgroundWork)
	}
	// paneSingleShell carries a live spinner line above the footer counter:
	// the shell counter is context, the spinner is what makes it running.
	if got := ClassifyPaneFrame("claude", paneSingleShell); got != FrameActive {
		t.Errorf("live spinner with a shell counter = %s, want active", got)
	}
	if got := ClassifyPaneFrame("claude", paneAwaitingAgent); got != FrameActive {
		t.Errorf("awaiting a background agent must stay active, got %s", got)
	}
}

// menuBelowAwaitedAgent is a turn waiting for background agents while one of
// them asks a question: an open menu at the bottom of the screen.
const menuBelowAwaitedAgent = "✻ Waiting for 2 background agents to finish\n\n" +
	"╭──────────────────────────────────────╮\n" +
	"│ Bash command                         │\n" +
	"│   npm test                           │\n" +
	"│ Do you want to proceed?              │\n" +
	"│ ❯ 1. Yes                             │\n" +
	"│   2. No                              │\n" +
	"╰──────────────────────────────────────╯\n"

// The busy check returns at an open Claude menu before anything sets up the
// state tracker, and the background-work check that follows writes to it.
// ClassifyPaneFrame judges every look of a pinned send's status, so a panic
// here would end the process.
func TestClassifyPaneFrame_MenuBelowAwaitedAgentDoesNotPanic(t *testing.T) {
	if !hasOpenInteractiveMenu(menuBelowAwaitedAgent) || !claudeBackgroundWorkPending(menuBelowAwaitedAgent) {
		t.Fatal("the frame must show an open menu and an awaited background agent")
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ClassifyPaneFrame panicked: %v", r)
		}
	}()
	t.Logf("verdict: %s", ClassifyPaneFrame("claude", menuBelowAwaitedAgent))
}
