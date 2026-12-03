package ui

// Patch 54 (seat usage in the preview). Under the PREVIEW tool header
// ("Claude @claude-c0e6cb2b") the pane shows the seat's subscription account,
// how much of each usage window is left with its reset time, and when that
// was observed. The data is ~/.agent-deck/seat-usage/<seat>.json, written by
// ~/.agent-deck/bin/seat-usage-refresh: every 15 minutes by seat-usage-refresh.timer,
// and by agent-deck itself after a seat switch (session.SwitchAttempt.Finish).
// No file, no lines: the section looks as it did before.
//
// The file holds readings, not the present: a seat nobody can read (signed
// out, or its probe failing) keeps its last one. So each window is judged
// against the clock here. Past its reset time it is "reset ..., no reading
// since" instead of a percentage, and one read more than seatWindowLag before
// the newest says when.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

type seatUsageWindow struct {
	Name       string  `json:"name"`
	Label      string  `json:"label"`
	UsedPct    float64 `json:"used_pct"`
	ResetsAt   string  `json:"resets_at"`
	ObservedAt string  `json:"observed_at"`
}

type seatUsage struct {
	Seat            string            `json:"seat"`
	Provider        string            `json:"provider"`
	Email           string            `json:"email"`
	Plan            string            `json:"plan"`
	Windows         []seatUsageWindow `json:"windows"`
	UsageObservedAt string            `json:"usage_observed_at"`
	CheckedAt       string            `json:"checked_at"`
	Note            string            `json:"note"`
	Credits         float64           `json:"credits"`
	Health          *seatHealth       `json:"health"`     // Patch 58
	DefaultOf       string            `json:"default_of"` // Patch 58: set on an alias record ("claude", "codex")
}

// seatUsageDir is overridable in tests.
var seatUsageDir = func() string {
	dir, err := agentpaths.LegacyDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "seat-usage")
}

var seatUsageCache struct {
	sync.Mutex
	entries map[string]seatUsageEntry
}

type seatUsageEntry struct {
	mtime time.Time
	usage *seatUsage
}

// loadSeatUsage returns the seat's usage file, re-reading it only when its
// mtime changed, so rendering the preview never parses JSON per frame.
func loadSeatUsage(seat string) *seatUsage {
	if seat == "" || strings.ContainsAny(seat, `/\`) || strings.HasPrefix(seat, ".") {
		return nil
	}
	dir := seatUsageDir()
	if dir == "" {
		return nil
	}
	path := filepath.Join(dir, seat+".json")
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	seatUsageCache.Lock()
	defer seatUsageCache.Unlock()
	if seatUsageCache.entries == nil {
		seatUsageCache.entries = map[string]seatUsageEntry{}
	}
	if e, ok := seatUsageCache.entries[path]; ok && e.mtime.Equal(st.ModTime()) {
		return e.usage
	}
	var u *seatUsage
	if data, err := os.ReadFile(path); err == nil {
		var v seatUsage
		if json.Unmarshal(data, &v) == nil {
			u = &v
		}
	}
	seatUsageCache.entries[path] = seatUsageEntry{mtime: st.ModTime(), usage: u}
	return u
}

// previewSeatName is the seat previewSeatSuffix names, without the " @".
func previewSeatName(inst *session.Instance) string {
	return strings.TrimPrefix(previewSeatSuffix(inst), " @")
}

var seatUsageNow = time.Now

// renderSeatUsageLines writes the Account / Usage / Checked lines for the
// selected session's seat, each fitted to width.
func renderSeatUsageLines(b *strings.Builder, inst *session.Instance, width int) {
	u := loadSeatUsage(previewSeatName(inst))
	if u == nil {
		return
	}
	labelStyle := lipgloss.NewStyle().Foreground(ColorText)
	valueStyle := lipgloss.NewStyle().Foreground(ColorText)
	dim := lipgloss.NewStyle().Foreground(ColorTextDim)
	now := seatUsageNow()
	line := func(label, value string, style lipgloss.Style) {
		room := max(1, width-cellWidth(label))
		b.WriteString(labelStyle.Render(label))
		b.WriteString(style.Render(cellTruncate(value, room, "…")))
		b.WriteString("\n")
	}

	if u.Email != "" || u.Plan != "" {
		acct := u.Email
		if u.Plan != "" {
			if acct != "" {
				acct += " · "
			}
			acct += seatPlanLabel(u.Plan)
		}
		line("Account: ", acct, valueStyle)
	}

	parts := make([]string, 0, len(u.Windows)+2)
	newest := seatNewestReading(u)
	windows := u.Windows
	if resets := seatAllWindowsReset(u, now); resets != nil {
		// Every window is past its reset: say it once, key words first. One
		// "<label> reset <clock>, no reading since" per window left only the
		// first in a 45-80 cell pane.
		parts = append(parts, "no reading since reset ("+strings.Join(resets, " · ")+")")
		windows = nil
	}
	for _, w := range windows {
		reset, hasReset, passed := seatWindowReset(w, now)
		if passed {
			// The reading is from before this reset: what is left now is not known.
			parts = append(parts, fmt.Sprintf("%s reset %s, no reading since", w.Label, seatClock(reset, now)))
			continue
		}
		left := math.Max(0, 100-w.UsedPct)
		p := fmt.Sprintf("%s %s left", w.Label, trimPct(left))
		var notes []string
		if hasReset {
			notes = append(notes, "resets "+seatClock(reset, now))
		}
		if obs, ok := parseSeatTime(w.ObservedAt); ok && newest.Sub(obs) > seatWindowLag {
			notes = append(notes, "as of "+seatClock(obs, now))
		}
		if len(notes) > 0 {
			p += " (" + strings.Join(notes, ", ") + ")"
		}
		parts = append(parts, p)
	}
	if u.Credits > 0 {
		parts = append(parts, fmt.Sprintf("credits %.0f", u.Credits))
	}
	if u.Note != "" && !seatNoteStale(u, now) {
		parts = append(parts, u.Note)
	}
	usage := strings.Join(parts, " · ")
	if usage == "" {
		usage = "no usage reading yet"
	}
	style := valueStyle
	if seatUsageExhausted(u, now) {
		style = lipgloss.NewStyle().Foreground(ColorYellow)
	}
	usage, style = seatHealthUsage(u, now, usage, style) // Patch 58
	line("Usage:   ", usage, style)
	renderSeatHealthLine(u, now, line) // Patch 58

	checked := ""
	if t, ok := parseSeatTime(u.UsageObservedAt); ok {
		checked = "usage as of " + seatClock(t, now) + " (" + seatAgo(now.Sub(t)) + ")"
	}
	if t, ok := parseSeatTime(u.CheckedAt); ok {
		if checked != "" {
			checked += " · "
		}
		checked += "refreshed " + seatClock(t, now)
	}
	if checked != "" {
		line("Checked: ", checked, dim)
	}
}

func seatUsageExhausted(u *seatUsage, now time.Time) bool {
	if u.Note != "" && !seatNoteStale(u, now) {
		return true
	}
	for _, w := range u.Windows {
		if _, _, passed := seatWindowReset(w, now); w.UsedPct >= 100 && !passed {
			return true
		}
	}
	return false
}

// seatNoteStale: the note (Codex's rate_limit_reached_type, copied from the
// newest session log) predates the reset of every window, so it no longer
// holds. A window with no known reset keeps the note: it may be the one the
// limit was reached on.
func seatNoteStale(u *seatUsage, now time.Time) bool {
	return seatAllWindowsReset(u, now) != nil
}

// seatAllWindowsReset is "<label> <reset clock>" per window when the seat has
// windows and every one is past its reset, else nil. A window with no known
// reset is never past it.
func seatAllWindowsReset(u *seatUsage, now time.Time) []string {
	if len(u.Windows) == 0 {
		return nil
	}
	out := make([]string, 0, len(u.Windows))
	for _, w := range u.Windows {
		reset, _, passed := seatWindowReset(w, now)
		if !passed {
			return nil
		}
		out = append(out, w.Label+" "+seatClock(reset, now))
	}
	return out
}

// seatWindowLag is how much older than the seat's newest reading a window's
// own reading may be before the Usage line says when it was taken: the
// "usage as of" time on the Checked line is the newest reading only. Jev
// stops trusting a /usage probe after the same hour.
const seatWindowLag = time.Hour

// seatWindowReset is the window's reset time, whether it is known, and whether
// it has already passed. A reading from before the reset describes the
// previous window, so it says nothing about what is left now.
func seatWindowReset(w seatUsageWindow, now time.Time) (reset time.Time, known, passed bool) {
	reset, known = parseSeatTime(w.ResetsAt)
	return reset, known, known && !reset.After(now)
}

// seatNewestReading is the latest observed_at among the seat's windows, or the
// zero time when no window carries one.
func seatNewestReading(u *seatUsage) time.Time {
	var newest time.Time
	for _, w := range u.Windows {
		if t, ok := parseSeatTime(w.ObservedAt); ok && t.After(newest) {
			newest = t
		}
	}
	return newest
}

func trimPct(v float64) string {
	return fmt.Sprintf("%.0f%%", math.Round(v))
}

// seatPlanLabel turns codex plan ids ("self_serve_business_prolite") into
// words; Claude's planDisplayName is already words.
func seatPlanLabel(plan string) string {
	return strings.ReplaceAll(plan, "_", " ")
}

func parseSeatTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// seatClock is a local clock time, with the weekday when not today, and with
// the date when more than seatClockWeekdayRange away (a weekday alone would
// read as the wrong week).
func seatClock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	if d := t.Sub(now); d > seatClockWeekdayRange || d < -seatClockWeekdayRange {
		return t.Format("Jan 2 15:04")
	}
	return t.Format("Mon 15:04")
}

const seatClockWeekdayRange = 6 * 24 * time.Hour

func seatAgo(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}
