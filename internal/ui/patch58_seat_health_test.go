package ui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// p58Now is 15 minutes after the health files' generated_at below.
var p58Now = time.Date(2026, 12, 3, 8, 30, 0, 0, time.UTC)

const (
	p58Fresh = "2026-12-03T08:15:02.123Z" // 15m before p58Now
	p58Stale = "2026-12-03T05:00:00Z"     // 3.5h before p58Now
)

// p58Dir points the seat-usage folder and the clock at a fresh test state and
// writes the given files (name without .json -> body).
func p58Dir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	prevDir, prevNow := seatUsageDir, seatUsageNow
	seatUsageDir = func() string { return dir }
	seatUsageNow = func() time.Time { return p58Now }
	resetSeatHealthScan()
	t.Cleanup(func() {
		seatUsageDir, seatUsageNow = prevDir, prevNow
		resetSeatHealthScan()
	})
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// p58Record is a seat file with one fresh week reading and the given health
// JSON ("" = no health key).
func p58Record(seat, provider, health string) string {
	h := ""
	if health != "" {
		h = `,"health":` + health
	}
	return `{"seat":"` + seat + `","provider":"` + provider + `","email":"a@x.com","plan":"Max",
	 "windows":[{"name":"seven_day","label":"week","used_pct":30,"resets_at":"2026-12-08T10:00:00Z","observed_at":"2026-12-03T08:10:00Z"}],
	 "usage_observed_at":"2026-12-03T08:10:00Z","checked_at":"2026-12-03T08:20:00Z"` + h + `}`
}

// p58Health is a health entry; alert, signed_in, login warn and generated_at vary.
func p58Health(provider, alert, signedIn string, warn bool, generated string) string {
	w := "false"
	if warn {
		w = "true"
	}
	login := `{"at":"2026-11-05T10:00:00Z","source":"login-command","age_days":27.9,"warn":` + w + `}`
	if provider == "codex" {
		login = `{"at":null,"source":null,"age_days":null,"warn":false}`
	}
	probe := `{"state":"ok","last_ok_at":"2026-12-03T08:15:01Z","last_attempt_at":"2026-12-03T08:15:01Z","failing_since":null,"failures":0,"detail":""}`
	if alert == "probe_failing" {
		probe = `{"state":"failing","last_ok_at":"2026-12-03T05:00:00Z","last_attempt_at":"2026-12-03T08:15:01Z","failing_since":"2026-12-03T06:10:00Z","failures":9,"detail":"timeout"}`
	}
	return `{"provider":"` + provider + `","enabled":true,"signed_in":` + signedIn + `,"sign_in_note":"",
	 "sign_in_changed_at":"2026-12-03T04:48:52Z","probe":` + probe + `,"login":` + login + `,
	 "alert":"` + alert + `","alert_since":null,"generated_at":"` + generated + `"}`
}

func p58Preview(t *testing.T, seat, tool string, width int) string {
	t.Helper()
	var b strings.Builder
	renderSeatUsageLines(&b, &session.Instance{Tool: tool, Account: seat}, width)
	return b.String()
}

func p58Line(t *testing.T, out, label string) string {
	t.Helper()
	for _, l := range strings.Split(ansi.Strip(out), "\n") {
		if strings.HasPrefix(l, label) {
			return l
		}
	}
	return ""
}

// --- preview ----------------------------------------------------------------

func TestPatch58_NoHealthOrHealthyIsByteIdentical(t *testing.T) {
	render := func(health string) string {
		p58Dir(t, map[string]string{"claude-2": p58Record("claude-2", "claude", health)})
		return p58Preview(t, "claude-2", "claude", 120)
	}
	base := render("")
	if !strings.Contains(ansi.Strip(base), "week 70% left (resets ") {
		t.Fatalf("baseline lost its usage line:\n%s", base)
	}
	for _, h := range []string{
		"null",
		p58Health("claude", "ok", "true", false, p58Fresh),
		p58Health("claude", "ok", "true", false, p58Stale),
		`{"alert":null,"probe":null,"login":null,"signed_in":null,"generated_at":null}`,
		`{}`,
	} {
		if got := render(h); got != base {
			t.Fatalf("health %s changed the preview:\n%q\nwant\n%q", h, got, base)
		}
	}
}

func TestPatch58_SignedOutClaudeWithOldReading(t *testing.T) {
	p58Dir(t, map[string]string{"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh))})
	out := p58Preview(t, "claude-2", "claude", 120)
	usage := p58Line(t, out, "Usage:")
	if !strings.HasPrefix(usage, "Usage:   signed out, run /login") || !strings.Contains(usage, "last reading ") {
		t.Fatalf("usage line: %q", usage)
	}
	if strings.Contains(ansi.Strip(out), "% left") {
		t.Fatalf("a signed-out seat must not show a window as left:\n%s", ansi.Strip(out))
	}
	if strings.Contains(usage, "as of") {
		t.Fatalf("fresh health needs no as-of: %q", usage)
	}
	if p58Line(t, out, "Account:") == "" {
		t.Fatalf("account line must stay:\n%s", ansi.Strip(out))
	}
}

func TestPatch58_SignedOutWithoutReading(t *testing.T) {
	p58Dir(t, map[string]string{"claude-9": `{"seat":"claude-9","provider":"claude","windows":[],"usage_observed_at":null,
	 "checked_at":"2026-12-03T08:20:00Z","health":` + p58Health("claude", "signed_out", "false", false, p58Fresh) + `}`})
	usage := p58Line(t, p58Preview(t, "claude-9", "claude", 120), "Usage:")
	if usage != "Usage:   signed out, run /login" {
		t.Fatalf("usage line: %q", usage)
	}
}

func TestPatch58_SignedOutCodex(t *testing.T) {
	p58Dir(t, map[string]string{"codex-3": p58Record("codex-3", "codex", p58Health("codex", "signed_out", "false", false, p58Fresh))})
	usage := p58Line(t, p58Preview(t, "codex-3", "codex", 120), "Usage:")
	if !strings.HasPrefix(usage, "Usage:   signed out, run codex login") {
		t.Fatalf("usage line: %q", usage)
	}
}

func TestPatch58_ProbeFailingKeepsWindowsAndSaysSince(t *testing.T) {
	p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58Health("claude", "probe_failing", "true", false, p58Fresh))})
	out := p58Preview(t, "claude-5", "claude", 120)
	if !strings.Contains(p58Line(t, out, "Usage:"), "week 70% left") {
		t.Fatalf("windows must be drawn as today:\n%s", ansi.Strip(out))
	}
	health := p58Line(t, out, "Health:")
	want := "Health:  usage check failing since " + seatClock(time.Date(2026, 12, 3, 6, 10, 0, 0, time.UTC), p58Now)
	if health != want {
		t.Fatalf("health line %q, want %q", health, want)
	}
}

func TestPatch58_LoginWarning(t *testing.T) {
	p58Dir(t, map[string]string{"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Fresh))})
	out := p58Preview(t, "claude-7", "claude", 120)
	if h := p58Line(t, out, "Health:"); h != "Health:  login 27 days old, run /login soon" {
		t.Fatalf("health line %q", h)
	}
	if !strings.Contains(p58Line(t, out, "Usage:"), "week 70% left") {
		t.Fatalf("usage must be unchanged:\n%s", ansi.Strip(out))
	}
}

func TestPatch58_LoginWarningWithUnknownAge(t *testing.T) {
	p58Dir(t, map[string]string{"claude-7": p58Record("claude-7", "claude",
		`{"alert":"ok","signed_in":true,"login":{"at":null,"age_days":null,"warn":true},"generated_at":"`+p58Fresh+`"}`)})
	if h := p58Line(t, p58Preview(t, "claude-7", "claude", 120), "Health:"); h != "Health:  login near its end, run /login soon" {
		t.Fatalf("health line %q", h)
	}
}

// p58LoginHealth is fresh health with alert and the given login object.
func p58LoginHealth(alert, login string) string {
	probe := `{"state":"ok","failures":0,"detail":""}`
	if alert == "probe_failing" {
		probe = `{"state":"failing","failing_since":"2026-12-03T06:10:00Z","failures":9,"detail":"timeout"}`
	}
	return `{"provider":"claude","enabled":true,"signed_in":true,"probe":` + probe + `,"login":` + login +
		`,"alert":"` + alert + `","alert_since":null,"generated_at":"` + p58Fresh + `"}`
}

const (
	p58EndsAhead = `{"at":"2026-11-05T10:00:00Z","source":"login-command","age_days":27.9,"ends_at":"2026-12-05T21:05:00Z","days_left":2.5,"warn":true}`
	p58Ended     = `{"at":"2026-11-05T10:00:00Z","source":"login-command","age_days":27.9,"ends_at":"2026-12-03T08:00:00Z","days_left":-0.0,"warn":true}`
)

var (
	p58EndAhead = time.Date(2026, 12, 5, 21, 5, 0, 0, time.UTC)
	p58EndPast  = time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
)

// Contract 5.D: a known end still ahead, at full width and in a 41-cell pane.
func TestPatch58_LoginEndsAhead(t *testing.T) {
	p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58LoginHealth("ok", p58EndsAhead))})
	u := loadSeatUsage("claude-5")
	text, tone := seatHealthNote(u, p58Now)
	want := "login ends " + seatClock(p58EndAhead, p58Now) + ", run /login before then"
	if text != want || tone != seatToneWarn {
		t.Fatalf("note %q tone %v, want %q warning", text, tone, want)
	}
	if h := p58Line(t, p58Preview(t, "claude-5", "claude", 120), "Health:"); h != "Health:  "+want {
		t.Fatalf("health line %q", h)
	}
	out := ansi.Strip(p58Preview(t, "claude-5", "claude", 41))
	h := p58Line(t, out, "Health:")
	if !strings.HasPrefix(h, "Health:  login ends ") || !strings.HasSuffix(h, "…") || cellWidth(h) > 41 {
		t.Fatalf("narrow health line %q", h)
	}
}

// Contract 5.D: the end reached by the deck's own clock (exactly now counts).
func TestPatch58_LoginEnded(t *testing.T) {
	for _, login := range []string{p58Ended, strings.Replace(p58Ended, "2026-12-03T08:00:00Z", "2026-12-03T08:30:00Z", 1)} {
		p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58LoginHealth("ok", login))})
		end, _ := parseSeatTime(strings.Split(strings.Split(login, `"ends_at":"`)[1], `"`)[0])
		text, tone := seatHealthNote(loadSeatUsage("claude-5"), p58Now)
		want := "login ended " + seatClock(end, p58Now) + ", run /login"
		if text != want || tone != seatToneError {
			t.Fatalf("note %q tone %v, want %q error", text, tone, want)
		}
		if h := p58Line(t, p58Preview(t, "claude-5", "claude", 120), "Health:"); h != "Health:  "+want {
			t.Fatalf("health line %q", h)
		}
		out := ansi.Strip(p58Preview(t, "claude-5", "claude", 41))
		if h := p58Line(t, out, "Health:"); !strings.HasPrefix(h, "Health:  login ended ") || cellWidth(h) > 41 {
			t.Fatalf("narrow health line %q", h)
		}
	}
}

// An end more than six days off is a date, via seatClock.
func TestPatch58_LoginEndsFarAheadIsADate(t *testing.T) {
	login := strings.Replace(p58EndsAhead, "2026-12-05T21:05:00Z", "2026-12-12T21:05:00Z", 1)
	p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58LoginHealth("ok", login))})
	text, _ := seatHealthNote(loadSeatUsage("claude-5"), p58Now)
	end := time.Date(2026, 12, 12, 21, 5, 0, 0, time.UTC)
	if want := "login ends " + end.Local().Format("Jan 2 15:04") + ", run /login before then"; text != want {
		t.Fatalf("note %q, want %q", text, want)
	}
}

// ends_at / days_left of the wrong type drop only themselves: the age wording
// and the rest of the health text still draw.
func TestPatch58_LoginEndsAtWrongType(t *testing.T) {
	login := `{"at":"2026-11-05T10:00:00Z","age_days":27.9,"ends_at":1765000000000,"days_left":"soon","warn":true}`
	p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58LoginHealth("probe_failing", login))})
	for _, w := range []int{120, 41} {
		out := ansi.Strip(p58Preview(t, "claude-5", "claude", w))
		h := p58Line(t, out, "Health:")
		if w == 120 && h != "Health:  usage check failing since "+seatClock(time.Date(2026, 12, 3, 6, 10, 0, 0, time.UTC), p58Now)+" · login 27 days old, run /login soon" {
			t.Fatalf("health line %q", h)
		}
		if !strings.HasPrefix(h, "Health:  usage check failing") || p58Line(t, out, "Account:") == "" {
			t.Fatalf("width %d:\n%s", w, out)
		}
	}
}

func TestPatch58_BadgeLoginEnd(t *testing.T) {
	p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58LoginHealth("ok", p58EndsAhead))})
	c, tone := seatBadgeCandidates(seatAttention())
	if want := "! claude-5 login ends " + seatClock(p58EndAhead, p58Now); len(c) != 2 || c[0] != want || c[1] != "! claude-5" || tone != seatToneWarn {
		t.Fatalf("badge %q tone %v, want %q warning", c, tone, want)
	}
	p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58LoginHealth("ok", p58Ended))})
	c, tone = seatBadgeCandidates(seatAttention())
	if want := "! claude-5 login ended " + seatClock(p58EndPast, p58Now); len(c) != 2 || c[0] != want || tone != seatToneError {
		t.Fatalf("badge %q tone %v, want %q error", c, tone, want)
	}
	// Several: an ended login makes the badge an error and sorts with errors.
	p58Dir(t, map[string]string{
		"claude-1": p58Record("claude-1", "claude", p58LoginHealth("ok", p58EndsAhead)),
		"claude-5": p58Record("claude-5", "claude", p58LoginHealth("ok", p58Ended)),
		"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Fresh)),
	})
	c, tone = seatBadgeCandidates(seatAttention())
	if tone != seatToneError || len(c) == 0 || c[0] != "! 3 seats: claude-5, claude-1, claude-7" {
		t.Fatalf("badge %q tone %v", c, tone)
	}
	// Several, none ended: a warning.
	p58Dir(t, map[string]string{
		"claude-1": p58Record("claude-1", "claude", p58LoginHealth("ok", p58EndsAhead)),
		"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Fresh)),
	})
	if c, tone = seatBadgeCandidates(seatAttention()); tone != seatToneWarn || len(c) == 0 || c[0] != "! 2 seats: claude-1, claude-7" {
		t.Fatalf("badge %q tone %v", c, tone)
	}
}

func TestPatch58_ProbeFailingAndLoginWarningShareOneLine(t *testing.T) {
	p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58Health("claude", "probe_failing", "true", true, p58Fresh))})
	h := p58Line(t, p58Preview(t, "claude-5", "claude", 200), "Health:")
	if !strings.Contains(h, "usage check failing since ") || !strings.Contains(h, " · login 27 days old, run /login soon") {
		t.Fatalf("health line %q", h)
	}
}

func TestPatch58_OldHealthSaysAsOf(t *testing.T) {
	asOf := " (as of " + seatClock(time.Date(2026, 12, 3, 5, 0, 0, 0, time.UTC), p58Now) + ")"
	p58Dir(t, map[string]string{
		"claude-2": p58RecordAt("claude-2", p58Health("claude", "signed_out", "false", false, p58Stale), "2026-12-03T04:00:00Z"),
		"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Stale)),
	})
	if u := p58Line(t, p58Preview(t, "claude-2", "claude", 200), "Usage:"); !strings.HasPrefix(u, "Usage:   signed out, run /login"+asOf) {
		t.Fatalf("usage line %q, want the as-of %q", u, asOf)
	}
	if h := p58Line(t, p58Preview(t, "claude-7", "claude", 200), "Health:"); h != "Health:  login 27 days old, run /login soon"+asOf {
		t.Fatalf("health line %q", h)
	}
}

func TestPatch58_NarrowPaneTruncates(t *testing.T) {
	p58Dir(t, map[string]string{
		"claude-5": p58Record("claude-5", "claude", p58Health("claude", "probe_failing", "true", true, p58Stale)),
		"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Stale)),
		"claude-2": p58RecordAt("claude-2", p58Health("claude", "signed_out", "false", false, p58Stale), "2026-12-03T04:00:00Z"),
	})
	for _, w := range []int{41, 45} {
		prefix := map[string]string{
			"claude-5": "Health:  usage check failing",
			"claude-7": "Health:  login 27 days old",
			"claude-2": "Usage:   signed out, run /login",
		}
		for seat, want := range prefix {
			out := ansi.Strip(p58Preview(t, seat, "claude", w))
			for i, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
				if cellWidth(l) > w {
					t.Fatalf("%s width %d: line %d too wide (%d): %q", seat, w, i, cellWidth(l), l)
				}
			}
			if l := p58Line(t, out, strings.SplitN(want, " ", 2)[0]); !strings.HasPrefix(l, want) || !strings.HasSuffix(l, "…") {
				t.Fatalf("%s width %d: line %q", seat, w, l)
			}
		}
	}
}

// The contract's signed-out text wins over "no reading since reset".
func TestPatch58_SignedOutBeatsAllWindowsReset(t *testing.T) {
	p58Dir(t, map[string]string{"claude-2": `{"seat":"claude-2","provider":"claude",
	 "windows":[{"name":"seven_day","label":"week","used_pct":99,"resets_at":"2026-12-01T10:00:00Z","observed_at":"2026-11-28T15:13:59Z"}],
	 "usage_observed_at":"2026-11-28T15:13:59Z","health":` + p58Health("claude", "signed_out", "false", false, p58Fresh) + `}`})
	u := p58Line(t, p58Preview(t, "claude-2", "claude", 200), "Usage:")
	if !strings.HasPrefix(u, "Usage:   signed out, run /login · last reading ") || strings.Contains(u, "no reading since") {
		t.Fatalf("usage line %q", u)
	}
}

// A wrong type inside health must cost only that field, never the
// Account / Usage / Checked lines.
func TestPatch58_BadHealthFieldKeepsThePreview(t *testing.T) {
	for _, h := range []string{
		`{"alert":"signed_out","signed_in":false,"probe":[],"login":"x","generated_at":"` + p58Fresh + `"}`,
		`{"alert":"probe_failing","probe":{"failures":"9","failing_since":7},"generated_at":"` + p58Fresh + `"}`,
		`[1,2]`, `"text"`, `7`,
	} {
		p58Dir(t, map[string]string{"claude-2": p58Record("claude-2", "claude", h)})
		out := ansi.Strip(p58Preview(t, "claude-2", "claude", 120))
		if p58Line(t, out, "Account:") == "" || p58Line(t, out, "Checked:") == "" {
			t.Fatalf("health %s lost the preview:\n%s", h, out)
		}
	}
	p58Dir(t, map[string]string{"claude-2": p58Record("claude-2", "claude",
		`{"alert":"signed_out","signed_in":false,"probe":[],"generated_at":"`+p58Fresh+`"}`)})
	if u := p58Line(t, p58Preview(t, "claude-2", "claude", 120), "Usage:"); !strings.HasPrefix(u, "Usage:   signed out") {
		t.Fatalf("the good fields still count: %q", u)
	}
}

func TestPatch58_ToneErrorVersusWarning(t *testing.T) {
	cases := []struct {
		h    seatHealth
		want seatTone
	}{
		{seatHealth{Alert: "ok"}, seatToneNone},
		{seatHealth{Alert: "signed_out"}, seatToneError},
		{seatHealth{Alert: "probe_failing"}, seatToneError},
		{seatHealth{Alert: "ok", Login: &seatHealthLogin{Warn: true}}, seatToneWarn},
		{seatHealth{Alert: "probe_failing", Login: &seatHealthLogin{Warn: true}}, seatToneError},
		{seatHealth{Alert: "something_new"}, seatToneNone},
	}
	ahead := &seatHealthLogin{Warn: true, EndsAt: "2026-12-05T21:05:00Z"}
	ended := &seatHealthLogin{Warn: true, EndsAt: "2026-12-03T08:00:00Z"}
	cases = append(cases, []struct {
		h    seatHealth
		want seatTone
	}{
		{seatHealth{Alert: "ok", Login: ahead}, seatToneWarn},
		{seatHealth{Alert: "ok", Login: ended}, seatToneError},
		{seatHealth{Alert: "ok", Login: &seatHealthLogin{Warn: false, EndsAt: "2026-12-03T08:00:00Z"}}, seatToneNone},
	}...)
	for i, c := range cases {
		if got := c.h.tone(p58Now); got != c.want {
			t.Fatalf("case %d: tone %v, want %v", i, got, c.want)
		}
	}
}

// --- header badge -----------------------------------------------------------

func TestPatch58_BadgeNothingToShow(t *testing.T) {
	p58Dir(t, map[string]string{
		"claude-1": p58Record("claude-1", "claude", ""),
		"claude-2": p58Record("claude-2", "claude", p58Health("claude", "ok", "true", false, p58Fresh)),
		"claude-3": p58Record("claude-3", "claude", p58Health("claude", "signed_out", "false", false, p58Stale)), // too old
	})
	if items := seatAttention(); len(items) != 0 {
		t.Fatalf("nothing should need attention, got %+v", items)
	}
	if c, _ := seatBadgeCandidates(seatAttention()); len(c) != 0 {
		t.Fatalf("no badge expected, got %q", c)
	}
}

func TestPatch58_BadgeOneSeat(t *testing.T) {
	p58Dir(t, map[string]string{
		"claude-1": p58Record("claude-1", "claude", p58Health("claude", "ok", "true", false, p58Fresh)),
		"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh)),
	})
	c, tone := seatBadgeCandidates(seatAttention())
	if len(c) == 0 || c[0] != "! claude-2 signed out" || tone != seatToneError {
		t.Fatalf("badge %q tone %v", c, tone)
	}
	p58Dir(t, map[string]string{"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Fresh))})
	c, tone = seatBadgeCandidates(seatAttention())
	if len(c) == 0 || c[0] != "! claude-7 login 27 days old" || tone != seatToneWarn {
		t.Fatalf("login warning badge %q tone %v", c, tone)
	}
	p58Dir(t, map[string]string{"claude-5": p58Record("claude-5", "claude", p58Health("claude", "probe_failing", "true", false, p58Fresh))})
	if c, tone = seatBadgeCandidates(seatAttention()); len(c) == 0 || c[0] != "! claude-5 usage check failing" || tone != seatToneError {
		t.Fatalf("probe badge %q tone %v", c, tone)
	}
}

func TestPatch58_BadgeSeveralSeats(t *testing.T) {
	p58Dir(t, map[string]string{
		"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Fresh)),
		"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh)),
		"codex-3":  p58Record("codex-3", "codex", p58Health("codex", "signed_out", "false", false, p58Fresh)),
	})
	c, tone := seatBadgeCandidates(seatAttention())
	if tone != seatToneError {
		t.Fatalf("a signed-out seat makes the badge an error, got %v", tone)
	}
	want := []string{
		"! 3 seats: claude-2, codex-3, claude-7",
		"! 3 seats: claude-2, codex-3, …",
		"! 3 seats: claude-2, …",
		"! 3 seats",
	}
	if strings.Join(c, "|") != strings.Join(want, "|") {
		t.Fatalf("candidates\n%q\nwant\n%q", c, want)
	}
}

// The claude / codex alias records carry their owner's health: one login is
// one seat in the badge.
func TestPatch58_BadgeCountsAnAliasOnce(t *testing.T) {
	// One login is named once: a record that says it is the default alias of another seat (default_of) is skipped,
	// whatever its name. A seat named "codex" with its own login and no default_of is a seat like any other.
	h := p58Health("claude", "signed_out", "false", false, p58Fresh)
	cx := p58Health("codex", "signed_out", "false", false, p58Fresh)
	alias := func(seat, provider, owner string, health string) string {
		return strings.Replace(p58Record(seat, provider, health), `"seat":"`+seat+`",`, `"seat":"`+seat+`","default_of":"`+owner+`",`, 1)
	}
	seats := func(items []seatAttentionItem) []string {
		var out []string
		for _, it := range items {
			out = append(out, it.seat)
		}
		return out
	}

	p58Dir(t, map[string]string{
		"claude-1": p58Record("claude-1", "claude", h),
		"claude":   alias("claude", "claude", "claude-1", h),
		"codex-3":  p58Record("codex-3", "codex", cx),
		"codex":    p58Record("codex", "codex", cx),
	})
	if got := strings.Join(seats(seatAttention()), ","); got != "claude-1,codex,codex-3" {
		t.Fatalf("own codex seat: items %s, want claude-1,codex,codex-3", got)
	}

	p58Dir(t, map[string]string{
		"claude-1": p58Record("claude-1", "claude", h),
		"claude":   alias("claude", "claude", "claude-1", h),
		"codex-3":  p58Record("codex-3", "codex", cx),
		"codex":    alias("codex", "codex", "codex-3", cx),
	})
	if got := strings.Join(seats(seatAttention()), ","); got != "claude-1,codex-3" {
		t.Fatalf("codex alias of codex-3: items %s, want claude-1,codex-3", got)
	}
}

func TestPatch58_BadgeSurvivesBadFiles(t *testing.T) {
	dir := p58Dir(t, map[string]string{
		"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh)),
		"empty":    ``,
		"cut":      `{"seat":"cut","health":{"alert":"signed_o`,
		"nullh":    `{"seat":"nullh","health":null}`,
		"arr":      `[]`,
	})
	if err := os.MkdirAll(filepath.Join(dir, "archive"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "archive", "claude-9.20261101T000000Z.json"),
		[]byte(p58Record("claude-9", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "claude-4.json.tmp"), []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	items := seatAttention()
	if len(items) != 1 || items[0].seat != "claude-2" {
		t.Fatalf("items %+v", items)
	}
}

func TestPatch58_BadgeMissingFolder(t *testing.T) {
	p58Dir(t, nil)
	seatUsageDir = func() string { return filepath.Join(t.TempDir(), "nope") }
	resetSeatHealthScan()
	if items := seatAttention(); len(items) != 0 {
		t.Fatalf("items %+v", items)
	}
	seatUsageDir = func() string { return "" }
	resetSeatHealthScan()
	if items := seatAttention(); len(items) != 0 {
		t.Fatalf("items %+v", items)
	}
}

// The folder is scanned at most once per seatHealthScanTTL; a seat file
// changing in between is picked up on the next scan.
func TestPatch58_BadgeScanIsCached(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 8, 30, 0, 0, time.UTC)
	clock := t0
	prev := seatHealthScanNow
	seatHealthScanNow = func() time.Time { return clock }
	t.Cleanup(func() { seatHealthScanNow = prev })

	dir := p58Dir(t, map[string]string{"claude-1": p58Record("claude-1", "claude", "")})
	if len(seatAttention()) != 0 {
		t.Fatal("nothing yet")
	}
	if err := os.WriteFile(filepath.Join(dir, "claude-2.json"),
		[]byte(p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh))), 0o600); err != nil {
		t.Fatal(err)
	}
	clock = t0.Add(seatHealthScanTTL - time.Nanosecond)
	if len(seatAttention()) != 0 {
		t.Fatal("a new file just before the TTL must wait for the next scan")
	}
	clock = t0.Add(seatHealthScanTTL)
	if len(seatAttention()) != 1 {
		t.Fatal("the scan at the TTL must find it")
	}
}

// --- header line ------------------------------------------------------------

func p58HeaderLine(t *testing.T, h *Home) string {
	t.Helper()
	for _, l := range strings.Split(h.View(), "\n") {
		if strings.Contains(stripAnsi(l), "Agent Deck") {
			return l
		}
	}
	t.Fatal("no header line")
	return ""
}

func TestPatch58_HeaderUnchangedWithNothingToShow(t *testing.T) {
	home := providerTestHome(t)
	for _, files := range []map[string]string{
		nil,
		{"claude-1": p58Record("claude-1", "claude", p58Health("claude", "ok", "true", false, p58Fresh))},
		{"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Stale))},
	} {
		for _, w := range []int{200, 80} {
			home.width = w
			p58Dir(t, files)
			got := p58HeaderLine(t, home)
			seatUsageDir = func() string { return "" } // as before patch 58: no folder
			resetSeatHealthScan()
			if want := p58HeaderLine(t, home); got != want {
				t.Fatalf("width %d files %v: header changed\n%q\nwant\n%q", w, files, got, want)
			}
		}
	}
}

func TestPatch58_HeaderBadgeWideAndNarrow(t *testing.T) {
	home := providerTestHome(t)
	p58Dir(t, map[string]string{
		"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh)),
	})
	line := stripAnsi(p58HeaderLine(t, home))
	if !strings.Contains(line, "! claude-2 signed out") || !strings.Contains(line, "v"+Version) {
		t.Fatalf("wide header: %q", line)
	}
	if strings.Index(line, "! claude-2") > strings.Index(line, "v"+Version) {
		t.Fatalf("badge must sit before the version: %q", line)
	}
	for _, w := range []int{80, 60} {
		home.width, home.height = w, 24
		line = stripAnsi(p58HeaderLine(t, home))
		if cellWidth(line) > w {
			t.Fatalf("width %d: header is %d cells: %q", w, cellWidth(line), line)
		}
		if !strings.Contains(line, "v"+Version) || !strings.Contains(line, "Agent Deck") {
			t.Fatalf("width %d: header lost its fixed parts: %q", w, line)
		}
		if w == 80 && !strings.Contains(line, "! claude-2") {
			t.Fatalf("width 80 must still show the badge: %q", line)
		}
	}
}

// The badge takes free room first: where the header has room, the left part
// keeps everything it shows without a badge, and the badge shortens instead.
func TestPatch58_HeaderBadgeShortensBeforeTheLeftDegrades(t *testing.T) {
	home := providerTestHome(t)
	files := map[string]string{
		"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh)),
		"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Fresh)),
	}
	for _, w := range []int{200, 120, 95} {
		home.width = w
		p58Dir(t, nil)
		seatUsageDir = func() string { return "" }
		plain := stripAnsi(p58HeaderLine(t, home))
		p58Dir(t, files)
		withBadge := stripAnsi(p58HeaderLine(t, home))
		left, _, _ := strings.Cut(plain, "  v"+Version)
		left = strings.TrimRight(left, " ")
		if !strings.HasPrefix(withBadge, left) {
			t.Fatalf("width %d: badge cost the left part\nwithout: %q\nwith:    %q", w, plain, withBadge)
		}
		long := "! 2 seats: claude-2, claude-7  v" + Version
		short := "! 2 seats  v" + Version
		if w >= 120 && !strings.Contains(withBadge, long) {
			t.Fatalf("width %d: room for the long badge: %q", w, withBadge)
		}
		if w == 95 && (strings.Contains(withBadge, "! 2 seats:") || !strings.Contains(withBadge, short)) {
			t.Fatalf("width 95: the badge must shorten to %q, not keep names: %q", short, withBadge)
		}
	}
}

// Contract 6.M: the header fits a fixed number of times per frame, whatever
// the number of seats, and picks the same badge as before.
func TestPatch58_HeaderFitCountDoesNotGrowWithSeats(t *testing.T) {
	count := func(n, width int) (int, string) {
		files := map[string]string{}
		for i := 0; i < n; i++ {
			s := "claude-" + strconv.Itoa(10+i)
			files[s] = p58Record(s, "claude", p58Health("claude", "signed_out", "false", false, p58Fresh))
		}
		p58Dir(t, files)
		h := &Home{width: width}
		calls := 0
		fit := func(right string) headerLine1 {
			calls++
			// A left part of 60 cells that degrades to 40 when the right is long.
			if 60+lipgloss.Width(right)+2 <= width {
				return headerLine1{left: strings.Repeat("x", 60)}
			}
			return headerLine1{left: strings.Repeat("y", 40)}
		}
		_, right := h.fitHeaderWithSeatBadge("v1", fit)
		return calls, ansi.Strip(right)
	}
	for _, width := range []int{200, 90, 70} {
		c2, r2 := count(2, width)
		c8, r8 := count(8, width)
		if c2 != c8 || c2 > 2 {
			t.Fatalf("width %d: %d fits with 2 seats, %d with 8", width, c2, c8)
		}
		t.Logf("width %d: %d fits; right %q / %q", width, c2, r2, r8)
	}
	if _, r := count(2, 200); r != "! 2 seats: claude-10, claude-11  v1" {
		t.Fatalf("wide: %q", r)
	}
	if _, r := count(8, 70); r != "! 8 seats  v1" {
		t.Fatalf("narrow (left degrades for the shortest): %q", r)
	}
}

// Contract 6.M: the badge scan skips a seat file over 1 MiB without reading it.
func TestPatch58_BadgeSkipsHugeFile(t *testing.T) {
	big := strings.Replace(p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh)),
		`"seat":"claude-2",`, `"seat":"claude-2","pad":"`+strings.Repeat("x", 1<<20)+`",`, 1)
	p58Dir(t, map[string]string{
		"claude-2": big,
		"claude-3": p58Record("claude-3", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh)),
	})
	items := seatAttention()
	if len(items) != 1 || items[0].seat != "claude-3" {
		t.Fatalf("items %+v", items)
	}
}

// p58RecordAt is p58Record with every reading at the given time.
func p58RecordAt(seat, health, observed string) string {
	return strings.ReplaceAll(p58Record(seat, "claude", health), "2026-12-03T08:10:00Z", observed)
}

// Contract 6.J: a reading newer than the health wins, in the preview and in
// the badge; one not newer leaves the signed-out text.
func TestPatch58_NewerReadingBeatsSignedOut(t *testing.T) {
	health := p58Health("claude", "signed_out", "false", false, "2026-12-03T08:15:00Z")
	for _, c := range []struct {
		observed  string
		signedOut bool
	}{
		{"2026-12-03T08:20:00Z", false},
		{"2026-12-03T08:15:00Z", true},
		{"2026-12-03T08:14:00Z", true},
	} {
		p58Dir(t, map[string]string{"claude-2": p58RecordAt("claude-2", health, c.observed)})
		u := p58Line(t, p58Preview(t, "claude-2", "claude", 200), "Usage:")
		if got := strings.HasPrefix(u, "Usage:   signed out"); got != c.signedOut {
			t.Fatalf("reading %s: usage line %q", c.observed, u)
		}
		if !c.signedOut && !strings.Contains(u, "week 70% left") {
			t.Fatalf("reading %s: the usual line must be drawn: %q", c.observed, u)
		}
		if n := len(seatAttention()); (n == 1) != c.signedOut {
			t.Fatalf("reading %s: %d badge items", c.observed, n)
		}
	}
	// Contract 8.C: usage_observed_at alone is not a reading. With no window, a
	// newer usage_observed_at leaves the seat signed out, in the preview and the badge.
	noWin := strings.Replace(p58RecordAt("claude-2", health, "2026-12-03T08:25:00Z"),
		`"windows":[{"name":"seven_day","label":"week","used_pct":30,"resets_at":"2026-12-08T10:00:00Z","observed_at":"2026-12-03T08:25:00Z"}]`,
		`"windows":[]`, 1)
	if !strings.Contains(noWin, `"windows":[]`) {
		t.Fatalf("fixture: windows not emptied: %s", noWin)
	}
	p58Dir(t, map[string]string{"claude-2": noWin})
	if u := p58Line(t, p58Preview(t, "claude-2", "claude", 200), "Usage:"); !strings.HasPrefix(u, "Usage:   signed out") {
		t.Fatalf("no window, newer usage_observed_at: usage line %q", u)
	}
	if n := len(seatAttention()); n != 1 {
		t.Fatalf("no window, newer usage_observed_at: %d badge items, want 1", n)
	}
	// Only a window's own observed_at newer than the health counts too.
	rec := strings.Replace(p58RecordAt("claude-2", health, "2026-12-03T08:00:00Z"),
		`"observed_at":"2026-12-03T08:00:00Z"`, `"observed_at":"2026-12-03T08:25:00Z"`, 1)
	p58Dir(t, map[string]string{"claude-2": rec})
	if u := p58Line(t, p58Preview(t, "claude-2", "claude", 200), "Usage:"); strings.Contains(u, "signed out") {
		t.Fatalf("a newer window reading must win: %q", u)
	}
}

// Contract 6.K: health with no readable time says so in the preview, and the
// badge ignores it.
func TestPatch58_UnknownHealthTime(t *testing.T) {
	for _, gen := range []string{`null`, `"yesterday"`, `7`} {
		health := strings.Replace(p58Health("claude", "signed_out", "false", false, "X"), `"X"`, gen, 1)
		warn := strings.Replace(p58Health("claude", "ok", "true", true, "X"), `"X"`, gen, 1)
		p58Dir(t, map[string]string{
			"claude-2": p58RecordAt("claude-2", health, "2026-12-03T04:00:00Z"),
			"claude-7": p58Record("claude-7", "claude", warn),
		})
		if u := p58Line(t, p58Preview(t, "claude-2", "claude", 200), "Usage:"); !strings.HasPrefix(u, "Usage:   signed out, run /login (time unknown) · last reading ") {
			t.Fatalf("generated_at %s: usage line %q", gen, u)
		}
		if h := p58Line(t, p58Preview(t, "claude-7", "claude", 200), "Health:"); h != "Health:  login 27 days old, run /login soon (time unknown)" {
			t.Fatalf("generated_at %s: health line %q", gen, h)
		}
		if n := len(seatAttention()); n != 0 {
			t.Fatalf("generated_at %s: the badge must ignore it, got %d", gen, n)
		}
	}
}

// TestPatch58_Examples logs rendered examples (go test -v) for review.
func TestPatch58_Examples(t *testing.T) {
	p58Dir(t, map[string]string{
		"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh)),
		"claude-5": p58Record("claude-5", "claude", p58Health("claude", "probe_failing", "true", true, p58Stale)),
		"codex-3":  p58Record("codex-3", "codex", p58Health("codex", "signed_out", "false", false, p58Stale)),
		"claude-7": p58Record("claude-7", "claude", p58Health("claude", "ok", "true", true, p58Fresh)),
		"claude-8": p58Record("claude-8", "claude", p58LoginHealth("ok", p58EndsAhead)),
		"claude-9": p58Record("claude-9", "claude", p58LoginHealth("ok", p58Ended)),
	})
	for _, w := range []int{100, 41} {
		for _, s := range []string{"claude-2", "claude-5", "codex-3", "claude-7", "claude-8", "claude-9"} {
			t.Logf("preview %s width %d:\n%s", s, w, ansi.Strip(p58Preview(t, s, "claude", w)))
		}
	}
	home := providerTestHome(t)
	for _, w := range []int{200, 120, 80, 60} {
		home.width = w
		t.Logf("header width %d: %q", w, stripAnsi(p58HeaderLine(t, home)))
	}
}

// The status chips stay clickable where they were: the badge sits on the right.
func TestPatch58_HeaderBadgeKeepsChipHitboxes(t *testing.T) {
	home := providerTestHome(t)
	p58Dir(t, nil)
	seatUsageDir = func() string { return "" }
	_ = home.View()
	before := append([]statusChipHitbox(nil), home.chipHitboxes...)
	p58Dir(t, map[string]string{"claude-2": p58Record("claude-2", "claude", p58Health("claude", "signed_out", "false", false, p58Fresh))})
	_ = home.View()
	var a, b []statusChipHitbox
	for _, hb := range before {
		if hb.y == statusChipSummaryY {
			a = append(a, hb)
		}
	}
	for _, hb := range home.chipHitboxes {
		if hb.y == statusChipSummaryY {
			b = append(b, hb)
		}
	}
	if len(a) == 0 || len(a) != len(b) {
		t.Fatalf("summary chips %d before, %d after", len(a), len(b))
	}
	for i := range a {
		if a[i].status != b[i].status || a[i].x0 != b[i].x0 || a[i].x1 != b[i].x1 {
			t.Fatalf("chip %d moved: %+v -> %+v", i, a[i], b[i])
		}
	}
}

// The seat health lines are drawn by the local preview for a local session,
// from this machine's seat-usage files. A remote row is drawn by
// renderRemotePreview, and the header badge is global, not a row action.
func TestPatch58_RemoteSessionNotApplicable(t *testing.T) {
	t.Skip("RemoteSession N/A: the seat health lines are drawn only by renderPreviewPane for a local *session.Instance from this machine's seat-usage files; a remote row is drawn by renderRemotePreview and its Account names a slot on the remote host whose health is not on this machine; the header badge is global, not a row action")
}
