package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func p54Seat(t *testing.T, seat, body string) {
	t.Helper()
	dir := t.TempDir()
	prev := seatUsageDir
	seatUsageDir = func() string { return dir }
	t.Cleanup(func() { seatUsageDir = prev })
	if err := os.WriteFile(filepath.Join(dir, seat+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPatch54_PreviewShowsAccountUsageAndChecked(t *testing.T) {
	now := time.Date(2026, 11, 9, 20, 30, 0, 0, time.UTC)
	seatUsageNow = func() time.Time { return now }
	t.Cleanup(func() { seatUsageNow = time.Now })
	p54Seat(t, "claude-c0e6cb2b", `{"seat":"claude-c0e6cb2b","provider":"claude",
	 "email":"aida@devcodesgpt.com","plan":"Ultra",
	 "windows":[{"name":"five_hour","label":"5h","used_pct":19,"resets_at":"2026-11-09T22:00:00Z"},
	            {"name":"seven_day","label":"week","used_pct":85,"resets_at":"2026-11-13T09:00:00Z"}],
	 "usage_observed_at":"2026-11-09T20:18:00Z","checked_at":"2026-11-09T20:27:00Z"}`)

	inst := &session.Instance{Tool: "claude", Account: "claude-c0e6cb2b"}
	var b strings.Builder
	renderSeatUsageLines(&b, inst, 120)
	out := ansi.Strip(b.String())
	for _, want := range []string{
		"Account: aida@devcodesgpt.com · Ultra",
		"5h 81% left (resets ", "week 15% left (resets ",
		"Checked: usage as of ", "(12m ago)", "refreshed ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	for i, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if cellWidth(l) > 120 {
			t.Fatalf("line %d too wide: %q", i, l)
		}
	}
}

func p54Render(t *testing.T, now time.Time, seat, body string) string {
	t.Helper()
	seatUsageNow = func() time.Time { return now }
	t.Cleanup(func() { seatUsageNow = time.Now })
	p54Seat(t, seat, body)
	var b strings.Builder
	renderSeatUsageLines(&b, &session.Instance{Tool: "claude", Account: seat}, 200)
	return ansi.Strip(b.String())
}

// Seat claude-2 on Wed 2026-12-02: its login had ended on Saturday, so the
// newest readings were Saturday's, and both weekly windows had reset on
// Tuesday. The pane still said "week 1% left (resets Tue 03:00)".
func TestPatch54_WindowPastItsResetIsNotShownAsLeft(t *testing.T) {
	out := p54Render(t, time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC), "claude-2",
		`{"seat":"claude-2","provider":"claude","email":"a@x.com","plan":"Max",
	 "windows":[{"name":"seven_day","label":"week","used_pct":99,"resets_at":"2026-12-01T10:00:00Z","observed_at":"2026-11-28T15:13:59.902Z"},
	            {"name":"seven_day_fable","label":"week (Fable)","used_pct":49,"resets_at":"2026-12-01T10:00:00Z","observed_at":"2026-11-28T15:13:59.902Z"}],
	 "usage_observed_at":"2026-11-28T15:13:59.902Z","checked_at":"2026-12-03T03:00:00Z"}`)
	for _, bad := range []string{"1% left", "51% left", "(resets "} {
		if strings.Contains(out, bad) {
			t.Fatalf("a reading from before the reset must not be shown as current; found %q in:\n%s", bad, out)
		}
	}
	for _, want := range []string{"week reset ", "week (Fable) reset ", ", no reading since", "(4d ago)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

// After the seat signed in again the status line gave a fresh week reading,
// while the per-model window kept Saturday's until the next /usage probe.
func TestPatch54_FreshWindowBesideOneThatReset(t *testing.T) {
	out := p54Render(t, time.Date(2026, 12, 3, 6, 23, 0, 0, time.UTC), "claude-2",
		`{"seat":"claude-2","provider":"claude",
	 "windows":[{"name":"seven_day","label":"week","used_pct":6,"resets_at":"2026-12-08T10:00:00Z","observed_at":"2026-12-03T06:22:29.142Z"},
	            {"name":"seven_day_fable","label":"week (Fable)","used_pct":49,"resets_at":"2026-12-01T10:00:00Z","observed_at":"2026-11-28T15:13:59.902Z"}],
	 "usage_observed_at":"2026-12-03T06:22:29.142Z","checked_at":"2026-12-03T06:23:00Z"}`)
	for _, want := range []string{"week 94% left (resets ", "week (Fable) reset ", ", no reading since"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "51% left") {
		t.Fatalf("the per-model reading is from before its reset:\n%s", out)
	}
}

// A window read hours before the newest one says when: the "usage as of" time
// on the Checked line is the newest reading only.
func TestPatch54_OldWindowBesideAFreshOneSaysWhen(t *testing.T) {
	out := p54Render(t, time.Date(2026, 12, 2, 22, 0, 0, 0, time.UTC), "claude-5",
		`{"seat":"claude-5","provider":"claude",
	 "windows":[{"name":"seven_day","label":"week","used_pct":30,"resets_at":"2026-12-08T10:00:00Z","observed_at":"2026-12-02T21:59:00Z"},
	            {"name":"seven_day_fable","label":"week (Fable)","used_pct":49,"resets_at":"2026-12-08T10:00:00Z","observed_at":"2026-12-02T17:00:00Z"}],
	 "usage_observed_at":"2026-12-02T21:59:00Z","checked_at":"2026-12-02T22:00:00Z"}`)
	week, fable, found := strings.Cut(out, " · week (Fable) ")
	if !found {
		t.Fatalf("expected both windows on the Usage line:\n%s", out)
	}
	if !strings.Contains(week, "week 70% left (resets ") || strings.Contains(week, "as of") {
		t.Fatalf("the newest window needs no reading time: %q", week)
	}
	if !strings.Contains(fable, "51% left (resets ") || !strings.Contains(fable, ", as of ") {
		t.Fatalf("a window read 5h before the newest must say when: %q", fable)
	}
}

func TestPatch54_FullWindowThatResetIsNotExhausted(t *testing.T) {
	seatUsageNow = func() time.Time { return time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { seatUsageNow = time.Now })
	full := func(resets string) *seatUsage {
		return &seatUsage{Windows: []seatUsageWindow{{Label: "week", UsedPct: 100, ResetsAt: resets}}}
	}
	if !seatUsageExhausted(full("2026-12-08T10:00:00Z")) {
		t.Fatal("a full window that has not reset yet is exhausted")
	}
	if seatUsageExhausted(full("2026-12-01T10:00:00Z")) {
		t.Fatal("a full reading from before the reset says nothing about the window now")
	}
}

func TestPatch54_NoFileNoLines(t *testing.T) {
	p54Seat(t, "other", `{}`)
	var b strings.Builder
	renderSeatUsageLines(&b, &session.Instance{Tool: "codex", Account: "codex-9"}, 100)
	if b.Len() != 0 {
		t.Fatalf("no usage file must render nothing, got %q", b.String())
	}
}

func TestPatch54_CodexNoteAndPlanWords(t *testing.T) {
	p54Seat(t, "codex-3", `{"seat":"codex-3","provider":"codex","email":"c@x.com",
	 "plan":"self_serve_business_prolite","windows":[],"note":"workspace owner credits depleted"}`)
	var b strings.Builder
	renderSeatUsageLines(&b, &session.Instance{Tool: "codex", Account: "codex-3"}, 120)
	out := ansi.Strip(b.String())
	if !strings.Contains(out, "self serve business prolite") || !strings.Contains(out, "workspace owner credits depleted") {
		t.Fatalf("unexpected:\n%s", out)
	}
}

func TestPatch54_RejectsPathSeat(t *testing.T) {
	if loadSeatUsage("../x") != nil || loadSeatUsage("a/b") != nil {
		t.Fatal("seat names with path separators must not be read")
	}
}

// The Usage and Checked lines read this machine's seat-usage file for a local
// session's account. A remote row is drawn by renderRemotePreview, and its
// Account names a slot on the remote host, whose readings are not on this machine.
func TestPatch54_RemoteSessionNotApplicable(t *testing.T) {
	t.Skip("RemoteSession N/A: renderSeatUsageLines takes a local *session.Instance and reads this machine's seat-usage file; remote rows are drawn by renderRemotePreview and their Account names a slot on the remote host")
}
