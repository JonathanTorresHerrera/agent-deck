package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrRecordAccountMismatch is returned when Claude's own hook shows that a
// session writes its transcript under another configured account than the
// one its record names: always while the session runs, and once it is stopped
// only when the record's own copy does not hold that transcript. A switch
// would copy the stale copy the record's account holds, so it refuses until
// the record is fixed. Test for it with errors.Is.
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
// checkRecordAccountMatchesTranscript. Start, restart and StartWithMessage do
// not: their superset selection (claude_resume_source.go) installs the newest
// copy into the record's account before the resume, or refuses diverged ones.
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
	// The hook path is only where Claude last wrote. A switch made before the
	// path moved with the account leaves it naming a copy that the record's own
	// copy, the one the switch exports, may hold byte for byte. For a stopped
	// session nothing is lost then, so the switch goes on: nothing writes while
	// the switch holds the session's lock, which starts take too. A running
	// session may be writing to the hook's copy right now, and the switch
	// exports the record's copy again only after the stop, so it refuses.
	if !nativeSwitchRunning(inst) && recordCopyHoldsTranscript(inst, path) {
		return nil
	}
	return fmt.Errorf("%w: the hook says this session writes %s under account %s, but the record says %s; fix the record first (`agent-deck session set %s account %s`, record-only when %s's copy holds everything), or stop the session and start it once: its start installs the newest copy into account %s",
		ErrRecordAccountMismatch, path, account, inst.Account, inst.ID, account, account, inst.Account)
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

// recordCopyHoldsTranscript reports whether the copy in inst's record account
// (locateExactClaudeSource, what a native switch exports) holds the transcript
// at path: the same bytes, those bytes as a strict prefix, or, for copies
// whose bytes differ, the uuid of its last conversation record (the rule
// superset selection installs by, claudeCopyHoldsLastRecord). Any error, a
// missing copy, or anything but two regular files is false.
func recordCopyHoldsTranscript(inst *Instance, path string) bool {
	own, err := locateExactClaudeSource(inst)
	if err != nil {
		return false
	}
	ownInfo, err := os.Lstat(own)
	if err != nil || !ownInfo.Mode().IsRegular() {
		return false
	}
	pathInfo, err := os.Lstat(path)
	if err != nil || !pathInfo.Mode().IsRegular() {
		return false
	}
	if ownInfo.Size() == pathInfo.Size() {
		a, errA := sha256File(own)
		b, errB := sha256File(path)
		if errA == nil && errB == nil && a == b {
			return true
		}
	} else if held, err := strictBytePrefix(path, own); err == nil && held {
		return true
	}
	return claudeCopyHoldsLastRecord(own, path)
}
