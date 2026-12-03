package session

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Codex resume-source guard (WO-DECK-RESUME-STALE-01, item 6).
//
// A Codex conversation can have a rollout copy in several Codex homes: the
// native account switch copies the rollout verbatim to the same relative path
// in the new home. A restart used to resume whatever copy sat in the target
// home, without comparing copies, so a stale copy could be resumed and fork the
// conversation.
//
// Codex appends to the rollout it resumes. RolloutRecorder's Resume arm opens
// the existing file read+append, never create or truncate
// (codex-rs/rollout/src/recorder.rs, open_rollout_for_append, at rust-v0.158.0
// and rust-v0.171.0); at most it first adds a '\n' to a torn last line. So the
// copies of one conversation that never forked are byte prefixes of each
// other, and the newest is the copy every other copy is a byte prefix of. A
// byte prefix keeps every offset into the old file valid in the new one.
//
// Selection never decides by size, mtime or newest event alone:
//   - one copy contains every other one: it is resumed, installed into the
//     target home first when it lives elsewhere;
//   - no copy contains all the others, the session_meta lines conflict, or one
//     home holds two live copies: the start is refused;
//   - the only superset is archived: refused until it is unarchived.
//
// Selection is read-only and may run anywhere (the guard). Only
// reconcileCodexResumeSource writes, under the destination's .switch-install
// lock, after re-selecting under that lock.
//
// Undecidable: a thread/revert moves a thread to a new rollout file
// (rollout-<ts>-<thread>_<rollout>.jsonl, whose session_meta names a
// history_base), and a cold rollout can be compressed to .jsonl.zst. Neither is
// byte-comparable with a plain copy, so when any candidate home holds one, or a
// copy's session_meta names a history_base, selection steps aside: no install,
// no divergence refusal, and only today's single-home checks on the target
// apply.

// codexResumeVerdict is what selection decided for one conversation id.
type codexResumeVerdict int

const (
	// codexResumeNotApplicable: not a locally resolvable Codex session with an id.
	codexResumeNotApplicable codexResumeVerdict = iota
	// codexResumeNoCopies: no rollout for the id in any candidate home.
	codexResumeNoCopies
	// codexResumeUndecidable: a copy that cannot be compared byte for byte
	// exists; today's checks on the target home apply.
	codexResumeUndecidable
	// codexResumeTargetCurrent: the target home's rollout already contains
	// every other copy. Nothing to do.
	codexResumeTargetCurrent
	// codexResumeInstall: a live rollout in another home contains every other
	// copy; reconcile installs it into the target home.
	codexResumeInstall
	// codexResumeDivergent: no copy contains all the others, the copies'
	// session_meta lines conflict, or one home holds two live copies.
	codexResumeDivergent
	// codexResumeRefused: the only superset is archived, or the chosen copy is
	// not a verified main thread for this session.
	codexResumeRefused
)

func (v codexResumeVerdict) String() string {
	switch v {
	case codexResumeNotApplicable:
		return "not_applicable"
	case codexResumeNoCopies:
		return "no_copies"
	case codexResumeUndecidable:
		return "undecidable"
	case codexResumeTargetCurrent:
		return "target_current"
	case codexResumeInstall:
		return "install"
	case codexResumeDivergent:
		return "divergent"
	case codexResumeRefused:
		return "refused"
	}
	return fmt.Sprintf("verdict_%d", int(v))
}

// Divergence reasons carried by CodexResumeDivergenceError.
const (
	codexDivergedCopies      = "diverged"
	codexConflictingHeads    = "conflicting session_meta"
	codexAmbiguousLiveCopies = "ambiguous"
)

// codexRolloutCopy is one exact rollout file for the conversation id.
type codexRolloutCopy struct {
	Home     string // candidate CODEX_HOME holding the copy
	Path     string // lexical path under Home
	RealPath string // filepath.EvalSymlinks(Path); a file is listed at most once live and once archived
	Rel      string // Path relative to Home (sessions/YYYY/MM/DD/rollout-<ts>-<id>.jsonl)
	Archived bool   // found under archived_sessions
	InTarget bool   // Home is the target home
	Size     int64
	ModTime  time.Time

	// Head is the parsed session_meta line (readCodexRolloutHead); HeadOK is
	// false when the first line is missing, torn or not session_meta.
	Head   codexRolloutHead
	HeadOK bool
	// HeadLen and HeadSum describe the exact first line, '\n' included. HeadLen
	// is 0 when the file has no complete first line.
	HeadLen int64
	HeadSum [32]byte
	// HistoryBase: session_meta names a history_base, so the rollout's history
	// is not self-contained.
	HistoryBase bool
}

// codexRolloutOther is a rollout for the id that cannot be compared byte for
// byte with a plain copy: a reverted thread's continuation file or a
// compressed (.jsonl.zst) rollout.
type codexRolloutOther struct {
	Path    string
	Size    int64
	ModTime time.Time
}

// codexRolloutCollection is everything collection found for one id.
type codexRolloutCollection struct {
	TargetHome   string
	Homes        []string
	Copies       []codexRolloutCopy
	Uncomparable []codexRolloutOther
}

// codexResumeSourcePlan is selection's result for one conversation id.
type codexResumeSourcePlan struct {
	SessionID    string
	TargetHome   string
	Homes        []string
	Copies       []codexRolloutCopy
	Uncomparable []codexRolloutOther
	// Target is the copy a resume in the target home reads (the first live
	// exact match there, as codexRolloutPathInHome picks it), nil if none.
	Target *codexRolloutCopy
	// Superset contains every other copy; nil unless TargetCurrent or Install
	// (or Refused because it is archived or not a main thread).
	Superset *codexRolloutCopy
	// InstallPath is where reconcile writes; "" unless Verdict == Install. It
	// is the target's own copy when there is one, else the superset's relative
	// path under the target home.
	InstallPath string
	Verdict     codexResumeVerdict
	// Missing maps a copy's path to the other copies it does not contain.
	Missing map[string][]string

	err         error
	fingerprint string
}

// Err is the refusal this plan carries, nil when the resume may go ahead.
func (p *codexResumeSourcePlan) Err() error {
	if p == nil {
		return nil
	}
	return p.err
}

// ErrCodexResumeSourceDivergent marks a refusal because the copies of one
// Codex conversation cannot be ordered: no copy contains all the others.
var ErrCodexResumeSourceDivergent = errors.New("codex rollout copies have diverged")

// CodexResumeDivergenceError names every copy, so an operator can keep the
// one they want and move the others aside.
type CodexResumeDivergenceError struct {
	SessionID  string
	TargetHome string
	// Reason is "diverged", "conflicting session_meta" or "ambiguous".
	Reason  string
	Copies  []codexRolloutCopy
	Missing map[string][]string
}

func (e *CodexResumeDivergenceError) Error() string {
	var b strings.Builder
	switch e.Reason {
	case codexConflictingHeads:
		fmt.Fprintf(&b, "refusing Codex recovery: rollout %s has copies with conflicting session_meta: ", e.SessionID)
	case codexAmbiguousLiveCopies:
		fmt.Fprintf(&b, "refusing Codex recovery: rollout %s has more than one live copy in one Codex home: ", e.SessionID)
	default:
		fmt.Fprintf(&b, "refusing Codex recovery: rollout %s has diverged copies and none contains the others: ", e.SessionID)
	}
	for k, c := range e.Copies {
		if k > 0 {
			b.WriteString("; ")
		}
		b.WriteString(c.Path)
		b.WriteString(" (")
		b.WriteString(codexHumanSize(c.Size))
		if c.InTarget {
			b.WriteString(", target home")
		}
		if c.Archived {
			b.WriteString(", archived")
		}
		if lacks := e.Missing[c.Path]; len(lacks) > 0 {
			b.WriteString(", lacks ")
			b.WriteString(strings.Join(lacks, ", "))
		}
		b.WriteString(")")
	}
	b.WriteString(". Keep the copy you want and rename every other copy listed to <its name>.diverged-<YYYYMMDD-HHMMSS> (renamed copies are ignored), then start the session again.")
	return b.String()
}

func (e *CodexResumeDivergenceError) Unwrap() error { return ErrCodexResumeSourceDivergent }

// errCodexNotMainThread keeps the existing guard's wording.
var errCodexNotMainThread = errors.New("refusing Codex recovery: recorded conversation is not a verified main thread for this session")

const (
	// codexHeadLineLimit bounds the session_meta line held in memory.
	codexHeadLineLimit = 64 << 20
	// codexTailProbe is the final window of a copy compared before the full
	// stream: a fork almost always differs there, so most refusals stop early.
	codexTailProbe = 64 << 10
	// codexCompareChunk is the streaming comparison buffer per file.
	codexCompareChunk = 1 << 20
	// codexResumeInstallLockWait bounds the wait for the .switch-install lock.
	codexResumeInstallLockWait = 30 * time.Second
	// codexResumeInstallAttempts bounds re-locking when the install path moves.
	codexResumeInstallAttempts = 3
)

// codexResumeMemo holds each instance's last plan, keyed by instance ID. A plan
// is reused only while its stat fingerprint is unchanged: any append changes a
// size or mtime and forces a fresh selection. Install always re-selects under
// the lock, so a stale memo can never cause a write.
var codexResumeMemo sync.Map // instance ID -> *codexResumeSourcePlan

// codexResumeCandidateHomes lists the Codex homes to search, deduped by their
// resolved path: the target (the home the launch exports), the live process's
// home, every profile's codex config_dir, [codex].config_dir, $CODEX_HOME and
// ~/.codex. Same enumeration as RecallRoots.
func codexResumeCandidateHomes(cfg *UserConfig, inst *Instance) []string {
	var homes []string
	seen := map[string]bool{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		dir = filepath.Clean(ExpandPath(dir))
		if !filepath.IsAbs(dir) {
			return
		}
		key := resolveCanonical(dir)
		if seen[key] {
			return
		}
		seen[key] = true
		homes = append(homes, dir)
	}
	add(inst.getCodexHomeDir())
	add(inst.ResolvedCodexHome())
	if cfg != nil {
		names := make([]string, 0, len(cfg.Profiles))
		for name := range cfg.Profiles {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			add(cfg.GetProfileCodexConfigDir(name))
		}
		add(cfg.Codex.ConfigDir)
	}
	add(os.Getenv("CODEX_HOME"))
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		add(filepath.Join(home, ".codex"))
	}
	return homes
}

type codexRolloutNameKind int

const (
	codexRolloutNotForID codexRolloutNameKind = iota
	codexRolloutExactName
	codexRolloutUncomparableName
)

// classifyCodexRolloutName sorts a file name found for id. Exact is
// rollout-<ts>-<id>.jsonl, the name codexRolloutPathInHome globs for.
// Uncomparable is a reverted thread's continuation (rollout-<ts>-<id>_<rollout>.jsonl)
// or any compressed .jsonl.zst rollout of the id. Everything else (agent-deck's
// .bak-, .pre-resume-, .pre-switch-, .diverged-, .tmp- and lock files) is
// not a rollout.
func classifyCodexRolloutName(name, id string) codexRolloutNameKind {
	if !strings.HasPrefix(name, "rollout-") {
		return codexRolloutNotForID
	}
	plain := strings.TrimSuffix(name, ".zst")
	compressed := plain != name
	if !strings.HasSuffix(plain, ".jsonl") {
		return codexRolloutNotForID
	}
	core := strings.TrimSuffix(plain, ".jsonl")
	switch {
	case strings.HasSuffix(core, "-"+id):
		if compressed {
			return codexRolloutUncomparableName
		}
		return codexRolloutExactName
	case strings.Contains(core, "-"+id+"_"):
		return codexRolloutUncomparableName
	}
	return codexRolloutNotForID
}

// codexRolloutPathsInHome returns every rollout for id under home: all exact
// live matches (sessions/YYYY/MM/DD), not just the first; all exact archived
// matches (archived_sessions); and the uncomparable ones (reverted
// continuations and compressed rollouts) from both trees. A directory that
// exists but cannot be read is an error, not an empty match: it may hold the
// newest copy.
func codexRolloutPathsInHome(id, home string) (live, archived, uncomparable []string, err error) {
	id = strings.TrimSpace(id)
	home = strings.TrimSpace(home)
	if id == "" || home == "" {
		return nil, nil, nil, nil
	}
	home = ExpandPath(home)
	name := "rollout-*" + id + "*"
	if _, err := filepath.Match(name, ""); err != nil {
		return nil, nil, nil, fmt.Errorf("locate Codex rollouts: %w", err)
	}
	trees := []struct {
		root     string
		depth    int
		archived bool
	}{
		{filepath.Join(home, "sessions"), 3, false},
		{filepath.Join(home, "archived_sessions"), 0, true},
		{filepath.Join(home, "archived_sessions"), 3, true},
	}
	for _, tree := range trees {
		matches, err := codexMatchRollouts(tree.root, tree.depth, name)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, m := range matches {
			switch classifyCodexRolloutName(filepath.Base(m), id) {
			case codexRolloutExactName:
				if tree.archived {
					archived = append(archived, m)
				} else {
					live = append(live, m)
				}
			case codexRolloutUncomparableName:
				uncomparable = append(uncomparable, m)
			}
		}
	}
	return live, archived, uncomparable, nil
}

// codexMatchRollouts returns the paths filepath.Glob returns for
// root/*/.../*/pattern with depth "*" levels, in the same order: it follows
// symlinked directories and skips entries that are not directories. Glob
// ignores I/O errors, so an unreadable directory looked empty; here only a
// missing one is empty, and any other failure to read one is returned.
func codexMatchRollouts(root string, depth int, pattern string) ([]string, error) {
	dirs := []string{root}
	for level := 0; level <= depth; level++ {
		var next []string
		for _, dir := range dirs {
			entries, err := codexReadRolloutDir(dir)
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				if level == depth {
					if ok, _ := filepath.Match(pattern, e.Name()); !ok {
						continue
					}
				}
				next = append(next, filepath.Join(dir, e.Name()))
			}
		}
		dirs = next
	}
	return dirs, nil
}

// codexReadRolloutDir lists dir, through a symlink, sorted by name. A missing
// path, or one that is not a directory, holds no rollouts.
func codexReadRolloutDir(dir string) ([]os.DirEntry, error) {
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return nil, nil
		}
		var entries []os.DirEntry
		if entries, err = os.ReadDir(dir); err == nil {
			return entries, nil
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return nil, fmt.Errorf("read Codex rollout directory %s: %w", dir, err)
}

// codexStatRollout returns the file info of a rollout candidate (through a
// symlink) and its real path; ok is false when it vanished or is not a regular
// file.
func codexStatRollout(path string) (info os.FileInfo, realPath string, ok bool, err error) {
	info, err = os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	if !info.Mode().IsRegular() {
		return nil, "", false, nil
	}
	realPath, err = filepath.EvalSymlinks(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	return info, filepath.Clean(realPath), true, nil
}

// collectCodexRolloutCopies stats every rollout for id in every candidate home.
// It reads no file content, so it is cheap enough to fingerprint the plan.
func collectCodexRolloutCopies(cfg *UserConfig, inst *Instance, id string) (*codexRolloutCollection, error) {
	if err := validateExactSessionID(id); err != nil {
		return nil, fmt.Errorf("invalid recorded conversation ID: %w", err)
	}
	target := filepath.Clean(ExpandPath(strings.TrimSpace(inst.getCodexHomeDir())))
	if target == "." || !filepath.IsAbs(target) {
		return nil, fmt.Errorf("target Codex home is unresolvable")
	}
	targetKey := resolveCanonical(target)
	col := &codexRolloutCollection{TargetHome: target, Homes: codexResumeCandidateHomes(cfg, inst)}
	// A file reached by several paths is listed once as a live copy and once
	// as an archived one, so a symlink in one home's archived_sessions cannot
	// hide the live copy it points to in a later home. The target home is
	// searched first, so a location there is never dropped for one elsewhere.
	// Two paths to one file are never compared byte for byte:
	// codexRolloutContains checks RealPath first.
	seen := map[string]bool{}   // every real path listed
	listed := map[string]bool{} // "<archived>|<real path>" of every copy listed
	for _, home := range col.Homes {
		inTarget := resolveCanonical(home) == targetKey
		live, archived, other, err := codexRolloutPathsInHome(id, home)
		if err != nil {
			return nil, err
		}
		for _, group := range []struct {
			paths    []string
			archived bool
		}{{live, false}, {archived, true}} {
			for _, p := range group.paths {
				info, realPath, ok, err := codexStatRollout(p)
				if err != nil {
					return nil, fmt.Errorf("inspect Codex rollout %s: %w", p, err)
				}
				key := fmt.Sprintf("%t|%s", group.archived, realPath)
				if !ok || listed[key] {
					continue
				}
				listed[key] = true
				seen[realPath] = true
				rel, relErr := filepath.Rel(home, p)
				if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					continue
				}
				col.Copies = append(col.Copies, codexRolloutCopy{
					Home: home, Path: p, RealPath: realPath, Rel: rel, Archived: group.archived,
					InTarget: inTarget, Size: info.Size(), ModTime: info.ModTime(),
				})
			}
		}
		for _, p := range other {
			info, realPath, ok, err := codexStatRollout(p)
			if err != nil {
				return nil, fmt.Errorf("inspect Codex rollout %s: %w", p, err)
			}
			if !ok || seen[realPath] {
				continue
			}
			seen[realPath] = true
			col.Uncomparable = append(col.Uncomparable, codexRolloutOther{Path: p, Size: info.Size(), ModTime: info.ModTime()})
		}
	}
	return col, nil
}

// fingerprint is a stat-only key for the memo: the homes, the working
// directory the main-thread check uses, and every candidate's identity, size
// and mtime.
func (c *codexRolloutCollection) fingerprint(inst *Instance, id string) string {
	parts := []string{id, resolveCanonical(c.TargetHome), canonicalDir(inst.EffectiveWorkingDir())}
	for _, h := range c.Homes {
		parts = append(parts, "h|"+resolveCanonical(h))
	}
	entries := make([]string, 0, len(c.Copies)+len(c.Uncomparable))
	for _, cp := range c.Copies {
		entries = append(entries, fmt.Sprintf("c|%t|%s|%s|%d|%d", cp.Archived, cp.Path, cp.RealPath, cp.Size, cp.ModTime.UnixNano()))
	}
	for _, o := range c.Uncomparable {
		entries = append(entries, fmt.Sprintf("u|%s|%d|%d", o.Path, o.Size, o.ModTime.UnixNano()))
	}
	sort.Strings(entries)
	return strings.Join(append(parts, entries...), "\n")
}

// readCodexRolloutHeadLine reads the first line of path, bounded by size (the
// stat size, so a concurrent appender is never read past). complete is false
// when no '\n' ends the first line within size.
func readCodexRolloutHeadLine(path string, size int64) (line []byte, complete bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(io.LimitReader(f, size), 64<<10)
	for {
		chunk, readErr := r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > codexHeadLineLimit {
			return nil, false, fmt.Errorf("first line of %s exceeds %d bytes", path, codexHeadLineLimit)
		}
		switch {
		case readErr == nil:
			return line, true, nil
		case errors.Is(readErr, bufio.ErrBufferFull):
			continue
		case errors.Is(readErr, io.EOF):
			return line, false, nil
		default:
			return nil, false, readErr
		}
	}
}

// codexHeadHasHistoryBase reports whether a session_meta line names a
// history_base: an exclusive prefix inherited from another rollout.
func codexHeadHasHistoryBase(line []byte) bool {
	var head struct {
		Type    string `json:"type"`
		Payload struct {
			HistoryBase json.RawMessage `json:"history_base"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &head) != nil || head.Type != "session_meta" {
		return false
	}
	hb := bytes.TrimSpace(head.Payload.HistoryBase)
	return len(hb) > 0 && !bytes.Equal(hb, []byte("null"))
}

// readCodexCopyHead fills a copy's head fields.
func readCodexCopyHead(c *codexRolloutCopy) error {
	line, complete, err := readCodexRolloutHeadLine(c.Path, c.Size)
	if err != nil {
		return fmt.Errorf("read Codex rollout head %s: %w", c.Path, err)
	}
	if complete {
		c.HeadLen = int64(len(line))
		c.HeadSum = sha256.Sum256(line)
		c.HistoryBase = codexHeadHasHistoryBase(line)
	}
	c.Head, c.HeadOK = readCodexRolloutHead(c.Path)
	return nil
}

// codexSameRange reports whether a and b hold the same n bytes at off. It
// fails when a is shorter than off+n (a is the copy whose size was stat'ed);
// a shorter b simply does not match.
func codexSameRange(a, b string, off, n int64) (bool, error) {
	if n <= 0 {
		return true, nil
	}
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()
	chunk := int64(codexCompareChunk)
	if n < chunk {
		chunk = n
	}
	bufA := make([]byte, chunk)
	bufB := make([]byte, chunk)
	for done := int64(0); done < n; {
		k := chunk
		if n-done < k {
			k = n - done
		}
		got, err := fa.ReadAt(bufA[:k], off+done)
		if int64(got) < k {
			if err == nil || errors.Is(err, io.EOF) {
				err = fmt.Errorf("%s changed while it was compared", a)
			}
			return false, err
		}
		got, err = fb.ReadAt(bufB[:k], off+done)
		if int64(got) < k {
			if err == nil || errors.Is(err, io.EOF) {
				return false, nil
			}
			return false, err
		}
		if !bytes.Equal(bufA[:k], bufB[:k]) {
			return false, nil
		}
		done += k
	}
	return true, nil
}

// codexRolloutContains reports whether copy x is a byte prefix of copy r, up
// to x's stat size. A concurrent append to either never changes the bytes
// compared.
func codexRolloutContains(r, x *codexRolloutCopy) (bool, error) {
	if x.RealPath == r.RealPath {
		return true, nil
	}
	if x.Size > r.Size {
		return false, nil
	}
	if x.Size == 0 {
		return true, nil
	}
	tail := x.Size
	if tail > codexTailProbe {
		tail = codexTailProbe
	}
	same, err := codexSameRange(x.Path, r.Path, x.Size-tail, tail)
	if err != nil || !same {
		return false, err
	}
	return codexSameRange(x.Path, r.Path, 0, x.Size)
}

// codexMainThreadHead is the existing guard's check: not a subagent thread,
// and recorded for this session's working directory.
func codexMainThreadHead(inst *Instance, c *codexRolloutCopy) bool {
	return c != nil && c.HeadOK && !c.Head.Subagent &&
		(c.Head.Cwd == "" || canonicalDir(c.Head.Cwd) == canonicalDir(inst.EffectiveWorkingDir()))
}

// selectCodexResumeSource collects and compares every copy of id. It never
// writes.
func selectCodexResumeSource(cfg *UserConfig, inst *Instance, id string) (*codexResumeSourcePlan, error) {
	id = strings.TrimSpace(id)
	if !codexResumeSelectionApplies(inst, id) {
		return &codexResumeSourcePlan{SessionID: id, Verdict: codexResumeNotApplicable}, nil
	}
	col, err := collectCodexRolloutCopies(cfg, inst, id)
	if err != nil {
		return nil, err
	}
	return analyzeCodexRolloutCopies(inst, id, col)
}

func codexResumeSelectionApplies(inst *Instance, id string) bool {
	return inst != nil && id != "" && IsCodexCompatible(inst.Tool) && inst.CodexRolloutIsResolvableLocally()
}

// analyzeCodexRolloutCopies decides the plan for a collection: it reads every
// copy's head, then streams byte comparisons against the largest copy.
func analyzeCodexRolloutCopies(inst *Instance, id string, col *codexRolloutCollection) (*codexResumeSourcePlan, error) {
	plan := &codexResumeSourcePlan{
		SessionID: id, TargetHome: col.TargetHome, Homes: col.Homes,
		Copies: col.Copies, Uncomparable: col.Uncomparable,
	}
	liveByHome := map[string][]int{}
	for k := range plan.Copies {
		c := &plan.Copies[k]
		if err := readCodexCopyHead(c); err != nil {
			return nil, err
		}
		if c.Archived {
			continue
		}
		key := resolveCanonical(c.Home)
		liveByHome[key] = append(liveByHome[key], k)
		if c.InTarget && plan.Target == nil {
			plan.Target = c
		}
	}

	undecidable := len(plan.Uncomparable) > 0
	for k := range plan.Copies {
		undecidable = undecidable || plan.Copies[k].HistoryBase
	}
	if undecidable {
		plan.Verdict = codexResumeUndecidable
		plan.err = codexTargetOnlyCheck(inst, plan)
		return plan, nil
	}

	var live []int
	for k := range plan.Copies {
		if !plan.Copies[k].Archived {
			live = append(live, k)
		}
	}
	if len(live) == 0 {
		if len(plan.Copies) == 0 {
			plan.Verdict = codexResumeNoCopies
			plan.err = fmt.Errorf("refusing Codex recovery: recorded conversation %s is unavailable in CODEX_HOME=%s and in every other configured Codex home; restore its rollout before restarting", id, plan.TargetHome)
			return plan, nil
		}
		plan.Verdict = codexResumeRefused
		plan.err = fmt.Errorf("refusing Codex recovery: recorded conversation %s is only in archived_sessions (%s); unarchive it first, then start the session again", id, codexCopyPaths(plan.Copies))
		return plan, nil
	}

	for _, home := range plan.Homes {
		if idx := liveByHome[resolveCanonical(home)]; len(idx) > 1 {
			copies := make([]codexRolloutCopy, 0, len(idx))
			for _, k := range idx {
				copies = append(copies, plan.Copies[k])
			}
			return codexDivergentPlan(plan, codexAmbiguousLiveCopies, copies), nil
		}
	}

	var head *codexRolloutCopy
	for k := range plan.Copies {
		c := &plan.Copies[k]
		if c.HeadOK && c.Head.ID != "" && c.Head.ID != id {
			return codexDivergentPlan(plan, codexConflictingHeads, plan.Copies), nil
		}
		if c.HeadLen == 0 {
			continue
		}
		if head == nil {
			head = c
		} else if c.HeadLen != head.HeadLen || c.HeadSum != head.HeadSum {
			return codexDivergentPlan(plan, codexConflictingHeads, plan.Copies), nil
		}
	}

	// Only a copy of the largest size can contain every other one. Among
	// equal sizes prefer a live copy, then the target's, so an archived copy
	// is the superset only when no live copy is as large, and identical live
	// copies resolve to TargetCurrent rather than an install.
	order := make([]int, len(plan.Copies))
	for k := range order {
		order[k] = k
	}
	sort.SliceStable(order, func(a, b int) bool {
		ca, cb := &plan.Copies[order[a]], &plan.Copies[order[b]]
		if ca.Size != cb.Size {
			return ca.Size > cb.Size
		}
		if ca.Archived != cb.Archived {
			return !ca.Archived
		}
		return ca.InTarget && !cb.InTarget
	})
	superset := &plan.Copies[order[0]]
	var lacks []string
	for _, k := range order[1:] {
		x := &plan.Copies[k]
		ok, err := codexRolloutContains(superset, x)
		if err != nil {
			return nil, fmt.Errorf("compare Codex rollouts %s and %s: %w", superset.Path, x.Path, err)
		}
		if !ok {
			lacks = append(lacks, x.Path)
		}
	}
	if len(lacks) > 0 {
		return codexDivergentPlan(plan, codexDivergedCopies, plan.Copies, map[string][]string{superset.Path: lacks}), nil
	}

	plan.Superset = superset
	switch {
	case superset.Archived:
		plan.Verdict = codexResumeRefused
		plan.err = fmt.Errorf("refusing Codex recovery: recorded conversation %s is newest in archived_sessions (%s); unarchive it first, then start the session again", id, superset.Path)
		return plan, nil
	case !codexMainThreadHead(inst, superset):
		plan.Verdict = codexResumeRefused
		plan.err = errCodexNotMainThread
		return plan, nil
	case superset.InTarget:
		plan.Verdict = codexResumeTargetCurrent
		return plan, nil
	}
	if plan.Target == nil {
		// Codex could resume an archived copy in the target home rather than
		// a live copy installed beside it.
		for k := range plan.Copies {
			if c := &plan.Copies[k]; c.InTarget && c.Archived {
				plan.Verdict = codexResumeRefused
				plan.err = fmt.Errorf("refusing Codex recovery: recorded conversation %s is archived in CODEX_HOME=%s (%s) and newer elsewhere (%s); unarchive it first, then start the session again", id, plan.TargetHome, c.Path, superset.Path)
				return plan, nil
			}
		}
	}
	plan.Verdict = codexResumeInstall
	if plan.Target != nil {
		plan.InstallPath = plan.Target.Path
	} else {
		plan.InstallPath = filepath.Join(plan.TargetHome, superset.Rel)
	}
	return plan, nil
}

// codexTargetOnlyCheck is today's single-home guard, applied when selection
// steps aside: the target home must hold the rollout, and it must be a
// verified main thread.
func codexTargetOnlyCheck(inst *Instance, plan *codexResumeSourcePlan) error {
	if plan.Target == nil {
		return fmt.Errorf("refusing Codex recovery: recorded conversation %s is unavailable in CODEX_HOME=%s; restore its rollout before restarting", plan.SessionID, plan.TargetHome)
	}
	if !codexMainThreadHead(inst, plan.Target) {
		return errCodexNotMainThread
	}
	return nil
}

func codexDivergentPlan(plan *codexResumeSourcePlan, reason string, copies []codexRolloutCopy, missing ...map[string][]string) *codexResumeSourcePlan {
	plan.Verdict = codexResumeDivergent
	if len(missing) > 0 {
		plan.Missing = missing[0]
	}
	plan.err = &CodexResumeDivergenceError{
		SessionID: plan.SessionID, TargetHome: plan.TargetHome, Reason: reason,
		Copies: append([]codexRolloutCopy(nil), copies...), Missing: plan.Missing,
	}
	return plan
}

func codexCopyPaths(copies []codexRolloutCopy) string {
	paths := make([]string, 0, len(copies))
	for _, c := range copies {
		paths = append(paths, c.Path)
	}
	return strings.Join(paths, "; ")
}

func codexHumanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// codexResumePlan is the memoized selection the guard and reconcile use. The
// error is the plan's refusal (always one line, beginning "refusing Codex
// recovery:"), or a collection/read failure. Callers return it unchanged.
//
// Verdicts and their errors:
//   - TargetCurrent, Install: nil.
//   - NoCopies: "recorded conversation <id> is unavailable in CODEX_HOME=...
//     and in every other configured Codex home".
//   - Divergent: *CodexResumeDivergenceError (errors.Is ErrCodexResumeSourceDivergent).
//   - Refused: the superset is archived, or the target holds only an archived
//     copy ("unarchive it first"), or "recorded conversation is not a verified
//     main thread for this session".
//   - Undecidable: today's single-home checks on the target home.
//   - NotApplicable: nil.
func (i *Instance) codexResumePlan(id string) (*codexResumeSourcePlan, error) {
	id = strings.TrimSpace(id)
	if !codexResumeSelectionApplies(i, id) {
		return &codexResumeSourcePlan{SessionID: id, Verdict: codexResumeNotApplicable}, nil
	}
	cfg, _ := LoadUserConfig()
	started := time.Now()
	col, err := collectCodexRolloutCopies(cfg, i, id)
	if err != nil {
		return nil, fmt.Errorf("refusing Codex recovery: %w", err)
	}
	collected := time.Since(started)
	fp := col.fingerprint(i, id)
	if i.ID != "" {
		if v, ok := codexResumeMemo.Load(i.ID); ok {
			if p, _ := v.(*codexResumeSourcePlan); p != nil && p.fingerprint == fp {
				return p, p.err
			}
		}
	}
	plan, err := analyzeCodexRolloutCopies(i, id, col)
	if err != nil {
		return nil, fmt.Errorf("refusing Codex recovery: %w", err)
	}
	plan.fingerprint = fp
	if i.ID != "" {
		codexResumeMemo.Store(i.ID, plan)
	}
	attrs := []any{
		slog.String("instance_id", i.ID),
		slog.String("session_id", id),
		slog.String("verdict", plan.Verdict.String()),
		slog.String("target_home", plan.TargetHome),
		slog.Int("copies", len(plan.Copies)),
		slog.Int("uncomparable", len(plan.Uncomparable)),
		slog.Int64("codex_resume_source_collect_ms", collected.Milliseconds()),
		slog.Int64("duration_ms", time.Since(started).Milliseconds()),
	}
	if plan.Superset != nil {
		attrs = append(attrs, slog.String("superset", plan.Superset.Path))
	}
	if plan.InstallPath != "" {
		attrs = append(attrs, slog.String("install_path", plan.InstallPath))
	}
	if plan.err != nil {
		attrs = append(attrs, slog.String("refusal", plan.err.Error()))
	}
	sessionLog.Info("codex_resume_source_planned", attrs...)
	return plan, plan.err
}

// codexResumeInstallPending reports whether the next spawn would install a
// newer rollout copy into the target home (memoized). Restart uses it to skip
// the respawn fast paths, which keep the old process alive while the command
// is built.
func (i *Instance) codexResumeInstallPending() bool {
	if i == nil || strings.TrimSpace(i.CodexSessionID) == "" {
		return false
	}
	plan, err := i.codexResumePlan(i.CodexSessionID)
	return err == nil && plan != nil && plan.Verdict == codexResumeInstall
}

// reconcileCodexResumeSource is the step that installs. The caller holds the
// instance spawn lock and has confirmed that no process owned by this session
// is alive. It refuses exactly what selection refuses, recording the failure.
func (i *Instance) reconcileCodexResumeSource() error {
	if i == nil || i.IsForkAwaitingStart || !IsCodexCompatible(i.Tool) || !i.CodexRolloutIsResolvableLocally() {
		return nil
	}
	id := strings.TrimSpace(i.CodexSessionID)
	if id == "" {
		return nil
	}
	plan, err := i.codexResumePlan(id)
	if err != nil {
		i.recordPrepareFailure("codex resume "+id, err)
		return err
	}
	if plan.Verdict != codexResumeInstall {
		return nil
	}
	if _, err := installCodexResumeSource(i, plan); err != nil {
		i.recordPrepareFailure("codex resume "+id, err)
		return err
	}
	return nil
}

// installCodexResumeSource installs the plan's superset into the target home.
// It takes the destination's .switch-install lock (the lock installStagedArtifact
// takes, so a native switch into the same file serializes with it), re-selects
// under the lock, and writes only when the fresh plan still installs into that
// destination. The returned backup is "" when the target held no copy.
func installCodexResumeSource(inst *Instance, plan *codexResumeSourcePlan) (backup string, err error) {
	if plan == nil || plan.Verdict != codexResumeInstall || plan.InstallPath == "" {
		return "", nil
	}
	dst := plan.InstallPath
	for attempt := 0; attempt < codexResumeInstallAttempts; attempt++ {
		var next string
		backup, next, err = codexInstallUnderLock(inst, plan.SessionID, dst)
		if err != nil || next == "" {
			return backup, err
		}
		dst = next
	}
	return "", fmt.Errorf("refusing Codex recovery: the copies of rollout %s kept changing during install; start the session again", plan.SessionID)
}

// codexInstallUnderLock installs into dst when a fresh selection under dst's
// lock still says so. next names another install path when the fresh plan
// moved; the caller then locks that one instead.
func codexInstallUnderLock(inst *Instance, id, dst string) (backup, next string, err error) {
	dir := filepath.Dir(dst)
	if err := ensureNoSymlinkPath(dir); err != nil {
		return "", "", fmt.Errorf("refusing Codex recovery: unsafe install path %s: %w", dst, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", fmt.Errorf("prepare Codex rollout install: %w", err)
	}
	cleanupStaleSwitchInstallLocks(dir)
	lock, err := AcquireConfigFileLockTimeout(dst+".switch-install", codexResumeInstallLockWait)
	if err != nil {
		return "", "", fmt.Errorf("lock Codex rollout install %s: %w", dst, err)
	}
	defer lock.Release()

	cfg, _ := LoadUserConfig()
	fresh, err := selectCodexResumeSource(cfg, inst, id)
	if err != nil {
		return "", "", fmt.Errorf("refusing Codex recovery: %w", err)
	}
	if err := fresh.Err(); err != nil {
		return "", "", err
	}
	if fresh.Verdict != codexResumeInstall {
		return "", "", nil
	}
	if fresh.InstallPath != dst {
		return "", fresh.InstallPath, nil
	}
	started := time.Now()
	backup, err = codexReplaceRollout(fresh.Superset, fresh.Target, dst)
	codexResumeMemo.Delete(inst.ID)
	if err != nil {
		return backup, "", err
	}
	// The thread-meta cache is keyed by session id only; drop the entry read
	// from the copy this install replaced.
	codexThreadMetaCache.Delete(id)
	sessionLog.Info("codex_resume_source_installed",
		slog.String("instance_id", inst.ID),
		slog.String("session_id", id),
		slog.String("superset", fresh.Superset.Path),
		slog.String("target", dst),
		slog.String("backup", backup),
		slog.Int64("duration_ms", time.Since(started).Milliseconds()))
	return backup, "", nil
}

// codexReplaceRollout copies src over dst atomically: back up dst, copy src to
// a temp file beside dst, fsync, verify, rename. expect is the target copy the
// selection compared (nil when the target held none); dst must still be exactly
// that file. dst is never opened for writing, and src is only read.
func codexReplaceRollout(src, expect *codexRolloutCopy, dst string) (backup string, err error) {
	before, statErr := os.Lstat(dst)
	existed := statErr == nil
	if statErr != nil && !os.IsNotExist(statErr) {
		return "", fmt.Errorf("inspect Codex rollout %s: %w", dst, statErr)
	}
	if existed && (before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular()) {
		return "", fmt.Errorf("refusing Codex recovery: %s is not a regular file; refusing to replace it", dst)
	}
	// Bytes written to dst after the selection compared it (a writer outside
	// this session) are not in the superset: refuse rather than overwrite them.
	switch {
	case expect == nil && existed:
		return "", fmt.Errorf("refusing Codex recovery: %s appeared after the copies were compared; start the session again", dst)
	case expect != nil && (!existed || before.Size() != expect.Size || !before.ModTime().Equal(expect.ModTime)):
		return "", fmt.Errorf("refusing Codex recovery: %s changed after the copies were compared; start the session again", dst)
	}
	if existed {
		if backup, err = codexSnapshotPreResume(dst); err != nil {
			return "", err
		}
	}

	tmp := fmt.Sprintf("%s.tmp-%d", dst, time.Now().UnixNano())
	reserve, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return backup, fmt.Errorf("reserve Codex rollout install: %w", err)
	}
	if err := reserve.Close(); err != nil {
		_ = os.Remove(tmp)
		return backup, err
	}
	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(tmp)
		}
	}()
	// The real path: copyFileVerified never follows a symlinked source.
	if err := copyFileVerified(src.RealPath, tmp); err != nil {
		return backup, fmt.Errorf("copy Codex rollout %s: %w", src.Path, err)
	}
	if err := syncRegularFile(tmp); err != nil {
		return backup, fmt.Errorf("sync Codex rollout install: %w", err)
	}
	if err := codexVerifyInstalledCopy(src, tmp); err != nil {
		return backup, err
	}
	// The same guard for the backup and copy window: refuse when dst changed
	// since it was backed up.
	now, statErr := os.Lstat(dst)
	switch {
	case existed && (statErr != nil || now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime())):
		return backup, fmt.Errorf("refusing Codex recovery: %s changed during install; its backup is %s", dst, backup)
	case !existed && statErr == nil:
		return backup, fmt.Errorf("refusing Codex recovery: %s appeared during install", dst)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return backup, fmt.Errorf("install Codex rollout %s: %w", dst, err)
	}
	installed = true
	fsyncDir(filepath.Dir(dst))
	return backup, nil
}

// codexVerifyInstalledCopy checks the temp copy against the selected superset:
// at least as long, with the same session_meta line and the same final bytes
// at the same offset.
func codexVerifyInstalledCopy(src *codexRolloutCopy, tmp string) error {
	info, err := os.Lstat(tmp)
	if err != nil {
		return err
	}
	if info.Size() < src.Size {
		return fmt.Errorf("refusing Codex recovery: the copy of %s is shorter than the selected rollout", src.Path)
	}
	if src.HeadLen > 0 {
		line, complete, err := readCodexRolloutHeadLine(tmp, info.Size())
		if err != nil {
			return err
		}
		if !complete || int64(len(line)) != src.HeadLen || sha256.Sum256(line) != src.HeadSum {
			return fmt.Errorf("refusing Codex recovery: the copy of %s does not start with its session_meta", src.Path)
		}
	}
	tail := src.Size
	if tail > codexTailProbe {
		tail = codexTailProbe
	}
	same, err := codexSameRange(src.Path, tmp, src.Size-tail, tail)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("refusing Codex recovery: the copy of %s does not end like the selected rollout", src.Path)
	}
	return nil
}

// codexSnapshotPreResume copies dst to <dst>.pre-resume-<UnixNano> and
// verifies the copy by hash. The name never ends in .jsonl, so neither Codex
// nor collection treats it as a rollout. It is never deleted automatically.
func codexSnapshotPreResume(dst string) (string, error) {
	want, err := sha256File(dst)
	if err != nil {
		return "", err
	}
	for n := 0; n < 100; n++ {
		suffix := fmt.Sprintf("%d", time.Now().UnixNano())
		if n > 0 {
			suffix = fmt.Sprintf("%s-%d", suffix, n)
		}
		backup := dst + ".pre-resume-" + suffix
		f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reserve Codex rollout backup: %w", err)
		}
		if err := f.Close(); err != nil {
			// The reservation holds no data yet and no backup path is
			// returned: remove it rather than leave an empty file.
			_ = os.Remove(backup)
			return "", err
		}
		if err := copyFileVerified(dst, backup); err != nil {
			_ = os.Remove(backup)
			return "", fmt.Errorf("back up Codex rollout %s: %w", dst, err)
		}
		if err := syncRegularFile(backup); err != nil {
			return "", fmt.Errorf("sync Codex rollout backup: %w", err)
		}
		fsyncDir(filepath.Dir(backup))
		got, err := sha256File(backup)
		if err != nil {
			return "", err
		}
		if got != want {
			return "", fmt.Errorf("refusing Codex recovery: %s changed while it was backed up; preserved %s", dst, backup)
		}
		return backup, nil
	}
	return "", fmt.Errorf("reserve Codex rollout backup beside %s: every candidate name exists", dst)
}
