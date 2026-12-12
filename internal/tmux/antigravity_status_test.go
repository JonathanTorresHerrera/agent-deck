package tmux

import (
	"fmt"
	"strings"
	"testing"
)

func TestAntigravityPaneStatus(t *testing.T) {
	frame := "────────────────\n>\n────────────────\n"
	tests := []struct {
		name    string
		pane    string
		busy    bool
		waiting bool
	}{
		{
			name:    "idle ready footer (Gemini 4 Neon live shape)",
			pane:    frame + "? for shortcuts                                 auto · Gemini 4 Neon · high\n\n",
			busy:    false,
			waiting: true,
		},
		{
			name:    "busy via esc to cancel footer (live shape)",
			pane:    "⢿  1/5 steps · Running command... 4s\n" + frame + "esc to cancel                                   auto · Gemini 4 Neon · high",
			busy:    true,
			waiting: false,
		},
		{
			name:    "busy via esc to cancel footer with open task drawer (live shape)",
			pane:    frame + "  ● [22:09:17] git commit -m fix... running\n────────────────\nesc to cancel        auto · Gemini 4 Neon · high · 1 task(s) · /tasks\n",
			busy:    true,
			waiting: false,
		},
		{
			name:    "busy via esc to cancel footer without spinner",
			pane:    frame + "esc to cancel    auto · Gemini 4 Neon · high",
			busy:    true,
			waiting: false,
		},
		{
			name:    "busy status row",
			pane:    frame + "Gemini Flash · (Esc to cancel)\nActive items: 1",
			busy:    true,
			waiting: false,
		},
		{
			name:    "old busy footer superseded by ready footer",
			pane:    frame + "esc to cancel\n" + frame + "? for shortcuts    auto · Gemini 4 Neon · high",
			busy:    false,
			waiting: true,
		},
		{
			name:    "old ready footer superseded by busy footer",
			pane:    frame + "? for shortcuts\n" + frame + "(Esc to cancel)",
			busy:    true,
			waiting: false,
		},
		{
			name:    "prose containing esc to cancel mid-transcript must not read busy",
			pane:    "The status bar shows esc to cancel while working.\nesc to cancel\n" + frame + "? for shortcuts    auto · Gemini 4 Neon · high\n",
			busy:    false,
			waiting: true,
		},
		{
			name:    "multiline draft at idle prompt",
			pane:    "  ────────────\n  > first line\n\n    third line\n  ────────────\nGemini Flash · ? for shortcuts\nToast below the footer",
			busy:    false,
			waiting: true,
		},
		{
			name:    "login menu reads as waiting for person",
			pane:    " Select login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project",
			busy:    false,
			waiting: true,
		},
		{
			name:    "trust menu reads as waiting for person",
			pane:    "Trust this folder?\nDo you trust the contents of this project?\n> Yes\n  No",
			busy:    false,
			waiting: true,
		},
		{
			name:    "appearance menu reads as waiting for person",
			pane:    "Select a color scheme\n> Dark\n  Light",
			busy:    false,
			waiting: true,
		},
		{
			name:    "rendering menu reads as waiting for person",
			pane:    "Select a rendering mode\n> Default\n  Alternate",
			busy:    false,
			waiting: true,
		},
		{
			name:    "footer quoted in transcript without composer frame",
			pane:    "? for shortcuts\n> A previous turn",
			busy:    false,
			waiting: false,
		},
		{
			name:    "command approval menu outranks esc to cancel footer (live capture)",
			pane:    "Run this command?\n> 1. Yes, run command\n  2. Yes, and always allow in this conversation for commands that start with '...'\n  3. Yes, and always allow for commands that start with '...' (Persist to settings.json)\n  4. No, cancel\n\n  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command\nesc to cancel        auto · Gemini 4 Neon · high\n",
			busy:    false,
			waiting: true,
		},
		{
			name:    "command approval menu outranks frozen spinner and esc to cancel footer",
			pane:    "⢿  1/5 steps · Running command... 4s\nRun this command?\n> 1. Yes, run command\n  2. Yes, and always allow in this conversation for commands that start with '...'\n  3. Yes, and always allow for commands that start with '...' (Persist to settings.json)\n  4. No, cancel\n\n  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command\nesc to cancel        auto · Gemini 4 Neon · high\n",
			busy:    false,
			waiting: true,
		},
		{
			name:    "prior approval menu in scrollback does not mask live busy composer",
			pane:    "Run this command?\n> 1. Yes, run command\n  4. No, cancel\n\n  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command\n" + frame + "esc to cancel        auto · Gemini 4 Neon · high\n",
			busy:    true,
			waiting: false,
		},
		{
			name:    "prose mentioning spinner glyphs mid-line is not busy",
			pane:    "Spinner frames are ⣾⣽⣻⢿⡿⣟⣯⣷ in Antigravity.\n" + frame + "? for shortcuts    auto · Gemini 4 Neon · high\n",
			busy:    false,
			waiting: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewSession("antigravity-status", t.TempDir())
			s.Command = "agy"
			if got := s.hasBusyIndicator(tt.pane); got != tt.busy {
				t.Errorf("hasBusyIndicator() = %v, want %v", got, tt.busy)
			}
			if got := s.hasPromptIndicator(tt.pane); got != tt.waiting {
				t.Errorf("hasPromptIndicator() = %v, want %v", got, tt.waiting)
			}
		})
	}
}

func TestAntigravityBusyViaEach8DotSpinnerFrame(t *testing.T) {
	frames := []string{"⣾", "⣽", "⣻", "⢿", "⡿", "⣟", "⣯", "⣷"}
	for _, ch := range frames {
		t.Run("frame_"+ch, func(t *testing.T) {
			s := NewSession("antigravity-spinner", t.TempDir())
			s.Command = "agy"
			// Spinner-only pane (no "esc to cancel" footer) proves each 8-dot
			// frame triggers busy detection on its own.
			pane := fmt.Sprintf("  %s  1/5 steps · Running command... 4s\n", ch)
			if !s.hasBusyIndicator(pane) {
				t.Errorf("hasBusyIndicator(%q) = false, want true", pane)
			}
		})
	}

	// Verify all 8-dot frames are also stripped during content normalization.
	joined := strings.Join(frames, "")
	if stripped := StripSpinnerRunes(joined + " working"); stripped != " working" {
		t.Errorf("StripSpinnerRunes() = %q, want %q", stripped, " working")
	}
}

func TestAntigravityReadyRejectsMenuUnderStaleComposer(t *testing.T) {
	frame := "────────────────\n>\n────────────────\n? for shortcuts\n"
	tests := []struct {
		name  string
		pane  string
		ready bool
	}{
		{"trust menu below a stale composer", frame + "Trust this folder?\n> Yes\n  No\n", false},
		{"login menu below a stale composer", frame + "Select login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project\n", false},
		{"appearance menu below a stale composer", frame + "Select a color scheme\n> Dark\n  Light\n", false},
		{"rendering menu below a stale composer", frame + "Select a rendering mode\n> Default\n  Alternate\n", false},
		{"command approval menu below a stale composer", frame + "Run this command?\n> 1. Yes, run command\n  4. No, cancel\n\n  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command\nesc to cancel        auto · Gemini 4 Neon · high\n", false},
		{"command approval menu alone is not composer-ready", "Run this command?\n> 1. Yes, run command\n  4. No, cancel\n\n  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command\nesc to cancel        auto · Gemini 4 Neon · high\n", false},
		{"prior approval menu above live ready composer stays ready", "Run this command?\n> 1. Yes, run command\n  4. No, cancel\n\n  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command\n" + frame, true},
		{"login menu alone is not composer-ready", "Select login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project\n", false},
		{"trust menu alone is not composer-ready", "Trust this folder?\nDo you trust the contents of this project?\n> Yes\n  No\n", false},
		{"toast below the footer stays ready", frame + "Toast: settings saved\n", true},
		{"status row below the footer stays ready", frame + "Gemini Flash · 12% context\n", true},
		{"live Neon ready footer", "────────────────\n>\n────────────────\n? for shortcuts    auto · Gemini 4 Neon · high\n", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewPromptDetector("antigravity").HasPrompt(tt.pane); got != tt.ready {
				t.Errorf("HasPrompt() = %v, want %v", got, tt.ready)
			}
		})
	}
}

func TestAntigravityBackgroundWorkPending(t *testing.T) {
	frame := "────────────────\n>\n────────────────\n"
	tests := []struct {
		name string
		pane string
		want bool
	}{
		{
			name: "live task drawer between composer and footer with 1 task(s)",
			pane: frame +
				"  ● [22:01:04] gh pr checks 15256 --watch --interval 30 running\n" +
				"────────────────\n" +
				"? for shortcuts                 auto · Gemini 4 Neon · high · 1 task(s) · /tasks\n",
			want: true,
		},
		{
			name: "live multi-task drawer between composer and footer with 3 task(s)",
			pane: frame +
				"  ● [21:10:19] npm run dev... running\n" +
				"  ● [20:58:20] python3 worker.py... running\n" +
				"  ● [20:55:22] exec python3 bridge.py running\n" +
				"────────────────\n" +
				"? for shortcuts                 auto · Gemini 4 Neon · high · 3 task(s) · /tasks\n",
			want: true,
		},
		{
			name: "zero task(s) with literal parens does not count as busy",
			pane: frame + "? for shortcuts                 auto · Gemini 4 Neon · high · 0 task(s) · /tasks\n",
			want: false,
		},
		{
			name: "singular 1 task with running task line above bar",
			pane: "● [20:57:10] go test ./internal/tmux... running\n" +
				frame +
				"? for shortcuts                 auto · Gemini 4 Neon · high · 1 task · /tasks\n",
			want: true,
		},
		{
			name: "plural 2 tasks with running task lines above bar",
			pane: "● [20:57:10] npm run dev... running\n" +
				"● [20:57:15] pytest -q... running\n" +
				frame +
				"? for shortcuts                 auto · Gemini 4 Neon · high · 2 tasks · /tasks\n",
			want: true,
		},
		{
			name: "narrow terminal wraps task counter onto second footer row",
			pane: "● [20:57:10] make build... running\n" +
				frame +
				"? for shortcuts\nauto · Gemini 4 Neon · high · 3 tasks · /tasks\n",
			want: true,
		},
		{
			name: "ANSI-colored footer with running task",
			pane: "● [20:57:10] tail -f app.log... running\n" +
				frame +
				"\x1b[2m? for shortcuts\x1b[0m   auto · Gemini 4 Neon · high \x1b[36m· 1 task · /tasks\x1b[0m\n",
			want: true,
		},
		{
			name: "zero tasks does not count as busy",
			pane: frame + "? for shortcuts                 auto · Gemini 4 Neon · high · 0 tasks · /tasks\n",
			want: false,
		},
		{
			name: "plain idle footer has no background work",
			pane: frame + "? for shortcuts                 auto · Gemini 4 Neon · high\n",
			want: false,
		},
		{
			name: "mid-transcript prose mentioning task footer is ignored",
			pane: "Observed footer: · 2 tasks · /tasks\n● [20:57:10] old command... running\n" +
				frame +
				"? for shortcuts                 auto · Gemini 4 Neon · high\n",
			want: false,
		},
		{
			name: "old task footer superseded by newer idle composer",
			pane: frame + "? for shortcuts   auto · 1 task · /tasks\n" +
				frame + "? for shortcuts   auto · Gemini 4 Neon · high\n",
			want: false,
		},
		{
			name: "menu below stale task footer does not read as background work",
			pane: frame + "? for shortcuts   auto · 1 task · /tasks\nTrust this folder?\n> Yes\n  No\n",
			want: false,
		},
		{
			name: "empty pane",
			pane: "",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := antigravityBackgroundWorkPending(tt.pane); got != tt.want {
				t.Errorf("antigravityBackgroundWorkPending() = %v, want %v", got, tt.want)
			}

			// Verify Session.markBackgroundWorkActiveLocked wiring for both
			// native agy sessions and custom compatible_with = "antigravity" tools.
			s := NewSession("antigravity-bg", t.TempDir())
			s.Command = "agy"
			s.ensureStateTrackerLocked()
			if got := s.markBackgroundWorkActiveLocked(tt.pane, 100, "agy-bg"); got != tt.want {
				t.Errorf("markBackgroundWorkActiveLocked(agy) = %v, want %v", got, tt.want)
			}

			custom := NewSession("custom-agy-bg", t.TempDir())
			custom.Command = "/usr/local/bin/custom-wrapper"
			custom.SetAntigravityCompatible(true)
			custom.ensureStateTrackerLocked()
			if got := custom.markBackgroundWorkActiveLocked(tt.pane, 100, "custom-bg"); got != tt.want {
				t.Errorf("markBackgroundWorkActiveLocked(compatible) = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAntigravityCommandApprovalMenuOutranksStopgapBusyPattern(t *testing.T) {
	pane := strings.Join([]string{
		"Run this command?",
		"> 1. Yes, run command",
		"  2. Yes, and always allow in this conversation for commands that start with '...'",
		"  3. Yes, and always allow for commands that start with '...' (Persist to settings.json)",
		"  4. No, cancel",
		"",
		"  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command",
		"esc to cancel        auto · Gemini 4 Neon · high",
	}, "\n") + "\n"

	// Even when a custom config override sets a broad esc-to-cancel busy pattern,
	// an open Antigravity approval menu must outrank it.
	raw := MergeRawPatterns(DefaultRawPatterns("antigravity"), &RawPatterns{
		BusyPatterns: []string{`re:(?m)^\s*esc to cancel\b`},
	}, nil)
	resolved, err := CompilePatterns(raw)
	if err != nil {
		t.Fatalf("CompilePatterns: %v", err)
	}

	s := NewSession("antigravity-approval-stopgap", t.TempDir())
	s.Command = "agy"
	s.SetPatterns(resolved)

	if s.hasBusyIndicator(pane) {
		t.Fatal("hasBusyIndicator() = true for open command-approval menu, want false")
	}
	if !s.hasPromptIndicator(pane) {
		t.Fatal("hasPromptIndicator() = false for open command-approval menu, want true")
	}
}

func TestDetectToolFromCommand_Antigravity(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{"bare agy", "agy --model gemini-4-neon-high", "antigravity"},
		{"absolute agy path", "/opt/bin/agy --conversation abc", "antigravity"},
		{"antigravity wrapper with gemini model flag", "/opt/bin/antigravity-wrapper --model gemini-4-neon-high", "antigravity"},
		{"antigravity not an argument", "echo agy", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := detectToolFromCommand(tt.command); got != tt.want {
				t.Errorf("detectToolFromCommand(%q) = %q, want %q", tt.command, got, tt.want)
			}
		})
	}
}
