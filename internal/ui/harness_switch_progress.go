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

const (
	switchSuccessVisibility = 5 * time.Second
	switchPendingVisibility = 30 * time.Second
)

// Keep the most recent operation per session even when its strip expires.
type switchReceiptStamp struct {
	operationID, key string
	updated          time.Time
}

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
		h.switchProgressSeen = make(map[string]switchReceiptStamp)
	}
	key := fmt.Sprintf("%s:%s:%d:%s", p.OperationID, p.AttemptID, p.Sequence, p.UpdatedAt.Format(time.RFC3339Nano))
	previous, seen := h.switchProgressSeen[p.InstanceID]
	if seen && (previous.key == key || p.UpdatedAt.Before(previous.updated)) {
		return
	}
	h.switchProgressSeen[p.InstanceID] = switchReceiptStamp{p.OperationID, key, p.UpdatedAt}
	if h.switchProgressOps == nil {
		h.switchProgressOps = make(map[string]*session.HarnessSwitchProgress)
	}
	hadStrip := h.switchStripHeight()
	for id, old := range h.switchProgressOps {
		if id != p.OperationID && old.InstanceID == p.InstanceID && (old.Status == "running" || old.Status == "pending") {
			delete(h.switchProgressOps, id)
			delete(h.switchProgressHidden, id)
			delete(h.switchOwnership, id)
		}
	}
	copy := *p
	copy.Steps = append([]session.HarnessSwitchStep(nil), p.Steps...)
	copy.Warnings = append([]string(nil), p.Warnings...)
	if len(h.switchProgressOps) == 0 {
		h.switchListExpanded = false
	}
	delete(h.switchOwnership, p.OperationID)
	h.switchProgressOps[p.OperationID] = &copy
	delete(h.switchProgressHidden, p.OperationID)
	if h.switchStripHeight() != hadStrip {
		h.syncViewport()
	}
	h.refreshSwitchDetails()
}

// Use existing previews only. A menu is evidence of a user decision, never
// evidence that a migration failed or that the target is ready.
func (h *Home) observeSwitchPreview(id, content string) {
	receipt, ok := h.switchProgressSeen[id]
	if !ok {
		return
	}
	p := h.switchProgressOps[receipt.operationID]
	if p == nil || p.InstanceID != id || (p.Status != "pending" && p.Status != "failed") {
		return
	}
	inst := h.getInstanceByID(id)
	if inst == nil || inst.Tool != "claude" {
		return
	}
	open := session.ClaudeOwnershipDialog(content)
	if h.switchOwnership[p.OperationID] == open {
		return
	}
	before := h.switchStripHeight()
	if open {
		if h.switchOwnership == nil {
			h.switchOwnership = make(map[string]bool)
		}
		h.switchOwnership[p.OperationID] = true
		delete(h.switchProgressHidden, p.OperationID)
	} else {
		delete(h.switchOwnership, p.OperationID)
	}
	if before != h.switchStripHeight() {
		h.syncViewport()
	}
	h.refreshSwitchDetails()
}

func (h *Home) refreshSwitchDetails() {
	if h.switchDetailsOpen && h.confirmDialog.IsVisible() && h.confirmDialog.noticeTitle == "Account switch details" {
		h.confirmDialog.noticeBody = h.switchDetailsText()
		h.confirmDialog.noticeActions = len(h.switchRecoveryIDs()) > 0
		h.confirmDialog.noticeReport = len(h.switchReports()) > 0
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
			delete(h.switchProgressHidden, id)
			delete(h.switchOwnership, id)
		} else if p.Status == "pending" && !h.switchOwnership[id] && !now.Before(p.UpdatedAt.Add(switchPendingVisibility)) {
			if h.switchProgressHidden == nil {
				h.switchProgressHidden = make(map[string]bool)
			}
			h.switchProgressHidden[id] = true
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
	if p.Status == "pending" {
		return "Verification pending"
	}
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
	if h.switchStripHeight() == 0 {
		return ""
	}
	ops := h.stripSwitches()
	if h.switchListExpanded {
		ops = h.visibleSwitches()
	}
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
		message = lipgloss.NewStyle().Foreground(color).Render(mark) + " " + switchStripText(p.Title) + " → " + switchStripText(displayConfirmAccount(p.TargetAccount)) + "  " + switchStepDots(p) + "  " + switchStepLabel(p)
	} else {
		running, complete, pending, failed, action := 0, 0, 0, 0, 0
		var current *session.HarnessSwitchProgress
		for _, p := range ops {
			if h.switchOwnership[p.OperationID] {
				action++
				continue
			}
			switch p.Status {
			case "running":
				running++
				current = p
			case "success":
				complete++
			case "pending":
				pending++
			case "failed":
				failed++
			}
		}
		color := ColorYellow
		if failed > 0 {
			color = ColorRed
		}
		message = lipgloss.NewStyle().Foreground(color).Render(fmt.Sprintf("Switches: %d running · %d complete · %d pending · %d failed", running, complete, pending, failed))
		if action > 0 {
			message = fmt.Sprintf("Action required: %d · ", action) + message
		}
		if current != nil {
			message += "  ·  " + switchStripText(current.Title) + " → " + switchStripText(displayConfirmAccount(current.TargetAccount)) + ": " + switchStepLabel(current)
		}
	}
	if len(ops) == 1 && h.switchOwnership[ops[0].OperationID] {
		message = "Claude needs account choice · " + switchStripText(ops[0].Title) + " → " + switchStripText(displayConfirmAccount(ops[0].TargetAccount))
	}
	hintText := "  ▸ Click list  Alt+O details"
	if h.switchListExpanded {
		rows := h.switchListRows()
		start := min(h.switchListOffset, len(ops)-rows)
		hintText = fmt.Sprintf("  ▾ %d–%d/%d · click to select · Alt+O details", start+1, start+rows, len(ops))
		if len(ops) > rows {
			hintText = "  ↕ scroll" + hintText
		}
	} else if h.width >= 140 {
		hintText = "  ▸ Click sessions · Alt+L · Alt+O details"
	}
	if h.width < 76 {
		hintText = "  ▸ List  Alt+O details"
		if h.switchListExpanded {
			hintText = "  ▾ Close  Alt+O details"
		}
	}
	hintText = cellTruncate(hintText, max(0, h.width-5), "")
	hint := lipgloss.NewStyle().Foreground(ColorComment).Render(hintText)
	// Keep the action visible when the name or current step is long.
	budget := h.width - 2 - cellWidth(hint)
	return lipgloss.NewStyle().Background(ColorSurface).Width(h.width).Render(" "+cellTruncate(message, budget, "…")+hint) + h.renderSwitchRows()
}

func (h *Home) switchStripHeight() int {
	// Hidden entries always belong to switchProgressOps. Keep this O(1):
	// the dashboard can redraw frequently after every pending receipt hides.
	if h.switchListExpanded && len(h.switchProgressOps) > 0 {
		return 1 + h.switchListRows()
	}
	if len(h.switchProgressOps) > len(h.switchProgressHidden) {
		return 1
	}
	return 0
}

func (h *Home) stripSwitches() []*session.HarnessSwitchProgress {
	ops := h.visibleSwitches()
	visible := ops[:0]
	for _, p := range ops {
		if !h.switchProgressHidden[p.OperationID] {
			visible = append(visible, p)
		}
	}
	return visible
}

func (h *Home) switchDetailsText() string {
	parts := make([]string, 0, len(h.switchProgressOps))
	recoveries := h.switchRecoveryIDs()
	selected := h.selectedSwitchRecoveryID()
	for _, p := range h.visibleSwitches() {
		copy := *p
		if copy.Status == "pending" {
			copy.Steps = append([]session.HarnessSwitchStep(nil), p.Steps...)
			for i := range copy.Steps {
				if copy.Steps[i].ID == "verifying" && copy.Steps[i].Status == "running" {
					copy.Steps[i].Status = "pending"
				}
			}
		}
		part := copy.Text()
		if h.switchOwnership[p.OperationID] {
			parts = append(parts, "Claude needs an account choice. Open this session and check Logged in as. Check the highlighted choice before pressing Enter. Confirm Copy to … and continue only for the intended account. Claude then asks once more: Continue copies the conversation, Go Back returns to the first question. Otherwise use Change login or exit. Do not retry while the menu is open.\n"+part)
			continue
		}
		if p.Status == "pending" {
			part += "\nAction: the operation returned, but target readiness was not confirmed. Inspect the target session before another switch."
		}
		_, archive := h.switchRecovery[p.OperationID]
		archive = archive && h.switchRetryAvailable(p)
		if archive || h.canRetrySwitch(p) {
			action := "retry this account switch"
			if archive {
				action = "archive the destination copy and retry"
			}
			switch {
			case len(recoveries) == 1:
				part += "\nAction: press r to " + action + " (confirmation required)"
			case p.OperationID == selected:
				part += "\nAction: selected; press r to " + action + ", Tab to select another"
			default:
				part += "\nAction: available; press Tab to select"
			}
		} else if p.Status == "failed" {
			part += "\nAction: inspect this receipt and the current session before starting another switch from Edit Session."
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "\n\n────────\n\n")
}

func (h *Home) switchRecoveryIDs() []string {
	ids := make([]string, 0, len(h.switchProgressOps))
	for _, p := range h.visibleSwitches() {
		_, archive := h.switchRecovery[p.OperationID]
		archive = archive && h.switchRetryAvailable(p)
		if archive || h.canRetrySwitch(p) {
			ids = append(ids, p.OperationID)
		}
	}
	return ids
}

func (h *Home) canRetrySwitch(p *session.HarnessSwitchProgress) bool {
	if !h.switchRetryAvailable(p) || len(p.Steps) == 0 {
		return false
	}
	inst := h.getInstanceByID(p.InstanceID)
	return inst != nil && inst.Account != p.TargetAccount
}

func (h *Home) switchRetryAvailable(p *session.HarnessSwitchProgress) bool {
	if p.Status != "failed" || h.switchOwnership[p.OperationID] {
		return false
	}
	if _, switching := h.resumingSessions[p.InstanceID]; switching {
		return false
	}
	return h.switchProgressSeen[p.InstanceID].operationID == p.OperationID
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
	h.confirmDialog.noticeActions = len(h.switchRecoveryIDs()) > 0
	h.confirmDialog.noticeReport = len(h.switchReports()) > 0
}

func (h *Home) closeSwitchDetails() {
	if !h.switchDetailsOpen {
		return
	}
	hadStrip := h.switchStripHeight()
	h.switchDetailsOpen = false
	for id, p := range h.switchProgressOps {
		if p.Status == "pending" && h.switchOwnership[id] {
			if h.switchProgressHidden == nil {
				h.switchProgressHidden = make(map[string]bool)
			}
			h.switchProgressHidden[id] = true
		}
		if p.Status == "failed" {
			if h.switchAcknowledged == nil {
				h.switchAcknowledged = make(map[string]time.Time)
			}
			h.switchAcknowledged[switchProgressAttemptKey(p)] = p.UpdatedAt
			delete(h.switchRecovery, p.OperationID)
			delete(h.switchProgressOps, id)
			delete(h.switchProgressHidden, id)
			delete(h.switchOwnership, id)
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
		p := h.switchProgressOps[id]
		if p == nil || !h.canRetrySwitch(p) {
			return nil
		}
		inst := h.getInstanceByID(p.InstanceID)
		h.switchDetailsOpen = false
		h.switchRecoveryConfirmID = id
		h.confirmDialog.ShowSwitchAccount(inst, inst.Tool, p.TargetAccount)
		return nil
	}
	if p := h.switchProgressOps[id]; p == nil || !h.switchRetryAvailable(p) {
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

func (h *Home) finishSwitchRecovery(id string, result *session.HarnessSwitchProgress) {
	if id == "" {
		return
	}
	hadStrip := h.switchStripHeight()
	delete(h.switchRecovery, id)
	// A poll may already have installed the new attempt under this same ID.
	if p := h.switchProgressOps[id]; p != nil && p.Status == "failed" && (result == nil || result.OperationID != id) {
		delete(h.switchProgressHidden, id)
		delete(h.switchOwnership, id)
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
