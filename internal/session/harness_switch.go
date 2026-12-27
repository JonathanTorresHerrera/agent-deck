package session

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// HarnessSwitchOptions is the common execution input for the CLI and TUI.
type HarnessSwitchOptions struct {
	OperationID string
	AttemptID   string // External MCP owner writes the terminal attempt receipt.
	Trigger     string
	Progress    func(HarnessSwitchProgress)
	progress    *HarnessSwitchProgress
	Target      SwitchPreviewTarget
	MaxBytes    int
	NoStart     bool
	// Storage, when set, makes ExecuteHarnessSwitch persist the account/native-ID
	// mutation to the registry itself, in the same operation as the transcript
	// install, instead of leaving that write to a second caller-side step that
	// can be skipped or forgotten. A caller that still performs its own
	// follow-up Storage.CommitNativeHarnessSwitch call gets a safe no-op
	// acknowledgement (HarnessSwitchResult.nativeStorageAcknowledgement).
	Storage *Storage
	// ArchiveDestination authorizes archiving an existing destination transcript
	// that is not provably stale (newer, or diverges after its common prefix
	// with the source) instead of refusing the switch. Nil/false preserves the
	// safe-by-default refusal; a stale destination (its newest event strictly
	// predates the source's) is always archived automatically regardless of
	// this flag.
	ArchiveDestination bool
	// ArchiveOnlyIfHeld narrows both ArchiveDestination and the automatic
	// archive of a stale destination: a destination that is not a strict
	// prefix of the source is archived only when the staged source holds its
	// last conversation record (claudeCopyHoldsLastRecord, the rule superset
	// selection installs by), checked under the destination's install lock. A
	// Codex rollout has no such record, so nothing is archived. `session set
	// <id> account` sets it: no resume reads an archived copy.
	ArchiveOnlyIfHeld bool
	// RequireStopped refuses a running session with ErrSwitchSourceRunning,
	// before any journal is replayed or written, so nothing has changed when
	// it does: `session set … account` moves only a stopped session's
	// conversation, and never stops or starts one. The check runs under the
	// switch source and journal locks, after the preview refusals; it holds
	// until the commit only once Start, restart and StartWithMessage take the
	// source lock too. A request for the account the session already has is
	// refused the same way, so a caller answers that one itself.
	RequireStopped bool
	// LeaveAccountDialog keeps a native Claude switch from looking at its
	// target's screen. If Claude asks there what to do with a conversation that
	// another login started, or has ended, the switch stays pending. The TUI
	// sets it: it shows its user that Claude needs an account choice and helps
	// to make it, or that the session has stopped. Every other caller gets
	// ErrSwitchAccountDialog or ErrSwitchTargetGone, and the session goes back
	// to its source account. A switch that had nothing to start only gets the
	// first of them, and leaves its session alone (checkRepeatedSwitch).
	LeaveAccountDialog bool
}

// ErrSwitchSourceRunning is returned when HarnessSwitchOptions.RequireStopped
// is set and the session is running. Nothing was stopped, copied or saved.
var ErrSwitchSourceRunning = errors.New("switch source is running")

// ErrSwitchDestinationDivergent marks the specific "destination already has a
// newer or genuinely divergent transcript" refusal so callers (CLI/TUI) can
// offer an explicit "archive destination and switch" retry instead of a dead
// end. It is never returned for a destination that install already proved
// stale: that case is archived automatically.
var ErrSwitchDestinationDivergent = errors.New("destination contains a divergent or newer conversation")

// HarnessSwitchResult is deliberately explicit about continuity. Committed is
// true only after the destination identity and readiness checks pass (or when
// the source was already at the requested target and the operation is a retry).
type HarnessSwitchResult struct {
	FreshSession         bool
	AttemptID            string
	Progress             *HarnessSwitchProgress
	Preview              *SwitchPreview
	OldTool              string
	NewTool              string
	OldAccount           string
	NewAccount           string
	Continuity           string
	Conversation         string
	SourceArtifactSHA256 string
	DestinationPath      string
	DestinationReady     bool
	Restarted            bool
	Committed            bool
	Warnings             []string
	LossDisclosure       []string
	// DestinationArchived is the path an existing destination transcript was
	// moved to before this switch installed the source's transcript in its
	// place, or "" when no archive happened.
	DestinationArchived string
	// RecordOnly is true when this operation changed only the session record:
	// a completed switch whose record update was lost was repaired, and no
	// conversation was copied, stopped or restarted.
	RecordOnly bool
	// TranscriptInstalled is true once this operation installed the
	// conversation in the target account.
	TranscriptInstalled bool
	// AccountCommitted is true while storage holds the account this operation
	// wrote: false for a no-op, for a run without storage until its caller
	// commits, and after a failed start rolled the account back.
	AccountCommitted bool
	// Rollback says what happened to the session after its target did not come
	// up: one of the SwitchRollback constants, or "" for any other switch.
	Rollback string
	// TargetScreen says what this operation saw on the screen of the target it
	// started, or of the session it had nothing to start for: one of the
	// SwitchTarget constants, or "" if it didn't look.
	TargetScreen string
	// nativeSource/nativeTarget are the exact durable mutation for the
	// post-lifecycle registry CAS. They remain private so callers cannot forge
	// a switch commit without ExecuteHarnessSwitch's journal binding.
	nativeSource                 switchIdentity
	nativeTarget                 switchIdentity
	nativeJournalPath            string
	nativeStorageAcknowledgement bool
	// transcriptProof says how this result knows the conversation is where
	// the target account looks for it. Storage refuses to move an account
	// without one.
	transcriptProof AccountChangeProof
	// transcriptPath replaces the recorded Claude transcript path in the same
	// storage commit when transcriptPathSet is true ("" clears it).
	transcriptPath    string
	transcriptPathSet bool
}

var ErrSwitchBusy = errors.New("session switch already in progress")

const (
	switchJournalVersion = 3
	switchPrepared       = "prepared"
	switchStaged         = "staged"
	switchInstalled      = "installed"
	switchCommitted      = "committed"
	switchCompleted      = "completed"
	switchFailed         = "failed"
)

type switchIdentity struct {
	InstanceID string `json:"instance_id"`
	Tool       string `json:"tool"`
	// StorageTool preserves the exact configured tool key for the registry CAS;
	// Tool remains the canonical harness used for switch routing.
	StorageTool     string    `json:"storage_tool,omitempty"`
	SessionID       string    `json:"session_id"`
	ClaudeID        string    `json:"claude_session_id,omitempty"`
	CodexID         string    `json:"codex_session_id,omitempty"`
	Account         string    `json:"account"`
	ProjectPath     string    `json:"project_path"`
	WorkingDir      string    `json:"working_dir,omitempty"`
	Title           string    `json:"title"`
	GroupPath       string    `json:"group_path"`
	Command         string    `json:"command"`
	Status          Status    `json:"status"`
	LastStartedAt   time.Time `json:"last_started_at,omitempty"`
	Generation      string    `json:"generation"`
	CodexHome       string    `json:"codex_home,omitempty"`
	CodexDetectedAt time.Time `json:"codex_detected_at,omitempty"`
}

type switchJournal struct {
	Version           int            `json:"version"`
	OperationID       string         `json:"operation_id"`
	State             string         `json:"state"`
	Source            switchIdentity `json:"source"`
	Target            switchIdentity `json:"target"`
	SourcePath        string         `json:"source_path,omitempty"`
	SourceSHA256      string         `json:"source_sha256,omitempty"`
	StageDir          string         `json:"stage_dir,omitempty"`
	PromptPath        string         `json:"prompt_path,omitempty"`
	PromptSHA256      string         `json:"prompt_sha256,omitempty"`
	Destination       string         `json:"destination,omitempty"`
	WasRunning        bool           `json:"was_running"`
	NoStart           bool           `json:"no_start"`
	UpdatedAt         time.Time      `json:"updated_at"`
	Failure           string         `json:"failure,omitempty"`
	RequestGeneration string         `json:"request_generation"`
	DestinationReady  bool           `json:"destination_ready"`
	TargetObserved    bool           `json:"target_observed"`
	// DestinationArchived is optional so journals written by older releases
	// (before this field existed) remain readable; its zero value means "no
	// archive happened", which is also correct for their operations.
	DestinationArchived string `json:"destination_archived,omitempty"`
	DestinationCreated  bool   `json:"destination_created,omitempty"`
	// SavedByOtherBuild marks a journal this fork's builds did not save: it had
	// no codex_detected_at, which they always write (a zero time is not
	// omitted) and upstream's never do. It stays when the journal is resumed
	// and saved again. See switchJournalInert.
	SavedByOtherBuild bool `json:"saved_by_other_build,omitempty"`
	// StageCreated marks a StageDir that a build with removeFailedSwitchStage
	// made. Older builds never set it, and drop it when they save the journal.
	StageCreated bool `json:"stage_created,omitempty"`
	// Rollback says how far a failed switch is on its way back to its source:
	// switchRollbackBegun, switchRollbackRecordRestored or, once it is there or
	// can't get there, one of the SwitchRollback constants.
	Rollback string `json:"rollback,omitempty"`
}

// ExecuteHarnessSwitch is the only mutating account/harness switch entry
// point. PreviewSwitch is repeated inside the operation lock: a CLI preview
// and a later TUI/CLI execution must not race a changed registry or artifact.
func executeHarnessSwitch(cfg *UserConfig, inst *Instance, opts HarnessSwitchOptions) (*HarnessSwitchResult, error) {
	if inst == nil {
		return nil, fmt.Errorf("session is nil")
	}
	if !validSwitchIdentity(inst.ID) {
		return nil, fmt.Errorf("session id is not a safe switch identity: %q", inst.ID)
	}

	preview := PreviewSwitch(cfg, inst, opts.Target)
	if preview.Refusal != nil {
		return nil, fmt.Errorf("switch refused [%s]: %s", preview.Refusal.Code, preview.Refusal.Message)
	}
	if preview.Execution == ExecutionPlanned {
		return nil, fmt.Errorf("switch is plan-only for %s -> %s: target lifecycle, fresh identity, readiness verification, and registry commit are not implemented", preview.SourceTool, preview.TargetHarness)
	}
	if preview.TargetAccount != "" && preview.TargetAccountStat != AccountStatusConfigured {
		return nil, fmt.Errorf("target account %q is not configured; authentication is not verified by Agent Deck", preview.TargetAccount)
	}

	requestGeneration := switchRequestGeneration(identityForInstance(inst), opts.Target, opts.NoStart)
	journalPath, err := switchJournalPathForRequest(inst.ID, requestGeneration)
	if err != nil {
		return nil, err
	}
	requestPath := journalPath
	lock, err := AcquireConfigFileLock(journalPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSwitchBusy, err)
	}
	defer lock.Release()
	if opts.RequireStopped && nativeSwitchRunning(inst) {
		return nil, fmt.Errorf("%w: session is running; `session set … account` only moves a stopped session's conversation. Use `agent-deck session switch-account %s %s` to stop, move and restart it, or stop it first.", ErrSwitchSourceRunning, inst.ID, opts.Target.Account)
	}

	journal, err := loadSwitchJournal(journalPath)
	if err != nil {
		return nil, err
	}
	if journal != nil && journal.Version == 1 && journal.State != switchCompleted && journal.State != switchFailed {
		return nil, fmt.Errorf("refusing recovery: unsupported uncertain legacy version-1 journal is preserved at %s; it will not be adopted or replayed", journalPath)
	}
	// A committed native journal has completed its lifecycle work but still
	// requires either the scoped storage CAS (from its source identity) or an
	// acknowledgement after that CAS was durably observed on its target. Neither
	// path may replay lifecycle work. The CAS moves only the record, so it runs
	// only once the copy is proven to hold the whole conversation
	// (recordRepairAllowed). A committed journal is unfinished: one that can't
	// be proven is refused and kept, never run over by a new switch.
	if journal != nil && journal.State == switchCommitted && sourceRecoveryIdentityMatches(journal.Source, inst) && journalMatchesRequest(journal, inst, preview, opts) {
		noteSwitchJournal(opts, journalPath)
		if ok, why, gateErr := recordRepairAllowed(journal, inst, preview); gateErr != nil || !ok {
			return nil, recordRepairRefused(journalPath, why, gateErr)
		}
		return recordRepairResult(opts, resultFromCommittedJournal(preview, journal, journalPath, false), journal, inst, preview), nil
	}
	if acknowledged, acknowledgedPath, findErr := committedNativeJournalForAcknowledgement(inst.ID, inst); findErr != nil {
		return nil, findErr
	} else if acknowledged != nil {
		noteSwitchJournal(opts, acknowledgedPath)
		return resultFromCommittedJournal(preview, acknowledged, acknowledgedPath, true), nil
	}
	// A completed journal stands in for its request only while nothing has
	// happened to the session since: the switch finished, and at most its record
	// update is missing. A switch saved after it means the session has moved, so
	// this request is a new switch and must run as one. A session that goes from
	// A to B and back asks for A to B again with the first switch's exact
	// request, because a restart through a switch keeps its start time. Save
	// times alone can miss that switch back, so a source that changed or moved
	// since counts too (switchSourceChangedSince). One that was deleted doesn't:
	// the session almost certainly no longer runs on it. A source that can't be
	// read, or that is gone from an account that can't be searched, shows
	// neither, and a new switch would save its journal over this one, so the
	// request is refused.
	//
	// A journal that would still stand in must also prove that its copy holds
	// the whole conversation and that a running session runs on it
	// (recordRepairAllowed). One that can't is history like a changed one, and
	// the request runs as a new switch. One whose proof can't be read is
	// refused and kept, as an unreadable source is.
	var repairApproved *switchJournal
	if journal != nil && journal.State == switchCompleted {
		later, findErr := laterSwitchJournalPath(inst.ID, journalPath, journal)
		if findErr != nil {
			return nil, findErr
		}
		changed := false
		if later == "" {
			if changed, findErr = switchSourceChangedSince(journal, inst); findErr != nil {
				return nil, unreadableSwitchSource(journalPath, findErr)
			}
		}
		unproven := ""
		if later == "" && !changed && journalMatchesRequest(journal, inst, preview, opts) {
			ok, why, gateErr := recordRepairAllowed(journal, inst, preview)
			if gateErr != nil {
				return nil, recordRepairRefused(journalPath, "", gateErr)
			}
			if ok {
				repairApproved = journal
			} else {
				unproven = why
			}
		}
		if later != "" || changed || unproven != "" {
			// A switch that is still unfinished may yet fail, and a failed one
			// moved nothing. Refuse as any new switch would, and keep this
			// journal where it is until that one is resolved.
			if incompletePath, blockErr := blockingSwitchJournalPath(inst.ID, journalPath); blockErr != nil {
				return nil, blockErr
			} else if incompletePath != "" {
				return nil, fmt.Errorf("refusing new switch: unresolved prior operation is preserved at %s; recover it before starting another switch", incompletePath)
			}
			if _, archiveErr := archiveSwitchJournal(journalPath, journal, "superseded"); archiveErr != nil {
				if changed {
					return nil, fmt.Errorf("refusing switch: the source %s changed or is gone since the completed switch at %s, and keeping that one as history failed: %w", journal.SourcePath, journalPath, archiveErr)
				}
				if unproven != "" {
					return nil, fmt.Errorf("refusing switch: the completed switch at %s can't stand in (%s), and keeping it as history failed: %w", journalPath, unproven, archiveErr)
				}
				return nil, fmt.Errorf("refusing switch: %s was saved after the completed switch at %s, and keeping that one as history failed: %w", later, journalPath, archiveErr)
			}
			journal = nil
		}
	}
	// Version-2 request names did not bind StorageTool. Before creating a
	// version-3 operation (or exporting any current source bytes), find an
	// exact completed predecessor so the only action is its scoped registry
	// CAS repair. A failed version-3 descendant from the old discovery bug is
	// also preserved, but cannot hide the earlier completed mutation.
	if journal == nil || (journal.Version >= switchJournalVersion && journal.State == switchFailed) {
		if completed, completedPath, findErr := completedSwitchJournalForRecovery(inst.ID, journalPath, inst, preview, opts); findErr != nil {
			return nil, findErr
		} else if completed != nil {
			// It stands in only once its copy is proven. Otherwise it stays
			// where it is, as history, and a new switch runs.
			ok, _, gateErr := recordRepairAllowed(completed, inst, preview)
			if gateErr != nil {
				return nil, recordRepairRefused(completedPath, "", gateErr)
			}
			if ok {
				noteSwitchJournal(opts, completedPath)
				return recordRepairResult(opts, resultFromCompletedJournal(preview, completed), completed, inst, preview), nil
			}
		}
	}
	// This request's own failed or inert journal must not hide another
	// request's unfinished one: that switch may have stopped the source. A
	// journal that may itself have stopped the source is always resumed. Two of
	// them would otherwise block each other's retries, with no way out.
	if journal == nil || journal.State == switchFailed || switchJournalInert(journal) {
		if incompletePath, findErr := blockingSwitchJournalPath(inst.ID, journalPath); findErr != nil {
			return nil, findErr
		} else if incompletePath != "" {
			return nil, fmt.Errorf("refusing new switch: unresolved prior operation is preserved at %s; recover it before starting another switch", incompletePath)
		}
	}
	if journal == nil {
		// Version 1 used one journal per session. Preserve it for recovery, but
		// never overwrite a completed or failed historical operation when this
		// request is distinct (for example, account A -> B -> A).
		legacyPath, legacyErr := switchJournalPath(inst.ID)
		if legacyErr != nil {
			return nil, legacyErr
		}
		legacy, loadErr := loadSwitchJournal(legacyPath)
		if loadErr != nil {
			return nil, loadErr
		}
		if legacy != nil {
			if legacy.Version == 1 && legacy.State != switchCompleted && legacy.State != switchFailed {
				return nil, fmt.Errorf("refusing recovery: unsupported uncertain legacy version-1 journal is preserved at %s; it will not be adopted or replayed", legacyPath)
			}
			later, moved, unreadable := "", false, false
			if legacy.State == switchCompleted {
				if later, loadErr = laterSwitchJournalPath(inst.ID, legacyPath, legacy); loadErr != nil {
					return nil, loadErr
				}
				if later == "" {
					changed, readErr := switchSourceChangedSince(legacy, inst)
					moved, unreadable = changed, readErr != nil
				}
			}
			switch {
			case later != "":
				// The session has switched since: this one is history.
			case moved:
				// The session went back to its source since: history as well.
			case unreadable:
				// It can't show that the session didn't, so it isn't used, as in
				// the version-2 scan. The new switch reads its source first.
			case journalMatchesRequest(legacy, inst, preview, opts):
				if legacy.State == switchCompleted {
					// Nor is one whose copy isn't proven to hold the whole
					// conversation, or whose proof can't be read.
					if ok, _, gateErr := recordRepairAllowed(legacy, inst, preview); gateErr != nil || !ok {
						break
					}
					repairApproved = legacy
				}
				journal, journalPath = legacy, legacyPath
			case legacy.State != switchCompleted && legacy.State != switchFailed:
				return nil, fmt.Errorf("refusing new switch: unresolved prior operation is preserved at %s; recover it before starting another switch", legacyPath)
			}
		}
	}
	if journal != nil && !journalMatchesRequest(journal, inst, preview, opts) {
		return nil, fmt.Errorf("refusing recovery: %s", journalRequestMismatchReason(journal, inst, preview, opts))
	}
	if journal != nil && journal.State == switchCompleted {
		// Every journal that gets here was proven above. One that wasn't
		// (a path this function doesn't know yet) is refused, not trusted.
		if journal != repairApproved {
			return nil, recordRepairRefused(journalPath, "the completed switch was not checked against its copy", nil)
		}
		noteSwitchJournal(opts, journalPath)
		return recordRepairResult(opts, resultFromCompletedJournal(preview, journal), journal, inst, preview), nil
	}
	if journal != nil && journal.State == switchFailed {
		// A failed journal is a tombstone, not permission to replay an old
		// mutation, and it must never block every future retry either: archive
		// it as history at this exact operation path and start a fresh attempt.
		archived, archiveErr := archiveFailedSwitchJournal(journalPath, journal)
		if archiveErr != nil {
			return nil, fmt.Errorf("previous switch failed: %s; preserving that failure as history also failed: %w", journal.Failure, archiveErr)
		}
		if archived != "" {
			removeFailedSwitchStage(journal)
		}
		journal, journalPath = nil, requestPath // the failed one can be at the old path
	}
	if IsClaudeCompatible(preview.SourceTool) && IsClaudeCompatible(preview.TargetHarness) {
		return executeNativeClaudeSwitch(cfg, inst, preview, opts, journalPath, journal)
	}
	if IsCodexCompatible(preview.SourceTool) && IsCodexCompatible(preview.TargetHarness) {
		return executeNativeCodexSwitch(cfg, inst, preview, opts, journalPath, journal)
	}
	if IsClaudeCompatible(preview.SourceTool) && IsCodexCompatible(preview.TargetHarness) {
		return executeClaudeCodexSwitch(cfg, inst, preview, opts, journalPath, journal)
	}
	return nil, fmt.Errorf("switch executor is not available for %s -> %s", preview.SourceTool, preview.TargetHarness)
}

func executeNativeClaudeSwitch(cfg *UserConfig, inst *Instance, preview *SwitchPreview, opts HarnessSwitchOptions, journalPath string, journal *switchJournal) (*HarnessSwitchResult, error) {
	if preview.TargetAccount == inst.Account {
		if err := checkNoSwitchLeftStopped(inst); err != nil {
			return nil, err
		}
		return nativeHarnessSwitchResult(&HarnessSwitchResult{Preview: preview, OldTool: inst.Tool, NewTool: inst.Tool, OldAccount: inst.Account, NewAccount: inst.Account, Continuity: "native", Conversation: "no-op: requested account is already active; no restart or native readiness assertion was made", Committed: true, DestinationReady: false}, identityForInstance(inst), identityForInstance(inst)), nil
	}
	// WO-DECK-RESUME-STALE-01: refuse before anything is stopped or copied
	// when the conversation's copies have diverged. Read-only.
	if err := inst.guardClaudeResumeSource(); err != nil {
		return nil, err
	}
	wasRunning := nativeSwitchRunning(inst)
	if wasRunning && strings.TrimSpace(inst.ClaudeSessionID) == "" {
		return nil, fmt.Errorf("refusing native switch for running session %q without an exact Claude session ID; no transcript may be guessed", inst.Title)
	}
	if cfg == nil {
		return nil, fmt.Errorf("configuration is unavailable; target account cannot be validated")
	}
	targetDir := preview.TargetAccountDir
	if preview.TargetAccount == "" {
		// Resolve the same inherited config dir the restarted instance will use.
		// This may come from conductor, group, environment, profile, or global
		// configuration, so a fixed ~/.claude fallback is unsafe.
		targetDir = GetClaudeConfigDirForInstance(defaultSwitchTargetInstance(inst, preview.TargetHarness))
	}
	if targetDir == "" {
		return nil, fmt.Errorf("target Claude account %q has no resolved config dir", preview.TargetAccount)
	}
	closable := journal == nil || switchJournalInert(journal)
	// The copy below can be gigabytes, and a session that stays busy can't be
	// switched. So wait for it before anything is read, saved or copied. A
	// journal that may have stopped its source is resumed as before.
	if closable && wasRunning {
		setSwitchStep(opts, "waiting_for_idle")
		if err := nativeSwitchWaitIdle(inst); err != nil {
			return switchFailedBeforeStop(journalPath, journal, closable, err)
		}
	}
	// Prove the exact source before anything is journaled or copied.
	var sourcePath, sourceHash string
	var sourceBytes int64
	var sourceInfo os.FileInfo // nil if the source is gone already, so it is checked again
	if inst.ClaudeSessionID != "" {
		setSwitchStep(opts, "resolve_session_id")
		source, err := provenClaudeSource(cfg, inst)
		if err != nil {
			return switchFailedBeforeStop(journalPath, journal, closable, err)
		}
		sourcePath, sourceHash, sourceBytes = source.Path, source.SourceSHA256, source.SourceBytes
		sourceInfo, _ = os.Stat(sourcePath)
	}

	// In the TUI, the session can change while the switch waits for it or reads
	// it, for example its title. That makes it another request, whose journal
	// belongs elsewhere. Saved here, an unfinished one could block the session.
	j, identity := journal, identityForInstance(inst)
	if j == nil {
		request := switchRequestGeneration(identity, opts.Target, opts.NoStart)
		if place, err := switchJournalPathForRequest(inst.ID, request); err != nil {
			return nil, err
		} else if place != journalPath {
			return nil, errors.New("the session changed before its switch was saved; nothing was saved or stopped, so try again")
		}
		j = &switchJournal{Version: switchJournalVersion, OperationID: switchOperationIDForRequest(inst.ID, request), State: switchPrepared,
			Source: identity, Target: targetIdentityFor(inst, preview), WasRunning: wasRunning, NoStart: opts.NoStart,
			RequestGeneration: request}
	} else if !journalMatchesRequest(j, inst, preview, opts) {
		return nil, fmt.Errorf("refusing recovery: %s", journalRequestMismatchReason(j, inst, preview, opts))
	}
	if err := writeSwitchJournal(journalPath, j); err != nil {
		return nil, err
	}
	noteSwitchJournal(opts, journalPath)
	if sourcePath != "" {
		// A running session may have written to its transcript, or replaced
		// it, while the journal was saved. Another size, file or modified time
		// shows that without reading a large one twice. A changed source gets
		// the whole check again, before the stop. So does one that was gone
		// before (os.SameFile is false for nil). The staged copy is still
		// checked against this hash.
		if info, err := os.Stat(sourcePath); err != nil || info.Size() != sourceBytes ||
			!os.SameFile(sourceInfo, info) || !info.ModTime().Equal(sourceInfo.ModTime()) {
			source, err := provenClaudeSource(cfg, inst)
			if err != nil {
				return switchFailedBeforeStop(journalPath, j, closable, err)
			}
			sourcePath, sourceHash = source.Path, source.SourceSHA256
		}
		j.SourcePath, j.SourceSHA256 = sourcePath, sourceHash
	}
	if j.StageDir == "" {
		stageRoot, err := switchStageRoot(inst.ID)
		if err != nil {
			return switchFailedBeforeStop(journalPath, j, closable, err)
		}
		if err := os.MkdirAll(stageRoot, 0o700); err != nil {
			return switchFailedBeforeStop(journalPath, j, closable, err)
		}
		j.StageDir, err = os.MkdirTemp(stageRoot, "native-")
		if err != nil {
			return switchFailedBeforeStop(journalPath, j, closable, fmt.Errorf("create switch staging directory: %w", err))
		}
		j.StageCreated = true
	}
	if sourcePath != "" {
		setSwitchStep(opts, "copying")
		// If another build saved this journal as "prepared", its source may
		// already be stopped, so a failed copy must not close it. No journal
		// names that copy's folder then, so nothing else would remove it.
		copyClosable := closable || j.State != switchPrepared
		copyFailed := func(err error) (*HarnessSwitchResult, error) {
			if !copyClosable {
				removeFailedSwitchStage(j)
			}
			return switchFailedBeforeStop(journalPath, j, copyClosable, err)
		}
		stagePath := filepath.Join(j.StageDir, filepath.Base(sourcePath))
		if _, err := os.Stat(stagePath); os.IsNotExist(err) {
			if err := copyFileVerified(sourcePath, stagePath); err != nil {
				return copyFailed(err)
			}
		}
		// Stage Claude's companion sidechain directory as well. It is not
		// required for --resume, but silently dropping it loses context.
		srcSidecar := filepath.Join(filepath.Dir(sourcePath), inst.ClaudeSessionID)
		stageSidecar := filepath.Join(j.StageDir, inst.ClaudeSessionID)
		if info, statErr := os.Stat(srcSidecar); statErr == nil && info.IsDir() {
			if _, stageErr := os.Stat(stageSidecar); os.IsNotExist(stageErr) {
				if err := copyDirVerified(srcSidecar, stageSidecar); err != nil {
					return copyFailed(err)
				}
			}
		}
		if got, err := sha256File(stagePath); err != nil || got != sourceHash {
			if err == nil {
				err = fmt.Errorf("staged source hash %s does not match %s", got, sourceHash)
			}
			return copyFailed(err)
		}
		j.State = switchStaged
		if err := writeSwitchJournal(journalPath, j); err != nil {
			return switchFailedBeforeStop(journalPath, j, closable, err)
		}
	}

	if wasRunning && nativeSwitchRunning(inst) {
		setSwitchStep(opts, "stopping")
		if err := stopNativeClaudeSource(j, inst); err != nil {
			return switchFailedOnStop(journalPath, j, inst, wasRunning, fmt.Errorf("stop source before install: %w", err))
		}
	}
	// KillAndWait flushes the source and confirms the old pane is gone. The
	// provisional pre-copy above is only a rollback snapshot: perform a second
	// exact-ID export now and stage those final bytes before installing anything.
	// A changed path/identity is a failure, never permission to fall back to an
	// mtime scan.
	if sourcePath != "" {
		setSwitchStep(opts, "installing")
		finalExport, exportErr := ExportClaudeContext(inst, 0)
		if exportErr != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, fmt.Errorf("final source export failed: %w", exportErr))
		}
		if err := claudeSourceResumesHere(inst, finalExport.Manifest.Artifact.Path); err != nil {
			// Claude re-keyed the transcript after the early check. Restarting the
			// source in its unchanged dir would open a fresh conversation over the
			// original one (--resume finds nothing there), so leave it stopped.
			return switchFailedAfterStop(journalPath, j, inst, false, fmt.Errorf(
				"final source export: %w; the source was left stopped: restarting it in %s would open a fresh conversation, because its transcript is keyed elsewhere", err, inst.EffectiveWorkingDir()))
		}
		sourcePath, sourceHash = finalExport.Manifest.Artifact.Path, finalExport.Manifest.Artifact.SourceSHA256
		j.SourcePath, j.SourceSHA256 = sourcePath, sourceHash
		stagePath := filepath.Join(j.StageDir, filepath.Base(sourcePath))
		if err := os.Remove(stagePath); err != nil && !os.IsNotExist(err) {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		if err := copyFileVerified(sourcePath, stagePath); err != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		if got, hashErr := sha256File(stagePath); hashErr != nil || got != sourceHash {
			if hashErr == nil {
				hashErr = fmt.Errorf("final staged source hash mismatch")
			}
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, hashErr)
		}
		// Re-stage the final sidecar as well; it may have been flushed on stop.
		stageSidecar := filepath.Join(j.StageDir, inst.ClaudeSessionID)
		if err := os.RemoveAll(stageSidecar); err != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		srcSidecar := filepath.Join(filepath.Dir(sourcePath), inst.ClaudeSessionID)
		if info, statErr := os.Stat(srcSidecar); statErr == nil && info.IsDir() {
			if err := copyDirVerified(srcSidecar, stageSidecar); err != nil {
				return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
			}
		}
		// Use the project directory selected by the exact exporter. This keeps
		// EffectiveWorkingDir/ProjectPath canonicalization consistent with the
		// resolver used to locate the source.
		dst := filepath.Join(ExpandPath(targetDir), "projects", filepath.Base(filepath.Dir(sourcePath)), filepath.Base(sourcePath))
		j.Destination = dst
		archived, err := installStagedArtifact(stagePath, dst, sourceHash, opts.ArchiveDestination, opts.ArchiveOnlyIfHeld)
		if err != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		j.DestinationArchived = archived
		noteTranscriptInstalled(opts)
		if info, statErr := os.Stat(stageSidecar); statErr == nil && info.IsDir() {
			if err := installStagedDirectory(stageSidecar, filepath.Join(filepath.Dir(dst), inst.ClaudeSessionID)); err != nil {
				return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
			}
		}
		j.State = switchInstalled
		if err := writeSwitchJournal(journalPath, j); err != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
	}
	// Windows Claude looks for a folder on a Windows drive under its Windows
	// path. Both paths are the session's own folder. Trust is a permission, so
	// never add another one, such as a parent or a worktree's main repo.
	trusted := []string{inst.EffectiveWorkingDir()}
	if dir := trustedWindowsDir(trusted[0], inst.TmuxSocketName); dir != "" {
		trusted = append(trusted, dir)
	}
	if trustErr := preAcceptClaudeTrust(filepath.Join(targetDir, ".claude.json"), trusted...); trustErr != nil {
		j.Failure = "folder trust pre-seed: " + trustErr.Error()
	}
	oldAccount := inst.Account
	setSwitchStep(opts, "switching_account")
	storageAcknowledged, err := commitNativeSwitchAccount(journalPath, j, inst, preview.TargetAccount, wasRunning, opts.Storage)
	if err != nil {
		return nil, err
	}

	conversation := "conversation migrated; native destination readiness has not yet been asserted"
	if sourcePath == "" {
		conversation = "no conversation to migrate (fresh session); target account committed; native destination readiness was not asserted"
	}
	result := nativeHarnessSwitchResult(&HarnessSwitchResult{Preview: preview, OldTool: inst.Tool, NewTool: inst.Tool, OldAccount: oldAccount, NewAccount: inst.Account, Continuity: "native", Conversation: conversation, SourceArtifactSHA256: sourceHash, DestinationPath: j.Destination, DestinationArchived: j.DestinationArchived, Committed: true, LossDisclosure: append([]string(nil), preview.Fidelity.Exclusions...)}, j.Source, j.Target)
	result.nativeJournalPath = journalPath
	result.nativeStorageAcknowledgement = storageAcknowledged
	result.AccountCommitted = storageAcknowledged
	result.TranscriptInstalled = j.Destination != ""
	result.transcriptProof = nativeSwitchCommitProof(j)
	setNativeSwitchTranscript(result, j)
	if !opts.NoStart && wasRunning {
		setSwitchStep(opts, "resuming")
		if err := startNativeSwitchInstance(inst); err != nil {
			// The journal says how the way back went. The error is the start's.
			failed := fmt.Sprintf("target start failed: %v", err)
			_ = noteSwitchRollback(journalPath, j, switchRollbackBegun, failed)
			_ = rollBackNativeClaudeSwitch(opts.Storage, inst, journalPath, j, result, failed)
			_ = noteSwitchRollback(journalPath, j, result.Rollback, j.Failure)
			return result, fmt.Errorf("target Claude session failed to start: %w", err)
		}
		// Start only requests a tmux launch; it is not native readiness
		// evidence. An input box on the target's screen isn't either: it does
		// not say whose conversation it belongs to. So keep readiness explicitly
		// pending rather than inferring it from mutable fields or Start success.
		// Only the account dialog and a target that has ended are evidence: the
		// switch did not work.
		setSwitchStep(opts, "verifying")
		if !opts.LeaveAccountDialog {
			if pane := nativeSwitchTargetPane(inst); pane != nil {
				if err := settleNativeClaudeTarget(opts.Storage, inst, pane, journalPath, j, result); err != nil {
					_ = noteSwitchRollback(journalPath, j, result.Rollback, j.Failure)
					return result, err
				}
			}
		}
		result.Restarted = true
		result.Conversation = "conversation migrated; target start requested; native destination readiness remains pending"
	}
	// Unless the watch above has completed it, the lifecycle journal remains
	// committed until the caller's scoped storage CAS succeeds and
	// completeNativeHarnessSwitchJournal durably acknowledges that success. Start
	// is never acknowledgement evidence.
	return result, nil
}

func executeNativeCodexSwitch(cfg *UserConfig, inst *Instance, preview *SwitchPreview, opts HarnessSwitchOptions, journalPath string, journal *switchJournal) (*HarnessSwitchResult, error) {
	setSwitchStep(opts, "resolve_session_id")
	if inst.CodexSessionID == "" && ReadHookSessionAnchor(inst.ID) != "" {
		if err := inst.guardCodexRecovery(true); err != nil {
			return nil, err
		}
	}
	if inst.CodexSessionID == "" && preview.TargetAccount != inst.Account {
		history, err := codexHasMainHistory(inst)
		if err != nil {
			return nil, fmt.Errorf("verify fresh Codex session: %w", err)
		}
		if !history && inst.CodexDetectedAt.IsZero() {
			result, err := executeFreshCodexSwitch(inst, preview, opts, journalPath, journal)
			if result != nil {
				// Nothing to carry over. Storage holds the account only while
				// the commit stands: a failed start reverts it.
				result.transcriptProof = proofFresh
				result.AccountCommitted = result.Committed && result.nativeStorageAcknowledgement
			}
			return result, err
		}
		// History must use the existing exact-ID resolver. It may recover an
		// authoritative process-owned main thread; failure still refuses.
	}
	wasRunning := nativeSwitchRunning(inst)
	if preview.TargetAccount != inst.Account {
		// Only a running Codex proves which conversation is its own. So that is
		// read before the wait, in case it stops by itself. If it still runs
		// after the wait, it is read again, because it can change until then.
		setSwitchStep(opts, "resolve_session_id")
		if err := reconcileCodexSwitchBinding(inst, opts.Storage); err != nil {
			return nil, fmt.Errorf("resolve Codex session ID: %w", err)
		}
		// As for Claude. Any resumed journal is handled as before.
		if journal == nil && wasRunning {
			setSwitchStep(opts, "waiting_for_idle")
			if err := nativeSwitchWaitIdle(inst); err != nil {
				return nil, err
			}
			if nativeSwitchRunning(inst) {
				setSwitchStep(opts, "resolve_session_id")
				if err := reconcileCodexSwitchBinding(inst, opts.Storage); err != nil {
					return nil, fmt.Errorf("resolve Codex session ID: %w", err)
				}
			}
		}
		inst.runtimeCodexHome = inst.getCodexHomeDir()
		preview.SourceSessionID = inst.CodexSessionID
		if journal == nil {
			var err error
			journalPath, err = switchJournalPathForRequest(inst.ID, switchRequestGeneration(identityForInstance(inst), opts.Target, opts.NoStart))
			if err != nil {
				return nil, err
			}
		} else if journal.Source.CodexID != inst.CodexSessionID {
			return nil, fmt.Errorf("Codex session ID changed during incomplete switch; inspect journal %s", journalPath)
		}
	}
	if cfg == nil {
		return nil, fmt.Errorf("configuration is unavailable; target Codex account cannot be validated")
	}
	targetHome := preview.TargetAccountDir
	if preview.TargetAccount == "" {
		targetHome = CodexHomeDirForInstance(defaultSwitchTargetInstance(inst, preview.TargetHarness))
	}
	if targetHome == "" {
		return nil, fmt.Errorf("target Codex account %q has no resolved home", preview.TargetAccount)
	}
	if preview.TargetAccount == inst.Account {
		return nativeHarnessSwitchResult(&HarnessSwitchResult{Preview: preview, OldTool: inst.Tool, NewTool: inst.Tool, OldAccount: inst.Account, NewAccount: inst.Account, Continuity: "native", Conversation: "no-op: requested account is already active; no restart or native readiness assertion was made", Committed: true, DestinationReady: false}, identityForInstance(inst), identityForInstance(inst)), nil
	}
	if strings.TrimSpace(inst.CodexSessionID) == "" {
		return nil, fmt.Errorf("refusing Codex native switch without an exact Codex session ID")
	}
	export, err := ExportCodexContext(inst, 0)
	if err != nil {
		return nil, fmt.Errorf("exact Codex source preflight failed: %w", err)
	}
	sourcePath, sourceHash := export.Manifest.Artifact.Path, export.Manifest.Artifact.SourceSHA256
	// A resumed Codex journal may have stopped its source already (a fresh
	// session is stopped from "prepared"), so only a new one can be closed.
	closable := journal == nil
	j := journal
	if j == nil {
		j = &switchJournal{Version: switchJournalVersion, OperationID: switchOperationIDForRequest(inst.ID, switchRequestGeneration(identityForInstance(inst), opts.Target, opts.NoStart)), State: switchPrepared, Source: identityForInstance(inst), Target: targetIdentityFor(inst, preview), WasRunning: wasRunning, NoStart: opts.NoStart,
			RequestGeneration: switchRequestGeneration(identityForInstance(inst), opts.Target, opts.NoStart)}
	}
	j.Target.CodexHome = ExpandPath(targetHome)
	if opts.progress != nil {
		j.OperationID = opts.progress.OperationID
		opts.progress.JournalPath = journalPath
		opts.progress.Warnings = append(opts.progress.Warnings, codexSwitchHookWarnings(inst.getCodexHomeDir(), targetHome)...)
	}
	j.SourcePath, j.SourceSHA256 = sourcePath, sourceHash
	// The prepared receipt is the first durable boundary. Do not create a
	// staging directory or copy a rollout until it exists: otherwise a failed
	// first write leaves unjournaled artifacts that recovery cannot account for.
	if j.State == switchPrepared {
		if err := harnessSwitchJournalWrite(journalPath, j); err != nil {
			return nil, fmt.Errorf("persist prepared Codex switch: %w", err)
		}
	}
	if j.StageDir == "" {
		root, rootErr := switchStageRoot(inst.ID)
		if rootErr != nil {
			return switchFailedBeforeStop(journalPath, j, closable, rootErr)
		}
		if err := os.MkdirAll(root, 0o700); err != nil {
			return switchFailedBeforeStop(journalPath, j, closable, err)
		}
		j.StageDir, err = os.MkdirTemp(root, "codex-")
		if err != nil {
			return switchFailedBeforeStop(journalPath, j, closable, err)
		}
		j.StageCreated = true
	}
	setSwitchStep(opts, "copying")
	stagePath := filepath.Join(j.StageDir, filepath.Base(sourcePath))
	if _, statErr := os.Stat(stagePath); os.IsNotExist(statErr) {
		if err := copyFileVerified(sourcePath, stagePath); err != nil {
			return switchFailedNative(journalPath, j, err)
		}
	}
	if got, hashErr := sha256File(stagePath); hashErr != nil || got != sourceHash {
		if hashErr == nil {
			hashErr = fmt.Errorf("staged Codex rollout hash mismatch")
		}
		return switchFailedNative(journalPath, j, hashErr)
	}
	j.State = switchStaged
	if err := writeSwitchJournal(journalPath, j); err != nil {
		return switchFailedBeforeStop(journalPath, j, closable, err)
	}
	if wasRunning && nativeSwitchRunning(inst) {
		setSwitchStep(opts, "stopping")
		if err := nativeSwitchStop(inst); err != nil {
			return switchFailedOnStop(journalPath, j, inst, wasRunning, err)
		}
	}
	// The first staged copy is provisional. Re-export after the synchronous stop
	// so normal-exit flushes are included in the exact final rollout.
	setSwitchStep(opts, "resolve_session_id")
	if wasRunning {
		finalExport, exportErr := ExportCodexContext(inst, 0)
		if exportErr != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, fmt.Errorf("final Codex export failed: %w", exportErr))
		}
		sourcePath, sourceHash = finalExport.Manifest.Artifact.Path, finalExport.Manifest.Artifact.SourceSHA256
		j.SourcePath, j.SourceSHA256 = sourcePath, sourceHash
		if err := os.Remove(stagePath); err != nil && !os.IsNotExist(err) {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		if err := copyFileVerified(sourcePath, stagePath); err != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		if got, hashErr := sha256File(stagePath); hashErr != nil || got != sourceHash {
			if hashErr == nil {
				hashErr = fmt.Errorf("final Codex staged hash mismatch")
			}
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, hashErr)
		}
	}
	setSwitchStep(opts, "installing")
	rel, err := filepath.Rel(ExpandPath(inst.getCodexHomeDir()), sourcePath)
	if err != nil || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return switchFailedAfterStop(journalPath, j, inst, wasRunning, fmt.Errorf("Codex rollout is outside source CODEX_HOME"))
	}
	destination := filepath.Join(ExpandPath(targetHome), rel)
	j.Destination = destination
	_, destinationStatErr := os.Lstat(destination)
	j.DestinationCreated = os.IsNotExist(destinationStatErr)
	archived, err := installStagedArtifact(stagePath, destination, sourceHash, opts.ArchiveDestination, opts.ArchiveOnlyIfHeld)
	if err != nil {
		if wasRunning {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		return switchFailedNative(journalPath, j, err)
	}
	j.DestinationArchived = archived
	noteTranscriptInstalled(opts)
	j.State = switchInstalled
	if err := writeSwitchJournal(journalPath, j); err != nil {
		if wasRunning {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		return nil, err
	}
	oldAccount := inst.Account
	oldIdentity := identityForInstance(inst)
	setSwitchStep(opts, "switching_account")
	storageAcknowledged, err := commitNativeSwitchAccount(journalPath, j, inst, preview.TargetAccount, wasRunning, opts.Storage)
	if err != nil {
		return nil, err
	}
	result := nativeHarnessSwitchResult(&HarnessSwitchResult{Preview: preview, OldTool: inst.Tool, NewTool: inst.Tool, OldAccount: oldAccount, NewAccount: inst.Account, Continuity: "native", Conversation: "Codex rollout migrated; native destination readiness has not yet been asserted", SourceArtifactSHA256: sourceHash, DestinationPath: destination, DestinationArchived: j.DestinationArchived, Committed: true, LossDisclosure: append([]string(nil), preview.Fidelity.Exclusions...)}, j.Source, j.Target)
	result.nativeJournalPath = journalPath
	result.nativeStorageAcknowledgement = storageAcknowledged
	result.AccountCommitted = storageAcknowledged
	result.TranscriptInstalled = true
	result.transcriptProof = proofInstalled
	if !opts.NoStart && wasRunning {
		setSwitchStep(opts, "resuming")
		if err := startNativeSwitchInstance(inst); err != nil {
			result.Committed = false
			restoreSwitchIdentity(inst, oldIdentity, oldIdentity.Command)
			storageErr := revertNativeSwitchJournalStorage(opts.Storage, inst, storageAcknowledged, j)
			var rollbackErr error
			if storageErr == nil {
				result.AccountCommitted = false
				// Only once storage no longer names the target may its copy go.
				if cleanupErr := cleanupFailedCodexInstall(j); cleanupErr != nil {
					err = fmt.Errorf("%w; cleanup: %v", err, cleanupErr)
				}
				rollbackErr = startNativeSwitchInstance(inst)
			} else {
				// Storage still names the target, whose copy stays: so must memory.
				keepCommittedSwitchTarget(inst, j)
			}
			j.State, j.Failure = switchFailed, err.Error()
			if storageErr != nil {
				j.Failure += "; persisted account restore failed: " + storageErr.Error()
			} else if rollbackErr != nil {
				j.Failure += "; source rollback failed: " + rollbackErr.Error()
			}
			_ = writeSwitchJournal(journalPath, j)
			if storageErr != nil {
				return result, fmt.Errorf("%w; persisted account restore failed: %v", err, storageErr)
			}
			if rollbackErr != nil {
				return result, fmt.Errorf("%w; source rollback failed: %v", err, rollbackErr)
			}
			return result, err
		}
		// A successful Start is not an observed Codex thread event. Keep this
		// native switch pending until an observer can provide fresh exact
		// evidence; never promote assigned fields to readiness evidence.
		setSwitchStep(opts, "verifying")
		result.Restarted = true
		result.Conversation = "Codex rollout migrated; target start requested; native destination readiness remains pending"
		if inst.tmuxSession != nil {
			deadline := time.Now().Add(15 * time.Second)
			for time.Now().Before(deadline) {
				if observeNativeCodexResume(inst, j.Source.CodexID, targetHome) {
					raw, captureErr := inst.tmuxSession.CapturePaneFresh()
					ready, reason := switchComposerReady(raw, "codex")
					if captureErr != nil || !ready {
						result.Conversation = "Target account process owns the exact conversation, but verification is pending: " + reason + "; inspect hook trust and the target composer"
						time.Sleep(200 * time.Millisecond)
						continue
					}

					result.DestinationReady, j.DestinationReady, j.TargetObserved = true, true, true
					result.Conversation = "Exact Codex conversation resumed by the new process in the target account home"
					if err := writeSwitchJournal(journalPath, j); err != nil {
						return result, err
					}
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
		}

	}
	// The lifecycle journal remains committed until the caller's scoped storage
	// CAS succeeds and completeNativeHarnessSwitchJournal durably acknowledges
	// that success. Start is never acknowledgement evidence.
	return result, nil
}

func executeClaudeCodexSwitch(cfg *UserConfig, inst *Instance, preview *SwitchPreview, opts HarnessSwitchOptions, journalPath string, journal *switchJournal) (*HarnessSwitchResult, error) {
	if preview.TargetAccount != "" && preview.TargetAccountStat != AccountStatusConfigured {
		return nil, fmt.Errorf("Codex target account %q is not configured", preview.TargetAccount)
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultHandoffMaxChars
	}
	wasRunning := inst.Exists()
	prompt, info, err := BuildClaudeToCodexHandoffPrompt(inst, opts.MaxBytes)
	if err != nil {
		return nil, fmt.Errorf("exact Claude handoff preflight failed: %w", err)
	}
	export, err := ExportClaudeContext(inst, 0)
	if err != nil {
		return nil, fmt.Errorf("exact Claude identity preflight failed: %w", err)
	}
	beforeHash := export.Manifest.Artifact.SourceSHA256
	j := journal
	if j == nil {
		j = &switchJournal{Version: switchJournalVersion, OperationID: switchOperationIDForRequest(inst.ID, switchRequestGeneration(identityForInstance(inst), opts.Target, opts.NoStart)), State: switchPrepared, Source: identityForInstance(inst), Target: targetIdentityFor(inst, preview), WasRunning: wasRunning, NoStart: opts.NoStart,
			RequestGeneration: switchRequestGeneration(identityForInstance(inst), opts.Target, opts.NoStart)}
	}
	j.SourcePath, j.SourceSHA256 = export.Manifest.Artifact.Path, beforeHash
	if j.PromptPath == "" {
		root, err := switchStageRoot(inst.ID)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(root, 0o700); err != nil {
			return nil, err
		}
		j.PromptPath = filepath.Join(root, "codex-handoff.txt")
		if err := os.WriteFile(j.PromptPath, []byte(prompt), 0o600); err != nil {
			return nil, fmt.Errorf("stage Codex handoff: %w", err)
		}
		j.PromptSHA256, err = sha256File(j.PromptPath)
		if err != nil {
			return nil, err
		}
	}
	j.State = switchStaged
	if err := writeSwitchJournal(journalPath, j); err != nil {
		return nil, err
	}
	previousDetectedAt := inst.CodexDetectedAt
	if wasRunning && inst.Exists() {
		if err := nativeSwitchStop(inst); err != nil {
			return switchFailedOnStop(journalPath, j, inst, wasRunning, fmt.Errorf("stop source before Codex handoff: %w", err))
		}
	}
	if wasRunning {
		// Rebuild both the exact source manifest and bounded prompt after the
		// synchronous stop; a normal exit may have flushed another turn.
		finalExport, exportErr := ExportClaudeContext(inst, 0)
		if exportErr != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, fmt.Errorf("final Claude export failed: %w", exportErr))
		}
		finalPrompt, finalInfo, promptErr := BuildClaudeToCodexHandoffPrompt(inst, opts.MaxBytes)
		if promptErr != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, fmt.Errorf("final Claude handoff failed: %w", promptErr))
		}
		j.SourcePath, j.SourceSHA256 = finalExport.Manifest.Artifact.Path, finalExport.Manifest.Artifact.SourceSHA256
		beforeHash = j.SourceSHA256
		if err := os.WriteFile(j.PromptPath, []byte(finalPrompt), 0o600); err != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		j.PromptSHA256, err = sha256File(j.PromptPath)
		if err != nil {
			return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
		}
		prompt, info = finalPrompt, finalInfo
	}
	old := identityForInstance(inst)
	oldCommand := inst.Command
	inst.Tool, inst.Account, inst.Command = preview.TargetHarness, preview.TargetAccount, "codex"
	inst.ClaudeSessionID, inst.CodexSessionID = "", ""
	inst.CodexDetectedAt = time.Time{}
	j.State = switchCommitted
	if err := writeSwitchJournal(journalPath, j); err != nil {
		restoreSwitchIdentity(inst, old, oldCommand)
		return switchFailedAfterStop(journalPath, j, inst, wasRunning, err)
	}
	result := &HarnessSwitchResult{Preview: preview, OldTool: old.Tool, NewTool: inst.Tool, OldAccount: old.Account, NewAccount: inst.Account, Continuity: "transferred", Conversation: fmt.Sprintf("context handoff staged from %s (%d messages; truncated=%v)", info.TranscriptPath, info.IncludedCount, info.Truncated), SourceArtifactSHA256: beforeHash, Committed: true, LossDisclosure: append([]string(nil), preview.Fidelity.Exclusions...)}
	if !opts.NoStart && wasRunning {
		if err := inst.startWithMessageUnderSwitchLock(prompt); err != nil {
			result.Committed = false
			restoreSwitchIdentity(inst, old, oldCommand)
			rollbackErr := inst.startUnderSwitchLock()
			j.State, j.Failure = switchFailed, fmt.Sprintf("Codex destination start failed: %v", err)
			if rollbackErr != nil {
				j.Failure += "; source rollback failed: " + rollbackErr.Error()
			}
			_ = writeSwitchJournal(journalPath, j)
			return result, fmt.Errorf("Codex handoff failed: %w", err)
		}
		if err := verifyNativeEvent(inst, preview.TargetHarness, preview.TargetAccount, previousDetectedAt); err != nil {
			result.Committed = false
			restoreSwitchIdentity(inst, old, oldCommand)
			rollbackErr := inst.startUnderSwitchLock()
			j.State, j.Failure = switchFailed, err.Error()
			if rollbackErr != nil {
				j.Failure += "; source rollback failed: " + rollbackErr.Error()
			}
			_ = writeSwitchJournal(journalPath, j)
			if rollbackErr != nil {
				return result, fmt.Errorf("%w; source rollback failed: %v", err, rollbackErr)
			}
			return result, err
		}
		j.Target.SessionID, j.Target.CodexID = inst.CodexSessionID, inst.CodexSessionID
		j.TargetObserved, j.DestinationReady = true, true
		result.Restarted, result.DestinationReady = true, true
	}
	if opts.NoStart || !wasRunning {
		j.State, j.DestinationReady, j.TargetObserved = switchCommitted, false, false
		j.UpdatedAt = time.Now()
		if err := writeSwitchJournal(journalPath, j); err != nil {
			return result, err
		}
		_ = info
		return result, nil
	}
	j.State, j.UpdatedAt = switchCompleted, time.Now()
	if err := writeSwitchJournal(journalPath, j); err != nil {
		return result, err
	}
	_ = info // metadata is represented by the preview's loss disclosure and journal hash.
	cleanupCompletedSwitchArtifacts(j)
	return result, nil
}

// Narrow seams keep native executor regressions filesystem-only: tests inject
// lifecycle state, stop/start outcomes, and journal failures without creating
// a tmux session.
var (
	nativeSwitchStart         = func(inst *Instance) error { return inst.startUnderSwitchLock() }
	nativeSwitchRunning       = func(inst *Instance) bool { return inst.Exists() }
	nativeSwitchWaitIdle      = gracefulSwitchWaitIdle
	nativeSwitchStop          = gracefulSwitchStop
	harnessSwitchJournalWrite = writeSwitchJournal
)

func startNativeSwitchInstance(inst *Instance) error {
	return nativeSwitchStart(inst)
}

// noteTranscriptInstalled records on the receipt that this attempt installed
// the conversation in the target account, even if a later step fails.
func noteTranscriptInstalled(opts HarnessSwitchOptions) {
	if opts.progress != nil {
		opts.progress.TranscriptInstalled = true
	}
}

// provenClaudeSource reads a native Claude switch's exact source and checks its
// identity, and that it is keyed to the dir the restarted session resumes in (it
// would restart with an empty conversation otherwise). First it refuses a
// session whose hook shows it writes under another account than its record
// names (ErrRecordAccountMismatch): the record's account then holds a stale
// copy, which the export would take. A running session must also not move its
// conversation when it exits.
func provenClaudeSource(cfg *UserConfig, inst *Instance) (ContextArtifact, error) {
	// The stop continues from this attempt's scan, never from an earlier one.
	worktreeScans.Delete(inst.ID)
	err := checkRecordAccountMatchesTranscript(cfg, inst)
	var export *ContextExport
	if err == nil {
		export, err = ExportClaudeContext(inst, 0)
	}
	if err == nil {
		err = claudeSourceResumesHere(inst, export.Manifest.Artifact.Path)
	}
	if err == nil && nativeSwitchRunning(inst) {
		err = preflightOwnWorktree(inst)
	}
	if err != nil {
		return ContextArtifact{}, fmt.Errorf("exact source preflight failed: %w", err)
	}
	return export.Manifest.Artifact, nil
}

// stopNativeClaudeSource stops a native Claude switch's source, but never while
// its journal still says "prepared": switchJournalInert takes that as proof
// that nothing was stopped.
func stopNativeClaudeSource(j *switchJournal, inst *Instance) error {
	if j.State == switchPrepared {
		return fmt.Errorf("refusing to stop the source while its switch journal is still %q", switchPrepared)
	}
	return nativeSwitchStop(inst)
}

// commitNativeSwitchAccount is the last durable boundary before a native
// target can start. If writing it fails after the source was stopped, restore
// the complete original identity and restart the source before returning.
//
// When storage is provided, the account/native-ID mutation is persisted to
// the registry right here, as part of this same operation, instead of being
// left to a second caller-side step that a crash or an early return could
// skip — the historical cause of a "successful" switch that left the
// session's account field empty. A storage write failure rolls the identity
// back and fails the whole switch before the target is ever started, exactly
// like any other post-install failure. The returned bool reports whether
// storage already durably holds the new account, so the caller's own
// eventual Storage.CommitNativeHarnessSwitch call (CLI/TUI) becomes a safe,
// idempotent acknowledgement rather than a second required mutation.
func commitNativeSwitchAccount(path string, j *switchJournal, inst *Instance, account string, wasRunning bool, storage *Storage) (bool, error) {
	if inst == nil || j == nil {
		return false, fmt.Errorf("native switch commit is missing source identity")
	}
	j.State = switchCommitted
	if err := harnessSwitchJournalWrite(path, j); err != nil {
		returnCause := fmt.Errorf("persist native switch commit: %w", err)
		_, rollbackErr := switchFailedAfterStop(path, j, inst, wasRunning, returnCause)
		return false, rollbackErr
	}
	// The target goes into memory only now, right before storage commits it:
	// a full save that runs in between (the TUI's) refuses an account its
	// snapshot does not hold (savedAccountChange).
	inst.Account = account
	if IsCodexCompatible(inst.Tool) {
		inst.runtimeCodexHome = j.Target.CodexHome
	}
	if storage == nil {
		// The caller's own commit writes it to storage. The target starts
		// first, and must not look like it writes under the old account.
		if IsClaudeCompatible(j.Target.Tool) {
			inst.ClaudeTranscriptPath = cleanJournalTranscript(j.Destination)
		}
		return false, nil
	}
	stub := nativeHarnessSwitchResult(&HarnessSwitchResult{Committed: true}, j.Source, identityForInstance(inst))
	stub.transcriptProof = nativeSwitchCommitProof(j)
	setNativeSwitchTranscript(stub, j)
	if err := storage.CommitNativeHarnessSwitch(inst, stub); err != nil {
		if errors.Is(err, statedb.ErrNativeSwitchSourceConflict) {
			if stoppedErr := leaveStoppedIfRecordMoved(path, j, inst, storage); stoppedErr != nil {
				return false, stoppedErr
			}
		}
		cause := fmt.Errorf("persist account to session record: %w", err)
		_, rollbackErr := switchFailedAfterStop(path, j, inst, wasRunning, cause)
		return false, rollbackErr
	}
	return true, nil
}

// ErrSwitchRecordChanged is wrapped by the error of a switch whose session
// record changed, or was removed, after the switch read it: its commit was
// refused once the session had been stopped. Unlike ErrStaleSessionRecord,
// which means nothing was stopped, the session was left stopped, because
// restarting it would run it on an account its record no longer names.
// Starting it again runs it on the account its record names.
var ErrSwitchRecordChanged = errors.New("session record changed during the switch")

// leaveStoppedIfRecordMoved handles a commit refused because the session's
// record no longer matches the switch's source. When the record still names
// the source's account and tool (another field changed), it returns nil, and
// the caller restores and restarts the source as for any failed commit.
// Otherwise it restores the source in memory, starts nothing, fails the
// journal, and returns an error wrapping ErrSwitchRecordChanged that says what
// the record names now. A Codex rollout the switch installed stays when the
// record names the target, whose next start resumes it, and when the record
// could not be read; it is undone when the record names neither or is gone.
func leaveStoppedIfRecordMoved(path string, j *switchJournal, inst *Instance, storage *Storage) error {
	row, readErr := storage.GetDB().LoadInstanceByID(j.Source.InstanceID)
	if readErr == nil && row != nil && recordNamesIdentity(row, j.Source) {
		return nil
	}
	var cause error
	switch {
	case readErr != nil:
		cause = fmt.Errorf("%w, and reading it again failed: %v; session %s was left stopped. Start it again to run it on the account its record names",
			ErrSwitchRecordChanged, readErr, j.Source.InstanceID)
	case row == nil:
		cause = fmt.Errorf("%w: it was removed; session %s was left stopped, and has no record left to start it from",
			ErrSwitchRecordChanged, j.Source.InstanceID)
	default:
		cause = fmt.Errorf("%w: it now names account %q and tool %q; session %s was left stopped. Start it again to run it on the account its record names",
			ErrSwitchRecordChanged, strings.TrimSpace(row.Account), strings.TrimSpace(row.Tool), j.Source.InstanceID)
	}
	restoreSwitchIdentity(inst, j.Source, j.Source.Command)
	if j.WasRunning {
		// The restore puts back the status from before the stop, but the stop
		// ended the process and nothing here starts it again.
		inst.Status = StatusStopped
	}
	if readErr == nil && (row == nil || !recordNamesIdentity(row, j.Target)) {
		if cleanupErr := cleanupFailedCodexInstall(j); cleanupErr != nil {
			cause = fmt.Errorf("%w; cleanup: %v", cause, cleanupErr)
		}
	}
	j.State, j.Failure, j.UpdatedAt = switchFailed, cause.Error(), time.Now()
	if err := writeSwitchJournal(path, j); err != nil {
		cause = fmt.Errorf("%w; failed to persist switch failure: %v", cause, err)
	}
	return cause
}

// recordNamesIdentity reports whether a stored record names id's account and
// tool, compared as the start guard compares them (checkStoredRecordUnchanged).
func recordNamesIdentity(row *statedb.InstanceRow, id switchIdentity) bool {
	return strings.TrimSpace(row.Account) == strings.TrimSpace(id.Account) &&
		storedToolStillMatches(strings.TrimSpace(row.Tool), strings.TrimSpace(nativeSwitchStorageIdentity(id).Tool))
}

// revertNativeSwitchStorage undoes an already-acknowledged storage account
// commit when a later step (starting the target) fails, so the in-memory
// identity restored by the caller never diverges from what storage durably
// holds. It is a no-op when storage was never written (storageAcknowledged is
// false, e.g. Storage was nil).
func revertNativeSwitchStorage(storage *Storage, inst *Instance, storageAcknowledged bool, committed, restored switchIdentity) error {
	if !storageAcknowledged || storage == nil {
		return nil
	}
	stub := nativeHarnessSwitchResult(&HarnessSwitchResult{Committed: true}, committed, restored)
	stub.transcriptProof = proofRollback
	return storage.CommitNativeHarnessSwitch(inst, stub)
}

// revertNativeSwitchJournalStorage is revertNativeSwitchStorage for j's own
// commit. A Claude record also gets back the transcript path j copied from.
func revertNativeSwitchJournalStorage(storage *Storage, inst *Instance, storageAcknowledged bool, j *switchJournal) error {
	if !storageAcknowledged || storage == nil {
		return nil
	}
	stub := nativeHarnessSwitchResult(&HarnessSwitchResult{Committed: true}, j.Target, j.Source)
	stub.transcriptProof = proofRollback
	if IsClaudeCompatible(j.Source.Tool) {
		stub.transcriptPath, stub.transcriptPathSet = cleanJournalTranscript(j.SourcePath), true
	}
	return storage.CommitNativeHarnessSwitch(inst, stub)
}

// keepCommittedSwitchTarget puts j's committed target back in memory after
// storage could not be rolled back, so the record a later save writes is the
// one storage holds, with the transcript that account has.
func keepCommittedSwitchTarget(inst *Instance, j *switchJournal) {
	inst.Account = j.Target.Account
	if IsCodexCompatible(inst.Tool) {
		inst.runtimeCodexHome = j.Target.CodexHome
	}
	if IsClaudeCompatible(inst.Tool) {
		inst.ClaudeTranscriptPath = cleanJournalTranscript(j.Destination)
	}
}

// setNativeSwitchTranscript makes result move a Claude record's transcript
// path to the copy j installed, or clear it when j installed none. A commit
// that moves the account without it would leave the path naming the old
// account, and claudeTranscriptElsewhere would then refuse the session's next
// start or switch.
func setNativeSwitchTranscript(result *HarnessSwitchResult, j *switchJournal) {
	if result == nil || j == nil || !IsClaudeCompatible(j.Target.Tool) {
		return
	}
	result.transcriptPath, result.transcriptPathSet = cleanJournalTranscript(j.Destination), true
}

// cleanJournalTranscript is a transcript path a journal recorded, cleaned, or
// "" when it recorded none.
func cleanJournalTranscript(path string) string {
	if path = strings.TrimSpace(path); path == "" {
		return ""
	}
	return filepath.Clean(path)
}

// nativeSwitchCommitProof is the proof a native switch commit carries: the
// conversation it installed, or none to carry over.
func nativeSwitchCommitProof(j *switchJournal) AccountChangeProof {
	if j != nil && j.Destination != "" {
		return proofInstalled
	}
	return proofFresh
}

func nativeHarnessSwitchResult(result *HarnessSwitchResult, source, target switchIdentity) *HarnessSwitchResult {
	if result == nil {
		return nil
	}
	result.nativeSource, result.nativeTarget = source, target
	return result
}

// completeNativeHarnessSwitchJournal acknowledges the storage CAS that follows
// a native lifecycle operation. Until Storage.CommitNativeHarnessSwitch has
// atomically persisted the exact source-to-target mutation, a committed
// journal remains deliberately non-terminal and blocks another switch.
func completeNativeHarnessSwitchJournal(result *HarnessSwitchResult) error {
	if result == nil || result.nativeJournalPath == "" {
		return nil
	}
	journal, err := loadSwitchJournal(result.nativeJournalPath)
	if err != nil {
		return fmt.Errorf("load native switch journal after storage commit: %w", err)
	}
	if journal == nil {
		return fmt.Errorf("native switch journal disappeared before storage acknowledgement")
	}
	if journal.State == switchCompleted {
		return nil
	}
	if journal.State != switchCommitted {
		return fmt.Errorf("native switch journal is %q before storage acknowledgement", journal.State)
	}
	if !sameSwitchIdentity(journal.Source, result.nativeSource) || !sameSwitchIdentity(journal.Target, result.nativeTarget) {
		return fmt.Errorf("native switch journal identity changed before storage acknowledgement")
	}
	journal.State, journal.UpdatedAt = switchCompleted, time.Now()
	if err := harnessSwitchJournalWrite(result.nativeJournalPath, journal); err != nil {
		return fmt.Errorf("persist native switch storage acknowledgement: %w", err)
	}
	cleanupCompletedSwitchArtifacts(journal)
	return nil
}

func sameSwitchIdentity(left, right switchIdentity) bool {
	return left.InstanceID == right.InstanceID &&
		left.Tool == right.Tool &&
		left.StorageTool == right.StorageTool &&
		left.SessionID == right.SessionID &&
		left.ClaudeID == right.ClaudeID &&
		left.CodexID == right.CodexID &&
		left.Account == right.Account &&
		left.ProjectPath == right.ProjectPath &&
		left.WorkingDir == right.WorkingDir &&
		left.Title == right.Title &&
		left.GroupPath == right.GroupPath &&
		left.Command == right.Command &&
		left.Status == right.Status &&
		left.LastStartedAt.Equal(right.LastStartedAt) &&
		left.Generation == right.Generation
}

func cleanupCompletedSwitchArtifacts(j *switchJournal) {
	if j == nil {
		return
	}
	// Only remove this operation's private staging directory. Never remove the
	// source artifact or destination, and leave failed/incomplete journals for
	// explicit recovery.
	if j.StageDir != "" {
		_ = os.RemoveAll(j.StageDir)
	}
	if j.PromptPath != "" && !strings.HasPrefix(filepath.Clean(j.PromptPath), filepath.Clean(j.StageDir)+string(os.PathSeparator)) {
		_ = os.Remove(j.PromptPath)
	}
}

// afterStageCompare runs between comparing a staged copy with its source and
// removing it. Tests change files there.
var afterStageCompare = func() {}

// stageCompareLimit is how long checking one failed copy may take. The retry
// waits for it, and whoever started the switch may kill it if it takes too long,
// even after it has stopped its source. A copy that needs longer, such as one
// with thousands of files on a Windows drive, stays. One slow call can still run
// over, and the removal itself isn't limited.
const stageCompareLimit = 10 * time.Second

// stageCompareNow is the clock for stageCompareLimit. Tests replace it.
var stageCompareNow = time.Now

// errStageCompareSlow ends a check that reached stageCompareLimit.
var errStageCompareSlow = errors.New("checking the staged copy takes too long")

// removeFailedSwitchStage removes a failed switch's staged copy after its
// journal is archived: nothing reads that copy again, and each failed attempt
// would otherwise keep a full copy of the conversation for good. It removes
// only a folder that was made for this journal (StageCreated), directly in this
// session's staging root, and only while the source still has every byte of it.
// A source can go missing after its switch failed, and then the copy may be all
// that is left.
//
// Comparing takes a while, so right before the removal no source may have
// changed at all, because one that was rewritten can look as if it only grew.
// No part of either path may be a link, which could lead to another folder or
// back to the copy. Then only what was compared is removed, and each file or
// folder only if it is still the same one. A folder is removed only when it is
// empty, so anything added to it in the meantime stays.
//
// In any doubt, or if the check takes longer than stageCompareLimit, the copy
// stays. That is harmless, so nothing here fails the retry.
func removeFailedSwitchStage(j *switchJournal) {
	root, err := switchStageRoot(j.Source.InstanceID)
	if err != nil || !j.StageCreated || j.SourcePath == "" || j.StageDir != filepath.Join(root, filepath.Base(j.StageDir)) ||
		ensureNoSymlinkPath(j.StageDir) != nil {
		return
	}
	type entry struct {
		path string
		info os.FileInfo
	}
	var staged, sources []entry // what is in the copy, parents first, and its source files
	var folders []string        // the copy's source folders
	deadline := stageCompareNow().Add(stageCompareLimit)
	// The staging folder mirrors the source's: a transcript or rollout, and
	// Claude's sidecar folder beside it.
	sourceDir := filepath.Dir(j.SourcePath)
	err = filepath.WalkDir(j.StageDir, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if stageCompareNow().After(deadline) {
			return errStageCompareSlow
		}
		rel, err := filepath.Rel(j.StageDir, path)
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		staged = append(staged, entry{path, info})
		source := filepath.Join(sourceDir, rel)
		if info.IsDir() {
			folders = append(folders, source)
			return nil
		}
		before, err := os.Lstat(source)
		if err != nil {
			return err
		}
		sources = append(sources, entry{source, before})
		return requireSameOrLonger(source, before, path, info, deadline)
	})
	afterStageCompare()
	if err != nil {
		return
	}
	for _, source := range sources {
		now, err := os.Lstat(source.path)
		if err != nil || !os.SameFile(source.info, now) || now.Size() != source.info.Size() ||
			!now.ModTime().Equal(source.info.ModTime()) || stageCompareNow().After(deadline) {
			return
		}
	}
	// Last, so a folder that became a link during the checks is found too. A
	// linked file was never a regular one.
	for _, folder := range folders {
		if ensureNoSymlinkPath(folder) != nil || stageCompareNow().After(deadline) {
			return
		}
	}
	for i := len(staged) - 1; i >= 0; i-- { // children first
		was := staged[i]
		now, err := os.Lstat(was.path)
		if err != nil || !os.SameFile(was.info, now) ||
			!now.IsDir() && (now.Size() != was.info.Size() || !now.ModTime().Equal(was.info.ModTime())) {
			return
		}
		if err := os.Remove(was.path); err != nil { // never recursive
			return
		}
	}
}

// requireSameOrLonger checks that path holds all of copied: the same bytes, or
// those bytes and then more, as a transcript that grew does. info and copiedInfo
// are their Lstats. It compares them in chunks, so a large transcript is never
// read into memory.
func requireSameOrLonger(path string, info os.FileInfo, copied string, copiedInfo os.FileInfo, deadline time.Time) error {
	if !info.Mode().IsRegular() || !copiedInfo.Mode().IsRegular() || os.SameFile(info, copiedInfo) {
		return fmt.Errorf("%s and %s are not two regular files", path, copied)
	}
	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer source.Close()
	staged, err := os.Open(copied)
	if err != nil {
		return err
	}
	defer staged.Close()
	want, got := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		if stageCompareNow().After(deadline) {
			return errStageCompareSlow
		}
		n, readErr := io.ReadFull(staged, want)
		if _, err := io.ReadFull(source, got[:n]); err != nil {
			return fmt.Errorf("%s no longer holds everything in %s: %w", path, copied, err)
		}
		if !bytes.Equal(got[:n], want[:n]) {
			return fmt.Errorf("%s no longer holds everything in %s", path, copied)
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func switchFailedNative(path string, j *switchJournal, cause error) (*HarnessSwitchResult, error) {
	j.State, j.Failure, j.UpdatedAt = switchFailed, cause.Error(), time.Now()
	if err := writeSwitchJournal(path, j); err != nil {
		cause = fmt.Errorf("%w; failed to persist switch failure: %v", cause, err)
	}
	return nil, cause
}

// switchFailedBeforeStop ends a switch that failed before it stopped its
// source. It closes the journal, because an unfinished one blocks every later
// switch of the session. It leaves a journal alone when closable is false: that
// journal was resumed, and its earlier run may have stopped the source. j is
// nil while nothing has been journaled.
//
// A failed copy, or one that fails its check, still closes any journal, as it
// always has. A resumed stale copy is never refreshed, so an open journal would
// block the session for good. The one exception is a Claude journal that
// another build saved as "prepared".
func switchFailedBeforeStop(path string, j *switchJournal, closable bool, cause error) (*HarnessSwitchResult, error) {
	if j == nil || !closable {
		return nil, cause
	}
	return switchFailedNative(path, j, cause)
}

func switchFailedOnStop(path string, j *switchJournal, inst *Instance, wasRunning bool, cause error) (*HarnessSwitchResult, error) {
	var stopErr *switchStopError
	if errors.As(cause, &stopErr) && stopErr.Terminated && stopErr.TeardownConfirmed {
		return switchFailedAfterStop(path, j, inst, wasRunning, cause)
	}
	// The source may still be alive or teardown may be uncertain. Never call
	// Start on that same instance; persist a failed journal for explicit retry.
	j.State, j.Failure, j.UpdatedAt = switchFailed, cause.Error(), time.Now()
	if err := writeSwitchJournal(path, j); err != nil {
		cause = fmt.Errorf("%w; failed to persist switch failure: %v", cause, err)
	}
	return nil, cause
}

func switchFailedAfterStop(path string, j *switchJournal, inst *Instance, wasRunning bool, cause error) (*HarnessSwitchResult, error) {
	// A failed post-stop commit must never leave the in-memory source carrying
	// the target identity. Restoration is independent of lifecycle state; only
	// restarting is conditional on a source that was running before the switch.
	restoreSwitchIdentity(inst, j.Source, j.Source.Command)
	if cleanupErr := cleanupFailedCodexInstall(j); cleanupErr != nil {
		cause = fmt.Errorf("%w; cleanup: %v", cause, cleanupErr)
	}
	var restoreErr error
	if wasRunning {
		restoreErr = startNativeSwitchInstance(inst)
	}
	j.State, j.Failure, j.UpdatedAt = switchFailed, cause.Error(), time.Now()
	if restoreErr != nil {
		j.Failure += "; source restore failed: " + restoreErr.Error()
		cause = fmt.Errorf("%w; source restore failed: %v", cause, restoreErr)
	}
	if err := writeSwitchJournal(path, j); err != nil {
		cause = fmt.Errorf("%w; failed to persist switch failure: %v", cause, err)
	}
	return nil, cause
}

// sidecarCopy is one file installStagedDirectory has already classified as
// safe to copy, decided during the pre-scan before any file is touched.
type sidecarCopy struct {
	source, target string
	// backupStalePrefix is true when target already exists as a strict byte
	// prefix of source (a leftover from an earlier switch) and must be
	// archived before source replaces it.
	backupStalePrefix bool
}

// installStagedDirectory installs a staged sidecar directory (Claude's
// companion subagents/ transcripts) without silently clobbering a diverged
// destination, and without ever failing — or partially installing — one file
// at a time.
//
// Every file is pre-scanned against its destination FIRST: identical files
// are left alone, a missing destination is copied, and a destination that is
// a strict byte prefix of the staged source (the same ancestry test
// installStagedArtifact already applies to the main transcript) is a stale
// leftover from an earlier switch — it is backed up as
// "<file>.bak-<YYYYMMDD>" (never clobbering an existing same-day backup) and
// the source installed in its place. Only once every file has cleared this
// scan are any files actually written; a genuinely divergent file anywhere in
// the tree refuses the WHOLE install with one error naming every conflict,
// so a multi-file sidecar (subagents/agent-1.jsonl, agent-2.jsonl, ...) can
// never end up with some files advanced and others left stuck mid-switch.
func installStagedDirectory(stage, destination string) error {
	if err := ensureNoSymlinkPath(destination); err != nil {
		return err
	}
	var copies []sidecarCopy
	var conflicts []string
	err := filepath.WalkDir(stage, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(stage, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		info, statErr := os.Lstat(target)
		if os.IsNotExist(statErr) {
			copies = append(copies, sidecarCopy{source: path, target: target})
			return nil
		}
		if statErr != nil {
			return statErr
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			conflicts = append(conflicts, fmt.Sprintf("refusing non-regular sidecar destination: %s", target))
			return nil
		}
		want, hashErr := sha256File(path)
		if hashErr != nil {
			return hashErr
		}
		got, hashErr := sha256File(target)
		if hashErr != nil {
			return hashErr
		}
		if got == want {
			return nil
		}
		isPrefix, prefixErr := strictBytePrefix(target, path)
		if prefixErr != nil {
			return prefixErr
		}
		if isPrefix {
			copies = append(copies, sidecarCopy{source: path, target: target, backupStalePrefix: true})
			return nil
		}
		conflicts = append(conflicts, fmt.Sprintf("sidecar destination already differs: %s", target))
		return nil
	})
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return fmt.Errorf("sidecar install refused, %d conflicting file(s) preserved and nothing copied:\n%s", len(conflicts), strings.Join(conflicts, "\n"))
	}
	for _, c := range copies {
		if err := os.MkdirAll(filepath.Dir(c.target), 0o700); err != nil {
			return err
		}
		if c.backupStalePrefix {
			if _, err := backupStaleSidecarFile(c.target); err != nil {
				return fmt.Errorf("archive stale sidecar destination: %w", err)
			}
		}
		if err := copyFileVerified(c.source, c.target); err != nil {
			return err
		}
	}
	return nil
}

// backupStaleSidecarFile moves an existing sidecar file aside as
// "<file>.bak-<YYYYMMDD>" before a stale-byte-prefix copy replaces it, so an
// earlier switch's leftover is archived rather than silently discarded. It
// never clobbers an existing backup from an earlier switch the same day: a
// numeric suffix is added instead.
func backupStaleSidecarFile(target string) (string, error) {
	stamp := time.Now().UTC().Format("20060102")
	for n := 0; ; n++ {
		suffix := stamp
		if n > 0 {
			suffix = fmt.Sprintf("%s-%d", stamp, n)
		}
		backup := target + ".bak-" + suffix
		if _, statErr := os.Lstat(backup); statErr == nil {
			continue
		} else if !os.IsNotExist(statErr) {
			return "", statErr
		}
		if err := os.Rename(target, backup); err != nil {
			return "", err
		}
		return backup, nil
	}
}

// installStagedArtifact installs an exact staged artifact without silently
// clobbering a destination conversation. An identical destination is already
// installed. A shorter destination may be advanced only when it is a strict
// byte prefix of the staged exact source; its own fsynced .bak- snapshot is
// retained before an atomic replacement.
//
// A destination that is not a strict prefix (a genuinely different history)
// is not automatically an unrecoverable refusal: if its own newest event
// timestamp is strictly older than the staged source's, it is a stale copy
// left behind by an earlier switch (for example, a prior account's pre-switch
// snapshot) and is archived to "<destination>.pre-switch-<timestamp>" before
// installing the source in its place. Only a destination that is provably
// newer, or whose staleness cannot be determined, still refuses by default;
// archiveDestination authorizes archiving it anyway (the CLI
// --archive-destination flag / TUI "Archive destination copy and switch"
// action). With archiveOnlyIfHeld, any archive here, stale or authorized,
// needs the stage to hold the destination's last conversation record.
func installStagedArtifact(stage, destination, expectedHash string, archiveDestination, archiveOnlyIfHeld bool) (archivedPath string, err error) {
	if expectedHash == "" {
		return "", fmt.Errorf("staged source hash is required")
	}
	stageInfo, err := os.Lstat(stage)
	if err != nil {
		return "", fmt.Errorf("inspect staged artifact: %w", err)
	}
	if stageInfo.Mode()&os.ModeSymlink != 0 || !stageInfo.Mode().IsRegular() {
		return "", fmt.Errorf("staged artifact is not a regular file: %s", stage)
	}
	stageHash, err := sha256File(stage)
	if err != nil {
		return "", err
	}
	if stageHash != expectedHash {
		return "", fmt.Errorf("staged source hash mismatch")
	}
	if err := ensureNoSymlinkPath(filepath.Dir(destination)); err != nil {
		return "", fmt.Errorf("unsafe destination: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return "", err
	}
	// A prior failed attempt at this exact destination may have left its lock
	// file behind; sweep it before taking a fresh one (flock itself does not
	// need this, but litter should not accumulate forever).
	cleanupStaleSwitchInstallLocks(filepath.Dir(destination))
	// All Agent Deck writers use this destination-specific interprocess lock.
	// The final hash revalidation below makes an external change a bounded
	// refusal rather than permission to overwrite bytes we did not snapshot.
	lock, err := AcquireConfigFileLock(destination + ".switch-install")
	if err != nil {
		return "", fmt.Errorf("lock destination install: %w", err)
	}
	defer lock.Release()

	info, err := os.Lstat(destination)
	if os.IsNotExist(err) {
		if err := copyFileVerified(stage, destination); err != nil {
			return "", err
		}
		got, err := sha256File(destination)
		if err != nil || got != expectedHash {
			if err == nil {
				err = fmt.Errorf("destination hash mismatch")
			}
			return "", err
		}
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reinspect destination artifact: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("refusing destination artifact: %s", destination)
	}
	destinationHash, err := sha256File(destination)
	if err != nil {
		return "", err
	}
	if destinationHash == expectedHash {
		return "", nil
	}

	isPrefix, err := strictBytePrefix(destination, stage)
	if err != nil {
		return "", fmt.Errorf("validate destination ancestry: %w", err)
	}
	if !isPrefix {
		stale, staleErr := destinationIsStaleByEvents(destination, stage)
		if staleErr != nil {
			stale = false
		}
		if !stale && !archiveDestination {
			return "", fmt.Errorf("%w; preserving both files and refusing overwrite: %s", ErrSwitchDestinationDivergent, destination)
		}
		// Here, under the install lock and as late as the checks above: a
		// copy that gained turns since the caller looked is not archived, nor
		// is a stale one (older newest event) that holds a turn the source
		// lacks.
		if archiveOnlyIfHeld && !claudeCopyHoldsLastRecord(stage, destination) {
			return "", fmt.Errorf("%w; it may hold turns the source lacks, so it is not archived: %s", ErrSwitchDestinationDivergent, destination)
		}
		archivedPath, err = archiveStaleDestination(destination)
		if err != nil {
			return "", fmt.Errorf("archive stale destination: %w", err)
		}
		if err := copyFileVerified(stage, destination); err != nil {
			return archivedPath, err
		}
		got, err := sha256File(destination)
		if err != nil || got != expectedHash {
			if err == nil {
				err = fmt.Errorf("destination hash mismatch after archiving stale destination")
			}
			return archivedPath, err
		}
		return archivedPath, nil
	}
	backup, err := snapshotConversationArtifact(destination, destinationHash)
	if err != nil {
		return "", err
	}
	// A concurrent non-cooperating writer cannot be safely overwritten. Keep
	// the durable snapshot and require an explicit retry/recovery instead.
	currentHash, err := sha256File(destination)
	if err != nil {
		return "", err
	}
	if currentHash != destinationHash {
		return "", fmt.Errorf("destination changed during safe append preparation; preserved snapshot at %s and refusing overwrite", backup)
	}

	tmp, err := os.CreateTemp(filepath.Dir(destination), ".switch-install-")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := copyFileVerified(stage, tmpPath); err != nil {
		return "", err
	}
	if err := syncRegularFile(tmpPath); err != nil {
		return "", fmt.Errorf("sync replacement artifact: %w", err)
	}
	currentHash, err = sha256File(destination)
	if err != nil {
		return "", err
	}
	if currentHash != destinationHash {
		return "", fmt.Errorf("destination changed before safe append install; preserved snapshot at %s and refusing overwrite", backup)
	}
	if err := os.Rename(tmpPath, destination); err != nil {
		return "", fmt.Errorf("atomically install advanced conversation: %w", err)
	}
	fsyncDir(filepath.Dir(destination))
	got, err := sha256File(destination)
	if err != nil || got != expectedHash {
		if err == nil {
			err = fmt.Errorf("destination hash mismatch after safe append install")
		}
		return "", err
	}
	return "", nil
}

// destinationIsStaleByEvents compares the newest event timestamp recorded
// inside each JSONL transcript. It reports true only when both files parse at
// least one timestamped event and the destination's newest event strictly
// predates the source's: an empty, unparseable, or tied comparison is never
// treated as stale, since that is not proof the destination is safe to lose.
func destinationIsStaleByEvents(destination, source string) (bool, error) {
	destTime, err := newestJSONLEventTimestamp(destination)
	if err != nil {
		return false, err
	}
	sourceTime, err := newestJSONLEventTimestamp(source)
	if err != nil {
		return false, err
	}
	if destTime.IsZero() || sourceTime.IsZero() {
		return false, fmt.Errorf("no timestamped events found for ancestry comparison")
	}
	return destTime.Before(sourceTime), nil
}

// newestJSONLEventTimestamp scans a Claude/Codex transcript JSONL file and
// returns the latest "timestamp" field across all lines. Lines that are not
// valid JSON objects, or that omit/misparse the field, are skipped rather
// than failing the whole scan: a transcript can carry a handful of malformed
// or unrelated lines without losing every other event's evidence.
func newestJSONLEventTimestamp(path string) (time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	var newest time.Time
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var event struct {
			Timestamp string `json:"timestamp"`
		}
		if err := json.Unmarshal(line, &event); err != nil || event.Timestamp == "" {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, event.Timestamp)
		if err != nil {
			continue
		}
		if ts.After(newest) {
			newest = ts
		}
	}
	if err := scanner.Err(); err != nil {
		return time.Time{}, err
	}
	return newest, nil
}

// archiveStaleDestination moves an existing destination transcript aside as
// "<destination>.pre-switch-<YYYYMMDD-HHMMSS>" so installing the source's
// transcript in its place never discards it.
func archiveStaleDestination(destination string) (string, error) {
	for n := 0; ; n++ {
		suffix := time.Now().UTC().Format("20060102-150405")
		if n > 0 {
			suffix = fmt.Sprintf("%s-%d", suffix, n)
		}
		archived := destination + ".pre-switch-" + suffix
		if _, statErr := os.Lstat(archived); statErr == nil {
			continue
		} else if !os.IsNotExist(statErr) {
			return "", statErr
		}
		if err := os.Rename(destination, archived); err != nil {
			return "", err
		}
		fsyncDir(filepath.Dir(archived))
		return archived, nil
	}
}

func strictBytePrefix(prefixPath, fullPath string) (bool, error) {
	prefixInfo, err := os.Lstat(prefixPath)
	if err != nil {
		return false, err
	}
	fullInfo, err := os.Lstat(fullPath)
	if err != nil {
		return false, err
	}
	if !prefixInfo.Mode().IsRegular() || prefixInfo.Mode()&os.ModeSymlink != 0 || !fullInfo.Mode().IsRegular() || fullInfo.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("ancestry comparison requires regular files")
	}
	if prefixInfo.Size() >= fullInfo.Size() {
		return false, nil
	}
	prefix, err := os.Open(prefixPath)
	if err != nil {
		return false, err
	}
	defer prefix.Close()
	full, err := os.Open(fullPath)
	if err != nil {
		return false, err
	}
	defer full.Close()

	buf := make([]byte, 32*1024)
	for {
		n, readErr := prefix.Read(buf)
		if n > 0 {
			fullBuf := make([]byte, n)
			if _, err := io.ReadFull(full, fullBuf); err != nil {
				return false, err
			}
			if !bytes.Equal(buf[:n], fullBuf) {
				return false, nil
			}
		}
		if readErr == io.EOF {
			return true, nil
		}
		if readErr != nil {
			return false, readErr
		}
	}
}

func snapshotConversationArtifact(destination, expectedHash string) (string, error) {
	for n := 0; ; n++ {
		suffix := fmt.Sprintf("%d", time.Now().UnixNano())
		if n > 0 {
			suffix = fmt.Sprintf("%s-%d", suffix, n)
		}
		backup := destination + ".bak-" + suffix
		f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reserve destination backup: %w", err)
		}
		if err := f.Close(); err != nil {
			return "", err
		}
		if err := copyFileVerified(destination, backup); err != nil {
			_ = os.Remove(backup)
			return "", fmt.Errorf("snapshot destination conversation: %w", err)
		}
		if err := syncRegularFile(backup); err != nil {
			return "", fmt.Errorf("sync destination backup: %w", err)
		}
		fsyncDir(filepath.Dir(backup))
		backupHash, err := sha256File(backup)
		if err != nil {
			return "", err
		}
		if backupHash != expectedHash {
			return "", fmt.Errorf("destination changed while snapshotting; preserved snapshot at %s and refusing overwrite", backup)
		}
		return backup, nil
	}
}

func syncRegularFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func verifyNativeEvent(inst *Instance, harness, account string, previousDetectedAt time.Time) error {
	if inst == nil || !inst.Exists() {
		return fmt.Errorf("destination harness is not running")
	}
	if inst.Tool != harness || inst.Account != account {
		return fmt.Errorf("destination mutable fields do not match requested target")
	}
	var id string
	var detectedAt time.Time
	if IsCodexCompatible(harness) {
		id, detectedAt = inst.CodexSessionID, inst.CodexDetectedAt
	} else if IsClaudeCompatible(harness) {
		id, detectedAt = inst.ClaudeSessionID, inst.ClaudeDetectedAt
	} else {
		return fmt.Errorf("no native readiness verifier for %q", harness)
	}
	if strings.TrimSpace(id) == "" || !detectedAt.After(previousDetectedAt) {
		return fmt.Errorf("destination lacks a fresh native identity event")
	}
	return nil
}

func restoreSwitchIdentity(inst *Instance, old switchIdentity, oldCommand string) {
	if inst == nil {
		return
	}
	inst.Tool, inst.Account, inst.Command = old.Tool, old.Account, oldCommand
	if old.StorageTool != "" {
		inst.Tool = old.StorageTool
	}
	inst.runtimeCodexHome = old.CodexHome
	inst.CodexDetectedAt = old.CodexDetectedAt
	inst.LastStartedAt, inst.Status = old.LastStartedAt, old.Status
	inst.ProjectPath, inst.Title, inst.GroupPath = old.ProjectPath, old.Title, old.GroupPath
	inst.ClaudeSessionID, inst.CodexSessionID = old.ClaudeID, old.CodexID
	if inst.ClaudeSessionID == "" && inst.CodexSessionID == "" {
		// Compatibility with journals written before per-tool IDs were split.
		if IsClaudeCompatible(old.Tool) {
			inst.ClaudeSessionID = old.SessionID
		} else if IsCodexCompatible(old.Tool) {
			inst.CodexSessionID = old.SessionID
		}
	}
}

func identityForInstance(inst *Instance) switchIdentity {
	if inst == nil {
		return switchIdentity{}
	}
	tool := canonicalSwitchHarness(inst.Tool)
	if tool == "" {
		tool = strings.ToLower(strings.TrimSpace(inst.Tool))
	}
	codexHome := ""
	if IsCodexCompatible(inst.Tool) {
		codexHome = inst.getCodexHomeDir()
	}
	return switchIdentity{CodexHome: codexHome, CodexDetectedAt: inst.CodexDetectedAt, InstanceID: inst.ID, Tool: tool, StorageTool: inst.Tool, SessionID: resolveSourceSessionID(inst), ClaudeID: inst.ClaudeSessionID, CodexID: inst.CodexSessionID, Account: strings.TrimSpace(inst.Account), ProjectPath: canonicalSwitchPath(inst.ProjectPath), WorkingDir: canonicalSwitchPath(inst.EffectiveWorkingDir()), Title: inst.Title, GroupPath: inst.GroupPath, Command: inst.Command, Status: inst.Status, LastStartedAt: inst.LastStartedAt}
}

func canonicalSwitchPath(path string) string {
	path = strings.TrimSpace(ExpandPath(path))
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

func targetIdentityFor(inst *Instance, preview *SwitchPreview) switchIdentity {
	id := identityForInstance(inst)
	id.Tool = canonicalSwitchHarness(preview.TargetHarness)
	if id.Tool == "" {
		id.Tool = strings.ToLower(strings.TrimSpace(preview.TargetHarness))
	}
	id.Account = strings.TrimSpace(preview.TargetAccount)
	id.Generation = "target"
	if IsClaudeCompatible(preview.TargetHarness) {
		id.SessionID, id.ClaudeID, id.CodexID = inst.ClaudeSessionID, inst.ClaudeSessionID, ""
	} else if IsCodexCompatible(preview.TargetHarness) {
		id.SessionID, id.ClaudeID, id.CodexID = inst.CodexSessionID, "", inst.CodexSessionID
	} else {
		id.SessionID, id.ClaudeID, id.CodexID = "", "", ""
	}
	return id
}
func validSwitchIdentity(id string) bool {
	return id != "" && filepath.Base(id) == id && !strings.ContainsRune(id, '\x00')
}
func switchOperationID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:12])
}
func switchOperationIDForRequest(id, requestGeneration string) string {
	return switchOperationID(id) + "-" + requestGeneration[:12]
}

// switchJournalPath is the version-1 single-journal location. It remains
// readable so an interrupted older operation can be recovered without moving
// or overwriting its evidence.
func switchJournalPath(id string) (string, error) {
	root, err := runtimeDataPath("harness-switch")
	if err != nil {
		return "", err
	}
	return filepath.Join(root, switchOperationID(id)+".json"), nil
}

// harnessSwitchSourceLockPath is stable for one source instance, unlike the
// request journal path which intentionally varies by destination. Cross-harness
// transactions use this same lock before they construct a distinct target.
func harnessSwitchSourceLockPath(id string) (string, error) {
	root, err := runtimeDataPath("harness-switch")
	if err != nil {
		return "", err
	}
	return filepath.Join(root, switchOperationID(id)+".source-transaction"), nil
}

func acquireHarnessSwitchSourceLock(id string) (*ConfigFileLock, error) {
	path, err := harnessSwitchSourceLockPath(id)
	if err != nil {
		return nil, err
	}
	return AcquireConfigFileLock(path)
}

func switchJournalPathForRequest(id, requestGeneration string) (string, error) {
	root, err := runtimeDataPath("harness-switch")
	if err != nil {
		return "", err
	}
	return filepath.Join(root, switchOperationIDForRequest(id, requestGeneration)+".json"), nil
}

// completedSwitchJournalForRecovery finds exactly one completed version-2
// journal that still binds this exact source and target. Version 2 recorded
// exact IDs and working directories, but not StorageTool; receipts missing
// any of that identity evidence are deliberately not recovered. It returns a
// memory-only copy with StorageTool = Tool inferred; the original journal is
// never rewritten.
func completedSwitchJournalForRecovery(id, exceptPath string, inst *Instance, preview *SwitchPreview, opts HarnessSwitchOptions) (*switchJournal, string, error) {
	root, err := runtimeDataPath("harness-switch")
	if err != nil {
		return nil, "", err
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	prefix := switchOperationID(id) + "-"
	var matched *switchJournal
	var matchedPath string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		if path == exceptPath {
			continue
		}
		journal, loadErr := loadSwitchJournal(path)
		if loadErr != nil {
			return nil, "", loadErr
		}
		if journal == nil || journal.Version != 2 || journal.State != switchCompleted ||
			journal.Source.SessionID == "" || journal.Target.SessionID == "" ||
			journal.Source.WorkingDir == "" || journal.Target.WorkingDir == "" ||
			!journalMatchesRequest(journal, inst, preview, opts) {
			continue
		}
		// Once the session has switched since, or went back to its source, it
		// is history, not a repair. One whose source can't be read, or can't be
		// looked for, can't show that the session didn't, so it isn't used
		// either: a new switch reads its source before it stops anything.
		if later, laterErr := laterSwitchJournalPath(id, path, journal); laterErr != nil {
			return nil, "", laterErr
		} else if later != "" {
			continue
		}
		if moved, readErr := switchSourceChangedSince(journal, inst); moved || readErr != nil {
			continue
		}
		if matched != nil {
			return nil, "", fmt.Errorf("refusing recovery: multiple compatible completed legacy operations are preserved at %s and %s", matchedPath, path)
		}
		// This copy is the recovery capability passed to the scoped storage CAS;
		// never fill fields into or rewrite the historical receipt on disk.
		copyJournal := *journal
		copyJournal.Source = journal.Source
		copyJournal.Target = journal.Target
		if copyJournal.Source.StorageTool == "" {
			copyJournal.Source.StorageTool = copyJournal.Source.Tool
		}
		if copyJournal.Target.StorageTool == "" {
			copyJournal.Target.StorageTool = copyJournal.Target.Tool
		}
		matched, matchedPath = &copyJournal, path
	}
	return matched, matchedPath, nil
}

// committedNativeJournalForAcknowledgement finds an exact native target that
// was already written by the scoped storage CAS, but whose journal completion
// write failed. It deliberately returns only version-3 same-harness journals:
// old nonterminal formats are uncertain evidence and are never adopted.
func committedNativeJournalForAcknowledgement(id string, inst *Instance) (*switchJournal, string, error) {
	root, err := runtimeDataPath("harness-switch")
	if err != nil {
		return nil, "", err
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	prefix := switchOperationID(id) + "-"
	var matched *switchJournal
	var matchedPath string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		journal, loadErr := loadSwitchJournal(path)
		if loadErr != nil {
			return nil, "", loadErr
		}
		if journal == nil || journal.Version < switchJournalVersion || journal.State != switchCommitted ||
			normalizedJournalHarness(journal.Source.Tool) != normalizedJournalHarness(journal.Target.Tool) ||
			!targetIdentityMatches(journal.Target, inst) || !instanceSnapshotMatchesNativeTarget(inst, journal.Target) {
			continue
		}
		if matched != nil {
			return nil, "", fmt.Errorf("refusing storage acknowledgement: multiple committed native journals match target identity at %s and %s", matchedPath, path)
		}
		matched, matchedPath = journal, path
	}
	return matched, matchedPath, nil
}

// incompleteSwitchJournalPath finds a distinct versioned operation that has
// not reached a terminal state. Different request paths deliberately retain
// historical completed journals, but they must not permit concurrent recovery
// or a second uncertain start for the same session.
func incompleteSwitchJournalPath(id, exceptPath string) (string, error) {
	root, err := runtimeDataPath("harness-switch")
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	prefix := switchOperationID(id) + "-"
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		if path == exceptPath {
			continue
		}
		journal, loadErr := loadSwitchJournal(path)
		if loadErr != nil {
			return "", loadErr
		}
		if journal != nil && journal.State != switchCompleted && journal.State != switchFailed {
			return path, nil
		}
	}
	return "", nil
}

// laterSwitchJournalPath returns a journal of this session that was saved after
// than and shows the session has switched since, or "". A switch that failed,
// or that had not stopped or installed anything yet (switchJournalInert), moved
// nothing, so it doesn't count. Nor does a journal archived as superseded
// (archiveSwitchJournal): it keeps the time it was last saved, and after a
// clock stepped back, that can read later than the journal that superseded it.
func laterSwitchJournalPath(id, exceptPath string, than *switchJournal) (string, error) {
	root, err := runtimeDataPath("harness-switch")
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	prefix := switchOperationID(id) + "-"
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if strings.Contains(entry.Name(), ".superseded-") {
			continue // <request>.superseded-<time>.json: history, see above
		}
		path := filepath.Join(root, entry.Name())
		if path == exceptPath {
			continue
		}
		journal, loadErr := loadSwitchJournal(path)
		if loadErr != nil {
			return "", loadErr
		}
		if journal == nil || journal.State == switchFailed || switchJournalInert(journal) || !journal.UpdatedAt.After(than.UpdatedAt) {
			continue
		}
		return path, nil
	}
	return "", nil
}

// switchSourceChangedSince reports whether the session went back to the source
// transcript a completed journal copied. A switch away from a source leaves it
// as it was: from then on the session writes the copy at the destination. So a
// source that no longer holds the bytes it copied, or that moved, means the
// session came back to it, which save times can miss: a clock that steps back,
// as a VM's or WSL's can after sleep, stamps the switch back earlier than the
// switch it undid.
//
// A journal that recorded no source, such as a fresh session's, can't tell, so
// only the save times decide for it, as before. A source that is gone is looked
// for in the account it was copied from (switchSourceMoved). Any other read
// error is returned, since whether the session came back can't be told: the
// journal must then neither stand in nor be retired.
func switchSourceChangedSince(j *switchJournal, inst *Instance) (bool, error) {
	if j.SourcePath == "" || j.SourceSHA256 == "" {
		return false, nil
	}
	got, err := sha256File(j.SourcePath)
	if absentPathErr(err) {
		return switchSourceMoved(j, inst)
	}
	if err != nil {
		return false, err
	}
	return got != j.SourceSHA256, nil
}

// switchSourceMoved reports whether the source a completed journal copied,
// gone from where the journal recorded it, is now elsewhere in the account it
// was copied from. From the switch on, the session runs on the copy, so only a
// session that came back can have moved its source, as Claude moves a
// transcript when a session enters or leaves a worktree. The journal is then
// history, and the new switch takes the source from where it is, or says why it
// can't. A source found nowhere was deleted, and the session almost certainly
// no longer runs on it. Its journal still stands in: a new switch would find no
// source, so the journal is the only repair left. An error means the account
// can't be searched, so whether the source moved is unknown.
func switchSourceMoved(j *switchJournal, inst *Instance) (bool, error) {
	name := filepath.Base(j.SourcePath)
	if IsCodexCompatible(j.Source.Tool) {
		// A rollout is <home>/sessions/<yyyy>/<mm>/<dd>/rollout-<time>-<id>.jsonl,
		// and a Codex switch looks for it by its ID in every day folder of its
		// home (exactCodexRolloutMatches). So another or renamed rollout with
		// the session's ID counts as moved. A journal that recorded no ID is
		// looked for by the name it recorded.
		sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(j.SourcePath))))
		rollout := func(file string) (bool, error) {
			if j.Source.CodexID == "" {
				return file == name, nil
			}
			return filepath.Match("rollout-*-"+j.Source.CodexID+".jsonl", file)
		}
		found, err := fileInDayFolders(sessions, 3, rollout)
		if os.IsNotExist(err) {
			return false, nil // no sessions folder at all
		}
		return found, err
	}
	// A transcript is <config dir>/projects/<project>/<name>. Like the last step
	// of locateExactClaudeSource, look in every real project folder, but not
	// under a multi-repo session's display path, where a copy is a stale
	// neighbour that a switch never takes.
	found, _, _, err := scanProjectsForExactTranscript(filepath.Dir(filepath.Dir(j.SourcePath)), name)
	if err != nil {
		return false, err
	}
	stale := displayProjectKeysToExclude(inst)
	for _, path := range found {
		if !stale[filepath.Base(filepath.Dir(path))] {
			return true, nil
		}
	}
	return false, nil
}

// fileInDayFolders reports whether match accepts the name of a file depth
// folders below dir: for a depth of 3, in the day folders of a Codex home's
// sessions folder. The folders are listed, not globbed, so no part of their
// path is read as a pattern, and a folder that can't be read is an error, not
// "not there". A folder below dir that is gone by the time it is read, or is a
// file, is skipped.
func fileInDayFolders(dir string, depth int, match func(name string) (bool, error)) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if depth == 0 {
			if found, err := match(entry.Name()); err != nil || found {
				return found, err
			}
			continue
		}
		found, err := fileInDayFolders(filepath.Join(dir, entry.Name()), depth-1, match)
		if absentPathErr(err) {
			continue
		}
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// unreadableSwitchSource refuses a switch whose completed journal recorded a
// source that can't be read, or that is gone from an account that can't be
// searched. Nothing is stopped or moved, and the journal stays as it is, for a
// retry once the source can be read.
func unreadableSwitchSource(journalPath string, err error) error {
	return fmt.Errorf("refusing switch: can't tell whether the session went back to the source of the completed switch at %s; nothing was stopped and that journal is kept: %w", journalPath, err)
}

// switchJournalInert reports whether an unfinished journal proves that its
// switch neither stopped its source nor installed anything. Only a native
// Claude switch of a session with a Claude ID is trusted to: it saves "staged"
// before it stops the source (stopNativeClaudeSource), and installs after that,
// so at "prepared" it has done neither. Every other unfinished journal keeps
// blocking. Some may have stopped their source: "staged" and later, and a fresh
// Codex session, which is stopped from "prepared".
//
// A journal known to be saved by another build is not trusted. (One that an
// older build of this fork saved again looks like ours.) Upstream's shared-store
// switch (v1.16.29 and later) stops a Claude session from "prepared", with the
// same journal version, and both builds can share one data folder. Tighten this
// before merging that switch; until then it fails
// TestSwitchLeftover_ClaudeSavesStagedBeforeItStopsTheSource.
func switchJournalInert(j *switchJournal) bool {
	return j != nil && !j.SavedByOtherBuild && j.Version == switchJournalVersion && j.State == switchPrepared &&
		j.Source.ClaudeID != "" && IsClaudeCompatible(j.Source.Tool) && IsClaudeCompatible(j.Target.Tool) &&
		j.Destination == "" && !j.DestinationReady && !j.TargetObserved
}

// blockingSwitchJournalPath returns this session's first unfinished journal
// that must block a new switch, or "". It closes and archives inert ones on the
// way: until 2026-12-01 a refused preflight left its journal at "prepared",
// which blocked every later switch of that session. The caller holds the
// session's source lock (ExecuteHarnessSwitch), so no journal found here
// belongs to a switch that is still running.
func blockingSwitchJournalPath(id, exceptPath string) (string, error) {
	for {
		path, err := incompleteSwitchJournalPath(id, exceptPath)
		if err != nil || path == "" {
			return "", err
		}
		journal, err := loadSwitchJournal(path)
		if err != nil {
			return "", err
		}
		if !switchJournalInert(journal) {
			return path, nil
		}
		journal.State = switchFailed
		journal.Failure = fmt.Sprintf("superseded by a new switch request; last saved %s as %q, so this switch had not stopped its source or installed anything",
			journal.UpdatedAt.UTC().Format(time.RFC3339), switchPrepared)
		if err := writeSwitchJournal(path, journal); err != nil {
			return "", fmt.Errorf("close superseded switch journal: %w", err)
		}
		if _, err := archiveFailedSwitchJournal(path, journal); err != nil {
			return "", err
		}
	}
}

// archiveFailedSwitchJournal renames a terminal failed journal out of the
// active request path so the same request generation can start a genuinely
// fresh attempt. The failure is preserved on disk as history (never deleted)
// instead of blocking every subsequent retry forever.
func archiveFailedSwitchJournal(path string, journal *switchJournal) (string, error) {
	return archiveSwitchJournal(path, journal, "failed")
}

// archiveSwitchJournal renames a journal out of its request path as history,
// named for what it was ("failed" or "superseded") and when it was last saved.
// It is never rewritten or deleted.
func archiveSwitchJournal(path string, journal *switchJournal, kind string) (string, error) {
	if journal == nil {
		return "", nil
	}
	stamp := journal.UpdatedAt
	if stamp.IsZero() {
		stamp = time.Now()
	}
	base := strings.TrimSuffix(path, ".json")
	for n := 0; ; n++ {
		suffix := stamp.UTC().Format("20060102-150405")
		if n > 0 {
			suffix = fmt.Sprintf("%s-%d", suffix, n)
		}
		archived := base + "." + kind + "-" + suffix + ".json"
		if _, statErr := os.Lstat(archived); statErr == nil {
			continue
		} else if !os.IsNotExist(statErr) {
			return "", statErr
		}
		if err := os.Rename(path, archived); err != nil {
			if os.IsNotExist(err) {
				// Already archived or removed by a racing recovery; nothing left
				// to preserve, and the caller can safely start a fresh journal.
				return "", nil
			}
			return "", fmt.Errorf("archive %s switch journal: %w", kind, err)
		}
		fsyncDir(filepath.Dir(archived))
		return archived, nil
	}
}

// staleSwitchInstallLockAge bounds how long an orphaned *.switch-install.lock
// file (left beside a destination transcript by a prior attempt) is kept
// around before a fresh attempt sweeps it. flock releases automatically when
// the process holding it exits, so a lock file surviving past its own process
// is inert clutter, not a live hold; this is housekeeping, not a hang fix.
const staleSwitchInstallLockAge = time.Hour

// cleanupStaleSwitchInstallLocks removes stale *.switch-install.lock files
// from dir before a new install attempt, so failed installs do not leave
// permanent litter beside the destination transcript.
func cleanupStaleSwitchInstallLocks(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-staleSwitchInstallLockAge)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".switch-install.lock") {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}

func switchStageRoot(id string) (string, error) {
	root, err := runtimeDataPath("harness-switch-staging")
	if err != nil {
		return "", err
	}
	return filepath.Join(root, switchOperationID(id)), nil
}

func loadSwitchJournal(path string) (*switchJournal, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var j switchJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("read switch journal: %w", err)
	}
	var saved struct {
		Source map[string]json.RawMessage `json:"source"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		return nil, fmt.Errorf("read switch journal: %w", err)
	}
	if _, ours := saved.Source["codex_detected_at"]; !ours {
		j.SavedByOtherBuild = true
	}
	return &j, nil
}
func writeSwitchJournal(path string, j *switchJournal) error {
	if j == nil {
		return fmt.Errorf("nil switch journal")
	}
	j.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".switch-journal-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := fsyncFile(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	fsyncDir(filepath.Dir(path))
	return nil
}

// switchRequestGeneration is the durable recovery binding. It excludes only
// ephemeral status, so a waiting -> idle refresh cannot poison a prepared
// retry. The exact native IDs, account, cwd, title, group, command, and launch
// incarnation are immutable and a real external edit cannot be replayed. The
// JSON payload is canonical rather than fmt's Go-value
// rendering: time zones, locations, and stripped monotonic readings therefore
// hash identically after a JSON disk round-trip.
func switchRequestGeneration(source switchIdentity, target SwitchPreviewTarget, noStart bool) string {
	harness := canonicalSwitchHarness(target.Harness)
	if harness == "" {
		harness = canonicalSwitchHarness(source.Tool)
	}
	if harness == "" {
		harness = strings.ToLower(strings.TrimSpace(target.Harness))
	}
	payload := struct {
		Version       int    `json:"version"`
		InstanceID    string `json:"instance_id"`
		Tool          string `json:"tool"`
		StorageTool   string `json:"storage_tool"`
		SessionID     string `json:"session_id"`
		ClaudeID      string `json:"claude_session_id"`
		CodexID       string `json:"codex_session_id"`
		Account       string `json:"account"`
		ProjectPath   string `json:"project_path"`
		WorkingDir    string `json:"working_dir"`
		Title         string `json:"title"`
		GroupPath     string `json:"group_path"`
		Command       string `json:"command"`
		LaunchAtUTC   string `json:"launch_at_utc"`
		TargetHarness string `json:"target_harness"`
		TargetAccount string `json:"target_account"`
		NoStart       bool   `json:"no_start"`
	}{
		Version: 3, InstanceID: source.InstanceID, Tool: canonicalSwitchHarness(source.Tool), StorageTool: source.StorageTool, SessionID: source.SessionID,
		ClaudeID: source.ClaudeID, CodexID: source.CodexID, Account: strings.TrimSpace(source.Account),
		ProjectPath: canonicalSwitchPath(source.ProjectPath), WorkingDir: canonicalSwitchPath(source.WorkingDir),
		Title: source.Title, GroupPath: source.GroupPath, Command: source.Command,
		LaunchAtUTC: source.LastStartedAt.UTC().Format(time.RFC3339Nano), TargetHarness: harness,
		TargetAccount: strings.TrimSpace(target.Account), NoStart: noStart,
	}
	if payload.Tool == "" {
		payload.Tool = strings.ToLower(strings.TrimSpace(source.Tool))
	}
	data, _ := json.Marshal(payload) // This fixed struct cannot fail to marshal.
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func normalizedJournalHarness(harness string) string {
	if normalized := canonicalSwitchHarness(harness); normalized != "" {
		return normalized
	}
	return strings.ToLower(strings.TrimSpace(harness))
}

func targetIdentityMatches(j switchIdentity, inst *Instance) bool {
	if inst == nil {
		return false
	}
	current := identityForInstance(inst)
	return j.InstanceID == current.InstanceID && normalizedJournalHarness(j.Tool) == current.Tool && (j.StorageTool == "" || j.StorageTool == current.StorageTool) && j.Account == current.Account &&
		j.ProjectPath == current.ProjectPath && (j.WorkingDir == "" || j.WorkingDir == current.WorkingDir) &&
		j.Title == current.Title && j.GroupPath == current.GroupPath && j.Command == current.Command &&
		j.SessionID == current.SessionID
}

// instanceSnapshotMatchesNativeTarget distinguishes an in-memory lifecycle
// target (whose last loaded row is still the source) from a target actually
// observed after the storage CAS. ConfirmNativeHarnessSwitchTarget performs the
// authoritative database check again before the journal is acknowledged.
func instanceSnapshotMatchesNativeTarget(inst *Instance, target switchIdentity) bool {
	if inst == nil || inst.storageSnapshot == nil || inst.storageSnapshot.stored == nil {
		return false
	}
	stored := inst.storageSnapshot.stored
	if stored.ID != target.InstanceID || stored.Tool != target.StorageTool || stored.Account != target.Account || stored.ProjectPath != target.ProjectPath || stored.Command != target.Command {
		return false
	}
	var ids struct {
		ClaudeSessionID string `json:"claude_session_id"`
		CodexSessionID  string `json:"codex_session_id"`
	}
	if err := json.Unmarshal(stored.ToolData, &ids); err != nil {
		return false
	}
	return ids.ClaudeSessionID == target.ClaudeID && ids.CodexSessionID == target.CodexID
}

// sourceRecoveryIdentityMatches is intentionally narrower than the TUI modal
// guard. Durable recovery accepts only ephemeral status churn, never a changed
// native ID, account, cwd, title, group, command, or launch incarnation.
func sourceRecoveryIdentityMatches(j switchIdentity, inst *Instance) bool {
	if inst == nil {
		return false
	}
	current := identityForInstance(inst)
	return j.InstanceID == current.InstanceID && normalizedJournalHarness(j.Tool) == current.Tool && (j.StorageTool == "" || j.StorageTool == current.StorageTool) && j.SessionID == current.SessionID &&
		j.ClaudeID == current.ClaudeID && j.CodexID == current.CodexID && j.Account == current.Account &&
		j.ProjectPath == current.ProjectPath && (j.WorkingDir == "" || j.WorkingDir == current.WorkingDir) &&
		j.Title == current.Title && j.GroupPath == current.GroupPath && j.Command == current.Command &&
		j.LastStartedAt.Equal(current.LastStartedAt)
}

// SwitchModalIdentity is a UI-only stale-confirmation guard. Unlike durable
// recovery, it rejects any identity or lifecycle change made while a modal was
// open. Its fields must not be added to switchRequestGeneration.
//
// Status is excluded on purpose: the background status poller rewrites a live
// session's Status on its own schedule, so comparing it made a confirmed
// switch fail with "session changed while switch was pending" whenever a tick
// landed in the window. sourceRecoveryIdentityMatches excludes it too.
type SwitchModalIdentity struct {
	identity switchIdentity
}

func CaptureSwitchModalIdentity(inst *Instance) SwitchModalIdentity {
	return SwitchModalIdentity{identity: identityForInstance(inst)}
}

func (captured SwitchModalIdentity) Matches(inst *Instance) bool {
	current := identityForInstance(inst)
	return captured.identity.InstanceID == current.InstanceID && captured.identity.Tool == current.Tool &&
		captured.identity.Account == current.Account && captured.identity.ProjectPath == current.ProjectPath &&
		captured.identity.WorkingDir == current.WorkingDir && captured.identity.Title == current.Title &&
		captured.identity.GroupPath == current.GroupPath && captured.identity.Command == current.Command &&
		captured.identity.ClaudeID == current.ClaudeID &&
		captured.identity.CodexID == current.CodexID && captured.identity.LastStartedAt.Equal(current.LastStartedAt)
}

func journalMatchesRequest(j *switchJournal, inst *Instance, preview *SwitchPreview, options ...HarnessSwitchOptions) bool {
	if j == nil || inst == nil || preview == nil || j.Version < 1 || j.RequestGeneration == "" {
		return false
	}
	noStart := false
	if len(options) > 0 {
		noStart = options[0].NoStart
	}
	target := SwitchPreviewTarget{Harness: preview.TargetHarness, Account: preview.TargetAccount}
	targetHarness := normalizedJournalHarness(target.Harness)
	if normalizedJournalHarness(j.Target.Tool) != targetHarness || j.Target.Account != strings.TrimSpace(target.Account) || j.NoStart != noStart {
		return false
	}
	if j.State == switchCompleted {
		// The lifecycle can finish before the scoped registry CAS. Accept either
		// the immutable target (already persisted) or exact source (CAS retry),
		// so repair never repeats stop/start/prompt work. DestinationReady is
		// never inferred from Start.
		return ((!j.NoStart && targetIdentityMatches(j.Target, inst)) || sourceRecoveryIdentityMatches(j.Source, inst)) && journalGenerationMatches(j, target, noStart)
	}
	return sourceRecoveryIdentityMatches(j.Source, inst) && journalGenerationMatches(j, target, noStart)
}

func journalGenerationMatches(j *switchJournal, target SwitchPreviewTarget, noStart bool) bool {
	if j.Version < switchJournalVersion {
		// Earlier versions used a different request payload (version 1 also used
		// fmt's representation of time.Time). Preserve their evidence and recover
		// only after the durable field comparison above; recomputing a newer
		// digest would reject an otherwise exact retry.
		return true
	}
	return j.RequestGeneration != "" && j.RequestGeneration == switchRequestGeneration(j.Source, target, noStart)
}

func journalRequestMismatchReason(j *switchJournal, inst *Instance, preview *SwitchPreview, options ...HarnessSwitchOptions) string {
	if j == nil || inst == nil || preview == nil {
		return "journal or session is incomplete"
	}
	if !sourceRecoveryIdentityMatches(j.Source, inst) {
		return "source immutable identity changed; journal is preserved and will not be replayed"
	}
	noStart := false
	if len(options) > 0 {
		noStart = options[0].NoStart
	}
	if j.NoStart != noStart {
		return "restart mode differs from the prepared operation; retry with the original --no-start setting or recover the preserved journal"
	}
	targetHarness := normalizedJournalHarness(preview.TargetHarness)
	if normalizedJournalHarness(j.Target.Tool) != targetHarness || j.Target.Account != strings.TrimSpace(preview.TargetAccount) {
		return "target harness/account differs from the prepared operation; journal is preserved and will not be replayed"
	}
	if j.Version >= switchJournalVersion && !journalGenerationMatches(j, SwitchPreviewTarget{Harness: preview.TargetHarness, Account: preview.TargetAccount}, noStart) {
		return "journal request binding is missing or corrupt; journal is preserved and will not be replayed"
	}
	return "journal identity does not match this request; journal is preserved and will not be replayed"
}

func resultFromCommittedJournal(preview *SwitchPreview, j *switchJournal, journalPath string, storageAlreadyCommitted bool) *HarnessSwitchResult {
	result := resultFromCompletedJournal(preview, j)
	result.nativeJournalPath = journalPath
	result.nativeStorageAcknowledgement = storageAlreadyCommitted
	if storageAlreadyCommitted {
		// Storage already holds this exact target: the commit only confirms it.
		result.transcriptProof = proofAck
	}
	return result
}

func resultFromCompletedJournal(preview *SwitchPreview, j *switchJournal) *HarnessSwitchResult {
	conversation := "switch recovered from completed journal"
	fresh := IsCodexCompatible(j.Source.Tool) && IsCodexCompatible(j.Target.Tool) && j.Source.CodexID == "" && j.SourcePath == ""
	if fresh {
		conversation = "fresh session, nothing migrated"
	}
	if !j.DestinationReady {
		conversation += "; native destination readiness remains pending"
	}
	return nativeHarnessSwitchResult(&HarnessSwitchResult{Preview: preview, OldTool: j.Source.Tool, NewTool: j.Target.Tool, OldAccount: j.Source.Account, NewAccount: j.Target.Account, FreshSession: fresh, Continuity: map[bool]string{true: "native", false: "transferred"}[IsClaudeCompatible(j.Target.Tool) || IsCodexCompatible(j.Source.Tool) && IsCodexCompatible(j.Target.Tool)], Conversation: conversation, SourceArtifactSHA256: j.SourceSHA256, DestinationPath: j.Destination, DestinationReady: j.DestinationReady, Committed: true, LossDisclosure: append([]string(nil), preview.Fidelity.Exclusions...)}, j.Source, j.Target)
}

// sha256File hashes a file as it reads it, so a large transcript is never held
// in memory whole.
func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
