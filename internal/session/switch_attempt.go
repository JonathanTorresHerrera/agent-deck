package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// SwitchAttempt is one terminal receipt per invocation, separate from the
// recoverable operation journal (which can be reused across many retries).
// If a caller's save fails after the switch returned, it appends a failed line
// with the same attempt_id (RecordSwitchSaveFailure), so the last line for an
// attempt_id is its final outcome.
// It contains identifiers/metadata only, never launch commands or credentials.
type SwitchAttempt struct {
	ID         string    `json:"attempt_id"`
	Timestamp  time.Time `json:"ts"`
	SessionID  string    `json:"session_id"`
	Title      string    `json:"title"`
	Tool       string    `json:"tool"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	TargetTool string    `json:"target_tool"`
	Trigger    string    `json:"trigger"`
	Step       string    `json:"step"`
	Outcome    string    `json:"outcome"`
	Error      string    `json:"error"`
	// OperationID and Journal name the switch operation and the journal file
	// (its base name) this attempt used, when it got that far.
	OperationID string `json:"operation_id,omitempty"`
	Journal     string `json:"journal,omitempty"`
	// RecordOnly, AccountCommitted and TranscriptInstalled say what this
	// attempt really did: repaired only the record, left storage holding the
	// new account, installed a conversation in the target account.
	RecordOnly          bool   `json:"record_only"`
	AccountCommitted    bool   `json:"account_committed"`
	TranscriptInstalled bool   `json:"transcript_installed"`
	Reason              string `json:"reason,omitempty"`
	// ReasonCode, TargetScreen and Rollback are the progress fields of the same
	// names.
	ReasonCode   string `json:"reason_code,omitempty"`
	TargetScreen string `json:"target_screen,omitempty"`
	Rollback     string `json:"rollback,omitempty"`
	// FinishedAt is when the receipt was written; Timestamp is when the
	// attempt started.
	FinishedAt time.Time `json:"finished_at"`
}

type SwitchAttemptError struct {
	AttemptID string
	Cause     error
}

func (e *SwitchAttemptError) Error() string {
	return fmt.Sprintf("Account switch failed (log %s): %v", e.AttemptID, e.Cause)
}
func (e *SwitchAttemptError) Unwrap() error { return e.Cause }
func SwitchAttemptID(err error) string {
	var e *SwitchAttemptError
	if errors.As(err, &e) {
		return e.AttemptID
	}
	return ""
}

func NewSwitchAttempt(inst *Instance, target SwitchPreviewTarget, trigger string) *SwitchAttempt {
	var nonce [16]byte
	// crypto/rand.Read terminates on entropy failure in supported Go versions.
	_, _ = rand.Read(nonce[:])
	a := &SwitchAttempt{ID: hex.EncodeToString(nonce[:]), Timestamp: time.Now().UTC(), To: target.Account, TargetTool: target.Harness, Trigger: trigger, Step: "preflight"}
	if inst != nil {
		a.SessionID, a.Title, a.Tool, a.From = inst.ID, inst.Title, inst.Tool, inst.Account
	}
	if a.Trigger == "" {
		a.Trigger = os.Getenv("AGENTDECK_SWITCH_TRIGGER")
		if a.Trigger == "" {
			if os.Getenv("JEV_ROUTER_HOME") != "" {
				a.Trigger = "rotator"
			} else {
				a.Trigger = "cli"
			}
		}
	}
	return a
}

// recordProgress copies what the executor's progress says this attempt did.
func (a *SwitchAttempt) recordProgress(p *HarnessSwitchProgress) {
	if a == nil || p == nil {
		return
	}
	a.OperationID = p.OperationID
	if p.JournalPath != "" && p.JournalPath != p.ProgressPath {
		a.Journal = filepath.Base(p.JournalPath)
	}
	a.RecordOnly, a.AccountCommitted, a.TranscriptInstalled = p.RecordOnly, p.AccountCommitted, p.TranscriptInstalled
	a.Reason, a.ReasonCode, a.TargetScreen, a.Rollback = p.Reason, p.ReasonCode, p.TargetScreen, p.Rollback
}

func (a *SwitchAttempt) Finish(outcome, step string, cause error) error {
	a.Outcome, a.Step = outcome, step
	a.FinishedAt = time.Now().UTC()
	if outcome == "success" && cause == nil {
		kickSeatUsageRefresh(a.From, a.To) // Patch 54: preview usage follows the switch
	}
	if cause != nil {
		a.Error = cause.Error()
	}
	err := a.appendReceipt()
	if err != nil {
		cause = errors.Join(cause, fmt.Errorf("persist switch attempt receipt: %w", err))
	}
	if cause != nil {
		return &SwitchAttemptError{AttemptID: a.ID, Cause: cause}
	}
	return nil
}

// appendReceipt appends this attempt as one line of switch-attempts.jsonl.
func (a *SwitchAttempt) appendReceipt() error {
	root, err := agentpaths.LegacyDir()
	if err == nil {
		err = os.MkdirAll(root, 0700)
		if err == nil {
			path := filepath.Join(root, "switch-attempts.jsonl")
			var lock *ConfigFileLock
			lock, err = AcquireConfigFileLock(path)
			if err == nil {
				defer lock.Release()
				var f *os.File
				f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
				if err == nil {
					data, marshalErr := json.Marshal(a)
					if marshalErr == nil {
						_, err = f.Write(append(data, '\n'))
					} else {
						err = marshalErr
					}
					if err == nil {
						err = f.Sync()
					}
					err = errors.Join(err, f.Close())
				}
			}
		}
	}
	return err
}

// RecordSwitchFailure covers adapter refusals before the executor is entered.
func RecordSwitchFailure(inst *Instance, target SwitchPreviewTarget, trigger, step string, cause error) error {
	return NewSwitchAttempt(inst, target, trigger).Finish("failed", step, cause)
}

// RecordSwitchSaveFailure records a failed final line for an attempt whose
// switch returned success but whose caller's follow-up save then failed. It
// reuses the attempt's id, and takes what the switch did (account committed,
// record only, transcript installed) from result. A nil result still writes a
// line, for a new attempt id. It returns only a failure to write the line.
func RecordSwitchSaveFailure(inst *Instance, trigger string, result *HarnessSwitchResult, cause error) error {
	a := NewSwitchAttempt(inst, SwitchPreviewTarget{}, trigger)
	if result != nil {
		if result.AttemptID != "" {
			a.ID = result.AttemptID
		}
		if result.OldTool != "" {
			a.Tool = result.OldTool
		}
		a.From, a.To, a.TargetTool = result.OldAccount, result.NewAccount, result.NewTool
		if result.Progress != nil {
			a.OperationID = result.Progress.OperationID
		}
		a.RecordOnly, a.AccountCommitted, a.TranscriptInstalled = result.RecordOnly, result.AccountCommitted, result.TranscriptInstalled
	}
	a.Outcome, a.Step, a.FinishedAt = "failed", "switching_account", time.Now().UTC()
	if cause != nil {
		a.Error = cause.Error()
	}
	return a.appendReceipt()
}

// RecordAccountSwitchSaveFailure is RecordSwitchSaveFailure for the
// account-only compatibility result.
func RecordAccountSwitchSaveFailure(inst *Instance, trigger string, result *AccountSwitchResult, cause error) error {
	if result == nil {
		return RecordSwitchSaveFailure(inst, trigger, nil, cause)
	}
	native := &HarnessSwitchResult{
		AttemptID: result.AttemptID, OldAccount: result.OldAccount, NewAccount: result.NewAccount,
		RecordOnly: result.RecordOnly, TranscriptInstalled: result.TranscriptInstalled, AccountCommitted: result.AccountCommitted,
		Progress: &HarnessSwitchProgress{OperationID: result.OperationID},
	}
	if inst != nil {
		native.NewTool = inst.Tool
	}
	return RecordSwitchSaveFailure(inst, trigger, native, cause)
}
