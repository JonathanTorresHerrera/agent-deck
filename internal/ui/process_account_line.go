package ui

// The preview's Process line: which account the selected session's running
// Claude process really got (session.ProcessAccountProbe), under the seat
// lines of the Claude section.
//
// The probe reads tmux and /proc, so it never runs on the render path. A
// tea.Cmd runs it when the debounced preview fetch settles on a session, and
// the tick runs it again for the selected session once its last result is
// older than processAccountCacheTTL or was dropped. Update prepares each probe
// from the session, and the command only runs what was prepared. Every
// lifecycle message that can replace or stop a session's process drops that
// session's result, and so does a save in the edit dialog, before its first
// write: a write can change the record the process is held to, and a field
// that fails stops the save with the fields before it written. The result of
// a probe dispatched before a drop is ignored. View only reads the cached
// result of the selected session.

import (
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// processAccountCacheTTL is how long a probe result stands before the selected
// session is probed again.
const processAccountCacheTTL = 30 * time.Second

// prepareProcessAccountProbe runs in Update, on the UI goroutine, and prepares
// the probe from the session there. The function it returns runs in the
// command: it observes tmux, /proc and the config and reads no field of the
// session. A var so tests can supply verdicts without processes.
var prepareProcessAccountProbe = func(inst *session.Instance) func() session.ProcessAccountVerdict {
	p := session.PrepareProcessAccountProbe(inst)
	return func() session.ProcessAccountVerdict { return p.Observe(0) }
}

// processAccountFetchedMsg carries one probe result back to Update. gen names
// the dispatch it answers.
type processAccountFetchedMsg struct {
	sessionID string
	gen       uint64
	verdict   session.ProcessAccountVerdict
}

// processAccountEntry is a session's last probe result and when it arrived.
type processAccountEntry struct {
	verdict session.ProcessAccountVerdict
	at      time.Time
}

// processAccountTone is how the Process line is drawn.
type processAccountTone int

const (
	processAccountToneNormal processAccountTone = iota
	processAccountToneWarn
	processAccountToneDim
)

// processAccountLine is the text and tone of the Process line for a verdict,
// as session.ObservedProcessAccount leaves it; ok is false when the preview
// shows no line for it. An unknown verdict shows only when
// session.ProcessAccountUnverified says the running process could not be
// verified, the sessions the account audit flags too. Any other unknown (not
// running, not Claude, nothing exported, no /proc, an expectation from the
// TUI's env, ...) means there was nothing to check.
func processAccountLine(v session.ProcessAccountVerdict) (text string, tone processAccountTone, ok bool) {
	v = session.ObservedProcessAccount(v)
	if !v.Known {
		if session.ProcessAccountUnverified(v) {
			return processAccountUnverifiedText(v.Reason), processAccountToneDim, true
		}
		return "", processAccountToneNormal, false
	}
	effective := processAccountName(v.EffectiveAccounts, v.EffectiveConfigDir)
	if v.Match {
		return effective + " · verified", processAccountToneNormal, true
	}
	runs := "runs on " + effective
	if v.EffectiveConfigDir == "" {
		// No config dir reached the process. What it uses instead, such as
		// a value from the Windows side, is not seen: say only what was.
		runs = "runs with no config dir passed"
	}
	return runs + ", recorded " + processAccountName(v.ExpectedAccounts, v.ExpectedConfigDir),
		processAccountToneWarn, true
}

// processAccountUnverifiedText is the Process line for a process the probe
// could not verify, by the verdict's reason. A reason with no wording here
// shows as itself, so one that session.ProcessAccountUnverified gains later
// still shows.
func processAccountUnverifiedText(reason string) string {
	why := reason
	switch reason {
	case session.ProcessAccountNoPane:
		why = "pane not readable"
	case session.ProcessAccountNoClaudeProcess:
		why = "no Claude process found"
	case session.ProcessAccountEnvironUnreadable:
		why = "process environment unreadable"
	case session.ProcessAccountScratchSourceUnknown:
		why = "worker scratch's account unknown"
	case session.ProcessAccountWSLENVUntranslated:
		why = "config dir passed to Windows untranslated"
	case session.ProcessAccountWindowsFormConfigDir:
		why = "config dir written the Windows way"
	case session.ProcessAccountRelativeConfigDir:
		why = "config dir is relative"
	case session.ProcessAccountLookTimedOut:
		why = "check did not finish in time"
	}
	return "not verified (" + why + ")"
}

// processAccountName names one side of a verdict: its configured accounts, or
// else the base name of its config dir.
func processAccountName(accounts []string, dir string) string {
	switch {
	case len(accounts) > 0:
		return strings.Join(accounts, ", ")
	case dir == "":
		return "no config dir"
	}
	return filepath.Base(dir)
}

// processAccountProbed reports whether the preview probes a session at all: a
// local, unsandboxed Claude session that is neither stopped nor failed. The
// probe would answer any other with a reason the line never shows.
func processAccountProbed(inst *session.Instance, status session.Status) bool {
	if inst == nil || inst.IsSSH() || inst.IsSandboxed() {
		return false
	}
	if status == session.StatusStopped || status == session.StatusError {
		return false
	}
	return session.IsClaudeCompatible(inst.GetToolThreadSafe())
}

// fetchProcessAccount returns the command that probes inst, or nil when the
// preview does not probe it, a probe for it is still running, or its last
// result is still fresh at now. It runs in Update, so the probe is prepared on
// the UI goroutine.
func (h *Home) fetchProcessAccount(inst *session.Instance, now time.Time) tea.Cmd {
	if inst == nil || !processAccountProbed(inst, inst.GetStatusThreadSafe()) {
		return nil
	}
	id := inst.ID
	h.processAccountMu.Lock()
	defer h.processAccountMu.Unlock()
	if _, running := h.processAccountInFlight[id]; running {
		return nil
	}
	if e, ok := h.processAccountCache[id]; ok && now.Sub(e.at) < processAccountCacheTTL {
		return nil
	}
	if h.processAccountInFlight == nil {
		h.processAccountInFlight = make(map[string]uint64)
	}
	h.processAccountGen++
	gen := h.processAccountGen
	h.processAccountInFlight[id] = gen
	observe := prepareProcessAccountProbe(inst)
	return func() tea.Msg {
		return processAccountFetchedMsg{sessionID: id, gen: gen, verdict: observe()}
	}
}

// storeProcessAccount keeps a probe result when it answers the probe its
// session still waits on; the result of a probe disowned by a drop is ignored.
// A result the line hides is kept too, so the tick does not probe the session
// again before that result expires. Results past their TTL are pruned on the
// way.
func (h *Home) storeProcessAccount(msg processAccountFetchedMsg, now time.Time) {
	h.processAccountMu.Lock()
	defer h.processAccountMu.Unlock()
	if gen, ok := h.processAccountInFlight[msg.sessionID]; !ok || gen != msg.gen {
		return
	}
	delete(h.processAccountInFlight, msg.sessionID)
	if h.processAccountCache == nil {
		h.processAccountCache = make(map[string]processAccountEntry)
	}
	for id, e := range h.processAccountCache {
		if now.Sub(e.at) >= processAccountCacheTTL {
			delete(h.processAccountCache, id)
		}
	}
	h.processAccountCache[msg.sessionID] = processAccountEntry{verdict: msg.verdict, at: now}
}

// invalidateProcessAccount drops a session's probe result and disowns any
// probe still running for it, so the next probe sees the session as it is now.
func (h *Home) invalidateProcessAccount(id string) {
	h.processAccountMu.Lock()
	delete(h.processAccountCache, id)
	delete(h.processAccountInFlight, id)
	h.processAccountMu.Unlock()
}

// renderProcessAccountLine writes the Process line for the selected session
// from its cached result, in the form of the seat lines. No result yet, a
// result the line does not show, or a session the preview does not probe: no
// line.
func (h *Home) renderProcessAccountLine(b *strings.Builder, inst *session.Instance, status session.Status, width int) {
	if !processAccountProbed(inst, status) {
		return
	}
	h.processAccountMu.Lock()
	e, ok := h.processAccountCache[inst.ID]
	h.processAccountMu.Unlock()
	if !ok {
		return
	}
	text, tone, show := processAccountLine(e.verdict)
	if !show {
		return
	}
	valueStyle := lipgloss.NewStyle().Foreground(ColorText)
	switch tone {
	case processAccountToneWarn:
		valueStyle = lipgloss.NewStyle().Foreground(ColorYellow)
	case processAccountToneDim:
		valueStyle = lipgloss.NewStyle().Foreground(ColorTextDim)
	}
	const label = "Process: "
	b.WriteString(lipgloss.NewStyle().Foreground(ColorText).Render(label))
	b.WriteString(valueStyle.Render(cellTruncate(text, max(1, width-cellWidth(label)), "…")))
	b.WriteString("\n")
}
