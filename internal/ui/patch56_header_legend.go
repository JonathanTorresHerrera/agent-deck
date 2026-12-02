package ui

import (
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Patch 56 (header legend). [display] header_legend turns the filter bar
// (header line 2) into a full legend for the provider badges.
//
// Two things change, both only when the setting is on:
//
//  1. Every provider that has a row in the list is named on the bar, not only
//     those with a live session. A provider whose sessions are all stopped or
//     errored still draws its badge on each row, so without this its symbol had
//     no name anywhere on screen. It is listed dimmed and without a count, and
//     it stays a click target like the others (providerCounts, providerSegments).
//
//  2. Header line 1 already draws each status as a clickable chip with its
//     count and its word ("● 3 running"). The filter bar repeated the same
//     counts as pills. Those repeats are left out, which is where the room for
//     the extra providers comes from. A pill is left out only when line 1
//     really drew that status as a chip in the same render, so a terminal too
//     narrow for the chips, or a [ui.header] without sessions_by_status, keeps
//     its pills exactly as before.
//
// With the setting off (the default) the header is byte-identical to before.

// statusesOnSummaryLine reports which statuses header line 1 drew as clickable
// chips in this render. View records those hitboxes before it renders the
// filter bar, so the filter bar can ask.
func (h *Home) statusesOnSummaryLine() map[session.Status]bool {
	on := map[session.Status]bool{}
	for _, hb := range h.chipHitboxes {
		if hb.y != statusChipSummaryY || hb.all || hb.scopeTarget || hb.provider != "" || hb.status == "" {
			continue
		}
		on[hb.status] = true
	}
	return on
}

// legendPillFilter returns the test renderFilterBar applies to each status
// count pill: true means leave the pill out. Never true with header_legend off.
//
// With it on, a pill is left out when header line 1 already draws that status
// as a chip, or when its count is zero and it is neither the selected filter
// nor a chip the user toggled off. A toggled-off chip must stay clickable so it
// can be turned back on, and the selected one shows which filter is active.
func (h *Home) legendPillFilter(counts map[session.Status]int) func(session.Status) bool {
	if !h.headerLegend {
		return func(session.Status) bool { return false }
	}
	onSummary := h.statusesOnSummaryLine()
	return func(s session.Status) bool {
		if onSummary[s] {
			return true
		}
		return counts[s] == 0 && h.statusFilter != s && !h.statusHidden(s)
	}
}

// providerLegendItems is the help overlay's provider-badge legend. The glyphs
// come from providerBadgeLetter, so the legend cannot drift from the badges.
// Keys fit the help overlay's 14-cell key column and descriptions its
// description column, so no row wraps.
func providerLegendItems() [][2]string {
	return [][2]string{
		{providerBadgeLetter("claude"), "Claude (Claude Code)"},
		{providerBadgeLetter("codex"), "ChatGPT (Codex)"},
		{providerBadgeLetter("cursor"), "Cursor (Cursor Agent)"},
		{providerBadgeLetter("gemini"), "Gemini"},
		{providerBadgeLetter("grok"), "Grok"},
		{providerBadgeLetter("opencode"), "OpenCode"},
		{providerBadgeLetter("shell"), "Plain shell, no agent"},
		{"a-z", "Any other tool: the first letter of its name"},
		{"click provider", "Top bar: show only that provider; click again to clear"},
		{"header_legend", "[display] option: name every provider on the top bar"},
	}
}
