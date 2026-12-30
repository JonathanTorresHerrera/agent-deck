package tmux

import "testing"

// A Claude pane mid-turn, modelled on a live frame (2026-12-29): the turn was
// started by a teammate's report, so no UserPromptSubmit hook fired and the
// hook on disk was still the previous turn's Stop.
const paneClaudeLiveTurnAfterStop = `● The navigation tests are updated.

● Running 1 shell command · 37s…
  ⎿  $ sleep 45; git diff HEAD --stat
     (ctrl+b to run in background)

· Levitating… (49s · ↓ 398 tokens)

──────────────────────────────────────────────────────────────────────────────────── work ─
>
─────────────────────────────────────────────────────────────────────────────────────────
  Opus 5.6 │ x ██████████ 100%
  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt · ← 3 agents · ↓ to manage
  ● main
  ( ) rules-controls  Split Rules and Controls
  ( ) memory-systems  Build Memory and Systems tabs
  ( ) nav-tests       Navigation and access tests`

// The same session after the turn ended: the footer drops the hint.
const paneClaudeIdleWithRoster = `● The navigation tests are updated.

✻ Churned for 1m 2s

──────────────────────────────────────────────────────────────────────────────────── work ─
>
─────────────────────────────────────────────────────────────────────────────────────────
  Opus 5.6 │ x ██████████ 100%
  ⏵⏵ bypass permissions on · 3 background tasks · ← 3 agents · ↓ to manage
  ● main
  ( ) rules-controls  Split Rules and Controls`

// The answer mentions the hint; the footer does not show it.
const paneClaudeIdleQuotesHint = `● Press esc to interrupt a running turn.

✻ Churned for 12s

─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents`

// A stale footer with the hint sits above a newer one without it.
const paneClaudeStaleFooterAboveIdle = `  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt · ← for agents

● Done.

✻ Churned for 12s

─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents`

// The previous turn ended on a question, then a teammate's report started a
// new one. A question in the answer is not an open menu.
const paneClaudeLiveTurnAfterQuestion = `● Would you like me to push it?

· Levitating… (4s · ↓ 98 tokens)

─────────────────────────────────────────────────────────────────────────────────────────
>
─────────────────────────────────────────────────────────────────────────────────────────
  Opus 5.6 │ x ██████████ 100%
  ⏵⏵ bypass permissions on · esc to interrupt · ← 3 agents
  ● main
  ( ) nav-tests  Navigation and access tests`

// Default permission mode: the row under the box is only the hint.
const paneClaudeLiveTurnBareHint = `· Levitating… (4s · ↓ 98 tokens)

─────────────────────────────────────────────────────────────────────────────────────────
>
─────────────────────────────────────────────────────────────────────────────────────────
  esc to interrupt`

// Idle in default mode; the answer quotes a whole busy footer.
const paneClaudeIdleQuotesFooter = `● The busy footer reads:
  ⏵⏵ bypass permissions on · esc to interrupt · ← for agents

✻ Churned for 12s

─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
  ? for shortcuts`

// Idle; a roster row's task text mentions the hint.
const paneClaudeIdleRosterMentionsHint = `✻ Churned for 12s

─────────────────────────────────────────────────────────────────────────────────────────
❯
─────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on · ← 2 agents
  ● main
  ( ) docs  Explain esc to interrupt in the guide`

func TestClaudeTurnLive(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{"live turn, footer shows the interrupt hint", paneClaudeLiveTurnAfterStop, true},
		{"live turn after an answer that asks a question", paneClaudeLiveTurnAfterQuestion, true},
		{"live turn, bare hint under the box", paneClaudeLiveTurnBareHint, true},
		{"idle, answer quotes a busy footer", paneClaudeIdleQuotesFooter, false},
		{"idle, roster row mentions the hint", paneClaudeIdleRosterMentionsHint, false},
		{"idle with agent roster", paneClaudeIdleWithRoster, false},
		{"idle, answer quotes the hint", paneClaudeIdleQuotesHint, false},
		{"idle, stale footer above the live one", paneClaudeStaleFooterAboveIdle, false},
		{"idle, nothing pending", paneIdleNoBackground, false},
		{"awaiting background agent", paneAwaitingAgent, false},
		{"open menu below an awaited agent", menuBelowAwaitedAgent, false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := claudeTurnLive(c.content); got != c.want {
				t.Fatalf("claudeTurnLive = %v, want %v for:\n%s", got, c.want, c.content)
			}
		})
	}
}

// The frames Codex 0.180 draws: the composer sits between two full-width
// rules, with an optional right-aligned notice above the upper one.
func TestCodexLiveStatusLine_FramedComposer(t *testing.T) {
	const rule = "────────────────────────────────────────────────────────────────────────"
	const notice = "                                  ⚠ weekly limit: 22% left · resets at 16:27 on 4 Jan · /status"
	tail := rule + "\n› Ask Codex to do anything\n" + rule + "\n  gpt-6-sol high · /private/tmp/x\n"
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{"status row, notice, framed composer", "◦ Working (7m 15s • esc to interrupt) · 1 background terminal running\n\n" + notice + "\n" + tail, true},
		{"status row, framed composer", "• Working (1m 50s • esc to interrupt)\n\n" + tail, true},
		{"worked-for rule, notice, framed composer", "• Working (9m 41s • esc to interrupt)\n\n• Done.\n\n─ Worked for 9m 41s ─────────────────\n\n" + notice + "\n" + tail, false},
		{"narrow pane, notice indented two columns", "• Working (1m 50s • esc to interrupt)\n  ⚠ weekly limit: 22% left · /status\n" + tail, true},
		{"two notices do not both get skipped", "• Working (1m 50s • esc to interrupt)\n" + notice + "\n" + notice + "\n" + tail, false},
		{"a transcript warning at column 0 is not a notice", "• Working (1m 50s • esc to interrupt)\n⚠ Heads up, you have less than 25% of your weekly limit left.\n" + tail, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := codexLiveStatusLine(c.content); got != c.want {
				t.Fatalf("codexLiveStatusLine = %v, want %v for:\n%s", got, c.want, c.content)
			}
		})
	}
}
