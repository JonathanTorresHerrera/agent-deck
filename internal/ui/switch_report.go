package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
)

// Freeze the reviewed failure independently of list order and retry eligibility.
type switchReport struct {
	operation, attempt, instance, note string
	updated                            time.Time
}

// Never forward arbitrary error text, account names, paths or journal contents.
// The assigned investigator can resolve the receipt locally by operation ID.
func newSwitchReport(p *session.HarnessSwitchProgress) *switchReport {
	if p == nil || p.Status != "failed" || !askAidaNativeIDPattern.MatchString(p.OperationID) {
		return nil
	}
	step := p.FailedStep
	switch step {
	case "preflight", "waiting_for_idle", "copying", "stopping", "resolve_session_id", "installing", "switching_account", "record_repair", "resuming", "verifying":
	default:
		step = "unknown"
	}
	issue := "see local receipt"
	switch reason := strings.ToLower(p.Reason); {
	case strings.Contains(reason, "size mismatch after copy"):
		issue = "copy size mismatch"
	case strings.Contains(reason, "permission denied"):
		issue = "permission denied"
	case strings.Contains(reason, "deadline exceeded"):
		issue = "timeout"
	}
	note := fmt.Sprintf("Please open an account switch bug ticket and route it through Jev to a new investigation session. Diagnose and fix the cause, then report back. Leave the affected session running and do not retry the switch. Operation %s, step %s, issue %s, account committed %t, conversation installed %t.", p.OperationID, step, issue, p.AccountCommitted, p.TranscriptInstalled)
	if askAidaNativeIDPattern.MatchString(p.AttemptID) {
		note += " Attempt " + p.AttemptID + "."
	}
	return &switchReport{p.OperationID, p.AttemptID, p.InstanceID, note, p.UpdatedAt}
}

func (h *Home) switchReports() []*switchReport {
	var reports []*switchReport
	for _, p := range h.visibleSwitches() {
		if report := newSwitchReport(p); report != nil && h.getInstanceByID(p.InstanceID) != nil {
			reports = append(reports, report)
		}
	}
	return reports
}

func (h *Home) previewSwitchReport() {
	reports := h.switchReports()
	if len(reports) == 0 {
		h.confirmDialog.noticeBody += "\nNo failed switch with an available session to report."
		return
	}
	chosen := reports[0]
	for i, r := range reports {
		if current := h.confirmDialog.switchReport; current != nil {
			if current.operation == r.operation {
				chosen = reports[(i+1)%len(reports)]
				break
			}
		} else if r.operation == h.switchRecoverySelected {
			chosen = r
			break
		}
	}
	inst := h.getInstanceByID(chosen.instance)
	body := fmt.Sprintf("Session: %s (%s)\n\n%s\n\nAsk Aida posts this note with the usual session metadata to the project channel and rings Aida. No transcript or raw logs included.", inst.Title, inst.ID, chosen.note)
	if warning := askAidaAlreadyAskedLine(inst, askAidaNow()); warning != "" {
		body += "\n" + warning
	}
	h.confirmDialog.ShowSwitchNotice("Report failed switch to Aida", body)
	h.confirmDialog.switchReport = chosen
}

func (h *Home) switchReportKey(key string) tea.Cmd {
	c := h.confirmDialog
	r := c.switchReport
	if r == nil {
		return nil
	}
	if len(h.switchProgressOps) == 0 {
		h.switchDetailsOpen = false
		c.Hide()
		return nil
	}
	switch key {
	case "esc", "o", "n":
		h.openSwitchDetails()
	case "tab":
		h.previewSwitchReport()
	case "c", "ctrl+c":
		return h.copySwitchNotice()
	case "enter":
		current := newSwitchReport(h.switchProgressOps[r.operation])
		if current == nil || *current != *r || h.getInstanceByID(r.instance) == nil {
			h.openSwitchDetails()
			c.noticeBody = "This failure changed or the session disappeared. Review current details below.\n\n" + c.noticeBody
			return nil
		}
		if h.askAidaInFlight[r.instance] || h.askAidaPending[r.instance] != nil {
			h.openSwitchDetails()
			c.noticeBody = "An earlier Ask Aida request is pending for this session. Wait for it or finish it with Ask Aida first.\n\n" + c.noticeBody
			return nil
		}
		h.switchDetailsOpen = false
		c.Hide()
		return h.handleAskAidaSubmit(askAidaSubmitMsg{instanceID: r.instance, note: r.note})
	}
	return nil
}
