package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// ErrClaudeSourceAccountBlank marks a Claude session whose record holds no
// account. Its source transcript is never taken from whichever config dir the
// reading process happens to resolve: that is how a rotator, the TUI and a CLI
// each answered the same question differently and landed on JT's exhausted
// default seat (WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01).
var ErrClaudeSourceAccountBlank = errors.New("Claude session has no recorded account")

// errAmbiguousClaudeSource marks two real exact-ID transcripts in one account.
var errAmbiguousClaudeSource = errors.New("ambiguous exact context artifact")

// errUnsafeClaudeSource marks a recorded working dir whose own transcript is
// reachable only through a symlink: an unsafe source, not a missing one.
var errUnsafeClaudeSource = errors.New("unsafe exact Claude source path")

// absentPathErr reports whether err means the path does not exist (or runs
// through a non-directory). A permission or I/O failure is never absence: a
// copy that could not be inspected may be the one that makes a source ambiguous.
func absentPathErr(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// locateExactClaudeSource returns the one transcript that may prove a Claude
// session's source bytes. The account comes from the session record only, and
// every candidate is <account config_dir>/projects/<one dir>/<ClaudeSessionID>.jsonl
// inside that account, reached through real directories:
//
//  1. where Claude's own hook payload said it writes this transcript
//     (ClaudeTranscriptPath), when that path is exactly such a file;
//  2. the canonical spellings of the recorded working dir (unchanged order:
//     distro spelling, then the host spellings claude.exe uses);
//  3. every real project dir of the account, by exact file name — a session
//     that moved into a worktree is re-keyed there while the record still names
//     the main checkout.
//
// A symlinked project dir or artifact is never evidence; two real matches in
// step 3 are refused as ambiguous; another account is never searched for a
// source (only named in the error, as a diagnostic). Errors name the account,
// its config dir and the project dirs searched.
func locateExactClaudeSource(inst *Instance) (string, error) {
	if inst == nil {
		return "", fmt.Errorf("Claude source instance is nil")
	}
	sid := strings.TrimSpace(inst.ClaudeSessionID)
	if err := validateExactSessionID(sid); err != nil {
		return "", fmt.Errorf("invalid Claude source identity: %w", err)
	}
	account := strings.TrimSpace(inst.Account)
	cfg, err := LoadUserConfig()
	if err != nil {
		return "", fmt.Errorf("load source Claude account %q: %w", account, err)
	}
	dir := ""
	home := fmt.Sprintf("account %q", account)
	switch {
	case account != "":
		if cfg != nil {
			dir = cleanConfigDir(cfg.GetProfileClaudeConfigDir(account))
		}
		if dir == "" {
			return "", fmt.Errorf("source Claude account %q has no configured config_dir", account)
		}
	case len(ConfiguredClaudeAccountDirs(cfg)) > 0:
		// Several seats exist. A blank record is still unambiguous when a
		// [conductors.*] or [groups.*] config_dir decides it: those are
		// TOML-scoped and outrank CLAUDE_CONFIG_DIR, so every reader lands on
		// the same home. Anything else (env, profile, global, default) depends
		// on the reading process: refuse loudly instead of trusting its env.
		resolved, source := GetClaudeConfigDirSourceForInstance(inst)
		if source != "group" && source != "conductor" {
			return "", blankClaudeAccountError(inst)
		}
		dir = cleanConfigDir(resolved)
		home = fmt.Sprintf("the %s's Claude home (blank account)", source)
	default:
		// No Claude account is configured: the resolved home is the only home
		// (an account-less install), so a blank account is not ambiguous.
		dir = cleanConfigDir(GetClaudeConfigDirForInstance(inst))
		home = "the only Claude home (no accounts configured)"
	}
	if dir == "" {
		return "", fmt.Errorf("source Claude config dir is empty")
	}
	projects := filepath.Join(dir, "projects")
	name := sid + ".jsonl"

	// 1. Claude's own report, inside this account only.
	if path, ok := recordedExactTranscript(inst.ClaudeTranscriptPath, projects, name); ok {
		return path, nil
	}

	// 2. The canonical spellings of the recorded working dir.
	candidates, err := claudeExactCandidatePaths(inst, dir)
	if err != nil {
		return "", err
	}
	var skipped []string
	unsafeCanonical := false
	tried := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		tried = append(tried, filepath.Base(filepath.Dir(candidate)))
		if _, statErr := os.Lstat(candidate); statErr != nil {
			if absentPathErr(statErr) {
				continue
			}
			return "", fmt.Errorf("inspect %s: %w", candidate, statErr)
		}
		if err := ensureNoSymlinkPath(candidate); err != nil {
			skipped = append(skipped, err.Error())
			unsafeCanonical = true
			continue
		}
		if regularNonSymlinkFile(candidate) {
			return candidate, nil
		}
	}

	// 3. Every real project dir of this account, by exact file name. For a
	// multi-repo session Claude keys the transcript by the launch cwd
	// (EffectiveWorkingDir); a copy keyed by the display ProjectPath is a known
	// stale neighbour and is never evidence.
	matches, scanned, scanSkipped, err := scanProjectsForExactTranscript(projects, name)
	if err != nil {
		return "", fmt.Errorf("scan %s for %s (%s): %w", projects, name, home, err)
	}
	skipped = append(skipped, scanSkipped...)
	if excluded := displayProjectKeysToExclude(inst); len(excluded) > 0 {
		kept := matches[:0]
		for _, m := range matches {
			if excluded[filepath.Base(filepath.Dir(m))] {
				skipped = append(skipped, "display ProjectPath key (not the launch cwd): "+filepath.Dir(m))
				continue
			}
			kept = append(kept, m)
		}
		matches = kept
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		dirs := make([]string, 0, len(matches))
		for _, m := range matches {
			dirs = append(dirs, filepath.Base(filepath.Dir(m)))
		}
		return "", fmt.Errorf("%w for %s in %s (config dir %s): %d real project dirs hold it (%s); refusing to guess",
			errAmbiguousClaudeSource, name, home, dir, len(matches), strings.Join(dirs, ", "))
	}

	msg := fmt.Sprintf("%s (config dir %s) has no real %s: tried %s; scanned %d project dir(s) under %s",
		home, dir, name, strings.Join(uniqueStrings(tried), ", "), scanned, projects)
	if len(skipped) > 0 {
		msg += "; refused (symlink or not the launch cwd): " + strings.Join(skipped, "; ")
	}
	if elsewhere := exactTranscriptLocations(cfg, account, name); len(elsewhere) > 0 {
		msg += "; the exact ID exists under " + strings.Join(elsewhere, ", ") +
			" (not used: a source is never borrowed from another account)"
	}
	if unsafeCanonical {
		// The recorded working dir's own transcript exists only through a
		// symlink: an unsafe source, not a missing one.
		return "", fmt.Errorf("%w: %s", errUnsafeClaudeSource, msg)
	}
	return "", fmt.Errorf("%w for %s: %s", errNoExactContextArtifact, name, msg)
}

// claudeSourceResumesHere refuses a native Claude switch whose exact source is
// keyed to a project dir the restarted session will not resume in. The switch
// installs the copy under the source's own key; the restart looks only under
// EffectiveWorkingDir's key, finds nothing and starts an empty conversation
// while the switch reports it migrated. That is worse than the refusal it
// replaces. The exact-ID scan finds such sources (a session that moved into a
// worktree before its record followed it), so the guard is required.
func claudeSourceResumesHere(inst *Instance, source string) error {
	key := filepath.Base(filepath.Dir(source))
	if claudeProjectKeysFor(inst.EffectiveWorkingDir())[key] {
		return nil
	}
	keyedTo := ""
	if cwd := strings.TrimSpace(inst.ClaudeTranscriptCwd); cwd != "" && claudeProjectKeysFor(cwd)[key] {
		keyedTo = fmt.Sprintf(" (Claude keyed it to %s)", cwd)
	}
	return fmt.Errorf("the exact transcript is keyed to projects/%s%s, but the session resumes in %s, where a restarted session would not find it and would start an empty conversation; nothing was journaled or copied. Let the session run a turn so its record follows it, or set the path explicitly (agent-deck session set %s path <dir>), then retry",
		key, keyedTo, inst.EffectiveWorkingDir(), inst.ID)
}

// blankClaudeAccountError explains, loudly, why a blank-account session has
// no exact source, and where its exact ID actually lives.
func blankClaudeAccountError(inst *Instance) error {
	ambientDir, source := GetClaudeConfigDirSourceForInstance(inst)
	cfg, _ := LoadUserConfig()
	name := strings.TrimSpace(inst.ClaudeSessionID) + ".jsonl"
	msg := fmt.Sprintf("session %s (%q) has no recorded account; its source transcript is not taken from the config dir this process happens to resolve (here %s, via %s), and the default seat is never assumed",
		inst.ID, inst.Title, cleanConfigDir(ambientDir), source)
	found := exactTranscriptLocations(cfg, "", name)
	switch {
	case len(found) == 1:
		msg += "; the exact transcript exists under " + found[0] +
			fmt.Sprintf("; record the account it runs under first (agent-deck session set %s account %s records it without copying anything), then switch", inst.ID, accountOfLocation(found[0]))
	case len(found) > 1:
		msg += "; the exact transcript exists under several accounts (" + strings.Join(found, ", ") + "); decide which one the session runs under and record it before switching"
	default:
		msg += "; no configured account holds its exact transcript"
	}
	return fmt.Errorf("%w: %s", ErrClaudeSourceAccountBlank, msg)
}

// recordedExactTranscript accepts a recorded transcript path only when it is
// exactly <projects>/<one dir>/<name>, a real regular file reached through
// real directories.
func recordedExactTranscript(recorded, projects, name string) (string, bool) {
	recorded = strings.TrimSpace(recorded)
	if recorded == "" || !filepath.IsAbs(recorded) {
		return "", false
	}
	recorded = filepath.Clean(recorded)
	if filepath.Base(recorded) != name || filepath.Dir(filepath.Dir(recorded)) != projects {
		return "", false
	}
	if ensureNoSymlinkPath(recorded) != nil || !regularNonSymlinkFile(recorded) {
		return "", false
	}
	return recorded, true
}

// scanProjectsForExactTranscript lists <projects>/<dir>/<name> for every real
// (non-symlink) project dir, reporting how many dirs were scanned and which
// symlinked dirs holding the name were skipped.
func scanProjectsForExactTranscript(projects, name string) (matches []string, scanned int, skipped []string, err error) {
	if err := ensureNoSymlinkPath(projects); err != nil {
		return nil, 0, nil, err
	}
	entries, err := os.ReadDir(projects)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil, nil
		}
		return nil, 0, nil, err
	}
	for _, entry := range entries {
		dir := filepath.Join(projects, entry.Name())
		info, statErr := os.Lstat(dir)
		if statErr != nil {
			if absentPathErr(statErr) {
				continue // removed since the listing
			}
			return nil, scanned, skipped, fmt.Errorf("inspect %s: %w", dir, statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				skipped = append(skipped, "path component is a symlink: "+dir)
			}
			continue
		}
		if !info.IsDir() {
			continue
		}
		scanned++
		candidate := filepath.Join(dir, name)
		cinfo, cerr := os.Lstat(candidate)
		if cerr != nil {
			if absentPathErr(cerr) {
				continue
			}
			return nil, scanned, skipped, fmt.Errorf("inspect %s: %w", candidate, cerr)
		}
		if cinfo.Mode().IsRegular() {
			matches = append(matches, candidate)
		}
	}
	sort.Strings(matches)
	return matches, scanned, skipped, nil
}

// exactTranscriptLocations names, for diagnostics only, every configured
// Claude account other than except whose real project dirs hold name, as
// "account <a> (projects/<dir>)". Nothing found here is ever used as a source.
func exactTranscriptLocations(cfg *UserConfig, except, name string) []string {
	var out []string
	dirs := ConfiguredClaudeAccountDirs(cfg)
	accounts := make([]string, 0, len(dirs))
	for account := range dirs {
		accounts = append(accounts, account)
	}
	sort.Strings(accounts)
	seen := map[string]bool{}
	for _, account := range accounts {
		if account == except {
			continue
		}
		projects := filepath.Join(dirs[account], "projects")
		matches, _, _, err := scanProjectsForExactTranscript(projects, name)
		if err != nil {
			continue
		}
		for _, m := range matches {
			// Two account names sharing one home would list the same file twice.
			if real, err := filepath.EvalSymlinks(m); err == nil {
				if seen[real] {
					continue
				}
				seen[real] = true
			}
			out = append(out, fmt.Sprintf("account %s (projects/%s)", account, filepath.Base(filepath.Dir(m))))
		}
	}
	return out
}

// displayProjectKeysToExclude returns the project-dir names keyed by the
// display ProjectPath when it differs from the launch cwd (multi-repo), in
// every spelling claudeExactCandidatePaths would produce for it.
func displayProjectKeysToExclude(inst *Instance) map[string]bool {
	project := strings.TrimSpace(inst.ProjectPath)
	if project == "" || filepath.Clean(project) == filepath.Clean(strings.TrimSpace(inst.EffectiveWorkingDir())) {
		return nil
	}
	probe := &Instance{ProjectPath: project, ClaudeSessionID: inst.ClaudeSessionID}
	paths, err := claudeExactCandidatePaths(probe, string(filepath.Separator))
	if err != nil {
		return nil
	}
	out := make(map[string]bool, len(paths))
	for _, p := range paths {
		out[filepath.Base(filepath.Dir(p))] = true
	}
	return out
}

// accountOfLocation extracts <a> from "account <a> (projects/<dir>)".
func accountOfLocation(location string) string {
	rest := strings.TrimPrefix(location, "account ")
	if i := strings.Index(rest, " ("); i >= 0 {
		return rest[:i]
	}
	return rest
}

func regularNonSymlinkFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
