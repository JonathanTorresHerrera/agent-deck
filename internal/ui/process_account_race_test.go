package ui

import (
	"fmt"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// fetchProcessAccount prepares the probe on the UI goroutine and leaves the
// command only the tmux and /proc work. Here the command runs on its own
// goroutine while the UI goroutine edits the session through SetField, as the
// edit dialog does. Run it with -race: a report means the command read a
// session field those edits write. The real probe runs here; with no tmux
// session it stops at not_running, before it looks for a pane.
func TestProcessAccountProbe_ConcurrentWithInstanceSetters(t *testing.T) {
	inst := paInstance(t, "setters")
	h := paHome(t, inst)
	for round := 0; round < 20; round++ {
		cmd := h.fetchProcessAccount(inst, time.Now())
		if cmd == nil {
			t.Fatalf("round %d: no probe command for a local Claude session", round)
		}
		done := make(chan tea.Msg, 1)
		go func() { done <- cmd() }()
		for i := 0; i < 25; i++ {
			if _, _, err := session.SetField(inst, session.FieldCommand, fmt.Sprintf("claude --model m%d", i%2), nil); err != nil {
				t.Fatalf("set command: %v", err)
			}
			if _, _, err := session.SetField(inst, session.FieldAccount, "", nil); err != nil {
				t.Fatalf("set account: %v", err)
			}
			if _, _, err := session.SetField(inst, session.FieldTool, "claude", nil); err != nil {
				t.Fatalf("set tool: %v", err)
			}
		}
		msg, ok := (<-done).(processAccountFetchedMsg)
		if !ok || msg.sessionID != inst.ID {
			t.Fatalf("round %d: the probe command returned %#v", round, msg)
		}
		h.Update(msg)
		h.invalidateProcessAccount(inst.ID)
	}
}
