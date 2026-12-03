package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrRecordRepairRefused is returned when a switch journal could stand in for
// a request (only the session record would change) but its copy is not proven
// to hold the whole conversation, and a new switch must not run over it.
var ErrRecordRepairRefused = errors.New("record repair refused")

// nativeSwitchPaneConfigDir returns the CLAUDE_CONFIG_DIR the deck set on the
// session's tmux pane when it launched it (ensureClaudeConfigDirEnv). It is
// false when there is no pane or the variable is not set, for example when
// the launch command set the config dir inline. Tests stub it.
var nativeSwitchPaneConfigDir = func(inst *Instance) (string, bool) {
	if inst == nil || inst.tmuxSession == nil {
		return "", false
	}
	dir, err := inst.tmuxSession.GetEnvironment("CLAUDE_CONFIG_DIR")
	dir = strings.TrimSpace(dir)
	if err != nil || dir == "" {
		return "", false
	}
	return dir, true
}

// recordRepairAllowed reports whether moving only the session record to the
// target of j, a completed or committed same-harness switch, loses no
// conversation. Its why says what is missing when it is not allowed. An error
// means it can't be told, for example a source that is there but can't be
// read: the caller must then neither repair the record nor retire j.
//
// R1, content: the source the record names now is located with the resolvers a
// real switch uses. j's copy must hold all of it: the same bytes, or the
// source is a strict byte prefix of the copy. A source found nowhere was
// deleted; the copy, the last one left, must then still be there. A session
// with no conversation, now and in j, has nothing to lose. A conversation j
// never copied refuses, and so does a Codex record with no conversation ID.
//
// R2, liveness: a running session must be shown to run on the target. Claude:
// its pane's CLAUDE_CONFIG_DIR is the target's config dir. Codex: its process
// holds the copy in the target home open. Without that proof the process may
// still write the source after this check.
//
// Neither rule reads a clock.
func recordRepairAllowed(j *switchJournal, inst *Instance, preview *SwitchPreview) (bool, string, error) {
	if j == nil || inst == nil || preview == nil {
		return false, "there is no completed switch to repair", nil
	}
	claude := IsClaudeCompatible(j.Source.Tool) && IsClaudeCompatible(j.Target.Tool)
	codex := IsCodexCompatible(j.Source.Tool) && IsCodexCompatible(j.Target.Tool)
	if !claude && !codex {
		return false, "the journal is not a same-harness switch", nil
	}
	current, err := currentSwitchSource(inst, claude)
	switch {
	case errors.Is(err, errNoSwitchSourceID) && !claude:
		// Codex names a conversation only once it has one, and its hook may
		// not have reported it yet. A record with no ID can't show that the
		// session wrote nothing; a new switch resolves the ID first.
		return false, "the record has no Codex conversation ID, so whether the session wrote one since can't be told", nil
	case errors.Is(err, errNoSwitchSourceID) && j.SourcePath == "":
		// Fresh then and now: there is no conversation to lose.
	case errors.Is(err, errNoSwitchSourceID):
		return false, "the record has no conversation ID, but the journal copied a conversation", nil
	case err == nil && j.SourcePath == "":
		return false, "the session now has a conversation this journal never copied", nil
	case err == nil:
		dest, why := recordRepairDestination(j, inst, preview, claude)
		if dest == "" {
			return false, why, nil
		}
		holds, why, err := copyHoldsSource(current, dest)
		if err != nil || !holds {
			return false, why, err
		}
	case errors.Is(err, errNoExactContextArtifact) && j.SourcePath == "":
		// Fresh then and now: there is no conversation to lose.
	case errors.Is(err, errNoExactContextArtifact):
		dest, why := recordRepairDestination(j, inst, preview, claude)
		if dest == "" {
			return false, why, nil
		}
		info, statErr := os.Lstat(dest)
		if statErr != nil && !absentPathErr(statErr) {
			return false, "", statErr
		}
		if statErr != nil || !info.Mode().IsRegular() {
			return false, "the source is gone, and so is the copy the journal installed at " + dest, nil
		}
	default:
		return false, "", err
	}
	if nativeSwitchRunning(inst) {
		if ok, why := runsOnRepairTarget(j, inst, preview, claude); !ok {
			return false, why, nil
		}
	}
	return true, "", nil
}

// errNoSwitchSourceID: the record names no conversation ID to look for.
var errNoSwitchSourceID = errors.New("the record has no conversation ID")

// currentSwitchSource locates the conversation the record names now, as a
// real switch's export would: Claude through locateExactClaudeSource, Codex
// through its rollout ID in the session's Codex home. A record with no ID
// returns errNoSwitchSourceID: nothing is looked for without one.
func currentSwitchSource(inst *Instance, claude bool) (string, error) {
	if claude {
		if strings.TrimSpace(inst.ClaudeSessionID) == "" {
			return "", errNoSwitchSourceID
		}
		return locateExactClaudeSource(inst)
	}
	sid := strings.TrimSpace(inst.CodexSessionID)
	if sid == "" {
		return "", errNoSwitchSourceID
	}
	if err := validateExactSessionID(sid); err != nil {
		return "", fmt.Errorf("invalid Codex session ID: %w", err)
	}
	paths, err := exactCodexRolloutMatches(sid, inst.getCodexHomeDir())
	if err != nil {
		return "", err
	}
	return uniqueRegularArtifact(paths, "rollout for "+sid)
}

// copyHoldsSource reports whether dest holds every byte of source: the same
// bytes, or source is a strict prefix of dest. Both are read as streams.
func copyHoldsSource(source, dest string) (bool, string, error) {
	destInfo, err := os.Lstat(dest)
	if err != nil {
		if absentPathErr(err) {
			return false, "the copy the journal installed at " + dest + " is gone", nil
		}
		return false, "", err
	}
	if !destInfo.Mode().IsRegular() {
		return false, "the copy at " + dest + " is not a regular file", nil
	}
	sourceInfo, err := os.Lstat(source)
	if err != nil {
		return false, "", err
	}
	if sourceInfo.Size() == destInfo.Size() {
		sourceHash, err := sha256File(source)
		if err != nil {
			return false, "", err
		}
		destHash, err := sha256File(dest)
		if err != nil {
			return false, "", err
		}
		if sourceHash == destHash {
			return true, "", nil
		}
		return false, "the source " + source + " differs from its copy at " + dest, nil
	}
	prefix, err := strictBytePrefix(source, dest)
	if err != nil {
		return false, "", err
	}
	if !prefix {
		return false, "the source " + source + " holds bytes its copy at " + dest + " does not", nil
	}
	return true, "", nil
}

// recordRepairDestination is where j installed its copy. Builds before the
// journal recorded it installed it where the executor still does: Claude under
// the target config dir's projects/<the source's project dir>, Codex at the
// source's path inside the target home. Empty, with why, when it can't be told.
func recordRepairDestination(j *switchJournal, inst *Instance, preview *SwitchPreview, claude bool) (string, string) {
	if dest := strings.TrimSpace(j.Destination); dest != "" {
		return filepath.Clean(dest), ""
	}
	if j.SourcePath == "" {
		return "", "the journal names no copy"
	}
	source := filepath.Clean(j.SourcePath)
	if claude {
		targetDir := claudeRepairTargetDir(inst, preview)
		if targetDir == "" {
			return "", "the target account has no Claude config dir"
		}
		return filepath.Join(targetDir, "projects", filepath.Base(filepath.Dir(source)), filepath.Base(source)), ""
	}
	targetHome := codexRepairTargetHome(j, inst, preview)
	sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(source))))
	if targetHome == "" || filepath.Base(sessions) != "sessions" {
		return "", "the journal names no copy, and where it went can't be told from its source " + source
	}
	rel, err := filepath.Rel(filepath.Dir(sessions), source)
	if err != nil {
		return "", "the journal names no copy, and where it went can't be told from its source " + source
	}
	return filepath.Join(targetHome, rel), ""
}

// claudeRepairTargetDir is the target's Claude config dir, resolved as the
// native executor resolves it.
func claudeRepairTargetDir(inst *Instance, preview *SwitchPreview) string {
	dir := preview.TargetAccountDir
	if preview.TargetAccount == "" {
		dir = GetClaudeConfigDirForInstance(defaultSwitchTargetInstance(inst, preview.TargetHarness))
	}
	return cleanConfigDir(dir)
}

// codexRepairTargetHome is the target's Codex home: the one j recorded, else
// the one the native executor resolves.
func codexRepairTargetHome(j *switchJournal, inst *Instance, preview *SwitchPreview) string {
	if home := strings.TrimSpace(j.Target.CodexHome); home != "" {
		return cleanConfigDir(home)
	}
	home := preview.TargetAccountDir
	if preview.TargetAccount == "" {
		home = CodexHomeDirForInstance(defaultSwitchTargetInstance(inst, preview.TargetHarness))
	}
	return cleanConfigDir(home)
}

// runsOnRepairTarget is R2: proof that a running session runs on j's target.
func runsOnRepairTarget(j *switchJournal, inst *Instance, preview *SwitchPreview, claude bool) (bool, string) {
	if claude {
		paneDir, ok := nativeSwitchPaneConfigDir(inst)
		if !ok {
			return false, "the session runs, and its pane does not show which config dir it runs on"
		}
		paneDir, targetDir := cleanConfigDir(paneDir), claudeRepairTargetDir(inst, preview)
		if targetDir != "" && (sameConfigDir(paneDir, targetDir) ||
			sameConfigDir(filepath.Join(paneDir, "projects"), filepath.Join(targetDir, "projects"))) {
			return true, ""
		}
		return false, "the session runs on " + paneDir + ", not on the target account"
	}
	sid := strings.TrimSpace(inst.CodexSessionID)
	if sid == "" {
		return false, "the session runs, and its record has no Codex conversation ID"
	}
	if home := codexRepairTargetHome(j, inst, preview); home != "" && observeNativeCodexResume(inst, sid, home) {
		return true, ""
	}
	return false, "the session runs, and its process does not hold the copy in the target Codex home"
}

// recordRepairRefused is the refusal for a journal that must stand in but
// can't be proven to: it is kept, and nothing runs.
func recordRepairRefused(journalPath, why string, err error) error {
	if err != nil {
		return fmt.Errorf("%w: can't tell whether the copy of the switch at %s holds the whole conversation; nothing was stopped and that journal is kept: %v", ErrRecordRepairRefused, journalPath, err)
	}
	return fmt.Errorf("%w: %s; nothing was stopped and the journal at %s is kept", ErrRecordRepairRefused, why, journalPath)
}

// recordRepairResult marks result, the stand-in of a proven journal j, as a
// record-only repair: only the record changes, and a Claude record's
// transcript path moves to the copy. A session that had no conversation keeps
// the path it has: R1 found none in the source account, so the path names
// nothing there.
func recordRepairResult(opts HarnessSwitchOptions, result *HarnessSwitchResult, j *switchJournal, inst *Instance, preview *SwitchPreview) *HarnessSwitchResult {
	setSwitchStep(opts, "record_repair")
	result.RecordOnly = true
	result.transcriptProof = proofRecordRepairVerified
	if IsClaudeCompatible(j.Target.Tool) && (j.SourcePath != "" || strings.TrimSpace(j.Destination) != "") {
		if dest, _ := recordRepairDestination(j, inst, preview, true); dest != "" {
			result.transcriptPath, result.transcriptPathSet = dest, true
		}
	}
	return result
}

// noteSwitchJournal records on the receipt which journal this attempt used.
func noteSwitchJournal(opts HarnessSwitchOptions, path string) {
	if opts.progress != nil && path != "" {
		opts.progress.JournalPath = path
	}
}
