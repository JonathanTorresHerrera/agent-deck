package ui

// Patch 58 (seat health). A seat whose login ended kept showing its last usage
// reading as if it were current, for days. Jev now judges each seat's health
// (signed in, usage probe working, login age) into <router home>/
// seat-health.json; seat-usage-refresh copies each seat's entry into its
// seat-usage file under "health". This patch draws it:
//
//   - Preview: a signed-out seat's Usage line says "signed out, run /login"
//     (Codex: "run codex login") in the error colour instead of any window
//     "left". A failing usage check or an ageing login gets a "Health:" line in
//     the warning colour. Health older than seatHealthFreshFor says "(as of …)".
//   - Header line 1: one badge before the version while any seat needs
//     attention, from health no older than seatHealthFreshFor.
//
// No "health" key, a null one, or alert "ok" without a login warning: every
// line is byte-for-byte what patch 54 drew, and the header is unchanged.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// seatHealth is one seat's entry from Jev's seat-health.json (contract v1),
// without Jev's internal notified and probe.last_logged_at, plus the file's
// generated_at. Null and missing fields stay at their zero value.
type seatHealth struct {
	Provider        string           `json:"provider"`
	Enabled         *bool            `json:"enabled"`
	SignedIn        *bool            `json:"signed_in"`
	SignInNote      string           `json:"sign_in_note"`
	SignInChangedAt string           `json:"sign_in_changed_at"`
	Probe           *seatHealthProbe `json:"probe"`
	Login           *seatHealthLogin `json:"login"`
	Alert           string           `json:"alert"`
	AlertSince      string           `json:"alert_since"`
	GeneratedAt     string           `json:"generated_at"`
}

type seatHealthProbe struct {
	State         string `json:"state"`
	LastOKAt      string `json:"last_ok_at"`
	LastAttemptAt string `json:"last_attempt_at"`
	FailingSince  string `json:"failing_since"`
	Failures      int    `json:"failures"`
	Detail        string `json:"detail"`
}

type seatHealthLogin struct {
	At       string   `json:"at"`
	Source   string   `json:"source"`
	AgeDays  *float64 `json:"age_days"`
	EndsAt   string   `json:"ends_at"`
	DaysLeft *float64 `json:"days_left"`
	Warn     bool     `json:"warn"`
}

// UnmarshalJSON keeps whatever fields decode and drops the rest: a wrong type
// inside "health" must not fail the whole seat file, which would take the
// Account / Usage / Checked lines with it.
func (h *seatHealth) UnmarshalJSON(b []byte) error {
	type plain seatHealth
	var p plain
	_ = json.Unmarshal(b, &p)
	*h = seatHealth(p)
	return nil
}

// seatHealthFreshFor is how old health may be before the preview says
// "(as of …)" and the header stops drawing a badge from it. Jev writes it
// every 15 minutes, so this is several missed runs.
const seatHealthFreshFor = 2 * time.Hour

type seatTone int

const (
	seatToneNone seatTone = iota
	seatToneWarn
	seatToneError
)

// tone is what the seat's health asks of the user: an error for a signed-out
// seat or a failing usage check, a warning for a login near the end of its
// life, nothing otherwise (unknown alert values included).
func (h *seatHealth) tone(now time.Time) seatTone {
	if h == nil {
		return seatToneNone
	}
	switch h.Alert {
	case "signed_out", "probe_failing":
		return seatToneError
	}
	if h.loginWarn() {
		if _, ended, known := h.loginEnd(now); known && ended {
			return seatToneError
		}
		return seatToneWarn
	}
	return seatToneNone
}

// loginEnd is when the claude.ai login ends (contract 5.B login.ends_at),
// whether that is already reached by the deck's own clock, and whether it is
// known. Jev's days_left is not used: it is measured from generated_at, which
// may be hours old.
func (h *seatHealth) loginEnd(now time.Time) (end time.Time, ended, known bool) {
	if h.Login == nil {
		return time.Time{}, false, false
	}
	end, known = parseSeatTime(h.Login.EndsAt)
	return end, known && !end.After(now), known
}

// loginReason is the login warning without the advice: "ends <clock>",
// "ended <clock>", or the age wording when the end is unknown.
func (h *seatHealth) loginReason(now time.Time) string {
	if end, ended, known := h.loginEnd(now); known {
		if ended {
			return "ended " + seatClock(end, now)
		}
		return "ends " + seatClock(end, now)
	}
	return h.loginAge()
}

func (h *seatHealth) loginWarn() bool { return h.Login != nil && h.Login.Warn }

// generated is when Jev judged this health, and whether that is known.
func (h *seatHealth) generated() (time.Time, bool) { return parseSeatTime(h.GeneratedAt) }

// fresh: health no older than seatHealthFreshFor. Unknown age is not fresh.
func (h *seatHealth) fresh(now time.Time) bool {
	t, ok := h.generated()
	return ok && now.Sub(t) <= seatHealthFreshFor
}

// asOf is " (as of <clock>)" for health past seatHealthFreshFor, " (time
// unknown)" when its time is missing or unreadable (contract 6.K), else "".
func (h *seatHealth) asOf(now time.Time) string {
	t, ok := h.generated()
	if !ok {
		return " (time unknown)"
	}
	if now.Sub(t) > seatHealthFreshFor {
		return " (as of " + seatClock(t, now) + ")"
	}
	return ""
}

// seatSignedOut: the health says signed out and no usage reading is newer
// than that statement (contract 6.J). A reading taken after Jev judged the
// seat means it answered since, so the usual Usage line stands. Health with
// no readable time cannot be compared and keeps its word.
func seatSignedOut(u *seatUsage) bool {
	h := u.Health
	if h == nil || h.Alert != "signed_out" {
		return false
	}
	at, ok := h.generated()
	if !ok {
		return true
	}
	// Only a window's own reading counts; usage_observed_at alone is not one (contract 8.C).
	return !seatNewestReading(u).After(at)
}

// seatLoginCommand is how a seat signs in again.
func seatLoginCommand(u *seatUsage) string {
	if u.Provider == "codex" || (u.Health != nil && u.Health.Provider == "codex") {
		return "codex login"
	}
	return "/login"
}

// loginAge is "27 days old", or "near its end" when Jev could not date it.
func (h *seatHealth) loginAge() string {
	if h.Login == nil || h.Login.AgeDays == nil {
		return "near its end"
	}
	return strconv.Itoa(int(math.Floor(*h.Login.AgeDays))) + " days old"
}

// seatHealthUsage replaces the Usage line of a signed-out seat: no window is
// drawn as left, only when the last reading was. Any other seat keeps the line
// and style patch 54 built.
func seatHealthUsage(u *seatUsage, now time.Time, usage string, style lipgloss.Style) (string, lipgloss.Style) {
	h := u.Health
	if !seatSignedOut(u) {
		return usage, style
	}
	text := "signed out, run " + seatLoginCommand(u) + h.asOf(now)
	if t, ok := parseSeatTime(u.UsageObservedAt); ok {
		text += " · last reading " + seatClock(t, now)
	}
	return text, lipgloss.NewStyle().Foreground(ColorRed)
}

// seatHealthNote is the text of the preview's "Health:" line: a failing usage
// check and a login warning, or "" when there is nothing to say.
func seatHealthNote(u *seatUsage, now time.Time) (string, seatTone) {
	h := u.Health
	if h == nil {
		return "", seatToneNone
	}
	var parts []string
	if h.Alert == "probe_failing" {
		p := "usage check failing"
		if h.Probe != nil {
			if t, ok := parseSeatTime(h.Probe.FailingSince); ok {
				p += " since " + seatClock(t, now)
			}
		}
		parts = append(parts, p)
	}
	tone := seatToneWarn
	if h.loginWarn() {
		cmd := seatLoginCommand(u)
		advice := ", run " + cmd + " soon"
		if _, ended, known := h.loginEnd(now); known && ended {
			advice, tone = ", run "+cmd, seatToneError
		} else if known {
			advice = ", run " + cmd + " before then"
		}
		parts = append(parts, "login "+h.loginReason(now)+advice)
	}
	if len(parts) == 0 {
		return "", seatToneNone
	}
	return strings.Join(parts, " · ") + h.asOf(now), tone
}

// renderSeatHealthLine writes the "Health:" line through patch 54's line
// helper: the error colour once the login has ended, the warning colour
// otherwise.
func renderSeatHealthLine(u *seatUsage, now time.Time, line func(label, value string, style lipgloss.Style)) {
	note, tone := seatHealthNote(u, now)
	if note == "" {
		return
	}
	color := ColorYellow
	if tone == seatToneError {
		color = ColorRed
	}
	line("Health:  ", note, lipgloss.NewStyle().Foreground(color))
}

// --- header badge -------------------------------------------------------------

// seatHealthScanTTL is how often the header re-lists the seat-usage folder.
// Each file is then read through loadSeatUsage, which re-parses it only when
// its mtime changed.
const seatHealthScanTTL = 5 * time.Second

// seatHealthScanNow is the clock the scan's TTL runs on: real time, not
// seatUsageNow. Tests replace it.
var seatHealthScanNow = time.Now

// seatHealthMaxFile is the largest seat file the badge scan reads.
const seatHealthMaxFile = 1 << 20

type seatHealthSeat struct {
	seat  string
	usage *seatUsage
}

var seatHealthScan struct {
	sync.Mutex
	dir   string
	at    time.Time
	seats []seatHealthSeat
}

func resetSeatHealthScan() {
	seatHealthScan.Lock()
	seatHealthScan.dir, seatHealthScan.at, seatHealthScan.seats = "", time.Time{}, nil
	seatHealthScan.Unlock()
}

// seatHealthSeats is every seat file in the folder that carries health,
// listed at most once per seatHealthScanTTL on seatHealthScanNow.
// A record with default_of set is an alias of another seat's login and is
// left out, so one login is named once. A seat that only happens to be named
// "claude" or "codex" and has its own login is counted.
func seatHealthSeats() []seatHealthSeat {
	dir := seatUsageDir()
	seatHealthScan.Lock()
	defer seatHealthScan.Unlock()
	now := seatHealthScanNow()
	if dir == seatHealthScan.dir && !seatHealthScan.at.IsZero() && now.Sub(seatHealthScan.at) < seatHealthScanTTL {
		return seatHealthScan.seats
	}
	seatHealthScan.dir, seatHealthScan.at, seatHealthScan.seats = dir, now, nil
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") {
			continue
		}
		seat := strings.TrimSuffix(name, ".json")
		// A seat file is a few KB; anything this big is not one (contract 6.M).
		if info, err := e.Info(); err != nil || info.Size() > seatHealthMaxFile {
			continue
		}
		if u := loadSeatUsage(seat); u != nil && u.Health != nil && u.DefaultOf == "" {
			seatHealthScan.seats = append(seatHealthScan.seats, seatHealthSeat{seat: seat, usage: u})
		}
	}
	return seatHealthScan.seats
}

type seatAttentionItem struct {
	seat, reason string
	tone         seatTone
}

// seatAttention is every seat whose fresh health needs the user, errors first,
// then by name.
func seatAttention() []seatAttentionItem {
	now := seatUsageNow()
	var items []seatAttentionItem
	for _, s := range seatHealthSeats() {
		h := s.usage.Health
		if h.Alert == "signed_out" && !seatSignedOut(s.usage) {
			// A reading newer than the health: not signed out (contract 6.J).
			ok := *h
			ok.Alert = "ok"
			h = &ok
		}
		tone := h.tone(now)
		if tone == seatToneNone || !h.fresh(now) {
			continue
		}
		reason := "login " + h.loginReason(now)
		switch h.Alert {
		case "signed_out":
			reason = "signed out"
		case "probe_failing":
			reason = "usage check failing"
		}
		items = append(items, seatAttentionItem{seat: s.seat, reason: reason, tone: tone})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].tone != items[j].tone {
			return items[i].tone > items[j].tone
		}
		return items[i].seat < items[j].seat
	})
	return items
}

// seatBadgeCandidates is the badge text from longest to shortest, so the
// header can take the first that fits, and its tone (the worst seat's).
// No items, no candidates.
func seatBadgeCandidates(items []seatAttentionItem) ([]string, seatTone) {
	if len(items) == 0 {
		return nil, seatToneNone
	}
	tone := items[0].tone
	if len(items) == 1 {
		return []string{"! " + items[0].seat + " " + items[0].reason, "! " + items[0].seat}, tone
	}
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.seat
	}
	n := len(items)
	out := make([]string, 0, n+1)
	for k := n; k >= 1; k-- {
		c := fmt.Sprintf("! %d seats: %s", n, strings.Join(names[:k], ", "))
		if k < n {
			c += ", …"
		}
		out = append(out, c)
	}
	return append(out, fmt.Sprintf("! %d seats", n)), tone
}

func renderSeatBadge(text string, tone seatTone) string {
	color := ColorYellow
	if tone == seatToneError {
		color = ColorRed
	}
	return lipgloss.NewStyle().Foreground(color).Bold(true).Render(text)
}

// fitHeaderWithSeatBadge fits header line 1 with the seat badge before the
// version badge. It returns the fitted left part and what goes on the right.
//
// The badge first takes the room the header leaves free: the longest text
// that fits without the left part losing anything it shows without a badge.
// When even the shortest text needs more, the left part degrades as usual
// (fit's order: optional segments, then short status words) to make room for
// the shortest text. When that still does not fit, or there is nothing to
// show, the right is versionBadge alone and the header is what it was before.
//
// At most two fits per frame, whatever the number of seats (contract 6.M):
// the base fit, and one for the shortest text when it needs the left part to
// degrade. Whether a text fits beside the unchanged left part is decided from
// widths alone: fit returns the most detailed left part that fits, so when the
// base left fits beside a longer right, fit would return that same left.
func (h *Home) fitHeaderWithSeatBadge(versionBadge string, fit func(right string) headerLine1) (headerLine1, string) {
	base := fit(versionBadge)
	cands, tone := seatBadgeCandidates(seatAttention())
	if len(cands) == 0 {
		return base, versionBadge
	}
	right := func(c string) string {
		r := renderSeatBadge(c, tone)
		if versionBadge != "" {
			r += "  " + versionBadge
		}
		return r
	}
	fits := func(left, r string) bool {
		return h.width <= 0 || lipgloss.Width(left)+lipgloss.Width(r)+2 <= h.width
	}
	for _, c := range cands {
		if r := right(c); fits(base.left, r) {
			return base, r
		}
	}
	r := right(cands[len(cands)-1])
	if hl := fit(r); fits(hl.left, r) {
		return hl, r
	}
	return base, versionBadge
}
