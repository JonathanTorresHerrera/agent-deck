package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// resolveCurrentCodexIdentity never ranks unrelated conversations by mtime.
// A live process-owned user thread wins; otherwise exactly one newer user
// rollout in this launch's cwd/home requires a completed no-process probe or
// matching live thread evidence. A live pane with unknown ownership stays uncertain. Subagents,
// exec/title threads, peer-owned IDs and copied historical files cannot bind.
func resolveCurrentCodexIdentity(inst *Instance, excluded map[string]bool) (string, error) {
	return resolveCurrentCodexIdentityInHome(inst, excluded, "")
}

// Reconciliation supplies the home it pinned before this observation. A pane
// replacement between observations must not pair the new thread with that old
// home. Other read-only callers do not request a pinned-home comparison.
func resolveCurrentCodexIdentityInHome(inst *Instance, excluded map[string]bool, requiredHome string) (string, error) {
	if inst == nil || !inst.CodexRolloutIsResolvableLocally() {
		return "", fmt.Errorf("Codex identity is not locally resolvable")
	}
	home := inst.getCodexHomeDir()
	paths, probeErr := codexPaneOwnPaths(inst)
	if probeErr == nil {
		liveHome, err := codexProcessHomeFromPaths(inst, paths)
		if err != nil {
			return "", err
		}
		if liveHome != "" {
			home = liveHome
		}
		if err := codexOwnWriterLockHomeError(paths, home); err != nil {
			return "", err
		}
	}
	if requiredHome != "" && canonicalDir(home) != canonicalDir(requiredHome) {
		return "", fmt.Errorf("Codex runtime home changed during identity observation; refusing to pair thread and home")
	}
	cwd := canonicalDir(inst.EffectiveWorkingDir())
	valid := func(path string) bool {
		head, ok := readCodexRolloutHead(path)
		return ok && head.UserThread && head.ID == extractCodexSessionIDFromPath(path) && !excluded[head.ID] && canonicalDir(head.Cwd) == cwd && validateExactSessionID(head.ID) == nil
	}
	// Parent Codex processes also keep their child review rollouts open.
	// Filter by session_meta before counting ownership; raw FD/thread counts
	// incorrectly make a single resumed user conversation look ambiguous.
	ownThread := ""
	if probeErr == nil {
		var conversationPaths []string
		lockDir := codexWriterLockDir(home)
		for _, path := range paths {
			id := codexOpenFileThread(path, lockDir)
			if id != "" && !excluded[id] && codexConversationFile(path, id, home) {
				conversationPaths = append(conversationPaths, path)
			}
		}
		var ambiguous bool
		ownThread, ambiguous = codexThreadIdentityFromPaths(conversationPaths, home)
		if ambiguous {
			return "", fmt.Errorf("ambiguous Codex session ID: multiple process-owned threads; refusing to guess")
		}
		userIDs := map[string]bool{}
		for _, path := range paths {
			fileID := extractCodexSessionIDFromPath(path)
			if fileID != "" && valid(path) {
				head, _ := readCodexRolloutHead(path)
				if head.ID == fileID {
					userIDs[head.ID] = true
				}
			}
		}
		if len(userIDs) > 1 {
			return "", fmt.Errorf("ambiguous Codex session ID: multiple process-owned user threads; refusing to guess")
		}
		for id := range userIDs {
			return id, nil
		}
		// A held writer lock is own-process evidence even when the rollout
		// descriptor is closed. Resolve that exact user rollout before an
		// unrelated same-project sibling can make the disk scan ambiguous.
		if ownThread != "" {
			path := codexRolloutPathInHome(ownThread, home)
			head, ok := readCodexRolloutHead(path)
			if ok && head.ID == ownThread && head.UserThread && !excluded[ownThread] && canonicalDir(head.Cwd) == cwd {
				return ownThread, nil
			}
		}
	}

	since := inst.LastStartedAt
	if since.IsZero() {
		since = inst.CreatedAt
	}
	// Without a launch boundary, a cold legacy record can only retain its exact
	// existing ID. It cannot adopt a conversation from an unscoped cwd scan.
	var candidates []string
	if !since.IsZero() {
		for _, c := range codexUserRolloutsForCwd(home, cwd, since, excluded) {
			if c.id == inst.CodexSessionID || !valid(c.path) {
				continue
			}
			started := codexRolloutStartedAt(c.path)
			if started.IsZero() || started.Before(since) {
				continue
			}
			candidates = append(candidates, c.id)
		}
	}
	if len(candidates) > 1 {
		return "", fmt.Errorf("ambiguous Codex session ID: %d user rollouts started after %s in %s (CODEX_HOME=%s); refusing to guess", len(candidates), since.Format(time.RFC3339), cwd, home)
	}
	if len(candidates) == 1 {
		// The disk branch can say which user rollout started in this project
		// since the launch, not whose pane runs it: a sibling session in the
		// same project, or its /new, matches as well as this pane's own
		// rotation. Riders of Codex's shared app-server daemon hold no thread
		// files at all, so this branch is all they ever reach. An unbound
		// instance has no stronger claim to that disk candidate than a bound
		// one. Require completed absence or matching live ownership, including
		// a writer lock whose rollout is not itself held open by the pane.
		if ownThread == candidates[0] {
			return candidates[0], nil
		}
		pids, err := codexPaneProcessPIDs(inst)
		if ownThread == "" && err == nil && len(pids) == 0 {
			return candidates[0], nil
		}
		noteCodexDiskMoveRefused(inst, candidates[0])
		// Retaining the cached binding is safe for status, but it does not
		// establish which thread an account switch may export or resume.
		return "", fmt.Errorf("uncertain Codex session ID: live pane has a newer rollout without process-owned evidence; refusing to guess")
	}
	if inst.CodexSessionID != "" {
		if ownThread != inst.CodexSessionID {
			// An empty own snapshot is not proof that the cached thread is
			// current: a new composer may hold a different writer lock without
			// a rollout, or open it just after this observation. Shared daemon
			// confirmation never substitutes for this own evidence. Preserve
			// exact cached recovery only after independent complete absence.
			pids, err := codexPaneProcessPIDs(inst)
			if ownThread != "" || err != nil || len(pids) > 0 {
				if probeErr != nil {
					return "", fmt.Errorf("uncertain Codex session ID: incomplete process-owned evidence; refusing cached switch identity: %w", probeErr)
				}
				return "", fmt.Errorf("uncertain Codex session ID: no matching own-process evidence; refusing cached switch identity")
			}
		}
		path := codexRolloutPathInHome(inst.CodexSessionID, home)
		if path != "" {
			head, ok := readCodexRolloutHead(path)
			// Legacy files selected by exact filename may omit header ID/cwd/source.
			// A contradictory explicit ID or subagent is still rejected.
			if ok && (head.ID == "" || head.ID == inst.CodexSessionID) && !head.Subagent && (head.Cwd == "" || canonicalDir(head.Cwd) == cwd) && !excluded[inst.CodexSessionID] {
				return inst.CodexSessionID, nil
			}
		}
	}
	return "", fmt.Errorf("no exact Codex user session ID in CODEX_HOME=%s for %s; hooks may be missing or awaiting trust review", home, cwd)
}

func codexRolloutStartedAt(path string) time.Time {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 4<<20)
	if !sc.Scan() {
		return time.Time{}
	}
	var head struct {
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Timestamp string `json:"timestamp"`
		} `json:"payload"`
	}
	if json.Unmarshal(sc.Bytes(), &head) != nil {
		return time.Time{}
	}
	stamp := head.Payload.Timestamp
	if stamp == "" {
		stamp = head.Timestamp
	}
	t, _ := time.Parse(time.RFC3339Nano, stamp)
	return t
}

// A reporting CLI inherits the caller's seat. That environment must not
// silently turn an account="" instance into a different configured account.
func (i *Instance) defaultCodexHome() string {
	ambient := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if i != nil && i.Account == "" && ambient != "" {
		if cfg, err := LoadUserConfig(); err == nil && cfg != nil {
			for name := range cfg.Profiles {
				if dir := cfg.GetProfileCodexConfigDir(name); dir != "" && canonicalDir(dir) == canonicalDir(ambient) {
					if cfg.Codex.ConfigDir != "" {
						return ExpandPath(cfg.Codex.ConfigDir)
					}
					home, _ := os.UserHomeDir()
					return filepath.Join(home, ".codex")
				}
			}
		}
	}
	return getCodexHomeDir()
}

// reconcileCodexSwitchBinding reads the durable source before resolving. Its
// scoped CAS repairs only the native ID, so a stale caller cannot overwrite an
// account/path/command change and the subsequent account CAS binds the ID that
// was actually exported. Later concurrent changes still fail that account CAS.
func reconcileCodexSwitchBinding(inst *Instance, storage *Storage) error {
	var source switchIdentity
	var excluded map[string]bool
	if storage != nil {
		rows, err := storage.Load()
		if err != nil {
			return err
		}
		excluded = codexThreadsOwnedByPeers(inst, rows)
		found := false
		for _, row := range rows {
			if row.ID == inst.ID {
				if row.Tool != inst.Tool || row.Account != inst.Account || row.Command != inst.Command || canonicalDir(row.ProjectPath) != canonicalDir(inst.ProjectPath) {
					return fmt.Errorf("Codex switch source changed in registry; reload before retrying")
				}
				source = identityForInstance(row)
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("Codex switch source was deleted from registry")
		}
	}
	priorHome := inst.runtimeCodexHome
	reconciled := false
	defer func() {
		if !reconciled {
			inst.runtimeCodexHome = priorHome
		}
	}()
	if home := codexProcessHome(inst); home != "" {
		inst.runtimeCodexHome = home
	}
	id, err := resolveCurrentCodexIdentityInHome(inst, excluded, inst.getCodexHomeDir())
	if err != nil {
		return err
	}
	target := identityForInstance(inst)
	target.CodexID, target.SessionID = id, id
	if storage != nil {
		repair := nativeHarnessSwitchResult(&HarnessSwitchResult{Committed: true}, source, target)
		if err := storage.CommitNativeHarnessSwitch(inst, repair); err != nil {
			return fmt.Errorf("persist refreshed Codex identity: %w", err)
		}
	}
	inst.CodexSessionID = id
	reconciled = true
	return nil
}

// Only undo bytes this operation installed and that no destination process has
// changed. Preserve a pre-existing identical file or any newly written events.
func cleanupFailedCodexInstall(j *switchJournal) error {
	if j == nil || !IsCodexCompatible(j.Source.Tool) || j.Destination == "" || (!j.DestinationCreated && j.DestinationArchived == "") {
		return nil
	}
	hash, err := sha256File(j.Destination)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if hash != j.SourceSHA256 {
		return fmt.Errorf("destination advanced; preserving %s", j.Destination)
	}
	if err := os.Remove(j.Destination); err != nil {
		return err
	}
	if j.DestinationArchived != "" {
		return os.Rename(j.DestinationArchived, j.Destination)
	}
	return nil
}

// A notify entry is configuration evidence, never a claim that Codex's hook
// trust review was accepted. Trust belongs to Codex and must not be bypassed.
func codexSwitchHookWarnings(sourceHome, targetHome string) []string {
	var warnings []string
	for _, home := range []string{sourceHome, targetHome} {
		data, err := os.ReadFile(filepath.Join(home, "config.toml"))
		if err != nil || !strings.Contains(string(data), "codex-notify") {
			warnings = append(warnings, fmt.Sprintf("Codex hooks not installed in %s; run CODEX_HOME=%s agent-deck codex-hooks install, then review/trust the hook in Codex. Fresh hook verification is unavailable until then.", home, home))
		} else {
			warnings = append(warnings, fmt.Sprintf("Codex notify configured in %s; trust approval is unverified. A 'Hooks need review' dialog must be accepted in that account's Codex TUI.", home))
		}
	}
	return warnings
}

// The old pane has exited before this is called. An exact user rollout held
// open by the replacement pane in the requested home is fresh native evidence
// even when notify hooks are missing or awaiting Codex trust approval.
func observeNativeCodexResume(inst *Instance, id, home string) bool {
	paths, err := codexPaneOwnPaths(inst)
	if err != nil {
		return false
	}
	if codexOwnWriterLockHomeError(paths, home) != nil {
		return false
	}
	expected := codexRolloutPathInHome(id, home)
	if expected == "" {
		return false
	}
	head, ok := readCodexRolloutHead(expected)
	if !ok || head.Subagent || (head.Cwd != "" && canonicalDir(head.Cwd) != canonicalDir(inst.EffectiveWorkingDir())) {
		return false
	}
	var conversationPaths []string
	lockDir := codexWriterLockDir(home)
	sessionsDir := canonicalDir(filepath.Join(ExpandPath(home), "sessions"))
	for _, path := range paths {
		thread := codexOpenFileThread(path, lockDir)
		if thread != "" && codexConversationFile(path, thread, home) {
			if extractCodexSessionIDFromPath(path) != "" {
				// The same ID can be copied across homes. Its presence in the
				// target home does not make another own conversation path safe.
				// The target's sessions directory may itself be a symlink.
				relative, err := filepath.Rel(sessionsDir, canonicalDir(path))
				if err != nil || filepath.IsAbs(relative) || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
					return false
				}
			}
			conversationPaths = append(conversationPaths, path)
		}
	}
	thread, ambiguous := codexThreadIdentityFromPaths(conversationPaths, home)
	if ambiguous || thread != id {
		return false
	}
	for _, path := range paths {
		if canonicalDir(path) == canonicalDir(expected) {
			return true
		}
	}
	return false
}

// Check own locks before filtering paths to a chosen home. A fresh composer
// can hold a different home's lock before writing any rollout, so rollout-only
// home discovery cannot establish that the chosen home is unambiguous.
func codexOwnWriterLockHomeError(paths []string, home string) error {
	lockDir := canonicalDir(codexWriterLockDir(home))
	for _, path := range paths {
		dir := filepath.Dir(path)
		id := codexWriterLockFileID(path)
		sameDir := canonicalDir(dir) == lockDir
		if !sameDir && filepath.Base(dir) != "thread-writer-locks" {
			// Kernel descriptor paths have already resolved symlinks. An
			// otherwise unidentified UUID lock can be another home's fresh
			// writer; no selected-home metadata can establish its origin.
			if id != "" || codexWriterLockFileID(strings.TrimSuffix(path, " (deleted)")) != "" {
				return fmt.Errorf("incomplete Codex runtime home: process-owned writer lock has unknown directory origin")
			}
			continue
		}
		if id == "" {
			return fmt.Errorf("incomplete Codex runtime home: invalid process-owned writer lock")
		}
		// Only positively identified non-conversation metadata may exclude a
		// lock. Missing or unreadable rollout metadata keeps it as evidence.
		lockHome := home
		if !sameDir {
			lockHome = filepath.Dir(dir)
		}
		rollout := codexRolloutPathInHome(id, lockHome)
		if head, ok := readCodexRolloutHead(rollout); ok && head.ID == id {
			meta := readCodexRolloutThreadMeta(rollout)
			if head.Subagent || (meta.valid && meta.Exec) {
				continue
			}
		}
		if !sameDir {
			return fmt.Errorf("ambiguous Codex runtime home: process-owned writer lock in another home; refusing to pair thread and home")
		}
	}
	return nil
}

// Read only native process-owned rollout paths. A tmux server's environment
// can predate the shell's CODEX_HOME= assignment and is not launch evidence.
func codexProcessHome(inst *Instance) string {
	if inst == nil || !inst.CodexRolloutIsResolvableLocally() {
		return ""
	}
	paths, err := codexPaneOwnPaths(inst)
	if err != nil {
		return ""
	}
	home, _ := codexProcessHomeFromPaths(inst, paths)
	return home
}

// Errors distinguish incomplete or conflicting homes from absent rollout
// evidence. A switch must not hide that uncertainty behind its prior home pin.
func codexProcessHomeFromPaths(inst *Instance, paths []string) (string, error) {
	home := ""
	for _, path := range paths {
		fileID := extractCodexSessionIDFromPath(path)
		if fileID == "" {
			continue
		}
		sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path))))
		if filepath.Base(sessions) != "sessions" {
			continue
		}
		head, ok := readCodexRolloutHead(path)
		if !ok {
			return "", fmt.Errorf("incomplete Codex runtime home: unreadable process-owned rollout; refusing to pair thread and home")
		}
		if head.ID != "" && head.ID != fileID {
			return "", fmt.Errorf("incomplete Codex runtime home: process-owned rollout ID contradicts its filename")
		}
		if !head.UserThread || canonicalDir(head.Cwd) != canonicalDir(inst.EffectiveWorkingDir()) {
			continue
		}
		candidate := filepath.Dir(sessions)
		if home != "" && canonicalDir(home) != canonicalDir(candidate) {
			return "", fmt.Errorf("ambiguous Codex runtime home: multiple process-owned homes; refusing to pair thread and home")
		}
		home = candidate
	}
	return home, nil
}

func cachedCodexPeerIDs(inst *Instance) map[string]bool {
	if inst.tmuxSession == nil {
		return nil
	}
	codexOwnershipCache.Lock()
	snapshot := codexOwnershipCache.bySocket[inst.tmuxSession.SocketName]
	codexOwnershipCache.Unlock()
	if snapshot.claims == nil {
		return nil
	}
	snapshot.claims.Lock()
	defer snapshot.claims.Unlock()
	excluded := map[string]bool{}
	for name, id := range snapshot.claims.bySession {
		if name != inst.tmuxSession.Name {
			excluded[id] = true
		}
	}
	return excluded
}
