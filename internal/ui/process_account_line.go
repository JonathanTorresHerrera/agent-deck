package ui

// The preview's Process line: which account the selected session's running
// Claude process really got (session.ProbeProcessAccount), under the seat
// lines of the Claude section.

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// processAccountCacheTTL is how long a probe result stands before the selected
// session is probed again.
const processAccountCacheTTL = 30 * time.Second

// prepareProcessAccountProbe runs in Update, on the UI goroutine, and takes
// from the session what the probe needs. The function it returns runs in the
// command and does only the tmux and /proc work. A var so tests can supply
// verdicts without processes. session.ProbeProcessAccount does both parts
// today, so the returned function calls it with the session.
var prepareProcessAccountProbe = func(inst *session.Instance) func() session.ProcessAccountVerdict {
	return func() session.ProcessAccountVerdict { return session.ProbeProcessAccount(inst, 0) }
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

// processAccountLine is the text and tone of the Process line for a verdict;
// ok is false when the preview shows no line for it.
func processAccountLine(v session.ProcessAccountVerdict) (text string, tone processAccountTone, ok bool) {
	return "", processAccountToneNormal, false
}

// fetchProcessAccount returns the command that probes inst, or nil.
func (h *Home) fetchProcessAccount(inst *session.Instance, now time.Time) tea.Cmd {
	return nil
}

// invalidateProcessAccount forgets a session's probe result.
func (h *Home) invalidateProcessAccount(id string) {}
