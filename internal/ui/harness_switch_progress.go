package ui

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/clipboard"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const switchSuccessVisibility = 5 * time.Second

type switchProgressFileStamp struct {
	modified time.Time
	size     int64
}

type switchRecoveryRequest struct {
	sessionID string
	harness   string
	account   string
	reason    string
}

type switchFailurePresentation struct {
	operationID string
	shownAt     time.Time
}

func switchProgressAttemptKey(p *session.HarnessSwitchProgress) string {
	if p.AttemptID != "" {
		return p.OperationID + ":" + p.AttemptID
	}
	return p.OperationID + ":legacy"
}

// Receipts update operation state without opening or focusing a dialog.
func (h *Home) presentHarnessSwitchProgress(p *session.HarnessSwitchProgress) {
	if p == nil || p.OperationID == "" {
		return
	}
	attemptKey := switchProgressAttemptKey(p)
	if acknowledgedAt, ok := h.switchAcknowledged[attemptKey]; ok && p.AttemptID == "" && p.Status == "running" && p.UpdatedAt.After(acknowledgedAt) {
		delete(h.switchAcknowledged, attemptKey)
	}
	if _, acknowledged := h.switchAcknowledged[attemptKey]; acknowledged && p.Status == "failed" {
		return
	}
	if shown, ok := h.switchFailureShown[p.InstanceID]; ok {
		if shown.operationID == p.OperationID && p.Status != "failed" && !p.UpdatedAt.After(shown.shownAt) {
			return
		}
		if p.OperationID != shown.operationID || p.UpdatedAt.After(shown.shownAt) {
			delete(h.switchFailureShown, p.InstanceID)
		}
	}
	if h.switchProgressSeen == nil {
		h.switchProgressSeen = make(map[string]string)
	}
	key := fmt.Sprintf("%s:%s:%d:%s", p.OperationID, p.AttemptID, p.Sequence, p.UpdatedAt.Format(time.RFC3339Nano))
	if h.switchProgressSeen[p.InstanceID] == key {
		return
	}
	h.switchProgressSeen[p.InstanceID] = key
	if h.switchProgressOps == nil {
		h.switchProgressOps = make(map[string]*session.HarnessSwitchProgress)
	}
	hadStrip := h.switchStripHeight()
	for id, old := range h.switchProgressOps {
		if id != p.OperationID && old.InstanceID == p.InstanceID && (old.Status == "running" || old.Status == "pending") {
			delete(h.switchProgressOps, id)
		}
	}
	copy := *p
	copy.Steps = append([]session.HarnessSwitchStep(nil), p.Steps...)
	copy.Warnings = append([]string(nil), p.Warnings...)
	h.switchProgressOps[p.OperationID] = &copy
	if h.switchStripHeight() != hadStrip {
		h.syncViewport()
	}
	if h.switchDetailsOpen && h.confirmDialog.IsVisible() && h.confirmDialog.noticeTitle == "Account switch details" {
		h.confirmDialog.noticeBody = h.switchDetailsText()
	}
}

// Historical receipts must not reappear when a new TUI selects their row.
func (h *Home) switchProgressIsCurrent(p *session.HarnessSwitchProgress) bool {
	return h.switchProgressSince.IsZero() || !p.UpdatedAt.Before(h.switchProgressSince)
}

func (h *Home) pollHarnessSwitchProgress() {
	ids := make(map[string]struct{}, len(h.resumingSessions)+len(h.switchProgressOps)+1)
	for id := range h.resumingSessions {
		ids[id] = struct{}{}
	}
	for _, p := range h.switchProgressOps {
		if p.Status == "running" || p.Status == "pending" {
			ids[p.InstanceID] = struct{}{}
		}
	}
	// A selected receipt discovers external MCP/CLI switches. The 2s home
	// tick stats one file per candidate and decodes only changed files.
	if inst := h.getSelectedSession(); inst != nil {
		ids[inst.ID] = struct{}{}
	}
	for id := range ids {
		path, err := session.HarnessSwitchProgressPath(id)
		if err != nil {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		stamp := switchProgressFileStamp{info.ModTime(), info.Size()}
		if h.switchProgressFiles == nil {
			h.switchProgressFiles = make(map[string]switchProgressFileStamp)
		}
		if h.switchProgressFiles[id] == stamp {
			continue
		}
		h.switchProgressFiles[id] = stamp
		if p, err := session.ReadHarnessSwitchProgress(id); err == nil && h.switchProgressIsCurrent(p) {
			h.presentHarnessSwitchProgress(p)
		}
	}
	h.expireSwitchSuccesses(time.Now())
}

func (h *Home) expireSwitchSuccesses(now time.Time) {
	hadStrip := h.switchStripHeight()
	for id, p := range h.switchProgressOps {
		if p.Status == "success" && !now.Before(p.UpdatedAt.Add(switchSuccessVisibility)) {
			delete(h.switchProgressOps, id)
		}
	}
	if h.switchStripHeight() != hadStrip {
		h.syncViewport()
	}
}

func (h *Home) visibleSwitches() []*session.HarnessSwitchProgress {
	ops := make([]*session.HarnessSwitchProgress, 0, len(h.switchProgressOps))
	for _, p := range h.switchProgressOps {
		ops = append(ops, p)
	}
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].UpdatedAt.Equal(ops[j].UpdatedAt) {
			return ops[i].OperationID < ops[j].OperationID
		}
		return ops[i].UpdatedAt.Before(ops[j].UpdatedAt)
	})
	return ops
}

func switchStepLabel(p *session.HarnessSwitchProgress) string {
	for _, step := range p.Steps {
		if step.Status == "running" || step.Status == "failed" {
			return switchStripText(step.Name)
		}
	}
	switch p.Status {
	case "success":
		return "Verified"
	case "failed":
		return "Failed"
	case "pending":
		return "Pending verification"
	default:
		return "Starting"
	}
}

func switchStripText(value string) string {
	return strings.Join(strings.Fields(tmux.StripANSI(value)), " ")
}

func switchStepDots(p *session.HarnessSwitchProgress) string {
	var b strings.Builder
	for _, step := range p.Steps {
		color := ColorComment
		switch step.Status {
		case "completed":
			color = ColorGreen
		case "running":
			color = ColorYellow
		case "failed":
			color = ColorRed
		}
		b.WriteString(lipgloss.NewStyle().Foreground(color).Render("●"))
	}
	return b.String()
}

// The one-row strip is placed below the header and budgeted from content.
func (h *Home) renderSwitchStrip() string {
	ops := h.visibleSwitches()
	if len(ops) == 0 {
		return ""
	}
	var message string
	if len(ops) == 1 {
		p := ops[0]
		mark, color := "◐", ColorYellow
		switch p.Status {
		case "success":
			mark, color = "✓", ColorGreen
		case "failed":
			mark, color = "✕", ColorRed
		}
		message = lipgloss.NewStyle().Foreground(color).Render(mark) + " " + switchStripText(p.Title) + " → " + switchStripText(p.TargetAccount) + "  " + switchStepDots(p) + "  " + switchStepLabel(p)
	} else {
		failed, active := 0, 0
		for _, p := range ops {
			if p.Status == "failed" {
				failed++
			} else if p.Status == "running" || p.Status == "pending" {
				active++
			}
		}
		color := ColorYellow
		if failed > 0 {
			color = ColorRed
		}
		message = lipgloss.NewStyle().Foreground(color).Render(fmt.Sprintf("Account switches: %d active · %d failed · %d total", active, failed, len(ops)))
	}
	hint := lipgloss.NewStyle().Foreground(ColorComment).Render("  Alt+O details")
	// Keep the action visible when the name or current step is long.
	budget := h.width - 2 - cellWidth(hint)
	return lipgloss.NewStyle().Background(ColorSurface).Width(h.width).Render(" " + cellTruncate(message, budget, "…") + hint)
}

func (h *Home) switchStripHeight() int {
	if len(h.switchProgressOps) > 0 {
		return 1
	}
	return 0
}

func (h *Home) switchDetailsText() string {
	parts := make([]string, 0, len(h.switchProgressOps))
	recoveries := h.switchRecoveryIDs()
	selected := h.selectedSwitchRecoveryID()
	for _, p := range h.visibleSwitches() {
		part := p.Text()
		if _, ok := h.switchRecovery[p.OperationID]; ok {
			switch {
			case len(recoveries) == 1:
				part += "\nRecovery: archive the destination copy and retry (press r)"
			case p.OperationID == selected:
				part += "\nRecovery: selected; press r to archive and retry, Tab to select another"
			default:
				part += "\nRecovery: available; press Tab to select"
			}
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "\n\n────────\n\n")
}

func (h *Home) switchRecoveryIDs() []string {
	ids := make([]string, 0, len(h.switchRecovery))
	for _, p := range h.visibleSwitches() {
		if _, ok := h.switchRecovery[p.OperationID]; ok {
			ids = append(ids, p.OperationID)
		}
	}
	return ids
}

func (h *Home) selectedSwitchRecoveryID() string {
	ids := h.switchRecoveryIDs()
	for _, id := range ids {
		if id == h.switchRecoverySelected {
			return id
		}
	}
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}

func (h *Home) advanceSwitchRecovery() {
	ids := h.switchRecoveryIDs()
	if len(ids) < 2 {
		return
	}
	selected := h.selectedSwitchRecoveryID()
	for i, id := range ids {
		if id == selected {
			h.switchRecoverySelected = ids[(i+1)%len(ids)]
			h.confirmDialog.noticeBody = h.switchDetailsText()
			return
		}
	}
}

func (h *Home) openSwitchDetails() {
	if len(h.switchProgressOps) == 0 {
		return
	}
	h.switchRecoverySelected = h.selectedSwitchRecoveryID()
	h.switchDetailsOpen = true
	h.confirmDialog.ShowSwitchNotice("Account switch details", h.switchDetailsText())
}

func (h *Home) closeSwitchDetails() {
	if !h.switchDetailsOpen {
		return
	}
	hadStrip := h.switchStripHeight()
	h.switchDetailsOpen = false
	for id, p := range h.switchProgressOps {
		if p.Status == "failed" {
			if h.switchAcknowledged == nil {
				h.switchAcknowledged = make(map[string]time.Time)
			}
			h.switchAcknowledged[switchProgressAttemptKey(p)] = p.UpdatedAt
			delete(h.switchRecovery, p.OperationID)
			delete(h.switchProgressOps, id)
		}
	}
	h.switchRecoverySelected = ""
	if h.switchStripHeight() != hadStrip {
		h.syncViewport()
	}
}

func (h *Home) openSwitchRecovery() tea.Cmd {
	id := h.selectedSwitchRecoveryID()
	request, ok := h.switchRecovery[id]
	if !ok {
		return nil
	}
	inst := h.getInstanceByID(request.sessionID)
	if inst == nil {
		h.confirmDialog.noticeBody += "\nThe source session is no longer available; review it before retrying."
		return nil
	}
	h.switchDetailsOpen = false
	h.switchRecoveryConfirmID = id
	h.confirmDialog.ShowArchiveDestinationSwitch(inst, request.harness, request.account, request.reason)
	return nil
}

func (h *Home) finishSwitchRecovery(id string) {
	if id == "" {
		return
	}
	hadStrip := h.switchStripHeight()
	delete(h.switchRecovery, id)
	if p := h.switchProgressOps[id]; p != nil && p.Status == "failed" {
		delete(h.switchProgressOps, id)
	}
	if h.switchRecoverySelected == id {
		h.switchRecoverySelected = ""
	}
	if h.switchStripHeight() != hadStrip {
		h.syncViewport()
	}
}

func switchSummaryOperationID(msg accountSwitchedMsg) string {
	if msg.operationID != "" {
		return msg.operationID
	}
	if msg.nativeProgress != nil && msg.nativeProgress.OperationID != "" {
		return msg.nativeProgress.OperationID
	}
	return fmt.Sprintf("tui-%s-%d", msg.sessionID, msg.generation)
}

// Some switches fail before a durable progress receipt exists; cross-harness
// switches also return a summary rather than the native step receipt. Keep
// those outcomes in the same unobtrusive strip and on-demand details view.
func (h *Home) presentAccountSwitchSummary(msg accountSwitchedMsg) {
	status := "success"
	if msg.pending {
		status = "pending"
	}
	if msg.err != nil && (!msg.pending || msg.nativeResult != nil || errors.Is(msg.err, session.ErrCrossHarnessRecoveryRequired)) {
		status = "failed"
	}
	op := switchSummaryOperationID(msg)
	reason := msg.summary
	if msg.err != nil && status == "failed" {
		reason = accountSwitchFailureBody(msg.err, msg.summary, msg.committed)
	}
	h.presentHarnessSwitchProgress(&session.HarnessSwitchProgress{
		InstanceID: msg.sessionID, OperationID: op, Title: msg.sourceTitle,
		TargetAccount: msg.account, FinalAccount: msg.account, Status: status,
		Reason: reason, Warnings: msg.warnings, UpdatedAt: time.Now(),
	})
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
