package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// The expanded list shares the strip's layout budget. It never owns keyboard focus.
const switchStripY = 2

func (h *Home) switchListRows() int {
	if !h.switchListExpanded {
		return 0
	}
	return min(len(h.switchProgressOps), min(6, max(0, h.height/4)))
}

func (h *Home) toggleSwitchList() {
	if len(h.switchProgressOps) == 0 {
		return
	}
	h.switchListExpanded = !h.switchListExpanded
	h.switchListOffset = 0
	h.switchListHits = nil
	h.syncViewport()
}

func (h *Home) switchPriority(p *session.HarnessSwitchProgress) int {
	if h.switchOwnership[p.OperationID] {
		return 0
	}
	switch p.Status {
	case "failed":
		return 1
	case "running":
		return 2
	case "pending":
		return 3
	default:
		return 4
	}
}

func (h *Home) switchListPage() []*session.HarnessSwitchProgress {
	ops := h.visibleSwitches()
	sort.SliceStable(ops, func(i, j int) bool {
		a, b := h.switchPriority(ops[i]), h.switchPriority(ops[j])
		if a != b {
			return a < b
		}
		return ops[i].UpdatedAt.After(ops[j].UpdatedAt)
	})
	rows := h.switchListRows()
	start := max(0, min(h.switchListOffset, len(ops)-rows))
	return ops[start : start+rows]
}

func (h *Home) renderSwitchRows() string {
	h.switchListHits = nil
	if h.switchListRows() == 0 {
		return ""
	}
	var b strings.Builder
	for _, p := range h.switchListPage() {
		label, color := "Complete", ColorGreen
		switch h.switchPriority(p) {
		case 0:
			label, color = "Action required", ColorYellow
		case 1:
			label, color = "Failed", ColorRed
		case 2:
			label, color = "In progress", ColorYellow
		case 3:
			label, color = "Unverified", ColorComment
		}
		step := switchStepLabel(p)
		if h.switchOwnership[p.OperationID] {
			step = "Choose account in Claude"
		} else if p.Status == "failed" && p.FailedStep != "" {
			step = switchStripText(p.FailedStep)
		}
		title := switchStripText(p.Title)
		if title == "" {
			title = switchStripText(p.InstanceID)
		}
		target := switchStripText(displayConfirmAccount(p.TargetAccount))
		width := max(1, h.width-2)
		status := lipgloss.NewStyle().Foreground(color).Render(fmt.Sprintf("%-15s", label))
		row := fmt.Sprintf("%s %s → %s · %s", status, cellTruncate(title, max(8, (width-20)*2/5), "…"), cellTruncate(target, max(6, (width-20)/4), "…"), step)
		b.WriteString("\n " + cellTruncate(row, width, "…"))
		h.switchListHits = append(h.switchListHits, p.OperationID)
	}
	return b.String()
}

func (h *Home) scrollSwitchList(msg tea.MouseMsg) bool {
	if !h.switchListExpanded || msg.Y < switchStripY || msg.Y >= switchStripY+h.switchStripHeight() {
		return false
	}
	delta := 1
	if msg.Button == tea.MouseButtonWheelUp {
		delta = -1
	}
	h.switchListOffset = max(0, min(h.switchListOffset+delta, len(h.switchProgressOps)-h.switchListRows()))
	return true
}

func (h *Home) clickSwitchList(y int) tea.Cmd {
	if y == switchStripY {
		h.toggleSwitchList()
		return nil
	}
	row := y - switchStripY - 1
	if row < 0 || row >= len(h.switchListHits) {
		return nil
	}
	// Resolve the clicked row from the rendered frame, even if a receipt just changed order.
	p := h.switchProgressOps[h.switchListHits[row]]
	if p == nil {
		return nil
	}
	inst := h.getInstanceByID(p.InstanceID)
	if inst == nil {
		h.setError(fmt.Errorf("session no longer available in this view"))
		return nil
	}
	h.switchListExpanded = false
	h.switchListHits = nil
	h.switchListOffset = 0
	h.clearFiltersHiding(inst)
	h.jumpToSession(inst)
	h.previewScrollOffset = 0
	h.syncViewport()
	if h.getSelectedSession() != inst {
		h.setError(fmt.Errorf("session is hidden in this view"))
		return nil
	}
	if h.canRetrySwitch(p) {
		h.switchRecoverySelected = p.OperationID
	}
	return h.fetchSelectedPreview()
}

// Only an explicit attach may move the highlight. Preview refreshes, failed
// switches, and unverified process accounts must never send keys.
func (h *Home) prepareSwitchChoice(inst *session.Instance, ts *tmux.Session) func() {
	stamp, ok := h.switchProgressSeen[inst.ID]
	if !ok || inst.Tool != "claude" {
		return nil
	}
	p := h.switchProgressOps[stamp.operationID]
	if p == nil || p.InstanceID != inst.ID || p.Status != "pending" || !p.AccountCommitted || p.TargetAccount != inst.Account || !h.switchOwnership[p.OperationID] {
		return nil
	}
	probe := prepareProcessAccountProbe(inst)
	return func() {
		v := probe()
		if !v.Known || !v.Match {
			return
		}
		pane, err := ts.PinForSend()
		if err == nil {
			session.HighlightClaudeCopy(pane)
		}
	}
}
