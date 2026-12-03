package ui

import (
	"fmt"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/clipboard"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	tea "github.com/charmbracelet/bubbletea"
)

func (h *Home) presentHarnessSwitchProgress(p *session.HarnessSwitchProgress) {
	if p == nil {
		return
	}
	if h.switchProgressSeen == nil {
		h.switchProgressSeen = make(map[string]string)
	}
	if op, ok := h.switchFailureShown[p.InstanceID]; ok && op == p.OperationID && p.Status != "failed" {
		return
	}
	key := fmt.Sprintf("%s:%d:%s", p.OperationID, p.Sequence, p.UpdatedAt.Format(time.RFC3339Nano))
	if h.switchProgressSeen[p.InstanceID] == key && p.Status != "running" {
		return
	}
	// Preserve unrelated confirmation decisions. Switch notices can be refreshed
	// while the instance and its pane are replaced by a registry watcher.
	if h.confirmDialog.IsVisible() && h.confirmDialog.GetConfirmType() != ConfirmNotice {
		return
	}
	title := "Account switch in progress"
	switch p.Status {
	case "success":
		title = "Account switch verified"
	case "failed":
		title = "Account switch failed"
	case "pending":
		title = "Account switch pending verification"
	}
	h.confirmDialog.ShowSwitchNotice(title, p.Text())
	h.switchProgressSeen[p.InstanceID] = key
}

// switchProgressIsCurrent reports whether a switch receipt changed while this
// TUI was running. Receipts outlive their switches and are never cleared, and
// the receipts already shown are remembered only in memory, so a receipt last
// written before this process started belongs to a switch that already ended
// (or was cut off with the process that ran it). Announcing it on focus after
// a restart read as a new switch starting, failing or still running.
func (h *Home) switchProgressIsCurrent(p *session.HarnessSwitchProgress) bool {
	return h.switchProgressSince.IsZero() || !p.UpdatedAt.Before(h.switchProgressSince)
}

func (h *Home) pollHarnessSwitchProgress() {
	// Follow operations launched in this TUI even when selection moves away.
	// resumingSessions also holds plain restarts, whose old receipts are
	// skipped so they neither show nor hide a current one.
	for id := range h.resumingSessions {
		if p, err := session.ReadHarnessSwitchProgress(id); err == nil && h.switchProgressIsCurrent(p) {
			h.presentHarnessSwitchProgress(p)
			return
		}
	}
	// MCP switches share the same durable receipt. Polling the selected row
	// makes their progress and final diagnostics visible without a TUI restart.
	if inst := h.getSelectedSession(); inst != nil {
		if p, err := session.ReadHarnessSwitchProgress(inst.ID); err == nil && h.switchProgressIsCurrent(p) {
			h.presentHarnessSwitchProgress(p)
		}
	}
}

func (h *Home) copySwitchNotice() tea.Cmd {
	text := h.confirmDialog.noticeBody
	return func() tea.Msg {
		copyText := h.paneClipboard
		if copyText == nil {
			copyText = clipboard.Copy
		}
		result, err := copyText(text, tmux.GetTerminalInfo().SupportsOSC52)
		if err != nil {
			return copyPaneResultMsg{sessionTitle: "Switch diagnostics", err: err}
		}
		return copyPaneResultMsg{sessionTitle: "Switch diagnostics", lineCount: result.LineCount}
	}
}
