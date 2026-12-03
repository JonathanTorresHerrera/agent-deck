package session

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// ErrRecordAccountMismatch is returned when Claude's own hook shows that a
// session writes its transcript under another configured account than the
// one its record names. A start would resume, and a switch would copy, the
// stale copy the record's account holds, so both refuse until the record is
// fixed. Test for it with errors.Is.
var ErrRecordAccountMismatch = errors.New("session record names another account than its transcript")

// claudeTranscriptElsewhere reports the configured account, other than the
// one inst's record names, whose projects dir holds the transcript Claude's
// hook last recorded for inst (inst.ClaudeTranscriptPath), and that path.
//
// ok is true only when that is positive:
//   - inst is Claude-compatible, has a session ID, and its record names an
//     account configured with a Claude config dir;
//   - the recorded path is absolute, named <ClaudeSessionID>.jsonl, and a
//     regular file (not a symlink);
//   - its projects dir (two levels up), through symlinks, is the projects dir
//     of another configured account and not the record account's own (two
//     accounts may share one config dir).
//
// Accounts that share one real projects dir are told apart by name: the first
// in sorted order is returned. A path it can't attribute (unset, relative,
// another spelling, gone, outside every account) never trips it.
//
// The native switch checks it before it exports (provenClaudeSource), through
// checkRecordAccountMatchesTranscript. Start, restart and StartWithMessage are
// to call that too, under the switch lock and before they spawn.
//
//	func claudeTranscriptElsewhere(cfg *UserConfig, inst *Instance) (account, path string, ok bool)
func claudeTranscriptElsewhere(cfg *UserConfig, inst *Instance) (account, path string, ok bool) {
	if cfg == nil || inst == nil || !IsClaudeCompatible(inst.Tool) {
		return "", "", false
	}
	record, sid := strings.TrimSpace(inst.Account), strings.TrimSpace(inst.ClaudeSessionID)
	path = strings.TrimSpace(inst.ClaudeTranscriptPath)
	if record == "" || path == "" || !filepath.IsAbs(path) || validateExactSessionID(sid) != nil {
		return "", "", false
	}
	path = filepath.Clean(path)
	if filepath.Base(path) != sid+".jsonl" || !regularNonSymlinkFile(path) {
		return "", "", false
	}
	dirs := ConfiguredClaudeAccountDirs(cfg)
	recordDir, configured := dirs[record]
	if !configured {
		return "", "", false
	}
	written, err := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(path)))
	if err != nil {
		return "", "", false
	}
	written = filepath.Clean(written)
	if realProjectsDir(recordDir) == written {
		return "", "", false
	}
	names := make([]string, 0, len(dirs))
	for name := range dirs {
		if name != record {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if realProjectsDir(dirs[name]) == written {
			return name, path, true
		}
	}
	return "", "", false
}

// checkRecordAccountMatchesTranscript returns ErrRecordAccountMismatch, with
// what to do about it, when claudeTranscriptElsewhere attributes inst's
// transcript to another account than its record names, and nil otherwise.
//
//	func checkRecordAccountMatchesTranscript(cfg *UserConfig, inst *Instance) error
func checkRecordAccountMatchesTranscript(cfg *UserConfig, inst *Instance) error {
	account, path, ok := claudeTranscriptElsewhere(cfg, inst)
	if !ok {
		return nil
	}
	return fmt.Errorf("%w: the hook says this session writes %s under account %s, but the record says %s; fix the record first (`agent-deck session set %s account %s`, record-only when %s's copy holds everything)",
		ErrRecordAccountMismatch, path, account, inst.Account, inst.ID, account, account)
}

// realProjectsDir is configDir's projects dir through symlinks, or "" when it
// can't be resolved.
func realProjectsDir(configDir string) string {
	if configDir == "" {
		return ""
	}
	real, err := filepath.EvalSymlinks(filepath.Join(configDir, "projects"))
	if err != nil {
		return ""
	}
	return filepath.Clean(real)
}
