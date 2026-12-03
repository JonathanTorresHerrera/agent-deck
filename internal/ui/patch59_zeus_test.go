package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestPatch59_ZeusBadgeAndName(t *testing.T) {
	for _, tool := range []string{"zeus", "zeus-yolo"} {
		if got := providerDisplayName(providerKey(tool)); got != "Zeus" {
			t.Errorf("%s display name = %q", tool, got)
		}
		if got := providerBadgeLetter(providerKey(tool)); got != "Z" {
			t.Errorf("%s badge = %q", tool, got)
		}
		if providerBadgeColor(providerKey(tool)) != ColorYellow {
			t.Errorf("%s badge colour is not yellow", tool)
		}
	}
	if providerBadgeLetter("claude") != "✻" || providerDisplayName("cursor") != "Cursor" {
		t.Fatal("other providers changed")
	}
}

func TestPatch59_ReflowPullsCentredBlocksLeft(t *testing.T) {
	in := []string{
		"", "",
		"                                   ▄",
		"            █▀▀█ █▀▀█ █▀▀█",
		"            █  █ █  █ █▀▀▀",
		"", "", "",
		"        ┃",
		"        ┃  Ask anything…",
		"        \x1b[38;5;4m┃  Build\x1b[0m",
		"", "", "", "",
		"  /repo:branch   1.19.6",
		"",
	}
	got := reflowCenteredLines(in)
	want := []string{
		"                       ▄",
		"█▀▀█ █▀▀█ █▀▀█",
		"█  █ █  █ █▀▀▀",
		"",
		"┃",
		"┃  Ask anything…",
		"┃  Build",
		"",
		"/repo:branch   1.19.6",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %q", len(got), len(want), got)
	}
	for i := range want {
		if ansi.Strip(got[i]) != want[i] {
			t.Errorf("line %d = %q, want %q", i, ansi.Strip(got[i]), want[i])
		}
	}
	if !strings.Contains(got[6], "\x1b[") {
		t.Errorf("colour lost on the cut line: %q", got[6])
	}
}

func TestPatch59_ReflowLeavesLeftAlignedTextAlone(t *testing.T) {
	in := []string{"> prompt", "  indented reply", "", "next"}
	got := reflowCenteredLines(in)
	if strings.Join(got, "\n") != strings.Join(in, "\n") {
		t.Fatalf("left-aligned text changed: %q", got)
	}
}

func TestPatch59_CenteredToolsAreOpenCodeFamily(t *testing.T) {
	for tool, want := range map[string]bool{"opencode": true, "zeus": true, "zeus-yolo": true, "claude": false, "codex": false, "": false} {
		if got := isCenteredTUITool(tool); got != want {
			t.Errorf("isCenteredTUITool(%q) = %v, want %v", tool, got, want)
		}
	}
}

func TestPatch59_ModernKeepsSubSessionConnector(t *testing.T) {
	forceTrueColorProfile()
	h := &Home{width: 140}
	inst := &session.Instance{ID: "p58", Title: "pretest"}
	st := p48State("pretest", "")
	render := func(sub bool) string {
		var b strings.Builder
		item := session.Item{Type: session.ItemTypeSession, Session: inst, Level: 1}
		if sub {
			item.Level, item.IsSubSession, item.IsLastSubSession = 2, true, true
		}
		h.renderSessionItem(&b, item, false, map[string]sessionRenderState{inst.ID: st}, 80)
		return ansi.Strip(b.String())
	}
	withModernStyle(t)
	if top := render(false); strings.ContainsAny(top, "├└│") {
		t.Fatalf("top-level modern row draws a connector: %q", top)
	}
	sub := render(true)
	if !strings.Contains(sub, "└─") {
		t.Fatalf("modern sub-session lost its connector: %q", sub)
	}
	// The elbow hangs under the parent's status glyph.
	top := render(false)
	if got, want := ansi.StringWidth(sub[:strings.Index(sub, "└")]), ansi.StringWidth(top[:strings.Index(top, "○")]); got != want {
		t.Fatalf("elbow at cell %d, parent glyph at %d:\n%q\n%q", got, want, top, sub)
	}
	// A sub-session drawn at group level (parent not listed) gets no connector.
	var ob strings.Builder
	h.renderSessionItem(&ob, session.Item{Type: session.ItemTypeSession, Session: inst, Level: 1, IsSubSession: true, IsLastSubSession: true},
		false, map[string]sessionRenderState{inst.ID: st}, 80)
	if orphan := ansi.Strip(ob.String()); strings.ContainsAny(orphan, "├└│─") {
		t.Fatalf("orphan sub-session draws a connector: %q", orphan)
	}
	setModernStyle(false)
	if classic := render(true); ansi.StringWidth(classic) != ansi.StringWidth(sub) {
		t.Fatalf("sub-session row width changed: classic %q, modern %q", classic, sub)
	}
}
