package ui

// Patch 57 (modern style). [display] modern_style restyles the main screen
// without moving a single cell, so every mouse target, row height and width
// budget is exactly what it was:
//
//   - the selected row is one bar across the pane (a background behind the
//     whole line) instead of separately highlighted cells;
//   - stopped rows recede: a small dim dot and a dim title, so running and
//     waiting sessions are what the eye lands on;
//   - the tree connector lines are blank; indentation carries the nesting;
//   - pane titles are muted labels on one rule that meets the divider;
//   - preview section headings are left-aligned with the rule after them;
//   - the preview's first rows are labelled like the tool section below them;
//   - the static status-filter hints leave the filter bar until one is on.
//
// Off by default; Settings → "Modern style". Everything here is a no-op when
// the setting is off.

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/charmbracelet/lipgloss"
)

// modernStyle is the cached setting. It is read on the render path and written
// by setModernStyle from the update loop (the same goroutine in Bubble Tea).
var modernStyle bool

// modernStoppedGlyph replaces ■ on stopped rows.
const modernStoppedGlyph = "·"

// setModernStyle switches the style and rebuilds the cached styles.
func setModernStyle(on bool) {
	themeMu.Lock()
	defer themeMu.Unlock()
	if modernStyle == on {
		return
	}
	modernStyle = on
	initStyles()
}

// modernSelBg is the selection bar's background for the current theme.
func modernSelBg() lipgloss.Color {
	if currentTheme == ThemeLight {
		return lipgloss.Color("#c3c8de")
	}
	return lipgloss.Color("#2f3558")
}

// applyModernStyles overrides the cached list styles. Called at the end of
// initStyles, so a theme switch keeps the modern look.
func applyModernStyles() {
	if !modernStyle {
		return
	}
	sel := modernSelBg()
	onSel := lipgloss.NewStyle().Foreground(ColorText).Background(sel)

	TreeConnectorStyle = lipgloss.NewStyle().Foreground(ColorComment)
	TreeConnectorSelStyle = onSel
	SessionStatusSelStyle = onSel
	SessionTitleSelStyle = onSel.Bold(true)

	GroupExpandStyle = lipgloss.NewStyle().Foreground(ColorComment)
	GroupCountStyle = lipgloss.NewStyle().Foreground(ColorComment)
	GroupNameSelStyle = lipgloss.NewStyle().Bold(true).Foreground(ColorCyan).Background(sel)
	GroupCountSelStyle = onSel
	GroupExpandSelStyle = onSel
}

// treeGlyph blanks a tree connector in modern style, keeping its width.
func treeGlyph(s string) string {
	if !modernStyle {
		return s
	}
	return strings.Repeat(" ", cellWidth(s))
}

// modernStatusIcon swaps the heavy stopped square for a small dot.
func modernStatusIcon(icon string) string {
	if modernStyle && icon == "■" {
		return modernStoppedGlyph
	}
	return icon
}

// modernSelOpen is the escape sequence that turns the selection background on,
// or "" when the terminal profile has no colour.
func modernSelOpen() string {
	s := lipgloss.NewStyle().Background(modernSelBg()).Render("X")
	i := strings.Index(s, "X")
	if i <= 0 {
		return ""
	}
	return s[:i]
}

// modernSelectionBar lays the selection background behind a whole rendered
// line and pads it to width. Each styled segment in the line ends with a full
// reset, so the background is re-opened after every reset; segments keep their
// own foreground colours.
func modernSelectionBar(line string, width int) string {
	open := modernSelOpen()
	if open == "" {
		return line
	}
	const reset = "\x1b[0m"
	out := open + strings.ReplaceAll(line, reset, reset+open)
	if pad := width - cellWidth(line); pad > 0 {
		out += strings.Repeat(" ", pad)
	}
	return out + reset
}

// renderListItem is renderItem plus the modern selection bar on the selected
// row. The embedded layout draws its own selected card and is left alone.
func (h *Home) renderListItem(
	b *strings.Builder,
	item session.Item,
	selected bool,
	itemIndex int,
	groupStats map[string]groupRenderStats,
	snapshot map[string]sessionRenderState,
	listWidth int,
) {
	if !modernStyle || !selected || h.embeddedLayout || listWidth <= 0 || item.Type == session.ItemTypeDivider {
		h.renderItem(b, item, selected, itemIndex, groupStats, snapshot, listWidth)
		return
	}
	var buf strings.Builder
	h.renderItem(&buf, item, selected, itemIndex, groupStats, snapshot, listWidth)
	raw := buf.String()
	trailing := strings.HasSuffix(raw, "\n")
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	for i, line := range lines {
		lines[i] = modernSelectionBar(line, listWidth)
	}
	b.WriteString(strings.Join(lines, "\n"))
	if trailing {
		b.WriteString("\n")
	}
}

// modernPanelTitle is the two-line pane title: a muted label, then the rule.
func modernPanelTitle(title string, width int) string {
	if width < 1 {
		width = 1
	}
	if cellWidth(title) > width {
		title = cellTruncate(title, width, "…")
	}
	label := lipgloss.NewStyle().Foreground(ColorTextDim).Bold(true).Render(title)
	if pad := width - cellWidth(title); pad > 0 {
		label += strings.Repeat(" ", pad)
	}
	rule := lipgloss.NewStyle().Foreground(ColorBorder).Render(strings.Repeat("─", width))
	return label + "\n" + rule
}

// modernSectionDivider is a left-aligned section heading with the rule after
// it: "▾ Claude @seat ─────────".
func modernSectionDivider(text string, width int) string {
	fill := width - cellWidth(text) - 1
	if fill < 3 {
		fill = 3
	}
	return lipgloss.NewStyle().Foreground(ColorText).Bold(true).Render(text) + " " +
		lipgloss.NewStyle().Foreground(ColorBorder).Render(strings.Repeat("─", fill))
}

// modernViewersLine turns the preview's "👁️ …" viewers line into a labelled
// row. Unchanged when modern style is off.
func modernViewersLine(line string) string {
	if !modernStyle {
		return line
	}
	v := strings.TrimPrefix(line, viewersEye+" ")
	switch v {
	case "no viewers":
		v = "none"
	case "viewers unknown":
		v = "unknown"
	default:
		v = strings.TrimPrefix(v, "viewers: ")
	}
	return "Viewers: " + v
}
