package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func withModernStyle(t *testing.T) {
	t.Helper()
	setModernStyle(true)
	t.Cleanup(func() { setModernStyle(false) })
}

func TestPatch57_OffByDefaultAndGlyphsUnchanged(t *testing.T) {
	if modernStyle {
		t.Fatal("modern style must be off by default")
	}
	if got := treeGlyph("├─"); got != "├─" {
		t.Fatalf("classic tree glyph changed: %q", got)
	}
	if got := modernStatusIcon("■"); got != "■" {
		t.Fatalf("classic stopped glyph changed: %q", got)
	}
	if got := modernViewersLine(viewersEye + " no viewers"); got != viewersEye+" no viewers" {
		t.Fatalf("classic viewers line changed: %q", got)
	}
}

func TestPatch57_GlyphsKeepTheirWidth(t *testing.T) {
	withModernStyle(t)
	for _, g := range []string{"├─", "└─", "│", "├── "} {
		got := treeGlyph(g)
		if strings.TrimSpace(got) != "" || cellWidth(got) != cellWidth(g) {
			t.Errorf("treeGlyph(%q) = %q, want blanks of the same width", g, got)
		}
	}
	if got := modernStatusIcon("■"); got != modernStoppedGlyph || cellWidth(got) != 1 {
		t.Fatalf("stopped glyph = %q", got)
	}
	if got := modernStatusIcon("●"); got != "●" {
		t.Fatalf("running glyph must not change: %q", got)
	}
}

func TestPatch57_SelectionBarFillsTheRow(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
	withModernStyle(t)

	line := "  " + lipgloss.NewStyle().Foreground(ColorGreen).Render("●") + " title"
	got := modernSelectionBar(line, 30)
	if w := cellWidth(got); w != 30 {
		t.Fatalf("bar width = %d, want 30", w)
	}
	open := modernSelOpen()
	if open == "" || !strings.HasPrefix(got, open) {
		t.Fatalf("bar must open with the selection background: %q", got)
	}
	// The background is re-opened after the glyph's reset, so the title and
	// the padding sit on the bar too.
	if !strings.Contains(got, "\x1b[0m"+open+" title") {
		t.Fatalf("background not restored after a styled segment: %q", got)
	}
	if !strings.HasSuffix(got, "\x1b[0m") {
		t.Fatalf("bar must end with a reset: %q", got)
	}
}

func TestPatch57_SelectionBarWithoutColourIsANoOp(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
	withModernStyle(t)
	if got := modernSelectionBar("  row", 20); got != "  row" {
		t.Fatalf("no-colour bar changed the line: %q", got)
	}
}

func TestPatch57_PanelTitleAndDividerWidths(t *testing.T) {
	withModernStyle(t)
	lines := strings.Split(modernPanelTitle("SESSIONS", 24), "\n")
	if len(lines) != 2 {
		t.Fatalf("panel title must stay two lines, got %d", len(lines))
	}
	for i, l := range lines {
		if w := cellWidth(l); w != 24 {
			t.Errorf("title line %d width = %d, want 24", i, w)
		}
	}
	d := stripAnsi(renderCollapsibleDivider("Claude @claude-3", 40, false))
	if !strings.HasPrefix(d, "▾ Claude @claude-3 ─") || cellWidth(d) != 40 {
		t.Fatalf("divider = %q (width %d)", d, cellWidth(d))
	}
	if d := stripAnsi(renderCollapsibleDivider("Notes", 40, true)); !strings.HasPrefix(d, "▸ Notes ─") {
		t.Fatalf("collapsed divider = %q", d)
	}
}

func TestPatch57_ViewersLineLabelled(t *testing.T) {
	withModernStyle(t)
	cases := map[string]string{
		viewersEye + " no viewers":       "Viewers: none",
		viewersEye + " viewers unknown":  "Viewers: unknown",
		viewersEye + " viewers: jt (PC)": "Viewers: jt (PC)",
	}
	for in, want := range cases {
		if got := modernViewersLine(in); got != want {
			t.Errorf("modernViewersLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPatch57_SettingsToggle(t *testing.T) {
	s := &SettingsPanel{cursor: int(SettingModernStyle)}
	if !s.toggleValue() || !s.modernStyle {
		t.Fatal("Modern style must toggle on")
	}
}

func TestPatch57_RowKeepsWidthDropsTreeAndSquare(t *testing.T) {
	forceTrueColorProfile()
	h := &Home{width: 140, showSessionTimestamps: true}
	inst := &session.Instance{ID: "p57", Title: "WO-DOMAIN-EXPOSURE-CODE-01", Account: "claude-3"}
	st := p48State(inst.Title, "claude-3")
	st.status = session.StatusStopped
	classic := ansi.Strip(p31RenderRow(h, inst, st, 80))
	if !strings.Contains(classic, "■") || !strings.ContainsAny(classic, "├└") {
		t.Fatalf("classic row lost its glyphs: %q", classic)
	}

	withModernStyle(t)
	modern := ansi.Strip(p31RenderRow(h, inst, st, 80))
	t.Logf("\nclassic: %q\nmodern:  %q", classic, modern)
	if strings.ContainsAny(modern, "├└│■") {
		t.Fatalf("modern row still draws tree lines or the square: %q", modern)
	}
	if !strings.Contains(modern, modernStoppedGlyph+" ") || !strings.Contains(modern, inst.Title) {
		t.Fatalf("modern row missing dot or title: %q", modern)
	}
	if ansi.StringWidth(modern) != ansi.StringWidth(classic) {
		t.Fatalf("row width changed: classic %d, modern %d", ansi.StringWidth(classic), ansi.StringWidth(modern))
	}
	if strings.Index(modern, "WO-") != strings.Index(classic, "WO-")-len("├─■")+len("  "+modernStoppedGlyph) {
		t.Fatalf("title column moved:\n%q\n%q", classic, modern)
	}
}
