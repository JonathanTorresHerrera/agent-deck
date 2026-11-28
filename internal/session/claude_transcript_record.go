package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

const (
	toolDataClaudeTranscriptPath = "claude_transcript_path"
	toolDataClaudeTranscriptCwd  = "claude_transcript_cwd"
)

// TranscriptRecordResult reports what RecordClaudeTranscriptLocation changed.
type TranscriptRecordResult struct {
	// Found is true when this storage holds the instance.
	Found bool
	// Recorded is true when the stored record changed.
	Recorded bool
	// MovedFrom is the previous ProjectPath when the record followed the
	// session to the directory Claude re-keyed its transcript to ("" when the
	// path did not move).
	MovedFrom string
}

// RecordClaudeTranscriptLocation records, from Claude's own hook payload, where
// this session's transcript is written and the cwd it is keyed to
// (WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01 item 4).
//
// A session that moves into a worktree (EnterWorktree, /cd) can be re-keyed
// there by Claude while the deck still records the main checkout; the switch
// preflight then looked in the wrong project dir and a restart resumed from
// the wrong cwd. Only a report that is provably this session's main
// conversation is accepted: the bound Claude session id, a transcript named
// <id>.jsonl directly under a "projects/<dir>" of a Claude home, existing as a
// real regular file. The cwd is recorded only when the transcript's project
// dir IS that cwd's key.
//
// When it is, and the cwd is the main checkout or a linked worktree of the
// SAME repository as the recorded path (not a multi-repo session), the record
// keeps that path: ProjectPath follows Claude's key, so restart, resume and the
// exact-source resolver all look where the transcript actually is. This is the
// inverse of the #1729 failure (a cd that did NOT re-key the transcript must
// never move the path) and keeps that guard intact: a cwd that is not the
// transcript's key is never followed, and SyncInstanceCwd is unchanged.
// WorktreePath/WorktreeBranch (deck-owned worktree cleanup) are not touched.
func (s *Storage) RecordClaudeTranscriptLocation(id, sessionID, transcriptPath, cwd string) (TranscriptRecordResult, error) {
	var res TranscriptRecordResult
	sessionID = strings.TrimSpace(sessionID)
	transcriptPath = strings.TrimSpace(transcriptPath)
	cwd = strings.TrimSpace(cwd)
	if id == "" || sessionID == "" || transcriptPath == "" || !filepath.IsAbs(transcriptPath) {
		return res, nil
	}
	transcriptPath = filepath.Clean(transcriptPath)
	if validateExactSessionID(sessionID) != nil || filepath.Base(transcriptPath) != sessionID+".jsonl" ||
		filepath.Base(filepath.Dir(filepath.Dir(transcriptPath))) != "projects" {
		return res, nil
	}
	if ensureNoSymlinkPath(transcriptPath) != nil || !regularNonSymlinkFile(transcriptPath) {
		return res, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return res, fmt.Errorf("storage database not initialized")
	}
	row, err := s.db.LoadInstanceByID(id)
	if err != nil {
		return res, err
	}
	if row == nil {
		return res, nil
	}
	res.Found = true
	if !IsClaudeCompatible(row.Tool) || readToolDataString(row.ToolData, "claude_session_id") != sessionID {
		return res, nil
	}

	keyed := ""
	if cwd != "" && filepath.IsAbs(cwd) && claudeProjectKeysFor(cwd)[filepath.Base(filepath.Dir(transcriptPath))] {
		keyed = filepath.Clean(cwd)
	}
	move := keyed != "" && filepath.Clean(row.ProjectPath) != keyed && !readToolDataBool(row.ToolData, "multi_repo_enabled") &&
		isDir(keyed) && sameGitRepository(row.ProjectPath, keyed)
	if !move && readToolDataString(row.ToolData, toolDataClaudeTranscriptPath) == transcriptPath &&
		readToolDataString(row.ToolData, toolDataClaudeTranscriptCwd) == keyed {
		return res, nil
	}

	original := statedb.CloneInstanceRow(row)
	row.ToolData = setToolDataStrings(row.ToolData, map[string]string{
		toolDataClaudeTranscriptPath: transcriptPath,
		toolDataClaudeTranscriptCwd:  keyed,
	})
	if move {
		res.MovedFrom = row.ProjectPath
		row.ProjectPath = keyed
	}
	if _, err := s.db.MergeInstanceSnapshots([]statedb.InstanceSnapshot{{Original: original, Stored: original, Desired: row}}, nil); err != nil {
		return TranscriptRecordResult{}, fmt.Errorf("persist Claude transcript location for %s: %w", id, err)
	}
	_ = s.db.Touch()
	res.Recorded = true
	return res, nil
}

// claudeProjectKeysFor returns every project-dir name Claude may key dir by:
// the distro spelling and, under WSL, the host spellings claude.exe uses.
func claudeProjectKeysFor(dir string) map[string]bool {
	probe := &Instance{ProjectPath: dir, ClaudeSessionID: "probe"}
	paths, err := claudeExactCandidatePaths(probe, string(filepath.Separator))
	if err != nil {
		return nil
	}
	keys := make(map[string]bool, len(paths))
	for _, p := range paths {
		keys[filepath.Base(filepath.Dir(p))] = true
	}
	return keys
}

// sameGitRepository reports whether a and b belong to one repository: the
// main checkout and its linked worktrees share one common git dir. It reads
// the .git file/dir layout directly instead of running git, because a
// worktree created by claude.exe (Windows git) names a D:/... gitdir that WSL
// git cannot resolve.
func sameGitRepository(a, b string) bool {
	ca, okA := gitCommonDir(a)
	cb, okB := gitCommonDir(b)
	return okA && okB && ca == cb
}

// gitCommonDir walks up from dir to the first .git: a directory (main
// checkout) is the common dir; a file (linked worktree) names its gitdir,
// whose commondir file names the common dir.
func gitCommonDir(dir string) (string, bool) {
	d := filepath.Clean(dir)
	for {
		dotGit := filepath.Join(d, ".git")
		if info, err := os.Lstat(dotGit); err == nil {
			switch {
			case info.IsDir():
				return canonicalDir(dotGit), true
			case info.Mode().IsRegular() && info.Size() < 4096:
				data, err := os.ReadFile(dotGit)
				if err != nil {
					return "", false
				}
				gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
				if !ok {
					return "", false
				}
				gitdir = distroPathFromHost(strings.TrimSpace(gitdir))
				if !filepath.IsAbs(gitdir) {
					gitdir = filepath.Join(d, gitdir)
				}
				common := gitdir
				if raw, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
					c := distroPathFromHost(strings.TrimSpace(string(raw)))
					if !filepath.IsAbs(c) {
						c = filepath.Join(gitdir, c)
					}
					common = c
				}
				return canonicalDir(common), true
			default:
				return "", false
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", false
		}
		d = parent
	}
}

// distroPathFromHost reads a Windows drive path (D:/x or D:\x) as the WSL
// mount path (/mnt/d/x). Anything else is returned unchanged.
func distroPathFromHost(p string) string {
	if len(p) >= 3 && isASCIILetter(p[0]) && p[1] == ':' && (p[2] == '/' || p[2] == '\\') {
		return "/mnt/" + strings.ToLower(p[:1]) + "/" + strings.ReplaceAll(p[3:], `\`, "/")
	}
	return p
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// ReadClaudeTranscriptPathFromToolData extracts the recorded transcript path.
func ReadClaudeTranscriptPathFromToolData(td json.RawMessage) string {
	return readToolDataString(td, toolDataClaudeTranscriptPath)
}

// ReadClaudeTranscriptCwdFromToolData extracts the recorded transcript cwd.
func ReadClaudeTranscriptCwdFromToolData(td json.RawMessage) string {
	return readToolDataString(td, toolDataClaudeTranscriptCwd)
}

func readToolDataString(td json.RawMessage, key string) string {
	var s string
	readToolDataValue(td, key, &s)
	return s
}

func readToolDataBool(td json.RawMessage, key string) bool {
	var b bool
	readToolDataValue(td, key, &b)
	return b
}

func readToolDataValue(td json.RawMessage, key string, into any) {
	if len(td) == 0 {
		return
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(td, &m) != nil {
		return
	}
	if raw, ok := m[key]; ok {
		_ = json.Unmarshal(raw, into)
	}
}

// setToolDataStrings sets each key explicitly (an empty value is written as
// "" so MergeToolDataExtras honours it as a clear).
func setToolDataStrings(td json.RawMessage, values map[string]string) json.RawMessage {
	m := map[string]json.RawMessage{}
	if len(td) > 0 {
		_ = json.Unmarshal(td, &m)
	}
	for k, v := range values {
		raw, _ := json.Marshal(v)
		m[k] = raw
	}
	out, err := json.Marshal(m)
	if err != nil {
		return td
	}
	return out
}
