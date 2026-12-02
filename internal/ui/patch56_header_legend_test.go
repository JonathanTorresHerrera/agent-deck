package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// legendTestHome is providerTestHome (claude 2 live with 1 running, grok 2
// live, codex 1 live) plus two providers that have a row but nothing live:
// cursor (errored) and gemini (stopped).
func legendTestHome(t *testing.T) *Home {
	t.Helper()
	home := providerTestHome(t)
	mk := func(id, tool string, st session.Status) *session.Instance {
		inst := session.NewInstanceWithTool(id, t.TempDir(), tool)
		inst.Status = st
		return inst
	}
	extra := []*session.Instance{
		mk("cursor-err", "cursor", session.StatusError),
		mk("gemini-stop", "gemini", session.StatusStopped),
	}
	home.instancesMu.Lock()
	home.instances = append(home.instances, extra...)
	for _, inst := range extra {
		home.instanceByID[inst.ID] = inst
	}
	home.instancesMu.Unlock()
	home.groupTree = session.NewGroupTree(home.instances)
	home.rebuildFlatItems()
	home.refreshSessionRenderSnapshot(nil)
	home.cachedStatusCounts.valid.Store(false)
	return home
}

// legendHeaderLines renders the view and returns header line 1 and the filter bar
// under it, ANSI stripped.
func legendHeaderLines(t *testing.T, h *Home) (summary, filter string) {
	t.Helper()
	lines := strings.Split(stripAnsi(h.View()), "\n")
	for i, l := range lines {
		if strings.Contains(l, "Agent Deck") && i+1 < len(lines) {
			return l, lines[i+1]
		}
	}
	t.Fatalf("no header line in the rendered view: %q", strings.Join(lines, "\n"))
	return "", ""
}

// statusGlyphs are the five per-status glyphs both header lines used to draw.
var statusGlyphs = []string{"●", "◐", "○", "■", "✕"}

func TestPatch56_OffByDefaultTheHeaderIsUnchanged(t *testing.T) {
	home := legendTestHome(t)
	if home.headerLegend {
		t.Fatal("header_legend must default to off")
	}
	_, filter := legendHeaderLines(t, home)
	for _, want := range []string{"● 1", "◐ 3", "✻ Claude 2", "⨯ Grok 2", "⌬ ChatGPT 1"} {
		if !strings.Contains(filter, want) {
			t.Fatalf("default filter bar lost %q: %q", want, filter)
		}
	}
	for _, not := range []string{"Cursor", "Gemini"} {
		if strings.Contains(filter, not) {
			t.Fatalf("default filter bar must list live providers only, found %q: %q", not, filter)
		}
	}
}

func TestPatch56_LegendNamesEveryProviderAndStopsRepeatingStatuses(t *testing.T) {
	home := legendTestHome(t)
	home.headerLegend = true
	summary, filter := legendHeaderLines(t, home)

	// Line 1 still carries every status once.
	for _, want := range []string{"● 1", "◐ 3", "○ 1", "■ 1", "✕ 1"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("header line 1 lost %q: %q", want, summary)
		}
	}
	// Line 2 no longer repeats them, and keeps the All chip.
	for _, glyph := range statusGlyphs {
		if strings.Contains(filter, glyph) {
			t.Fatalf("filter bar still repeats the %s count that line 1 already shows: %q", glyph, filter)
		}
	}
	if !strings.Contains(filter, "All") {
		t.Fatalf("filter bar lost its All chip: %q", filter)
	}
	// Every provider with a row is named; the live ones keep their counts.
	for _, want := range []string{"✻ Claude 2", "⨯ Grok 2", "⌬ ChatGPT 1", "▸ Cursor", "✦ Gemini"} {
		if !strings.Contains(filter, want) {
			t.Fatalf("legend is missing %q: %q", want, filter)
		}
	}
	// A provider with nothing live is named without a count.
	for _, not := range []string{"Cursor 0", "Gemini 0"} {
		if strings.Contains(filter, not) {
			t.Fatalf("a provider with nothing live must not show a count, found %q: %q", not, filter)
		}
	}
}

// With the legend OFF, filtering to a provider that has no live session still
// appends it via providerCountsForBar. That entry has live == 0, so it must keep
// taking the selected-pill branch and render its count exactly as before — the
// dimmed, count-less legend form is for the legend only. Pins the coupling that
// keeps "off by default" byte-identical.
func TestPatch56_OffByDefaultFilteredEmptyProviderKeepsItsCount(t *testing.T) {
	home := providerTestHome(t) // no gemini session at all
	if home.headerLegend {
		t.Fatal("header_legend must default to off")
	}
	home.toggleProviderFilter("gemini")
	_, filter := legendHeaderLines(t, home)
	if !strings.Contains(filter, "Gemini 0") {
		t.Fatalf("with the legend off a filtered empty provider must keep its count: %q", filter)
	}
}

func TestPatch56_ProviderWithNothingLiveIsStillAClickTarget(t *testing.T) {
	home := legendTestHome(t)
	home.headerLegend = true
	_ = home.View()
	for _, key := range []string{"cursor", "gemini", "claude"} {
		if findProviderChip(home, key) == nil {
			t.Fatalf("no click target for %s in %+v", key, home.chipHitboxes)
		}
	}
}

// When header line 1 drew no status chips (a terminal too narrow for them, or
// [ui.header] without sessions_by_status), the filter bar is the only place
// left to click a status, so it must keep its pills.
func TestPatch56_PillsStayWhenLineOneDrewNoChips(t *testing.T) {
	home := legendTestHome(t)
	home.headerLegend = true
	home.chipHitboxes = home.chipHitboxes[:0]
	bar := stripAnsi(home.renderFilterBar())
	for _, want := range []string{"● 1", "◐ 3", "○ 1", "■ 1", "✕ 1"} {
		if !strings.Contains(bar, want) {
			t.Fatalf("with no chips on line 1 the filter bar must keep %q: %q", want, bar)
		}
	}
}

// A chip the user toggled off must stay on screen so it can be clicked back on,
// even when its count is zero and line 1 therefore draws nothing for it.
func TestPatch56_ToggledOffZeroCountPillStays(t *testing.T) {
	home := providerTestHome(t) // no stopped session at all
	home.headerLegend = true
	home.hiddenStatuses = map[session.Status]bool{session.StatusStopped: true}
	_, filter := legendHeaderLines(t, home)
	if !strings.Contains(filter, "■ 0") {
		t.Fatalf("a toggled-off status with no sessions must keep its pill: %q", filter)
	}
}

func TestPatch56_HelpListsEveryProviderBadge(t *testing.T) {
	overlay := NewHelpOverlay()
	overlay.SetSize(200, 300) // tall enough that nothing scrolls
	overlay.Show()
	view := stripAnsi(overlay.View())
	if !strings.Contains(view, "PROVIDER BADGES") {
		t.Fatalf("help overlay has no provider badge legend: %q", view)
	}
	lines := strings.Split(view, "\n")
	for _, item := range providerLegendItems() {
		found := false
		for _, line := range lines {
			if strings.Contains(line, item[0]) && strings.Contains(line, item[1]) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("help legend is missing the row %q -> %q", item[0], item[1])
		}
	}
	// The legend covers every provider that has an explicit badge.
	for _, key := range []string{"claude", "codex", "grok", "gemini", "shell", "opencode", "cursor"} {
		covered := false
		for _, item := range providerLegendItems() {
			if item[0] == providerBadgeLetter(key) {
				covered = true
				break
			}
		}
		if !covered {
			t.Fatalf("provider %s has a badge but no row in the help legend", key)
		}
	}
}

func TestPatch56_SettingAppliesFromConfig(t *testing.T) {
	h := &Home{}
	h.applyListDisplaySettings(session.DisplaySettings{HeaderLegend: true})
	if !h.headerLegend {
		t.Fatal("applyListDisplaySettings must read header_legend")
	}
	h.applyListDisplaySettings(session.DisplaySettings{})
	if h.headerLegend {
		t.Fatal("header_legend must default to off")
	}

	// Startup read-back through NewHome.
	home := setXDGTestHome(t)
	writeXDGTestConfig(t, home, "[display]\nheader_legend = true\n")
	if !NewHome().headerLegend {
		t.Fatal("NewHome must read [display] header_legend at startup")
	}
}
