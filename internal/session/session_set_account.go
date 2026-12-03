package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// `agent-deck session set <id> account <name>` (WO-DECK-RESUME-STALE-01, item 5).
//
// A Claude or Codex session's account names the config dir (or CODEX_HOME)
// its conversation is resumed from. Writing the field alone, as SetField does,
// moves the session away from its conversation, and the copy the old command
// made afterwards keyed the project by the WSL spelling, wrote through the
// -mnt-d- symlink entry or into a dir claude.exe never reads, and only warned
// when it failed. SetAccount replaces that. It changes only the record when
// that provably loses nothing, and otherwise runs the real switch, which moves
// a stopped session's conversation and refuses a running one.

// SessionSetAccountTrigger is the trigger the receipts of
// `agent-deck session set <id> account <name>` carry.
const SessionSetAccountTrigger = "session-set"

// AccountNamesConversation reports whether a tool's account decides where its
// conversation is resumed from: Claude- and Codex-compatible tools. Their
// account changes go through SetAccount, and a full save refuses one made any
// other way (the same test, savedAccountChange). For every other tool the
// account is a plain field (SetField).
//
//	func AccountNamesConversation(tool string) bool
func AccountNamesConversation(tool string) bool { return accountNamesConversation(tool) }

// SetAccountOptions configures SetAccount.
type SetAccountOptions struct {
	// Storage commits the change. It is required: no caller-side save follows.
	Storage *Storage
	// ArchiveDestination lets the real switch archive a copy in the target
	// account that is newer than the source's, or diverges from it, instead
	// of refusing (HarnessSwitchOptions.ArchiveDestination). No resume reads
	// an archived copy, so SetAccount refuses it unless the recorded copy
	// holds every turn of the target's (setAccountArchiveRisk), and the switch
	// checks that again when it archives (HarnessSwitchOptions.ArchiveOnlyIfHeld).
	ArchiveDestination bool
}

// SetAccountResult says what SetAccount did.
type SetAccountResult struct {
	OldAccount string
	NewAccount string
	// NoOp: the session already had the account. Nothing ran, and no receipt
	// was written.
	NoOp bool
	// RecordOnly: only the record changed, and nothing was copied. Proof says
	// why nothing was lost.
	RecordOnly bool
	// Proof is the record-only proof (same_config_dir, blank_record,
	// verified_superset), or the one the switch committed with (installed,
	// fresh, ...).
	Proof               string
	AccountCommitted    bool
	TranscriptInstalled bool
	// Destination is the conversation file the new account resumes: the copy
	// the switch installed, or the copy a record-only change now records. It
	// is empty when there is none, or when the recorded path was kept.
	Destination string
	// DestinationArchived is where the switch moved a copy it replaced in
	// the target account.
	DestinationArchived string
	AttemptID           string
	OperationID         string
	Conversation        string
	Warnings            []string
}

// setAccountAcquireSourceLock takes the switch source lock for SetAccount;
// tests replace it to see when SetAccount starts to wait for the lock.
var setAccountAcquireSourceLock = AcquireSwitchSourceLock

// SetAccount gives inst, a Claude- or Codex-compatible session, the named
// account ("" is the inherited default).
//
//   - The account it already has: nothing runs (NoOp).
//   - Otherwise, under the switch source lock, it decides whether moving the
//     record alone loses nothing:
//     -- blank_record: a Claude record with no account, whose config dir
//     depends on the reading process, gets the account it already runs
//     under. No other account may hold its exact transcript, and Claude's
//     hook and a running pane must not show it writes elsewhere.
//     -- same_config_dir: both accounts resolve to the same config dir.
//     -- verified_superset (Claude): the target account's copy holds the
//     recorded account's copy, where the session resumes it: every byte of
//     it, or, when their bytes differ, its last conversation record by uuid
//     (the rule superset selection installs by). A running session must be
//     shown to run on the target.
//     It then commits the record through the scoped compare-and-swap, still
//     under the lock, and writes a receipt.
//   - Otherwise it runs ExecuteHarnessSwitch with RequireStopped and NoStart:
//     a stopped session's conversation is copied, then the account moves; a
//     running one is refused with ErrSwitchSourceRunning. The executor
//     writes the receipt.
//
// An error means the account did not move: the result is nil, and the error
// carries the receipt (SwitchAttemptID) and, when the switch ran, its
// progress (HarnessSwitchProgressFor). A switch that fails after installing
// the conversation in the target account leaves that copy there (progress
// TranscriptInstalled): the install only adds to or archives the target's
// copy, and the record still names the old account. A result means storage
// holds the new account (or already did: NoOp, checked against storage under
// the lock). Anything that fails after that commit, such as writing the
// receipt, is one of its Warnings.
//
//	func SetAccount(cfg *UserConfig, inst *Instance, account string, opts SetAccountOptions) (*SetAccountResult, error)
func SetAccount(cfg *UserConfig, inst *Instance, account string, opts SetAccountOptions) (*SetAccountResult, error) {
	if inst == nil {
		return nil, fmt.Errorf("set account: session is nil")
	}
	if !accountNamesConversation(inst.Tool) {
		return nil, fmt.Errorf("set account of session %s: a %s session's account names no conversation; set it as any other field", inst.ID, inst.Tool)
	}
	if opts.Storage == nil {
		return nil, fmt.Errorf("set account of session %s: storage is required", inst.ID)
	}
	account = strings.TrimSpace(account)
	oldAccount := inst.Account
	if account == strings.TrimSpace(oldAccount) {
		// Another process may have moved the record since inst was loaded:
		// the request is a no-op only while storage still holds the account.
		lock, err := setAccountAcquireSourceLock(inst.ID)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSwitchBusy, err)
		}
		defer lock.Release()
		if err := inst.checkStoredRecordUnchanged(); err != nil {
			return nil, err
		}
		return &SetAccountResult{OldAccount: oldAccount, NewAccount: oldAccount, NoOp: true}, nil
	}
	target := SwitchPreviewTarget{Harness: inst.Tool, Account: account}
	// Made before anything can change the record: it names the old account.
	attempt := NewSwitchAttempt(inst, target, SessionSetAccountTrigger)
	if cfg == nil {
		return nil, attempt.Finish("failed", "preflight", fmt.Errorf("the account configuration is unavailable"))
	}
	lock, err := setAccountAcquireSourceLock(inst.ID)
	if err != nil {
		return nil, attempt.Finish("failed", "preflight", fmt.Errorf("%w: %v", ErrSwitchBusy, err))
	}
	decision, err := decideSetAccount(cfg, inst, target)
	if err != nil {
		lock.Release()
		return nil, attempt.Finish("failed", "preflight", err)
	}
	if !decision.proof.IsZero() {
		return commitSetAccountRecordOnly(inst, account, decision, opts.Storage, lock, attempt)
	}
	// A Codex rollout is left to the install, which archives none under
	// ArchiveOnlyIfHeld: a target home without one takes the plain install.
	if opts.ArchiveDestination && IsClaudeCompatible(inst.Tool) {
		if risk, divergent := setAccountArchiveRisk(cfg, inst, target); risk != "" {
			lock.Release()
			err := fmt.Errorf("refusing --archive-destination for session %s: %s, and no resume reads an archived copy; %s. Nothing was changed",
				inst.ID, risk, setAccountStartOnce(inst))
			if divergent {
				err = fmt.Errorf("%w: %v", ErrSwitchDestinationDivergent, err)
			}
			return nil, attempt.Finish("failed", "preflight", err)
		}
	}
	// The executor takes the source lock itself (it is not reentrant), and
	// checks everything again under it.
	lock.Release()
	result, err := ExecuteHarnessSwitch(cfg, inst, HarnessSwitchOptions{
		Target:             target,
		NoStart:            true,
		Storage:            opts.Storage,
		Trigger:            SessionSetAccountTrigger,
		RequireStopped:     true,
		ArchiveDestination: opts.ArchiveDestination,
		ArchiveOnlyIfHeld:  true,
	})
	if result == nil || !result.Committed || !result.AccountCommitted {
		if err == nil {
			err = fmt.Errorf("the switch of session %s did not commit account %q", inst.ID, account)
		}
		err = setAccountRefusalGuidance(cfg, inst, target, err)
		if decision.why != "" {
			err = fmt.Errorf("%w (record-only was not possible: %s)", err, decision.why)
		}
		return nil, err
	}
	out := &SetAccountResult{OldAccount: oldAccount, NewAccount: inst.Account, Proof: result.transcriptProof.String(),
		RecordOnly: result.RecordOnly, AccountCommitted: result.AccountCommitted, TranscriptInstalled: result.TranscriptInstalled,
		DestinationArchived: result.DestinationArchived, AttemptID: result.AttemptID, Conversation: result.Conversation,
		Warnings: append([]string(nil), result.Warnings...)}
	if result.TranscriptInstalled {
		out.Destination = result.DestinationPath
	}
	if result.Progress != nil {
		out.OperationID = result.Progress.OperationID
	}
	if err != nil {
		// It failed after storage took the new account, with the conversation
		// already in place: the journal acknowledgement or the receipt. The
		// move is done, so it is not reported as a failure.
		out.Warnings = append(out.Warnings, "the account moved, but: "+err.Error())
	}
	return out, nil
}

// setAccountDecision is what SetAccount does with a request, decided under
// the switch source lock.
type setAccountDecision struct {
	// proof is the record-only proof; the zero value runs the real switch.
	proof AccountChangeProof
	// transcriptPath is the Claude copy the record names after a record-only
	// change; "" keeps the recorded path.
	transcriptPath string
	// why says, when the real switch runs, why the record alone could not move.
	why string
}

// decideSetAccount decides, under the switch source lock, whether moving only
// inst's record to target loses nothing (a record-only proof), whether the
// request must be refused (an error), or whether the real switch must run.
func decideSetAccount(cfg *UserConfig, inst *Instance, target SwitchPreviewTarget) (setAccountDecision, error) {
	// Another process may have switched the session while this one waited.
	if err := inst.checkStoredRecordUnchanged(); err != nil {
		return setAccountDecision{}, err
	}
	preview := PreviewSwitch(cfg, inst, target)
	undecidedBlank := blankClaudeRecordUndecided(cfg, inst)
	if preview.Refusal != nil && !(undecidedBlank && preview.Refusal.Code == "blank-account") {
		return setAccountDecision{}, fmt.Errorf("switch refused [%s]: %s", preview.Refusal.Code, preview.Refusal.Message)
	}
	if preview.TargetAccount != "" && preview.TargetAccountStat != AccountStatusConfigured {
		return setAccountDecision{}, fmt.Errorf("target account %q is not configured; authentication is not verified by Agent Deck", preview.TargetAccount)
	}
	if undecidedBlank {
		// The switch can't move such a session: its source is refused as
		// blank (ErrClaudeSourceAccountBlank). Recording the account is the
		// documented way out.
		return blankRecordDecision(cfg, inst, preview)
	}
	if preview.TargetAccount == "" {
		return setAccountDecision{why: "the inherited default account is resolved by the switch"}, nil
	}
	claude := IsClaudeCompatible(inst.Tool)
	targetDir := cleanConfigDir(preview.TargetAccountDir)
	if sourceDir := recordedConfigDir(cfg, inst, claude); sourceDir != "" && targetDir != "" && sameConfigDir(sourceDir, targetDir) {
		return setAccountDecision{proof: ProofSameConfigDir}, nil
	}
	if !claude {
		return setAccountDecision{why: "a Codex conversation moves only through the switch, which resolves its conversation ID first"}, nil
	}
	dest, why := claudeTargetCopyHoldsSource(cfg, inst, preview)
	if dest == "" {
		return setAccountDecision{why: why}, nil
	}
	if nativeSwitchRunning(inst) {
		// The session must be shown to write the target's copy, or it may
		// still append to the source after this check (F2 R2).
		if ok, why := runsOnRepairTarget(&switchJournal{}, inst, preview, true); !ok {
			return setAccountDecision{why: why}, nil
		}
	}
	return setAccountDecision{proof: ProofVerifiedSuperset, transcriptPath: dest}, nil
}

// commitSetAccountRecordOnly commits a record-only decision under lock, which
// it releases, and writes the attempt's receipt after that.
func commitSetAccountRecordOnly(inst *Instance, account string, decision setAccountDecision, storage *Storage, lock *ConfigFileLock, attempt *SwitchAttempt) (*SetAccountResult, error) {
	oldAccount := inst.Account
	result, err := storage.CommitRecordOnlyAccountChange(inst, account, decision.proof, decision.transcriptPath)
	lock.Release()
	attempt.Reason = decision.proof.String()
	if err != nil {
		return nil, attempt.Finish("failed", "record_repair", err)
	}
	attempt.RecordOnly, attempt.AccountCommitted = true, result.AccountCommitted
	out := &SetAccountResult{OldAccount: oldAccount, NewAccount: inst.Account, RecordOnly: true, Proof: decision.proof.String(),
		AccountCommitted: result.AccountCommitted, Destination: decision.transcriptPath, AttemptID: attempt.ID,
		Conversation: result.Conversation}
	if err := attempt.Finish("success", "record_repair", nil); err != nil {
		// The record has changed; only its receipt is missing.
		out.Warnings = append(out.Warnings, "the account moved, but: "+err.Error())
	}
	return out, nil
}

// blankClaudeRecordUndecided reports whether inst is a Claude session whose
// record names no account, and whose config dir depends on the process that
// reads it: accounts are configured, and no [conductors.*] or [groups.*]
// config_dir decides it. locateExactClaudeSource refuses such a source.
func blankClaudeRecordUndecided(cfg *UserConfig, inst *Instance) bool {
	if !IsClaudeCompatible(inst.Tool) || strings.TrimSpace(inst.Account) != "" || len(ConfiguredClaudeAccountDirs(cfg)) == 0 {
		return false
	}
	_, level := GetClaudeConfigDirSourceForInstance(inst)
	return level != "group" && level != "conductor"
}

// blankRecordDecision decides a request to record an account for a Claude
// session whose record names none (blankClaudeRecordUndecided). Recording the
// account the session already runs under copies nothing (blank_record). That
// holds only while no other account holds its exact transcript, and neither
// Claude's hook nor a running pane shows that it writes somewhere else; a
// running session's pane must also show that it runs on the target's config
// dir. Anything else is refused: the record would name an account whose copy
// may be stale or missing, under a receipt that looks clean.
func blankRecordDecision(cfg *UserConfig, inst *Instance, preview *SwitchPreview) (setAccountDecision, error) {
	target := preview.TargetAccount
	targetDir := cleanConfigDir(preview.TargetAccountDir)
	if target == "" || targetDir == "" {
		return setAccountDecision{}, fmt.Errorf("account %q has no Claude config dir", target)
	}
	transcriptPath := ""
	if sid := strings.TrimSpace(inst.ClaudeSessionID); sid != "" {
		if err := validateExactSessionID(sid); err != nil {
			return setAccountDecision{}, fmt.Errorf("invalid Claude session ID: %w", err)
		}
		name := sid + ".jsonl"
		dirs := ConfiguredClaudeAccountDirs(cfg)
		accounts := make([]string, 0, len(dirs))
		for account := range dirs {
			accounts = append(accounts, account)
		}
		sort.Strings(accounts)
		targetProjects := realProjectsDir(targetDir)
		for _, account := range accounts {
			// Another name for the target's own home is still the target.
			if sameConfigDir(dirs[account], targetDir) {
				continue
			}
			// This is a proof that no other copy exists, so an account that
			// can't be searched refuses (exactTranscriptLocations, which only
			// feeds messages, skips it).
			projects, err := filepath.EvalSymlinks(filepath.Join(dirs[account], "projects"))
			if err != nil && !absentPathErr(err) {
				return setAccountDecision{}, fmt.Errorf("refusing to record account %s: account %s's projects could not be searched for the transcript (%v), so a copy there can't be ruled out. Nothing was changed", target, account, err)
			}
			if err != nil {
				continue
			}
			// Projects that are the target's own, through a symlink.
			if projects = filepath.Clean(projects); projects == targetProjects {
				continue
			}
			found, _, skipped, err := scanProjectsForExactTranscript(projects, name)
			if err != nil {
				return setAccountDecision{}, fmt.Errorf("refusing to record account %s: account %s's projects could not be searched for the transcript (%v), so a copy there can't be ruled out. Nothing was changed", target, account, err)
			}
			// Claude writes through a symlinked project dir; the scan does not.
			if len(skipped) > 0 {
				return setAccountDecision{}, fmt.Errorf("refusing to record account %s: account %s may hold the transcript behind a symlinked project dir (%s), which this check does not follow, so a copy there can't be ruled out. Nothing was changed",
					target, account, strings.Join(skipped, "; "))
			}
			if len(found) > 0 {
				return setAccountDecision{}, fmt.Errorf("%w; refusing to record account %s: another account holds its exact transcript, so the record could name a stale or empty copy. Nothing was changed",
					blankClaudeAccountError(inst), target)
			}
		}
		if path, ok := hookTranscriptOutside(inst, targetDir); ok {
			return setAccountDecision{}, fmt.Errorf("%w: Claude's hook says this session writes %s, outside account %s's config dir %s; refusing to record that account. Nothing was changed",
				ErrRecordAccountMismatch, path, target, targetDir)
		}
		matches, _, _, err := scanProjectsForExactTranscript(filepath.Join(targetDir, "projects"), name)
		if err == nil && len(matches) == 1 {
			transcriptPath = matches[0]
		}
	}
	if nativeSwitchRunning(inst) {
		// The checks above only rule other copies out. The pane is the one
		// positive evidence of where a running session writes, as for a
		// verified superset (runsOnRepairTarget).
		paneDir, ok := nativeSwitchPaneConfigDir(inst)
		if !ok {
			return setAccountDecision{}, fmt.Errorf("%w: session %s runs and its pane does not show which config dir it runs on, so it can't be shown to write under account %s; stop it and run this again. Nothing was changed",
				ErrSwitchSourceRunning, inst.ID, target)
		}
		paneDir = cleanConfigDir(paneDir)
		if !sameConfigDir(paneDir, targetDir) && !sameConfigDir(filepath.Join(paneDir, "projects"), filepath.Join(targetDir, "projects")) {
			return setAccountDecision{}, fmt.Errorf("session %s runs on config dir %s (its pane's CLAUDE_CONFIG_DIR), not on account %s's %s; record the account it runs under. Nothing was changed",
				inst.ID, paneDir, target, targetDir)
		}
	}
	return setAccountDecision{proof: ProofBlankRecord, transcriptPath: transcriptPath}, nil
}

// hookTranscriptOutside returns the transcript Claude's hook last recorded for
// inst when it is a real <ClaudeSessionID>.jsonl whose projects dir, through
// symlinks, is not configDir's. Like claudeTranscriptElsewhere, a path it
// can't read positively (unset, relative, another spelling, gone) is no
// evidence; unlike it, any other dir counts, a configured account or not.
func hookTranscriptOutside(inst *Instance, configDir string) (string, bool) {
	sid, path := strings.TrimSpace(inst.ClaudeSessionID), strings.TrimSpace(inst.ClaudeTranscriptPath)
	if path == "" || !filepath.IsAbs(path) || validateExactSessionID(sid) != nil {
		return "", false
	}
	path = filepath.Clean(path)
	if filepath.Base(path) != sid+".jsonl" || !regularNonSymlinkFile(path) {
		return "", false
	}
	written, err := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(path)))
	if err != nil {
		return "", false
	}
	if filepath.Clean(written) == realProjectsDir(configDir) {
		return "", false
	}
	return path, true
}

// recordedConfigDir is the config dir (Claude) or CODEX_HOME (Codex) inst's
// record resolves to, or "" when the record alone does not decide it.
func recordedConfigDir(cfg *UserConfig, inst *Instance, claude bool) string {
	account := strings.TrimSpace(inst.Account)
	switch {
	case claude && account != "":
		return cleanConfigDir(cfg.GetProfileClaudeConfigDir(account))
	case claude:
		// A blank record decided by its group or conductor.
		return cleanConfigDir(GetClaudeConfigDirForInstance(inst))
	case account != "":
		return cleanConfigDir(cfg.GetProfileCodexConfigDir(account))
	}
	return ""
}

// claudeTargetCopyHoldsSource returns the target account's copy of inst's
// conversation when moving only the record to it loses nothing
// (verified_superset). That copy must be where a restarted session resumes it,
// reached through real directories, and hold the copy the record names now:
// the same bytes, that copy as a strict prefix, or, when the bytes differ,
// its last conversation record by uuid (claudeCopyHoldsLastRecord). A record
// whose account holds no copy has nothing to lose. When Claude's hook
// says the session writes under another account than the record's, that must
// be the target, and the hook's file this copy. Otherwise it returns "" and
// why.
func claudeTargetCopyHoldsSource(cfg *UserConfig, inst *Instance, preview *SwitchPreview) (string, string) {
	if strings.TrimSpace(inst.ClaudeSessionID) == "" {
		return "", "the record names no conversation"
	}
	targetDir := claudeRepairTargetDir(inst, preview)
	if targetDir == "" {
		return "", "the target account has no Claude config dir"
	}
	var dest string
	source, err := locateExactClaudeSource(inst)
	switch {
	case err == nil:
		// Where the switch would install its copy.
		dest = filepath.Join(targetDir, "projects", filepath.Base(filepath.Dir(source)), filepath.Base(source))
	case errors.Is(err, errNoExactContextArtifact):
		source = ""
		if dest = claudeResumableCopy(inst, targetDir); dest == "" {
			return "", "neither the recorded account nor the target account holds the conversation where the session resumes"
		}
	default:
		return "", err.Error()
	}
	if err := claudeSourceResumesHere(inst, dest); err != nil {
		return "", err.Error()
	}
	if err := ensureNoSymlinkPath(dest); err != nil {
		return "", "the target account's copy is not reached through real directories: " + err.Error()
	}
	if !regularNonSymlinkFile(dest) {
		return "", "the target account has no copy at " + dest
	}
	if source != "" {
		holds, why, err := copyHoldsSource(source, dest)
		if err != nil {
			return "", "the two copies could not be compared: " + err.Error()
		}
		// Copies a switch or an import wrote can differ in bytes; selection's
		// own rule then decides.
		if !holds && !claudeCopyHoldsLastRecord(dest, source) {
			return "", why
		}
	}
	if account, hookPath, ok := claudeTranscriptElsewhere(cfg, inst); ok {
		if !sameConfigDir(cleanConfigDir(cfg.GetProfileClaudeConfigDir(account)), targetDir) {
			return "", fmt.Sprintf("Claude's hook says the session writes %s under account %s", hookPath, account)
		}
		if !sameExistingFile(hookPath, dest) {
			return "", fmt.Sprintf("Claude's hook says the session writes %s, not the target account's copy %s", hookPath, dest)
		}
	}
	return dest, ""
}

// claudeResumableCopy is the target account's exact copy of inst's
// conversation where a session started in its working dir resumes it: the
// file Claude's hook recorded, when it lies in that account, else the first
// canonical spelling of the working dir that holds a real file. "" when there
// is none.
func claudeResumableCopy(inst *Instance, targetDir string) string {
	name := strings.TrimSpace(inst.ClaudeSessionID) + ".jsonl"
	if path, ok := recordedExactTranscript(inst.ClaudeTranscriptPath, filepath.Join(targetDir, "projects"), name); ok {
		return path
	}
	candidates, err := claudeExactCandidatePaths(inst, targetDir)
	if err != nil {
		return ""
	}
	for _, candidate := range candidates {
		if ensureNoSymlinkPath(candidate) == nil && regularNonSymlinkFile(candidate) {
			return candidate
		}
	}
	return ""
}

// sameExistingFile reports whether a and b both exist and are one file.
func sameExistingFile(a, b string) bool {
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

// setAccountStartOnce is what a refused `session set <id> account` can do
// instead: a start installs the newest copy into the recorded account, or
// refuses diverged copies and names them, after which the move can be proven.
func setAccountStartOnce(inst *Instance) string {
	return fmt.Sprintf("stop the session if it runs, start it once (its start installs the newest copy into account %q), then run this again", inst.Account)
}

// setAccountArchiveRisk says why archiving the target account's copy of
// inst's conversation, as --archive-destination lets the switch do, could
// drop turns, or "" when it can't: there is no copy to archive, or the
// recorded copy holds it (claudeCopyHolds: the same bytes, a strict prefix,
// or its last conversation record by uuid, the rule superset selection
// installs by). divergent is true when the target's copy exists and may hold
// more, what the switch refuses as ErrSwitchDestinationDivergent. A Codex
// rollout the switch refuses to overwrite is not a prefix of the recorded one,
// so it always holds something the recorded one lacks.
func setAccountArchiveRisk(cfg *UserConfig, inst *Instance, target SwitchPreviewTarget) (risk string, divergent bool) {
	if !IsClaudeCompatible(inst.Tool) {
		return "a Codex rollout the switch refuses to overwrite holds content the recorded one lacks", false
	}
	targetDir := claudeRepairTargetDir(inst, PreviewSwitch(cfg, inst, target))
	if targetDir == "" {
		return "the target account has no Claude config dir", false
	}
	source, err := locateExactClaudeSource(inst)
	if errors.Is(err, errNoExactContextArtifact) {
		return "", false
	}
	if err != nil {
		return err.Error(), false
	}
	// Where the switch would install its copy (executeNativeClaudeSwitch).
	dest := filepath.Join(targetDir, "projects", filepath.Base(filepath.Dir(source)), filepath.Base(source))
	if _, err := os.Lstat(dest); absentPathErr(err) {
		return "", false
	}
	if claudeCopyHolds(source, dest) {
		return "", false
	}
	return fmt.Sprintf("account %q's copy %s may hold turns the recorded copy lacks", target.Account, dest), true
}

// setAccountGuidanceError replaces the message of a refused switch with what
// `session set <id> account` can do about it, and keeps the error it replaces
// for errors.Is and errors.As (the receipt, the progress).
type setAccountGuidanceError struct {
	message string
	cause   error
}

func (e *setAccountGuidanceError) Error() string { return e.message }
func (e *setAccountGuidanceError) Unwrap() error { return e.cause }

// setAccountRefusalGuidance adds to a refused switch what to do instead,
// without sending the user back to `session set` itself:
//   - ErrRecordAccountMismatch, Claude's hook names a copy the recorded
//     account's does not hold: start the session once;
//   - ErrSwitchDestinationDivergent: --archive-destination when the recorded
//     copy holds every turn of the target's, else start the session once.
func setAccountRefusalGuidance(cfg *UserConfig, inst *Instance, target SwitchPreviewTarget, err error) error {
	switch {
	case errors.Is(err, ErrRecordAccountMismatch):
		account, path, ok := claudeTranscriptElsewhere(cfg, inst)
		if !ok {
			return err
		}
		return &setAccountGuidanceError{cause: err, message: fmt.Sprintf("%v: Claude's hook says session %s last wrote %s under account %s, and account %s's copy does not hold it, so moving the record can't be proven safe; %s. Nothing was changed",
			ErrRecordAccountMismatch, inst.ID, path, account, inst.Account, setAccountStartOnce(inst))}
	case errors.Is(err, ErrSwitchDestinationDivergent):
		if risk, _ := setAccountArchiveRisk(cfg, inst, target); risk != "" {
			return fmt.Errorf("%w; do not archive it: %s; %s", err, risk, setAccountStartOnce(inst))
		}
		return fmt.Errorf("%w; the recorded copy holds every turn of it, so re-run with --archive-destination to archive it and move the conversation anyway", err)
	}
	return err
}
