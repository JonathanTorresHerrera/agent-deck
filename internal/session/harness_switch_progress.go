package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var activeHarnessSwitchProgress sync.Map // instance ID -> lifecycle callback; source lock owns registration.

func notifyHarnessSwitchLifecycle(inst *Instance, step string) {
	if callback, ok := activeHarnessSwitchProgress.Load(inst.ID); ok {
		callback.(func(string))(step)
	}
}

type HarnessSwitchStep struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

type HarnessSwitchProgress struct {
	AttemptID     string              `json:"attempt_id"`
	OperationID   string              `json:"operation_id"`
	InstanceID    string              `json:"instance_id"`
	Title         string              `json:"title"`
	TargetAccount string              `json:"target_account"`
	FinalAccount  string              `json:"final_account"`
	Status        string              `json:"status"`
	Steps         []HarnessSwitchStep `json:"steps"`
	FailedStep    string              `json:"failed_step,omitempty"`
	Reason        string              `json:"reason,omitempty"`
	// ReasonCode is a stable name for why the switch failed, for the failures
	// that have one: a SwitchReason constant. Reason is text for a person.
	ReasonCode string `json:"reason_code,omitempty"`
	// TargetScreen says what the switch saw on the screen of the target it
	// started, or of the session it had nothing to start for: one of the
	// SwitchTarget constants, or nothing if it didn't look.
	TargetScreen string `json:"target_screen,omitempty"`
	// Rollback says what happened to the session after its target did not come
	// up: one of the SwitchRollback constants.
	Rollback       string    `json:"rollback,omitempty"`
	Sequence       uint64    `json:"seq"`
	LatestLogEntry string    `json:"latest_log_entry"`
	LogPath        string    `json:"log_path"`
	JournalPath    string    `json:"journal_path"`
	ProgressPath   string    `json:"progress_path"`
	UpdatedAt      time.Time `json:"updated_at"`
	Warnings       []string  `json:"warnings,omitempty"`
	// AccountCommitted, RecordOnly and TranscriptInstalled copy the result's
	// fields of the same names, so a receipt says which step really happened:
	// whether storage holds the new account, whether only the record was
	// repaired, and whether a conversation was installed.
	AccountCommitted    bool `json:"account_committed"`
	RecordOnly          bool `json:"record_only"`
	TranscriptInstalled bool `json:"transcript_installed"`
}

type HarnessSwitchFailure struct {
	Progress *HarnessSwitchProgress
	Cause    error
}

func (e *HarnessSwitchFailure) Error() string { return e.Cause.Error() }
func (e *HarnessSwitchFailure) Unwrap() error { return e.Cause }

func HarnessSwitchProgressFor(result *HarnessSwitchResult, err error) *HarnessSwitchProgress {
	if result != nil && result.Progress != nil {
		return result.Progress
	}
	var failure *HarnessSwitchFailure
	if errors.As(err, &failure) {
		return failure.Progress
	}
	return nil
}

func ReadHarnessSwitchProgress(id string) (*HarnessSwitchProgress, error) {
	path, err := HarnessSwitchProgressPath(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p HarnessSwitchProgress
	if err = json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// HarnessSwitchProgressPath lets the TUI stat a receipt before decoding it.
// A switch writes this small file only when its step changes.
func HarnessSwitchProgressPath(id string) (string, error) {
	if !validSwitchIdentity(id) {
		return "", fmt.Errorf("invalid switch instance ID")
	}
	return runtimeDataPath(filepath.Join("harness-switch-progress", switchOperationID(id)+".json"))
}

// ExecuteHarnessSwitch holds the source lock through progress, lifecycle and
// registry work. The receipt lives outside the restarted harness, and survives
// TUI/CLI recreation. A failed lock never overwrites an active operation.
func ExecuteHarnessSwitch(cfg *UserConfig, inst *Instance, opts HarnessSwitchOptions) (result *HarnessSwitchResult, err error) {
	attempt := NewSwitchAttempt(inst, opts.Target, opts.Trigger)
	external := opts.AttemptID != ""
	if external {
		attempt.ID = opts.AttemptID
	}
	defer func() {
		outcome, step := "pending", "preflight"
		if result != nil {
			result.AttemptID = attempt.ID
			if result.DestinationReady {
				outcome = "success"
			}
			if result.Progress != nil {
				step = result.Progress.activeStep()
			}
		}
		if p := HarnessSwitchProgressFor(result, err); p != nil {
			p.AttemptID = attempt.ID
			step = p.activeStep()
			attempt.recordProgress(p)
		}
		if err != nil {
			outcome = "failed"
		}
		if external {
			if err != nil {
				err = &SwitchAttemptError{AttemptID: attempt.ID, Cause: err}
			}
		} else {
			err = attempt.Finish(outcome, step, err)
		}
	}()
	if inst == nil || !validSwitchIdentity(inst.ID) {
		return nil, fmt.Errorf("session has no safe switch identity")
	}
	lock, err := acquireHarnessSwitchSourceLock(inst.ID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSwitchBusy, err)
	}
	defer lock.Release()
	// The commit is bound to the record this copy was loaded from. Refuse a
	// copy whose record has changed since, before anything is stopped: its
	// switch would stop the session and only then fail that commit.
	if err := inst.checkStoredRecordUnchanged(); err != nil {
		return nil, err
	}
	// The same for a record removed since, when this switch commits to
	// storage. Start and restart let a missing record through.
	if opts.Storage != nil {
		if err := inst.checkStoredRecordStillExists(); err != nil {
			return nil, err
		}
	}
	p, err := newHarnessSwitchProgress(inst, opts)
	if err != nil {
		return nil, err
	}
	p.AttemptID = attempt.ID
	// What this attempt did is its own, even on a receipt it shares with an
	// earlier attempt of the same operation.
	p.AccountCommitted, p.RecordOnly, p.TranscriptInstalled = false, false, false
	p.ReasonCode, p.TargetScreen, p.Rollback = "", "", ""
	opts.progress = p
	activeHarnessSwitchProgress.Store(inst.ID, func(step string) { setSwitchStep(opts, step) })
	defer activeHarnessSwitchProgress.Delete(inst.ID)
	setSwitchStep(opts, "preflight")
	defer func() {
		if err == nil && result != nil && result.Committed && opts.Storage != nil {
			err = opts.Storage.CommitNativeHarnessSwitch(inst, result)
		}
		if err == nil {
			// After the commit, so that a refusal leaves no unfinished journal.
			err = checkRepeatedSwitch(inst, opts, result)
		}
		p.FinalAccount = inst.Account
		if result != nil {
			// The executor marks an install on the progress as it happens, so
			// a failure after it still says the conversation was installed.
			p.AccountCommitted, p.RecordOnly = result.AccountCommitted, result.RecordOnly
			p.TranscriptInstalled = p.TranscriptInstalled || result.TranscriptInstalled
			p.TargetScreen, p.Rollback = result.TargetScreen, result.Rollback
		}
		if err != nil {
			p.Status, p.Reason = "failed", err.Error()
			switch {
			case errors.Is(err, ErrSwitchAccountDialog):
				p.ReasonCode = SwitchReasonAccountDialog
			case errors.Is(err, ErrSwitchTargetGone):
				p.ReasonCode = SwitchReasonTargetGone
			}
			for i := range p.Steps {
				if p.Steps[i].Status == "running" {
					p.Steps[i].Status = "failed"
					p.FailedStep = p.Steps[i].ID
					now := time.Now()
					p.Steps[i].CompletedAt = &now
				}
			}
			if p.FailedStep == "" {
				p.FailedStep = "switching_account"
			}
		} else if result != nil && result.Committed && result.DestinationReady {
			p.Status = "success"
		} else {
			p.Status = "pending"
			p.Reason = "Account committed; native destination readiness remains pending"
			if result != nil && result.Conversation != "" {
				p.Reason = result.Conversation
			}
		}
		now := time.Now()
		for i := range p.Steps {
			if p.Status == "success" && p.Steps[i].Status == "pending" {
				p.Steps[i].Status = "skipped"
				p.Steps[i].CompletedAt = &now
			}
			if p.Steps[i].Status == "running" && p.Status == "success" {
				p.Steps[i].Status = "completed"
				p.Steps[i].CompletedAt = &now
			}
			if opts.NoStart && p.Steps[i].Status != "failed" && (p.Steps[i].ID == "resuming" || p.Steps[i].ID == "verifying") {
				p.Steps[i].Status = "skipped"
				p.Steps[i].CompletedAt = &now
			}
		}
		if result != nil {
			result.Progress = p
			result.Warnings = append(result.Warnings, p.Warnings...)
		}
		p.publish(opts.Progress)
		if err != nil {
			err = &HarnessSwitchFailure{Progress: p, Cause: err}
		}
	}()
	return executeHarnessSwitch(cfg, inst, opts)
}

func displaySwitchAccount(account string) string {
	if account == "" {
		return "default"
	}
	return account
}

func setSwitchStep(opts HarnessSwitchOptions, id string) {
	p := opts.progress
	if p == nil {
		return
	}
	now := time.Now()
	for i := range p.Steps {
		s := &p.Steps[i]
		if s.Status == "running" {
			s.Status = "completed"
			s.CompletedAt = &now
		}
		if s.ID == id {
			s.Status = "running"
			if s.StartedAt == nil {
				s.StartedAt = &now
			}
			s.CompletedAt = nil
		}
	}
	p.publish(opts.Progress)
}

func (p *HarnessSwitchProgress) publish(callback func(HarnessSwitchProgress)) {
	p.Sequence++
	p.UpdatedAt = time.Now()
	entry, _ := json.Marshal(struct {
		OperationID string    `json:"operation_id"`
		Seq         uint64    `json:"seq"`
		Status      string    `json:"status"`
		Step        string    `json:"step"`
		Reason      string    `json:"reason,omitempty"`
		At          time.Time `json:"at"`
	}{p.OperationID, p.Sequence, p.Status, p.activeStep(), p.Reason, p.UpdatedAt})
	p.LatestLogEntry = string(entry)
	if err := os.MkdirAll(filepath.Dir(p.LogPath), 0700); err == nil {
		if f, e := os.OpenFile(p.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); e == nil {
			_, _ = f.Write(append(entry, '\n'))
			_ = f.Close()
		}
	}
	data, _ := json.MarshalIndent(p, "", "  ")
	if err := os.MkdirAll(filepath.Dir(p.ProgressPath), 0700); err == nil {
		_ = writeFileDurable(p.ProgressPath, data, 0600)
	}
	if callback != nil {
		snapshot := *p
		snapshot.Steps = append([]HarnessSwitchStep(nil), p.Steps...)
		snapshot.Warnings = append([]string(nil), p.Warnings...)
		callback(snapshot)
	}
}
func (p *HarnessSwitchProgress) activeStep() string {
	for _, s := range p.Steps {
		if s.Status == "running" || s.Status == "failed" {
			return s.ID
		}
	}
	return p.Status
}

func (p *HarnessSwitchProgress) Text() string {
	if p == nil {
		return ""
	}
	var b strings.Builder
	if p.Status == "success" {
		fmt.Fprintf(&b, "Switched %s to %s\n", p.Title, displaySwitchAccount(p.FinalAccount))
	} else {
		fmt.Fprintf(&b, "%s -> %s: %s\n", p.Title, displaySwitchAccount(p.TargetAccount), p.Status)
	}
	for n, s := range p.Steps {
		fmt.Fprintf(&b, "%d. %s [%s]\n", n+1, s.Name, s.Status)
	}
	if p.FailedStep != "" {
		fmt.Fprintf(&b, "\nAccount switch failed (log %s)\nFailed step: %s\n", p.AttemptID, p.FailedStep)
	}
	if p.Reason != "" {
		fmt.Fprintf(&b, "\n%s\n", p.Reason)
	}
	if len(p.Warnings) > 0 {
		fmt.Fprintf(&b, "\n%s\n", strings.Join(p.Warnings, "\n"))
	}
	fmt.Fprintf(&b, "\noperation_id: %s\nLatest entry: %s\nJournal: %s\nDeck log: %s\nProgress: %s", p.OperationID, p.LatestLogEntry, p.JournalPath, p.LogPath, p.ProgressPath)
	return b.String()
}

// Fields is shared by CLI and MCP adapters; diagnostics are never clipped.
func (p *HarnessSwitchProgress) Fields() map[string]any {
	if p == nil {
		return map[string]any{}
	}
	data, _ := json.Marshal(p)
	fields := map[string]any{}
	_ = json.Unmarshal(data, &fields)
	return fields
}

func newHarnessSwitchProgress(inst *Instance, opts HarnessSwitchOptions) (*HarnessSwitchProgress, error) {
	path, pathErr := runtimeDataPath(filepath.Join("harness-switch-progress", switchOperationID(inst.ID)+".json"))
	if pathErr != nil {
		return nil, pathErr
	}
	logPath, pathErr := logDataPath("harness-switch.jsonl")
	if pathErr != nil {
		return nil, pathErr
	}
	request := switchRequestGeneration(identityForInstance(inst), opts.Target, opts.NoStart)
	p := &HarnessSwitchProgress{OperationID: switchOperationIDForRequest(inst.ID, request), InstanceID: inst.ID, Title: inst.Title, TargetAccount: opts.Target.Account, FinalAccount: inst.Account, Status: "running", LogPath: logPath, JournalPath: path, ProgressPath: path}
	p.Steps = harnessSwitchSteps(opts.Target.Account, nil)
	if opts.OperationID != "" {
		if !validSwitchIdentity(opts.OperationID) || len(opts.OperationID) > 200 {
			return nil, fmt.Errorf("invalid switch operation ID")
		}
		p.OperationID = opts.OperationID
		if prior, err := ReadHarnessSwitchProgress(inst.ID); err == nil && prior.OperationID == opts.OperationID {
			if prior.TargetAccount != opts.Target.Account {
				return nil, fmt.Errorf("switch progress target changed")
			}
			// An older build's receipt has fewer steps; keep what it recorded.
			prior.Steps = harnessSwitchSteps(opts.Target.Account, prior.Steps)
			return prior, nil
		}
	}
	return p, nil
}

// harnessSwitchSteps lists a switch's steps in the order they happen. Steps
// a run skips stay pending, and are marked skipped when it succeeds:
//
//	preflight           checks before anything is saved, stopped or copied
//	waiting_for_idle    waits for a running source to finish its turn
//	copying             stages a copy of the source conversation
//	stopping            stops the source
//	resolve_session_id  proves the exact conversation (and reads it again)
//	installing          installs the final copy in the target account
//	switching_account   commits the target account
//	record_repair       repairs only the record of a completed switch
//	resuming            starts the session on the target account
//	verifying           checks that the target account is active
//
// Steps in prior keep their status and times, so a receipt written by an
// older build gains the steps it did not know.
func harnessSwitchSteps(targetAccount string, prior []HarnessSwitchStep) []HarnessSwitchStep {
	names := [][2]string{
		{"preflight", "Preflight"},
		{"waiting_for_idle", "Waiting for idle"},
		{"copying", "Copying the conversation"},
		{"stopping", "Stopping (graceful exit)"},
		{"resolve_session_id", "Resolving session ID"},
		{"installing", "Installing the conversation"},
		{"switching_account", "Switching account -> " + displaySwitchAccount(targetAccount)},
		{"record_repair", "Repairing the record (nothing copied)"},
		{"resuming", "Resuming"},
		{"verifying", "Verifying the new account is active"},
	}
	steps := make([]HarnessSwitchStep, 0, len(names))
	for _, name := range names {
		step := HarnessSwitchStep{ID: name[0], Name: name[1], Status: "pending"}
		for _, old := range prior {
			if old.ID == name[0] {
				step = old
				break
			}
		}
		steps = append(steps, step)
	}
	return steps
}

// RecordHarnessSwitchProgress joins MCP's graceful-exit and readiness phases
// to the same receipt used by the native executor. It never changes a session
// account, starts a process, or installs/trusts hooks.
func RecordHarnessSwitchProgress(inst *Instance, operationID, targetAccount, step, status, reason string) (*HarnessSwitchProgress, error) {
	return recordHarnessSwitchProgress(inst, operationID, targetAccount, step, status, reason, 0)
}

// RecordHarnessSwitchProgressWithin is RecordHarnessSwitchProgress for a
// caller that must not block, such as the TUI's update loop. A start or
// restart of the same session holds the session's switch lock until its spawn
// finishes, so this waits at most wait for it and then returns an error
// wrapping ErrSwitchBusy, having written nothing.
func RecordHarnessSwitchProgressWithin(inst *Instance, operationID, targetAccount, step, status, reason string, wait time.Duration) (*HarnessSwitchProgress, error) {
	if wait <= 0 {
		return nil, fmt.Errorf("progress wait must be positive")
	}
	return recordHarnessSwitchProgress(inst, operationID, targetAccount, step, status, reason, wait)
}

// recordHarnessSwitchProgress waits for the switch lock without a bound when
// wait is 0.
func recordHarnessSwitchProgress(inst *Instance, operationID, targetAccount, step, status, reason string, wait time.Duration) (*HarnessSwitchProgress, error) {
	if inst == nil || !validSwitchIdentity(inst.ID) || operationID == "" {
		return nil, fmt.Errorf("progress requires exact session and operation IDs")
	}
	var lock *ConfigFileLock
	var err error
	if wait > 0 {
		var path string
		if path, err = harnessSwitchSourceLockPath(inst.ID); err == nil {
			lock, err = AcquireConfigFileLockTimeout(path, wait)
		}
	} else {
		lock, err = acquireHarnessSwitchSourceLock(inst.ID)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSwitchBusy, err)
	}
	defer lock.Release()
	opts := HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: inst.Tool, Account: targetAccount}, OperationID: operationID}
	p, err := newHarnessSwitchProgress(inst, opts)
	if err != nil {
		return nil, err
	}
	if prior, readErr := ReadHarnessSwitchProgress(inst.ID); readErr == nil && prior.OperationID != operationID && prior.Status == "running" && time.Since(prior.UpdatedAt) < 10*time.Minute {
		return nil, ErrSwitchBusy
	}
	validStep := false
	for _, s := range p.Steps {
		if s.ID == step {
			validStep = true
		}
	}
	if !validStep {
		return nil, fmt.Errorf("unknown switch progress step %q", step)
	}
	switch status {
	case "running", "pending", "success", "failed":
	default:
		return nil, fmt.Errorf("invalid switch progress status")
	}
	if status == "success" && inst.Account != targetAccount {
		return nil, fmt.Errorf("cannot report success: target account is not committed")
	}
	opts.progress = p
	p.Status = "running"
	setSwitchStep(opts, step)
	p.Status, p.Reason, p.FinalAccount = status, reason, inst.Account
	if status == "failed" {
		p.FailedStep = step
	}
	if status == "success" || status == "failed" {
		now := time.Now()
		for i := range p.Steps {
			if status == "success" && p.Steps[i].Status == "pending" {
				p.Steps[i].Status = "skipped"
				p.Steps[i].CompletedAt = &now
			}
			if p.Steps[i].Status == "running" {
				p.Steps[i].Status = "completed"
				if status == "failed" {
					p.Steps[i].Status = "failed"
				}
				p.Steps[i].CompletedAt = &now
			}
		}
	}
	p.publish(nil)
	return p, nil
}
