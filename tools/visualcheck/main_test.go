package main

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func TestCapturePanePreservesLeadingSpaces(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "bin", "tmux")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '    ╭box╮\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s := &suite{root: root, project: root, ctx: context.Background(), env: []string{"PATH=/usr/bin:/bin"}}
	got, err := s.capturePane("fixture")
	if err != nil {
		t.Fatal(err)
	}
	if got != "    ╭box╮" {
		t.Fatalf("capture = %q, want first-line indentation", got)
	}
}

func TestScrubRemotePollKeepsDividerFixed(t *testing.T) {
	a := "  ▾ remotes/lab (0) · unreachable: host down · poll 7ms    │ PREVIEW"
	b := "  ▾ remotes/lab (0) · unreachable: host down · poll 12ms   │ PREVIEW"
	if scrubFrame(a) != scrubFrame(b) {
		t.Fatalf("remote rows drift after scrub:\n%s\n%s", scrubFrame(a), scrubFrame(b))
	}
}

var regenerateGoldens = flag.Bool("visualcheck.regenerate", false, "regenerate visual check goldens")

func TestScrubFrameRedactsVolatileText(t *testing.T) {
	cases := []struct {
		name, in, wantContains string
	}{
		{"uuid", "session a1b2c3d4-e5f6-4789-a012-b3c4d5e6f789 attached", "<uuid>"},
		{"version", "Agent Deck v1.16.10", "<version>"},
		{"clock-time", "updated at 14:32:09", "<time>"},
		{"relative-age", "3m ago", "<age> ago"},
		{"shell-tmux-label", "[agentdeck_shell-live_b4a97a39]", "[agentdeck_shell-live_<id>]"},
		{"socket-pid", "tmux -L vc-12345", "vc-<pid>"},
		{"vs16-emoji-padding", "│ 👁️  no viewers", "│ 👁️ no viewers"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := scrubFrame(c.in)
			if !strings.Contains(got, c.wantContains) {
				t.Fatalf("scrubFrame(%q) = %q, want it to contain %q", c.in, got, c.wantContains)
			}
		})
	}
}

func TestScrubVersionBuildMetadata(t *testing.T) {
	got := scrubFrame("Agent Deck v1.16.22+local.jevslot.1")
	if got != "Agent Deck <version>" {
		t.Fatalf("scrubFrame version = %q, want complete build metadata removed", got)
	}
}

func TestScrubRenderedCalendarDate(t *testing.T) {
	got := scrubFrame("⏱ just now (Oct 15 23:59)")
	if got != "⏱ <age> (<date> <time>)" {
		t.Fatalf("scrubFrame date = %q, want calendar date normalized", got)
	}
}

func TestScrubFrameIsIdempotent(t *testing.T) {
	in := "v1.2.3 session f47ac10b-58cc-4372-a567-0e02b2c3d479 at 09:15:00, 5m ago, socket vc-999"
	once := scrubFrame(in)
	twice := scrubFrame(once)
	if once != twice {
		t.Fatalf("scrubFrame is not idempotent:\nonce:  %q\ntwice: %q", once, twice)
	}
}

func TestListBodyLinesExcludesHeaderAndFooterBadges(t *testing.T) {
	// A minimal frame shaped like the real TUI's: a footer hotkey legend
	// paints its key badges with the exact same accent background as a
	// selected row (see cursorHighlightBG), and the header's filter tabs
	// do the same. Both must be excluded or cursor detection false-matches
	// on them (this pinned a real bug found during rehearsal).
	const badgeBG = "\x1b[48;2;121;162;247m"
	frame := strings.Join([]string{
		" Agent Deck",
		"  All " + badgeBG + " \x1b[49m filter",
		"SESSIONS                     ",
		"──────────────────────────── ",
		"  ▾ alpha (7)                ",
		"   ├─ ○ claude-idle claude   ",
		"────────────────────────────────────────────────────────────────────────────────",
		"⏎ " + badgeBG + "Toggle\x1b[49m n/N New",
	}, "\n")
	body := listBodyLines(frame)
	for _, line := range body {
		if strings.Contains(line, badgeBG) {
			t.Fatalf("listBodyLines leaked a header/footer badge line into the body: %q\nfull body: %#v", line, body)
		}
	}
	found := false
	for _, line := range body {
		if strings.Contains(stripANSI(line), "claude-idle") {
			found = true
		}
	}
	if !found {
		t.Fatalf("listBodyLines dropped a real row; body: %#v", body)
	}
}

func TestListBodyLinesKeepsRowBesidePreviewDivider(t *testing.T) {
	frame := strings.Join([]string{
		"SESSIONS                         │ PREVIEW",
		"──────────────────────────────── │ ────────────────────────────────────────",
		"  ▶└─ ■ claude-stopped claude      │ " + strings.Repeat("─", 80),
		"Session: Enter Attach",
	}, "\n")
	if _, found := cursorOnRow(frame, "claude-stopped"); !found {
		t.Fatalf("selected session row was discarded because preview has a divider:\n%s", frame)
	}
}

func TestGalleryRowOrderHasNoDuplicates(t *testing.T) {
	seen := map[string]bool{}
	for _, row := range galleryRowOrder {
		if seen[row] {
			t.Fatalf("galleryRowOrder has a duplicate: %q", row)
		}
		seen[row] = true
	}
}

// TestVisualCheckAgainstRealBinary is the actual visual check: it drives a
// real agent-deck binary through every screen in a private tmux server and
// diffs frames against the committed goldens. It needs Linux (the hook
// fixture and status classification paths are exercised the same way
// production runs them) and a real tmux, so it skips outright on macOS —
// this is the g14-test.sh / `make visual-check` path, never bare `go test`
// on a dev machine. VISUALCHECK_BINARY may name an already-built binary
// (set by `make visual-check`); otherwise this builds cmd/agent-deck itself,
// so a plain `go test ./tools/visualcheck` on the test box is enough.
func TestVisualCheckAgainstRealBinary(t *testing.T) {
	if *regenerateGoldens {
		t.Skip("golden regeneration runs only in TestVisualCheckRegenerateGoldens")
	}
	runVisualCheckTest(t)
}

func TestVisualCheckRegenerateGoldens(t *testing.T) {
	if !*regenerateGoldens {
		t.Skip("pass -args -visualcheck.regenerate explicitly")
	}
	t.Setenv("UPDATE_GOLDEN", "1")
	runVisualCheckTest(t)
}

func runVisualCheckTest(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Skip("run on the g14 test box; see README.md")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatal("tmux required")
	}
	bin := os.Getenv("VISUALCHECK_BINARY")
	_, thisFile, _, _ := runtime.Caller(0)
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "agent-deck")
		cmd := exec.Command("go", "build", "-o", bin, "./cmd/agent-deck")
		cmd.Dir = repoRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build cmd/agent-deck: %v\n%s", err, out)
		}
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	code := runMain([]string{abs})
	artifacts := artifactDir()
	t.Logf("visualcheck artifacts: %s", artifacts)
	if err := os.MkdirAll(artifacts, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"contact-sheet.html", "visualcheck-report.json"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(artifacts, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if code != 0 {
		t.Fatalf("visualcheck exited %d against %s; see contact-sheet.html in %s", code, abs, artifacts)
	}
}

func TestPreviewShowsLivePane(t *testing.T) {
	frame := func(output ...string) string {
		rows := []string{
			"SESSIONS                     │ PREVIEW",
			"──────────────────────────── │ ──────────────────────",
			"1·▾ alpha (7) ● 1 ◐ 1        │ shell-live  ○ idle",
			"    ▾ backend (3) ● 1        │",
			"     ├─ ✕ codex-idle codex   │ ─────── Output ───────",
		}
		for _, o := range output {
			rows = append(rows, "     ├─ ● claude-ru… claude  │ "+o)
		}
		rows = append(rows,
			"  ▶└─ ○ shell-live shell     │",
			"                             │",
			"────────────────────────────────────────────────────",
			"⏎ Attach n/N New │ ↑↓ Nav q Quit",
		)
		return strings.Join(rows, "\n")
	}
	live := "$ \n\n\n"
	cases := []struct {
		name string
		pane string
		want bool
	}{
		{"refreshed", frame("$"), true},
		{"pre-attach cache", frame("$  export AGENTDECK_INSTANCE_ID=ab-cd AGENTDECK_PRO...", "/identity/ab-cd/identity.md", "$"), false},
		{"truncated live line", frame("$ echo hel..."), false},
		{"empty preview", frame(), false},
		{"no output section yet", "SESSIONS │ PREVIEW\n  ▶└─ ○ shell-live shell │ $", false},
		{"attached pane", "$ ", false},
	}
	for _, c := range cases {
		if got := previewShowsLivePane(c.pane, live); got != c.want {
			t.Errorf("%s: previewShowsLivePane = %v, want %v\n%s", c.name, got, c.want, c.pane)
		}
	}
	if !previewShowsLivePane(frame("$ echo hel..."), "$ echo hello world\n") {
		t.Error("a preview line truncated with ... should match the live line it abbreviates")
	}
	if !previewShowsLivePane(frame("$ echo hel…"), "$ echo hello world\n") {
		t.Error("a preview line truncated with … should match the live line it abbreviates")
	}
	goldens, err := filepath.Glob(filepath.Join("testdata", "golden", "13-detach-shell_*.golden"))
	if err != nil || len(goldens) == 0 {
		t.Fatalf("no 13-detach-shell goldens found: %v", err)
	}
	for _, g := range goldens {
		b, err := os.ReadFile(g)
		if err != nil {
			t.Fatal(err)
		}
		if !previewShowsLivePane(string(b), live) {
			t.Errorf("%s: the approved frame should count as a refreshed preview", g)
		}
	}
}

func TestClippedDialogBorder(t *testing.T) {
	whole := "  ╭────╮\n  │ hi │\n  ╰────╯"
	if reason := clippedDialogBorder(whole); reason != "" {
		t.Fatalf("whole box reported clipped: %s", reason)
	}
	clipped := "  │ hi │\n  ╰────╯"
	if clippedDialogBorder(clipped) == "" {
		t.Fatal("box without its top border was not reported")
	}
}

// TestCommittedGoldensKeepWholeDialogBoxes scans every committed frame for a
// dialog that lost its top or bottom border (17-local-search at 80x24 lost
// its top border once round 1's fitter and round 5's search composed).
func TestCommittedGoldensKeepWholeDialogBoxes(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(goldenDir, "*.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no goldens under %s", goldenDir)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if reason := clippedDialogBorder(string(data)); reason != "" {
			t.Errorf("%s: %s", filepath.Base(path), reason)
		}
	}
}

func TestForkPreviewSettled(t *testing.T) {
	const title = "claude-waiting (fork)  ◐ waiting"
	const name = "Name:    claude-waiting (fork)"
	const output = "Claude Code synthetic fixture"
	frame := func(lines ...string) string { return " │ " + strings.Join(lines, "\n │ ") }
	cases := []struct {
		name  string
		width int
		pane  string
		want  bool
	}{
		{"narrow settled", 80, frame(title, "Status:  clean", name), true},
		{"medium settled", 120, frame(title, name, output), true},
		{"wide settled", 200, frame(title, name, output), true},
		{"narrow early name", 80, frame(title, "Status:  clean", "Name:    auto petname — \"claude-waiting (fork)\" after restart"), false},
		{"medium early name", 120, frame(title, output, "Name:    auto petname — \"claude-waiting (fork)\" after restart"), false},
		{"wide early name", 200, frame(title, output, "Name:    auto petname — \"claude-waiting (fork)\" after restart"), false},
		{"missing name", 120, frame(title, output), false},
		{"wrong name", 120, frame(title, output, "Name:    claude-waiting"), false},
		{"narrow name suffix", 80, frame(title, "Status:  clean", name+"-other"), false},
		{"medium name suffix", 120, frame(title, output, name+"-other"), false},
		{"wide name suffix", 200, frame(title, output, name+"-other"), false},
		{"narrow missing clean", 80, frame(title, name, output), false},
		{"medium missing output", 120, frame(title, name, "Status:  clean"), false},
		{"wide missing output", 200, frame(title, name, "Status:  clean"), false},
		{"medium still starting", 120, frame(title, name, output, "Starting Claude session..."), false},
		{"wide still starting", 200, frame(title, name, output, "Starting Claude session..."), false},
		{"narrow checking again", 80, frame(title, name, "Status:  clean", "checking..."), false},
		{"medium checking again", 120, frame(title, name, output, "checking..."), false},
		{"wide checking again", 200, frame(title, name, output, "checking..."), false},
		{"not waiting", 120, frame(name, output, "claude-waiting (fork)  ● running"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Keep each original preview control independent of the new tree
			// gate by supplying a settled left tree for the same fixed width.
			titles := map[int]string{80: "claude-wait…", 120: "claude-waiting…", 200: "claude-waiting (fork)"}
			pane := "SESSIONS │ PREVIEW\n1·▾ alpha (8) ● 1 ◐ 2 │\n  ▶└─ ◐ " + titles[c.width] + " [fork] │\n" + c.pane
			if got := forkPreviewSettled(pane, c.width); got != c.want {
				t.Fatalf("forkPreviewSettled = %v, want %v", got, c.want)
			}
		})
	}
	for _, c := range []struct {
		file  string
		width int
	}{
		{"14-fork_80x24.golden", 80},
		{"14-fork_120x40.golden", 120},
		{"14-fork_200x50.golden", 200},
	} {
		t.Run(c.file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "golden", c.file))
			if err != nil {
				t.Fatal(err)
			}
			pane := string(raw)
			if !forkPreviewSettled(pane, c.width) {
				t.Fatal("approved fork golden must satisfy readiness")
			}
			if strings.Count(pane, name) != 1 {
				t.Fatal("golden must contain exactly one expected remote name")
			}
			early := strings.Replace(pane, name, "Name:    auto petname — \"claude-waiting (fork)\" after restart", 1)
			if forkPreviewSettled(early, c.width) {
				t.Fatal("the observed early-name frame must not satisfy readiness")
			}
			// Change only the selected left row or alpha's own count. The
			// right preview's waiting status/name/output stay valid throughout.
			lines := strings.Split(pane, "\n")
			alpha, fork := -1, -1
			for i, line := range lines {
				col := strings.TrimSpace(sessionsColumn(line))
				if col == "1·▾ alpha (8) ● 1 ◐ 2" {
					if alpha != -1 {
						t.Fatal("golden contains duplicate alpha rows")
					}
					alpha = i
				}
				if strings.HasPrefix(col, "▶└─ ◐ ") {
					if fork != -1 {
						t.Fatal("golden contains duplicate selected fork rows")
					}
					fork = i
				}
			}
			if alpha < 0 || fork <= alpha {
				t.Fatal("golden must contain alpha followed by its selected fork")
			}
			leftChanged := func(index int, old, replacement string) string {
				changed := append([]string(nil), lines...)
				col := sessionsColumn(changed[index])
				if strings.Count(col, old) != 1 {
					t.Fatalf("mutation must match one left-column field: %q", old)
				}
				changed[index] = strings.Replace(col, old, replacement, 1) + changed[index][len(col):]
				return strings.Join(changed, "\n")
			}
			rightOnly := func(index int) string {
				changed := append([]string(nil), lines...)
				col := sessionsColumn(changed[index])
				if len(col) == len(changed[index]) {
					t.Fatal("golden row must have a preview boundary")
				}
				changed[index] = strings.Repeat(" ", len([]rune(col))) + changed[index][len(col):] + " " + strings.TrimSpace(col)
				return strings.Join(changed, "\n")
			}
			belowOtherGroup := append([]string(nil), lines...)
			belowOtherGroup[fork] = "2·▾ beta (4) ◐ 2 │\n" + belowOtherGroup[fork]
			duplicate := append([]string(nil), lines...)
			duplicate[fork] += "\n" + duplicate[fork]
			duplicateAlpha := append([]string(nil), lines...)
			duplicateAlpha[alpha] = strings.Replace(duplicateAlpha[alpha], "◐ 2", "◐ 1", 1) + "\n" + duplicateAlpha[alpha]
			duplicateUnselected := append([]string(nil), lines...)
			unselectedFork := strings.Replace(lines[fork], "▶", " ", 1)
			duplicateUnselected[fork] += "\n" + unselectedFork
			duplicateIdle := append([]string(nil), lines...)
			duplicateIdle[fork] += "\n" + strings.Replace(unselectedFork, "◐", "○", 1)
			observed := leftChanged(fork, "◐", "○")
			observed = strings.Replace(observed, "1·▾ alpha (8) ● 1 ◐ 2", "1·▾ alpha (8) ● 1 ◐ 1", 1)
			for _, bad := range []struct {
				name, pane string
			}{
				{"preview name suffix", strings.Replace(pane, name, name+"-other", 1)},
				{"name only in left column", strings.Replace(pane, "│ "+name, name+" │", 1)},
				{"name only in output", strings.Replace(pane, name, "Other:   claude-waiting (fork)", 1) + "\n │ ▾ Output\n │ " + name},
				{"duplicate preview name", strings.Replace(pane, name, name+"\n │ "+name, 1)},
				{"selected fork idle", leftChanged(fork, "◐", "○")},
				{"alpha waiting one", leftChanged(alpha, "◐ 2", "◐ 1")},
				{"observed tree idle preview waiting", observed},
				{"alpha waiting twenty", leftChanged(alpha, "◐ 2", "◐ 20")},
				{"fork unselected", leftChanged(fork, "▶", " ")},
				{"selected parent", leftChanged(fork, "└─", "├─")},
				{"fork title boundary", leftChanged(fork, " [", "-other [")},
				{"fork only in preview", rightOnly(fork)},
				{"alpha only in preview", rightOnly(alpha)},
				{"other group waiting two", leftChanged(alpha, "alpha", "beta")},
				{"fork below another group", strings.Join(belowOtherGroup, "\n")},
				{"duplicate selected fork", strings.Join(duplicate, "\n")},
				{"duplicate alpha with stale counts", strings.Join(duplicateAlpha, "\n")},
				{"duplicate unselected fork", strings.Join(duplicateUnselected, "\n")},
				{"duplicate idle unselected fork", strings.Join(duplicateIdle, "\n")},
				{"running count unsettled", leftChanged(alpha, "● 1", "● 0")},
				{"reload in progress", pane + "\n⟳ Reloading..."},
			} {
				t.Run(bad.name, func(t *testing.T) {
					if forkPreviewSettled(bad.pane, c.width) {
						t.Fatal("unsettled or wrongly scoped tree must not satisfy readiness")
					}
				})
			}
		})
	}
}

func TestCaptureForkPreviewRecordsAcceptedPane(t *testing.T) {
	for _, spec := range widthSpecs {
		t.Run(spec.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "golden", "14-fork_"+spec.name+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			// Give the accepted observation real volatile bytes, so storing a
			// normalized or different observation fails raw as well as scrub.
			golden := string(data)
			if strings.Count(golden, "<version>") != 1 {
				t.Fatal("golden must contain one version placeholder")
			}
			accepted := strings.Replace(golden, "<version>", "v1.2.3", 1)
			unsettled := strings.Replace(accepted, "1·▾ alpha (8) ● 1 ◐ 2", "1·▾ alpha (8) ● 1 ◐ 1", 1)
			// No suite/transport exists: recapturing would panic. This is the
			// same admission-and-record method called by stepFork's poll.
			prior := frameCapture{step: "prior", raw: "prior", scrub: "prior"}
			w := &widthRun{spec: spec, frames: []frameCapture{prior}}
			wrongName := strings.Replace(accepted, "Name:    claude-waiting (fork)", "Name:    claude-waiting (fork)-other", 1)
			if w.captureForkPreview(wrongName) || len(w.frames) != 1 {
				t.Fatal("a wrong complete preview name must not append a frame")
			}
			if w.captureForkPreview(unsettled) || len(w.frames) != 1 {
				t.Fatal("rejected observation must not append a frame")
			}
			if !w.captureForkPreview(accepted) || len(w.frames) != 2 {
				t.Fatal("accepted observation must append exactly one frame")
			}
			got := w.frames[1]
			if got.step != "14-fork" || got.width != spec.name || got.raw != accepted || got.scrub != scrubFrame(accepted) || got.advisory != "" {
				t.Fatal("stored frame must contain the exact accepted raw pane and its scrubbed bytes")
			}
			if got.raw == got.scrub {
				t.Fatal("control must distinguish raw bytes from scrubbed bytes")
			}
			if w.captureForkPreview(unsettled) || len(w.frames) != 2 || w.frames[0] != prior || w.frames[1] != got {
				t.Fatal("a later rejected observation must not replace the accepted frame or prior history")
			}
		})
	}
}

// Synthetic golden tests must not scrub a coincidental real host name (for
// example a host called "switch") out of fixed UI text. Keep every other rule,
// including the owned shell-label scrub, unchanged and restore on cleanup.
func fixedFixtureHostname(t *testing.T) {
	t.Helper()
	original := scrubRules
	rules := make([]scrubRule, 0, len(original)+1)
	for _, rule := range original {
		if rule.name != "hostname" {
			rules = append(rules, rule)
		}
	}
	scrubRules = append(rules, scrubRule{"hostname", regexp.MustCompile(regexp.QuoteMeta("synthetic-host.example")), "<hostname>"})
	t.Cleanup(func() { scrubRules = original })
}

func TestAttachedShellPaneCleared(t *testing.T) {
	fixedFixtureHostname(t)
	const owner = "agentdeck_shell-live_b4a97a39"
	for _, spec := range widthSpecs {
		t.Run(spec.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "golden", "12-attach-shell_"+spec.name+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			golden := string(data)
			if strings.Count(golden, "agentdeck_shell-live_<id>") != 1 {
				t.Fatal("golden must contain one owned shell footer")
			}
			pane := strings.Replace(golden, "agentdeck_shell-live_<id>", owner, 1)
			if !attachedShellPaneCleared(pane, spec, owner) || scrubFrame(pane) != golden {
				t.Fatal("actual width golden must admit the owned cleared shell")
			}
			changedHint := strings.Replace(pane, "ctrl+s switch", "ctrl+s switch session", 1)
			if changedHint == pane || !attachedShellPaneCleared(changedHint, spec, owner) || scrubFrame(changedHint) == golden {
				t.Fatal("hint changes must reach the golden comparison as a real difference")
			}
			if attachedShellPaneCleared(pane, spec, "") {
				t.Fatal("missing owned shell identity must not admit a pane")
			}
			lines := strings.Split(pane, "\n")
			if len(lines) != spec.height {
				t.Fatal("golden height must match the fixed width specification")
			}
			changedLine := func(index int, value string) string {
				changed := append([]string(nil), lines...)
				changed[index] = value
				return strings.Join(changed, "\n")
			}
			observed := append([]string(nil), lines...)
			observed[0] = "<id>/.local/share/agent-deck/runtime/identity/<id>-<id>/identity.m"
			observed[1] = "d"
			observed[2] = "$ clear"
			misplaced := append([]string(nil), lines...)
			misplaced[len(lines)-2], misplaced[len(lines)-1] = misplaced[len(lines)-1], ""
			for _, bad := range []struct {
				name, pane string
			}{
				{"observed wrapped tail and clear", strings.Join(observed, "\n")},
				{"clear echo", changedLine(0, "$ clear")},
				{"residual body text", changedLine(1, "identity.md")},
				{"list header", changedLine(0, "SESSIONS")},
				{"wrong prompt", changedLine(0, ">")},
				{"indented prompt", changedLine(0, " $")},
				{"wrong owner", strings.Replace(pane, owner, "agentdeck_shell-live_12345678", 1)},
				{"missing footer", changedLine(len(lines)-1, "")},
				{"misplaced footer", strings.Join(misplaced, "\n")},
				{"wrong footer status", changedLine(len(lines)-1, "["+owner+"] not-shell")},
				{"wrong footer target", strings.Replace(pane, "| shell-live", "| foreign-shell", 1)},
				{"extra row", "\n" + pane},
				{"missing row", strings.Join(append(append([]string(nil), lines[:1]...), lines[2:]...), "\n")},
			} {
				t.Run(bad.name, func(t *testing.T) {
					if attachedShellPaneCleared(bad.pane, spec, owner) {
						t.Fatal("uncleared body or incorrect attached-shell boundary must not be admitted")
					}
				})
			}
		})
	}
}

func TestCaptureAttachedShellRecordsAcceptedPane(t *testing.T) {
	fixedFixtureHostname(t)
	const owner = "agentdeck_shell-live_b4a97a39"
	for _, spec := range widthSpecs {
		t.Run(spec.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "golden", "12-attach-shell_"+spec.name+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			golden := string(data)
			accepted := strings.Replace(golden, "agentdeck_shell-live_<id>", owner, 1)
			unsettled := strings.Replace(accepted, "$\n", "$ clear\n", 1)
			// No suite/transport exists. The callback's actual admission path
			// must record the accepted argument without recapturing a pane.
			prior := frameCapture{step: "prior", raw: "prior", scrub: "prior"}
			w := &widthRun{spec: spec, sd: &seed{shellLive: seededSession{tmuxName: owner}}, frames: []frameCapture{prior}}
			if w.captureAttachedShell(unsettled) || len(w.frames) != 1 {
				t.Fatal("rejected observation must not append a frame")
			}
			if !w.captureAttachedShell(accepted) || len(w.frames) != 2 {
				t.Fatal("accepted observation must append exactly one frame")
			}
			got := w.frames[1]
			if got.step != "12-attach-shell" || got.width != spec.name || got.raw != accepted || got.scrub != golden || got.scrub != scrubFrame(accepted) || got.advisory != "" {
				t.Fatal("stored frame must retain exact accepted raw bytes and their existing scrub")
			}
			if got.raw == got.scrub {
				t.Fatal("owned identity control must distinguish raw and scrubbed bytes")
			}
			if w.captureAttachedShell(unsettled) || len(w.frames) != 2 || w.frames[0] != prior || w.frames[1] != got {
				t.Fatal("a later rejected pane must not replace the accepted frame or history")
			}
		})
	}
}
