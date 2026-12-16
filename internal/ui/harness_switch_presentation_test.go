package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
)

func switchPresentationFor(t *testing.T, h *Home, instanceID string) *session.HarnessSwitchProgress {
	t.Helper()
	for _, p := range h.switchProgressOps {
		if p.InstanceID == instanceID {
			return p
		}
	}
	t.Fatalf("no switch indicator for %s", instanceID)
	return nil
}

func TestSwitchTUIPresentationStatus(t *testing.T) {
	tests := []struct {
		name                      string
		committed, ready, pending bool
		want                      string
	}{
		{name: "ready success", committed: true, ready: true, want: "success"},
		{name: "native pending", committed: true, pending: true, want: "pending"},
		{name: "failure", want: "failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := switchTUIStatus(tt.committed, tt.ready, tt.pending); got != tt.want {
				t.Fatalf("status = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAccountSwitchPendingDoesNotAttachCrossHarnessTarget(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	source.Account = "personal"
	target := session.NewInstanceWithTool("target", source.ProjectPath, "codex")
	target.Account = "work"
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.resumingSessions[source.ID] = time.Now()
	h.instancesMu.Unlock()

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account,
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "codex", account: "work", target: target,
		pending: true, summary: "distinct codex target created; status=pending; readiness=pending",
		err: session.ErrCrossHarnessPending,
	})

	if h.getInstanceByID(target.ID) != nil {
		t.Fatal("pending cross-harness target was auto-attached")
	}
	if target.Tool != "codex" || target.Account != "work" {
		t.Fatalf("pending target was not preserved: %#v", target)
	}
	if h.getInstanceByID(source.ID) != source || source.Tool != "claude" || source.Account != "personal" {
		t.Fatalf("source changed while pending: %#v", source)
	}
	if _, stillResuming := h.resumingSessions[source.ID]; stillResuming {
		t.Fatal("pending completion did not clear the source spinner")
	}
	if h.confirmDialog.IsVisible() {
		t.Fatal("pending switch stole focus")
	}
	if p := switchPresentationFor(t, h, source.ID); p.Status != "pending" || !strings.Contains(p.Reason, "status=pending") {
		t.Fatalf("pending indicator = %#v", p)
	}
}

func TestNativeAccountSwitchReadyUsesSuccessMessage(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("source", t.TempDir(), "codex")
	source.Account = "work"
	h.storage = nil // this presentation test must not persist the synthetic row
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.instancesMu.Unlock()

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: "personal",
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "codex", account: "work", committed: true,
		summary: "status=success; readiness=ready; native destination observed",
	})
	if h.err == nil || !strings.Contains(h.err.Error(), "status=success; readiness=ready") {
		t.Fatalf("ready switch presentation = %v, want explicit success and ready", h.err)
	}
}

func TestNativeAccountSwitchPendingUsesPendingNotice(t *testing.T) {
	h := NewHome()
	// The backend has durably assigned the new native account, but no fresh
	// destination event has made it ready. The current snapshot therefore
	// matches the target while the message retains the original source account.
	source := session.NewInstanceWithTool("source", t.TempDir(), "codex")
	source.Account = "work"
	h.storage = nil // this presentation test must not persist the synthetic row
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.instancesMu.Unlock()

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: "personal",
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "codex", account: "work", committed: true, pending: true,
		summary: "status=pending; readiness=pending; native target start requested",
	})

	if h.confirmDialog.IsVisible() {
		t.Fatal("native pending switch stole focus")
	}
	if p := switchPresentationFor(t, h, source.ID); p.Status != "pending" || !strings.Contains(p.Reason, "readiness=pending") {
		t.Fatalf("native pending indicator = %#v", p)
	}
}

func TestAccountSwitchErrorWithVerifiedTargetDoesNotAttach(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	target := session.NewInstanceWithTool("target", source.ProjectPath, "codex")
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.resumingSessions[source.ID] = time.Now()
	h.instancesMu.Unlock()

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account,
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "codex", account: "work", target: target, targetReady: true,
		err: errors.New("injected post-commit persistence failure"),
	})

	if h.getInstanceByID(target.ID) != nil {
		t.Fatal("verified target with an error and pending=false was attached")
	}
	if h.confirmDialog.IsVisible() || switchPresentationFor(t, h, source.ID).Status != "failed" {
		t.Fatal("error result must show a non-blocking failure indicator")
	}
}

func TestAccountSwitchVerifiedCrossHarnessTargetAttaches(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	target := session.NewInstanceWithTool("target", source.ProjectPath, "codex")
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.resumingSessions[source.ID] = time.Now()
	h.instancesMu.Unlock()

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account,
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "codex", account: "work", target: target, targetReady: true,
		summary: "status=success; readiness=ready",
	})

	if h.getInstanceByID(target.ID) != target {
		t.Fatal("positively verified target was not attached")
	}
}

func TestNativeHarnessSwitchMessageClassifiesResultAndError(t *testing.T) {
	tests := []struct {
		name                   string
		result                 *session.HarnessSwitchResult
		err                    error
		wantCommitted          bool
		wantReady, wantPending bool
		wantStatus             string
		wantRecoveryRequired   bool
	}{
		{
			name:       "nil result",
			err:        errors.New("executor failed before a result"),
			wantStatus: "unchanged",
		},
		{
			name:                 "committed journal error with readiness pending",
			result:               &session.HarnessSwitchResult{Committed: true, DestinationReady: false, Conversation: "journal transition failed"},
			err:                  errors.New("persist completed journal"),
			wantCommitted:        true,
			wantStatus:           "failed",
			wantRecoveryRequired: true,
		},
		{
			name:                 "committed journal error with readiness ready",
			result:               &session.HarnessSwitchResult{Committed: true, DestinationReady: true, Conversation: "journal transition failed"},
			err:                  errors.New("persist completed journal"),
			wantCommitted:        true,
			wantReady:            true,
			wantStatus:           "failed",
			wantRecoveryRequired: true,
		},
		{
			name:          "ordinary native pending",
			result:        &session.HarnessSwitchResult{Committed: true, Conversation: "native readiness pending"},
			wantCommitted: true,
			wantPending:   true,
			wantStatus:    "pending",
		},
		{
			name:          "ready success",
			result:        &session.HarnessSwitchResult{Committed: true, DestinationReady: true, Conversation: "native readiness observed"},
			wantCommitted: true,
			wantReady:     true,
			wantStatus:    "success",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := nativeHarnessSwitchMessage(accountSwitchedMsg{summary: "unchanged"}, tt.result, tt.err)
			if msg.err != tt.err || msg.committed != tt.wantCommitted || msg.targetReady != tt.wantReady || msg.pending != tt.wantPending {
				t.Fatalf("mapped message = %#v", msg)
			}
			if tt.result == nil {
				if msg.summary != "unchanged" {
					t.Fatalf("nil result summary = %q, want unchanged", msg.summary)
				}
				return
			}
			if !strings.Contains(msg.summary, "status="+tt.wantStatus) {
				t.Fatalf("summary = %q, want status=%s", msg.summary, tt.wantStatus)
			}
			if strings.Contains(msg.summary, "recovery_required=true") != tt.wantRecoveryRequired {
				t.Fatalf("summary = %q, recovery_required=%t", msg.summary, tt.wantRecoveryRequired)
			}
			if tt.err != nil && (strings.Contains(msg.summary, "status=pending") || strings.Contains(msg.summary, "status=success")) {
				t.Fatalf("error was presented as pending or success: %q", msg.summary)
			}
		})
	}
}

func TestCrossHarnessSwitchMessageMapsNilTargetFailure(t *testing.T) {
	msg := crossHarnessSwitchMessage(accountSwitchedMsg{sessionID: "source"}, &session.SwitchPreview{TargetHarness: "codex"}, &session.CrossHarnessSwitchResult{TargetCreated: false}, errors.New("load target failed"))
	if msg.target != nil || msg.targetReady || msg.summary == "" || !strings.Contains(msg.summary, "status=failed") {
		t.Fatalf("nil target result was not mapped safely: %#v", msg)
	}
}

func TestAccountSwitchFailureUsesFailureNotice(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.instancesMu.Unlock()

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account,
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "codex", account: "work", err: errors.New("injected switch failure"),
	})
	if h.confirmDialog.IsVisible() || switchPresentationFor(t, h, source.ID).Status != "failed" {
		t.Fatal("failure result must show a non-blocking failure indicator")
	}
}

// A native switch whose failure can't be recorded in time, because a start or
// restart of the session holds its switch lock, still reports the failure,
// and the receipt that shows an earlier step does not replace that notice.
func TestNativeSwitchFailureShownWhenItsReceiptCannotBeUpdated(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := NewHome()
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.instancesMu.Unlock()
	lock, err := session.AcquireSwitchSourceLock(source.ID)
	if err != nil {
		t.Fatalf("hold the switch lock: %v", err)
	}
	defer lock.Release()
	running := &session.HarnessSwitchProgress{InstanceID: source.ID, OperationID: "op-1", Status: "running", UpdatedAt: time.Now()}

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account,
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "claude", account: "work", nativeProgress: running, err: errors.New("injected restart failure"),
	})
	if h.confirmDialog.IsVisible() {
		t.Fatal("failure indicator stole focus")
	}
	if p := switchPresentationFor(t, h, source.ID); p.Status != "failed" || !strings.Contains(p.Reason, "injected restart failure") {
		t.Fatalf("failure indicator = %#v", p)
	}
	h.presentHarnessSwitchProgress(running)
	if p := switchPresentationFor(t, h, source.ID); p.Status != "failed" {
		t.Fatalf("after a poll the failure was replaced: %#v", p)
	}
}

// A refused switch because the destination is not provably stale (newer, or
// genuinely divergent) must never be an acknowledge-only dead end: it offers
// the explicit "Archive & Switch" retry instead of a plain failure notice.
func TestAccountSwitchDivergentDestinationOffersArchiveAction(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	source.Account = "personal"
	h.instancesMu.Lock()
	h.instances = []*session.Instance{source}
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	h.instancesMu.Unlock()

	_, _ = h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account,
		sourceProject: source.ProjectPath, sourceTitle: source.Title, sourceGroup: source.GroupPath,
		sourceCommand: source.Command, sourceStatus: source.Status,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "claude", account: "seminno",
		destinationDivergent: true,
		err:                  fmt.Errorf("%w; preserving both files and refusing overwrite: /path/to.jsonl", session.ErrSwitchDestinationDivergent),
	})

	if h.confirmDialog.IsVisible() || switchPresentationFor(t, h, source.ID).Status != "failed" {
		t.Fatal("divergent destination should first show a non-blocking failure")
	}
	h.openSwitchDetails()
	if !strings.Contains(h.confirmDialog.noticeBody, "press r") {
		t.Fatal("details did not offer archive retry")
	}
	h.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if !h.confirmDialog.IsVisible() || h.confirmDialog.GetConfirmType() != ConfirmArchiveDestinationSwitch {
		t.Fatalf("requested archive action did not open: visible=%t type=%v", h.confirmDialog.IsVisible(), h.confirmDialog.GetConfirmType())
	}
	if h.confirmDialog.TargetHarness() != "claude" || h.confirmDialog.TargetAccount() != "seminno" {
		t.Fatalf("archive action lost the retry target: harness=%q account=%q", h.confirmDialog.TargetHarness(), h.confirmDialog.TargetAccount())
	}

	// Golden frame: the rendered dialog must name both the risk and the
	// specific recovery action, never leaving the user with only "failed".
	frame := h.confirmDialog.View()
	for _, want := range []string{"Archive Destination Copy?", "Archive & Switch", "pre-switch-", "never deleted", "Cancel"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("archive-destination dialog frame missing %q:\n%s", want, frame)
		}
	}
}

func TestAccountSwitchDivergentDestinationKeepsNativeReceipt(t *testing.T) {
	h := NewHome()
	source := session.NewInstanceWithTool("source", t.TempDir(), "claude")
	source.Account = "personal"
	h.instanceByID[source.ID] = source
	h.switchGenerations[source.ID] = 1
	native := switchIndicatorFixture(source.ID, source.Title, "work")
	native.OperationID = "native-operation"
	native.AttemptID = "native-attempt"
	native.Status, native.Steps[0].Status = "failed", "failed"
	native.Reason = "destination divergent"
	h.Update(accountSwitchedMsg{
		sessionID: source.ID, generation: 1,
		sourceTool: source.Tool, sourceAccount: source.Account, sourceProject: source.ProjectPath,
		sourceTitle: source.Title, sourceGroup: source.GroupPath, sourceCommand: source.Command,
		sourceClaudeID: source.ClaudeSessionID, sourceCodexID: source.CodexSessionID, sourceCWD: source.EffectiveWorkingDir(),
		targetHarness: "claude", account: "work", nativeProgress: native,
		destinationDivergent: true, err: session.ErrSwitchDestinationDivergent,
	})
	shown := switchPresentationFor(t, h, source.ID)
	if shown.OperationID != native.OperationID || len(shown.Steps) != len(native.Steps) || shown.ProgressPath != native.ProgressPath {
		t.Fatalf("native divergent receipt was replaced by a synthetic summary: %#v", shown)
	}
	if _, ok := h.switchRecovery[native.OperationID]; !ok || len(h.switchProgressOps) != 1 {
		t.Fatal("native divergent failure lost recovery or created duplicate indicators")
	}
}

func TestSwitchProgressSurvivesRestartAndPresentsTerminalReceipt(t *testing.T) {
	h := NewHome()
	h.width = 120
	p := &session.HarnessSwitchProgress{InstanceID: "fixture", OperationID: "operation-123", Title: "Aida fixture", TargetAccount: "codex-4", FinalAccount: "codex-4", Status: "running", Sequence: 1,
		Steps:   []session.HarnessSwitchStep{{ID: "stopping", Name: "Stopping (graceful exit)", Status: "running"}},
		LogPath: "/logs/harness-switch.jsonl", JournalPath: "/runtime/switch.json", ProgressPath: "/runtime/progress.json", LatestLogEntry: `{"operation_id":"operation-123","seq":1}`}
	h.presentHarnessSwitchProgress(p)
	if h.confirmDialog.IsVisible() || !strings.Contains(h.renderSwitchStrip(), "Stopping (graceful exit)") {
		t.Fatal("running switch is invisible or stole focus")
	}
	// The status receipt is independent of the instance/pane and survives its
	// replacement by a storage watcher during a restart.
	h.instanceByID = map[string]*session.Instance{}
	p.Status = "success"
	p.Sequence++
	h.presentHarnessSwitchProgress(p)
	if !strings.Contains(h.renderSwitchStrip(), "codex-4") || switchPresentationFor(t, h, "fixture").Status != "success" {
		t.Fatal("success missing named account")
	}
	p.Status = "failed"
	p.FailedStep = "verifying"
	p.Reason = "Hooks need review"
	p.Sequence++
	h.presentHarnessSwitchProgress(p)
	h.openSwitchDetails()
	for _, want := range []string{"operation-123", "Hooks need review", "/logs/harness-switch.jsonl", `"seq":1`} {
		if !strings.Contains(h.confirmDialog.noticeBody, want) {
			t.Fatalf("missing copyable diagnostic %q", want)
		}
	}
}
