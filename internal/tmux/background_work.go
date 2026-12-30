package tmux

import (
	"regexp"
	"strings"
)

// Claude Code prints two different "not finished yet" indicators at the
// prompt after the foreground turn ends. They mean different things for the
// status light, so they are matched separately.
//
// claudeAwaitedAgentRe: the turn ended by handing off to a background agent
// and Claude resumes on its own when that agent reports back:
//
//	✻ Waiting for 1 background agent to finish
//
// Nothing the operator types here is needed, so the session stays green for as
// long as that line is the newest sign of the turn (claudeTurnMovedOn).
//
// claudeBackgroundShellRe: run_in_background shells or a Monitor left behind
// by a turn that is otherwise complete:
//
//	✻ Churned for 6m 24s · done 4:36 PM · 2 shells still running
//	✻ Baked for 13s · done 2:02 PM · 1 monitor still running
//	⏵⏵ bypass permissions on · 2 shells · ← for agents   (footer; segment present iff shells>0)
//
// Those shells can run for hours (dev servers, tail -f, test runs on another
// box, hung monitors) after the model has printed its completion sentinel and
// gone back to the prompt. The session is waiting for input; the operator can
// and should act on it. Before the status-detection audit of 2026-09-23 this
// case was mapped to running, which is exactly the false green the audit was
// opened for (6 of 6 "running" rows on one remote host were this). It now
// stays waiting and is reported through SubstateBackgroundWork instead.
var (
	claudeAwaitedAgentRe    = regexp.MustCompile(`(?i)waiting\s+for\s+\d+\s+background\s+agents?\s+to\s+finish`)
	claudeBackgroundShellRe = regexp.MustCompile(`(?i)` +
		`\d+\s+(?:shells?|monitors?)\s+still\s+running` + // completion line
		`|·\s*\d+\s+(?:shells?|monitors?)\s*·`) // footer counter
)

// backgroundWorkScanLines bounds the scan to the pane tail (completion line +
// input box + footer) so a transcript that merely mentions "shells" in prose
// further up the scrollback cannot trip the detector.
const backgroundWorkScanLines = 20

// claudeBackgroundWorkPending reports whether the (ANSI-stripped) Claude pane
// shows a turn that is still owed a background agent's result, i.e. Claude
// will resume without operator input. Pure and Claude-shaped; callers gate it
// to Claude sessions.
//
// The "Waiting for…" line stays in the transcript after the agent has reported
// back, so only what stands BELOW the last one tells whether it still holds.
// Matching the line alone left a finished session running for as long as the
// line was in the tail. An idle session prints nothing that could push it out,
// and every send that waits for the turn to end was held until it expired.
func claudeBackgroundWorkPending(content string) bool {
	if content == "" {
		return false
	}
	recent := strings.Join(lastNLines(content, backgroundWorkScanLines), "\n")
	hits := claudeAwaitedAgentRe.FindAllStringIndex(recent, -1)
	if len(hits) == 0 {
		return false
	}
	return !claudeTurnMovedOn(recent[hits[len(hits)-1][1]:])
}

// claudeTurnMovedOn reports whether the text below an awaited-agent line shows
// that Claude went on after it: a completed-turn summary ("✻ Worked for 2m 3s ·
// done 5:14 PM"), or a later submitted prompt. The bottom-most prompt line is
// the input box, or the cursor of an open menu, so text on that one is not a
// submitted prompt. Any other output below the line proves nothing: rosters,
// tips and token counters are drawn there while the agent is still running.
func claudeTurnMovedOn(below string) bool {
	lines := strings.Split(below, "\n")
	seenInputBox := false
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(StripANSI(lines[i]))
		if IsClaudeCompletedTurnLine(line) {
			return true
		}
		if isPrompt, hasText := isClaudePromptLine(line); isPrompt {
			if seenInputBox && hasText {
				return true
			}
			seenInputBox = true
		}
	}
	return false
}

// claudeFooterScanLines bounds the search for Claude's mode footer. The footer
// is followed by the agent roster, one row per agent, so it can sit well
// above the last few lines.
const claudeFooterScanLines = 60

// claudeTurnLive reports whether the (ANSI-stripped) Claude pane shows a turn
// in progress: the mode footer under the input box carries the interrupt
// hint.
//
//	⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt · ← 3 agents
//
// Claude starts a turn without a UserPromptSubmit hook when a background task
// or a teammate reports back, so the last hook on disk is still the previous
// turn's Stop.
//
// Only the rows under the input box are read: from its lower rule down to the
// agent roster. Transcript text sits above the box and cannot match. An open
// menu replaces the box and blocks the turn; the strict ClaudeMenuOpen is
// used because an answer that merely asks "Would you like me to push?" is
// not a menu.
func claudeTurnLive(content string) bool {
	if content == "" || ClaudeMenuOpen(content) {
		return false
	}
	lines := lastNLines(content, claudeFooterScanLines)
	box := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if isHorizontalRuleLine(lines[i]) {
			box = i
			break
		}
	}
	if box < 0 {
		return false
	}
	for _, line := range lines[box+1:] {
		if claudeRosterRowRe.MatchString(line) {
			break
		}
		if strings.Contains(strings.ToLower(line), "esc to interrupt") {
			return true
		}
	}
	return false
}

// claudeBackgroundShellsPending reports whether the (ANSI-stripped) Claude
// pane shows background shells or monitors still alive at the prompt. This is
// informational (SubstateBackgroundWork); it never makes the session running.
func claudeBackgroundShellsPending(content string) bool {
	return paneTailMatches(content, claudeBackgroundShellRe)
}

// antigravityTaskCountRe matches the background-task counter Antigravity CLI
// renders in its ready footer when one or more background tasks are still
// running after the foreground turn finishes (e.g.
// "? for shortcuts   auto · Gemini 4 Neon · high · 1 task(s) · /tasks",
// "· 3 task(s) · /tasks", or "· 1 task · /tasks" / "· 2 tasks · /tasks").
// Requires N >= 1 so "· 0 task(s)" / "· 0 tasks" never triggers it.
var antigravityTaskCountRe = regexp.MustCompile(`(?i)·[ \t]*[1-9]\d*[ \t]+(?:task\(s\)|tasks?\b)`)

// antigravityBackgroundWorkPending reports whether an Antigravity pane sitting
// at its ready composer still has running background tasks indicated in the
// live bottom status bar ("· N task(s)", N >= 1). Anchoring through the live
// ready footer ensures mid-transcript prose or a stale footer above a newer
// idle composer or menu cannot false-positive.
func antigravityBackgroundWorkPending(content string) bool {
	if content == "" {
		return false
	}
	content = StripANSI(content)
	if !antigravityPrompt.MatchString(content) || antigravityMenuAfterFooter(content) {
		return false
	}
	idx := strings.LastIndex(content, "? for shortcuts")
	if idx < 0 {
		return false
	}
	return antigravityTaskCountRe.MatchString(content[idx:])
}

// paneTailMatches reports whether re matches within the last
// backgroundWorkScanLines lines of content.
func paneTailMatches(content string, re *regexp.Regexp) bool {
	if content == "" {
		return false
	}
	recent := strings.Join(lastNLines(content, backgroundWorkScanLines), "\n")
	return re.MatchString(recent)
}
