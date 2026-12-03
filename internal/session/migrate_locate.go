package session

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// LocateConversationConfigDir finds the Claude config dir that actually holds
// the instance's conversation file on disk (#1571).
//
// Why: legacy session records carry an empty Account field. The config-dir
// resolver then falls through to env/profile/global defaults, which can
// lexically equal the switch target — MigrateConversationFrom sees src == dst,
// returns ("", nil), and switch-account declares "nothing to migrate" while
// the real conversation sits in a different profile's config dir. The
// restarted `claude --resume <id>` then finds no conversation and the session
// loops in error. The disk is authoritative: scan every configured config dir
// for projects/<encoded-cwd>/<sid>.jsonl and treat the dir that contains it
// as the source.
//
// Candidates scanned (deduped, in order): extraCandidates (callers pass the
// resolver's answer first), every [profiles.<name>.claude].config_dir, the
// global [claude].config_dir, and ~/.claude.
//
// When inst.ClaudeSessionID is set, only exact <sid>.jsonl copies count, and
// the copy that contains every other copy's last record wins
// (selectClaudeResumeSource, WO-DECK-RESUME-STALE-01). Size never decides: a
// stale copy padded with suppressed records can be larger than the current
// one. The winner may sit under a project key other than ProjectPath's. When
// the copies have diverged, the copy in the instance's own config dir is
// returned (nothing if it has none) and a warning is logged. Stubs only (no
// conversation data) return nothing. When the copies cannot be compared
// (Undecidable, including copies without record uuids, or a selection error),
// the LARGEST exact match wins, as before selection existed: a poisoned
// few-hundred-byte stub left by a failed restart must never shadow the real
// conversation. When the id is empty, the newest UUID-named conversation file
// across all candidates wins.
//
// Selection reads transcripts, so this is for the switch and resume paths.
// Status and display paths use locateConversationConfigDirByStat.
//
// Returns ("", "", 0) when no conversation exists anywhere (fresh session).
func LocateConversationConfigDir(cfg *UserConfig, inst *Instance, extraCandidates ...string) (configDir, sessionID string, size int64) {
	if !locateConversationApplies(inst) {
		return "", "", 0
	}
	sid := inst.ClaudeSessionID
	if sid == "" {
		return newestConversationConfigDir(conversationConfigDirCandidates(cfg, extraCandidates...), conversationProjectDirNames(inst.ProjectPath))
	}
	plan, err := selectClaudeResumeSource(cfg, inst, sid, extraCandidates...)
	if err == nil {
		dir, id, n, legacy := claudeLocateFromPlan(plan, GetClaudeConfigDirForInstance(inst))
		if plan.Verdict == resumeSourceDivergent {
			sessionLog.Warn("conversation_locate_divergent",
				slog.String("instance_id", logging.SanitizeValue(inst.ID)),
				slog.String("session_id", logging.SanitizeValue(sid)),
				slog.String("own_copy_dir", logging.SanitizeValue(dir)),
				slog.Int("copies", len(plan.Copies)))
		}
		if !legacy {
			return dir, id, n
		}
	}
	return largestConversationConfigDir(conversationConfigDirCandidates(cfg, extraCandidates...), conversationProjectDirNames(inst.ProjectPath), sid)
}

// locateConversationConfigDirByStat is LocateConversationConfigDir as it was
// before selection: with a session id the largest exact copy, otherwise the
// newest conversation. It only stats files, so status and display paths (the
// usage-limit check behind Substate) can call it on every poll; selection may
// read every copy of a transcript and must not run there.
func locateConversationConfigDirByStat(cfg *UserConfig, inst *Instance, extraCandidates ...string) (configDir, sessionID string, size int64) {
	if !locateConversationApplies(inst) {
		return "", "", 0
	}
	candidates := conversationConfigDirCandidates(cfg, extraCandidates...)
	projDirNames := conversationProjectDirNames(inst.ProjectPath)
	if sid := inst.ClaudeSessionID; sid != "" {
		return largestConversationConfigDir(candidates, projDirNames, sid)
	}
	return newestConversationConfigDir(candidates, projDirNames)
}

// locateConversationApplies reports whether inst is a local Claude session
// whose conversation can be looked for on this machine.
func locateConversationApplies(inst *Instance) bool {
	if inst == nil || inst.Tool != "claude" || inst.ProjectPath == "" {
		return false
	}
	// Every candidate is a directory on THIS machine, keyed on
	// ConvertToClaudeDirName(inst.ProjectPath). For an --ssh session ProjectPath
	// is a local placeholder, so the scan would name a LOCAL session's
	// conversation — and a switch-account caller then MIGRATES the file it
	// names, moving a transcript out from under the session that owns it
	// (#1851).
	return inst.TranscriptIsResolvableLocally()
}

// largestConversationConfigDir returns the candidate dir holding the largest
// exact <sid>.jsonl, its id and size, or ("", "", 0).
func largestConversationConfigDir(candidates, projDirNames []string, sid string) (string, string, int64) {
	bestSize := int64(-1)
	bestDir := ""
	for _, dir := range candidates {
		for _, projDirName := range projDirNames {
			info, err := os.Stat(filepath.Join(dir, "projects", projDirName, sid+".jsonl"))
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if info.Size() > bestSize {
				bestSize, bestDir = info.Size(), dir
			}
		}
	}
	if bestDir == "" {
		return "", "", 0
	}
	return bestDir, sid, bestSize
}

// newestConversationConfigDir returns the candidate dir holding the newest
// UUID-named conversation file, its id and size, or ("", "", 0).
func newestConversationConfigDir(candidates, projDirNames []string) (string, string, int64) {
	var bestDir, bestID string
	var bestSize int64
	var bestMod time.Time
	for _, dir := range candidates {
		for _, projDirName := range projDirNames {
			path, id := newestConversationFile(filepath.Join(dir, "projects", projDirName))
			if path == "" {
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			if bestDir == "" || info.ModTime().After(bestMod) {
				bestDir, bestID, bestSize, bestMod = dir, id, info.Size(), info.ModTime()
			}
		}
	}
	return bestDir, bestID, bestSize
}

func conversationProjectDirNames(projectPath string) []string {
	seen := map[string]bool{}
	var names []string
	for _, path := range []string{resolveRealPath(projectPath), filepath.Clean(projectPath)} {
		name := ConvertToClaudeDirName(path)
		if path != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// conversationConfigDirCandidates returns the deduped list of config dirs to
// scan for a conversation: extras first (resolver answer), then every
// configured profile dir (sorted for determinism), the global dir, and the
// ~/.claude default.
func conversationConfigDirCandidates(cfg *UserConfig, extras ...string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(dir string) {
		dir = ExpandPath(strings.TrimSpace(dir))
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		key := resolveRealPath(dir)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, dir)
	}
	for _, e := range extras {
		add(e)
	}
	if cfg != nil {
		names := make([]string, 0, len(cfg.Profiles))
		for name := range cfg.Profiles {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			add(cfg.GetProfileClaudeConfigDir(name))
		}
		add(cfg.Claude.ConfigDir)
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, ".claude"))
	}
	return out
}

// VerifyConversationInDir confirms cfgDir holds the instance's conversation
// file (#1571 post-switch verification: never report a successful switch when
// the target dir cannot actually resume the conversation). wantSize > 0
// additionally requires the file size to be within 1% of wantSize, so a
// poisoned stub at the resume path fails loudly instead of masquerading as
// the migrated conversation.
func VerifyConversationInDir(inst *Instance, cfgDir string, wantSize int64) error {
	if inst == nil || inst.ClaudeSessionID == "" {
		return fmt.Errorf("no claude session id to verify")
	}
	dir := ExpandPath(strings.TrimSpace(cfgDir))
	if dir == "" {
		return fmt.Errorf("empty config dir")
	}
	path := resolveClaudeTranscriptPath(dir, inst.ProjectPath, inst.ClaudeSessionID)
	if path == "" {
		return fmt.Errorf("conversation missing from target: %s", filepath.Join(dir, "projects", "*", inst.ClaudeSessionID+".jsonl"))
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("conversation missing from target: %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("conversation path is not a regular file: %s", path)
	}
	if wantSize > 0 {
		diff := info.Size() - wantSize
		if diff < 0 {
			diff = -diff
		}
		tolerance := wantSize / 100
		if diff > tolerance {
			return fmt.Errorf("conversation size mismatch in target: %s has %d bytes, expected ~%d", path, info.Size(), wantSize)
		}
	}
	return nil
}
