package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// Resume-source guard for Claude conversations (WO-DECK-RESUME-STALE-01).
//
// A Deck session's conversation lives in
// <account config dir>/projects/<project key>/<sid>.jsonl, and account
// switches copy it, so one conversation can have copies in several accounts
// and under several keys. Selection compares every exact copy and picks the
// one that contains every other copy's last top-level record uuid: the
// superset. It never chooses by size, mtime or event time, because a resumed
// stale copy carries the newest events. When no copy contains all the others,
// the copies have diverged and the resume is refused. When the copies cannot
// be compared (no uuids, an unreadable tail, an unreadable account), the
// caller keeps today's behaviour.
//
// selectClaudeResumeSource only reads. Only reconcileClaudeResumeSource
// writes. Its caller must hold the instance spawn lock and must have confirmed
// that the old process is dead. It installs the superset over the copy the
// resume will read, under that file's .switch-install lock (the lock
// installStagedArtifact takes). It re-runs selection under the lock and backs
// the old copy up to <sid>.jsonl.pre-resume-<unixnanos> first.
//
// Lock order: [switch source, switch journal], then the instance spawn lock,
// then <dst>.switch-install. The memo mutex is a leaf lock that is never held
// across I/O.

const (
	claudeResumeMemoTTL         = time.Minute
	claudeResumeMemoMaxEntries  = 512
	claudeResumeInstallLockWait = 30 * time.Second
	claudeResumeInstallAttempts = 3
	claudeResumeBackupInfix     = ".pre-resume-"
)

var (
	claudeResumeUUIDKey      = []byte(`"uuid"`)
	claudeResumeSessionIDKey = []byte(`"sessionId"`)
)

// claudeTranscriptCopy is one exact <sid>.jsonl under a candidate config dir.
// Backup-style names (<sid>.jsonl.<anything>) are never copies.
type claudeTranscriptCopy struct {
	ConfigDir string    // candidate config dir, as configured
	Account   string    // configured account owning ConfigDir ("" when none does)
	Key       string    // project key: ConfigDir/projects/<Key>/<sid>.jsonl
	Path      string    // lexical path
	RealPath  string    // filepath.EvalSymlinks(Path): the dedupe key, and the file read
	Size      int64     // Lstat size at collection; every read stops there
	ModTime   time.Time // Lstat mtime at collection
	HasData   bool      // some line carries "sessionId" (sessionHasConversationData's test)
	LastUUID  string    // top-level uuid of the last non-suppressed record that has one
	LastOff   int64     // offset of that record's line
	LastSum   [32]byte  // sha256 of that line, without its '\n'
	LastLen   int       // length of that line
	InTarget  bool      // ConfigDir is the config dir the resume reads from
	SameCwd   bool      // Key is a spelling of the launch working dir
	tailErr   error     // the tail or the data check could not be read
}

// claudeResumeSourcePlan is selection's answer for one conversation.
type claudeResumeSourcePlan struct {
	SessionID   string
	TargetDir   string                 // config dir the resume reads from
	Copies      []claudeTranscriptCopy // every exact copy, in candidate order
	Target      *claudeTranscriptCopy  // the copy the resume would read; nil when it would read none
	Superset    *claudeTranscriptCopy  // the copy that contains every other copy (TargetCurrent, Install)
	InstallPath string                 // real path to write (Install)
	InstallErr  error                  // why InstallPath cannot be written safely (Install)
	Verdict     resumeSourceVerdict
	Missing     map[string][]string // representative RealPath -> last uuids of other copies it lacks
	Reason      string              // short reason, for logs

	cfg       *UserConfig
	extras    []string
	dirs      []string
	knownKeys []string
	probes    []claudeResumeProbe
}

func (p *claudeResumeSourcePlan) decide(v resumeSourceVerdict, reason string) *claudeResumeSourcePlan {
	p.Verdict, p.Reason = v, reason
	return p
}

// ErrClaudeResumeSourceDivergent is wrapped by every divergence refusal:
// errors.Is(err, ErrClaudeResumeSourceDivergent) holds for it.
var ErrClaudeResumeSourceDivergent = errors.New("claude conversation copies have diverged")

// ClaudeResumeDivergenceError names every diverged copy. Error() is one line
// that puts the paths first, so displays that truncate keep them.
type ClaudeResumeDivergenceError struct {
	SessionID string
	Copies    []claudeTranscriptCopy
	Missing   map[string][]string
	stamp     string
}

func (e *ClaudeResumeDivergenceError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "refusing Claude resume: conversation %s has diverged copies and none contains the others: ", e.SessionID)
	for n, c := range e.Copies {
		if n > 0 {
			b.WriteString("; ")
		}
		b.WriteString(c.RealPath)
		b.WriteString(" (")
		if c.Account != "" {
			fmt.Fprintf(&b, "account %s", c.Account)
		} else {
			fmt.Fprintf(&b, "config dir %s", c.ConfigDir)
		}
		fmt.Fprintf(&b, ", %s, last %s", formatClaudeResumeSize(c.Size), c.LastUUID)
		if missing := e.Missing[c.RealPath]; len(missing) > 0 {
			fmt.Fprintf(&b, ", missing %s", strings.Join(missing, ","))
		}
		b.WriteString(")")
		if !c.SameCwd {
			b.WriteString(" (different project dir)")
		}
	}
	stamp := e.stamp
	if stamp == "" {
		stamp = "<YYYYMMDD-HHMMSS>"
	}
	other := "the other"
	if len(e.Copies) > 2 {
		other = "each of the others"
	}
	fmt.Fprintf(&b, ". Keep the copy you want: rename %s to %s.jsonl.diverged-%s (it is then ignored), then start the session again.", other, e.SessionID, stamp)
	return b.String()
}

func (e *ClaudeResumeDivergenceError) Unwrap() error { return ErrClaudeResumeSourceDivergent }

func (p *claudeResumeSourcePlan) divergenceError() *ClaudeResumeDivergenceError {
	e := &ClaudeResumeDivergenceError{SessionID: p.SessionID, Missing: map[string][]string{}, stamp: time.Now().Format("20060102-150405")}
	for _, c := range p.Copies {
		if c.HasData && c.LastUUID != "" {
			e.Copies = append(e.Copies, c)
		}
	}
	for k, v := range p.Missing {
		e.Missing[k] = append([]string(nil), v...)
	}
	return e
}

func formatClaudeResumeSize(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1f KB", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// claudeResumeTargetDir is the config dir the resume reads from: the account's
// dir when cfg names the account, else GetClaudeConfigDirForInstance, with
// sessionHasConversationData's $HOME/.claude fallback.
func claudeResumeTargetDir(cfg *UserConfig, inst *Instance) string {
	if cfg != nil && inst.Account != "" {
		if dir := cfg.GetProfileClaudeConfigDir(inst.Account); dir != "" {
			return filepath.Clean(dir)
		}
	}
	dir := GetClaudeConfigDirForInstance(inst)
	if dir == "" {
		dir = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	return filepath.Clean(dir)
}

// claudeResumeCandidateDirs lists, deduped by real path, every config dir that
// may hold a copy: the target dir first, then the caller's extras, every
// configured profile, the global dir and ~/.claude
// (conversationConfigDirCandidates), then $CLAUDE_CONFIG_DIR and every
// conductor and group config_dir.
func claudeResumeCandidateDirs(cfg *UserConfig, inst *Instance, extras ...string) []string {
	head := append([]string{claudeResumeTargetDir(cfg, inst)}, extras...)
	dirs := conversationConfigDirCandidates(cfg, head...)
	seen := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		seen[resolveRealPath(d)] = true
	}
	add := func(dir string) {
		dir = ExpandPath(strings.TrimSpace(dir))
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		if key := resolveRealPath(dir); !seen[key] {
			seen[key] = true
			dirs = append(dirs, dir)
		}
	}
	add(envClaudeConfigDirIgnoringScratchLeak())
	if cfg != nil {
		for _, name := range sortedClaudeResumeKeys(cfg.Conductors) {
			add(cfg.Conductors[name].Claude.ConfigDir)
		}
		for _, name := range sortedClaudeResumeKeys(cfg.Groups) {
			add(cfg.Groups[name].Claude.ConfigDir)
		}
	}
	return dirs
}

func sortedClaudeResumeKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// claudePrimaryProjectKey is sessionHasConversationData's key, computed the
// same way: the encoded EvalSymlinks(EffectiveWorkingDir()), or "-".
func claudePrimaryProjectKey(inst *Instance) string {
	projectPath := inst.EffectiveWorkingDir()
	resolved := projectPath
	if r, err := filepath.EvalSymlinks(projectPath); err == nil {
		resolved = r
	}
	if key := ConvertToClaudeDirName(resolved); key != "" {
		return key
	}
	return "-"
}

// claudePrimaryTranscriptPath is the primary path sessionHasConversationData
// tests: <configDir>/projects/<claudePrimaryProjectKey>/<sid>.jsonl.
// sessionHasConversationData calls it, so the two cannot drift apart.
func claudePrimaryTranscriptPath(inst *Instance, configDir, sid string) (string, error) {
	if configDir == "" {
		configDir = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	fileName, err := conversationPathComponent(sid + ".jsonl")
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, "projects", claudePrimaryProjectKey(inst), fileName), nil
}

// claudeResumeKnownKeys lists, in priority order, the project keys this
// instance's conversation may sit under. They are probed in every candidate
// dir without a directory listing, and the memo re-checks them.
func claudeResumeKnownKeys(inst *Instance) []string {
	var keys []string
	seen := map[string]bool{}
	add := func(k string) {
		if k == "" || seen[k] {
			return
		}
		if _, err := conversationPathComponent(k); err != nil {
			return
		}
		seen[k] = true
		keys = append(keys, k)
	}
	add(claudePrimaryProjectKey(inst))
	if wd := inst.EffectiveWorkingDir(); wd != "" {
		add(ConvertToClaudeDirName(wd))
	}
	probe := &Instance{ProjectPath: inst.ProjectPath, MultiRepoEnabled: inst.MultiRepoEnabled, MultiRepoTempDir: inst.MultiRepoTempDir, ClaudeSessionID: "probe"}
	if paths, err := claudeExactCandidatePaths(probe, string(filepath.Separator)); err == nil {
		for _, p := range paths {
			add(filepath.Base(filepath.Dir(p)))
		}
	}
	if inst.ProjectPath != "" {
		for _, k := range conversationProjectDirNames(inst.ProjectPath) {
			add(k)
		}
	}
	if p := strings.TrimSpace(inst.ClaudeTranscriptPath); p != "" {
		add(filepath.Base(filepath.Dir(p)))
	}
	if cwd := strings.TrimSpace(inst.ClaudeTranscriptCwd); cwd != "" {
		for _, k := range sortedClaudeResumeKeys(claudeProjectKeysFor(cwd)) {
			add(k)
		}
	}
	return keys
}

// claudeResumeAccountNames maps each candidate dir to the configured account
// that owns it.
func claudeResumeAccountNames(cfg *UserConfig, dirs []string) map[string]string {
	out := map[string]string{}
	accounts := ConfiguredClaudeAccountDirs(cfg)
	names := sortedClaudeResumeKeys(accounts)
	for _, dir := range dirs {
		clean := cleanConfigDir(dir)
		for _, name := range names {
			if sameConfigDir(clean, accounts[name]) {
				out[dir] = name
				break
			}
		}
	}
	return out
}

// claudeResumeProbe is the Lstat state of one probed path, so the memo can
// tell whether anything changed since selection.
type claudeResumeProbe struct {
	path   string
	exists bool
	size   int64
	mod    int64
	mode   fs.FileMode
}

func probeClaudeResumePath(path string) (claudeResumeProbe, os.FileInfo, error) {
	p := claudeResumeProbe{path: path}
	info, err := os.Lstat(path)
	if err != nil {
		if claudeResumeAbsent(err) {
			return p, nil, nil
		}
		return p, nil, err
	}
	p.exists, p.size, p.mod, p.mode = true, info.Size(), info.ModTime().UnixNano(), info.Mode()
	return p, info, nil
}

func claudeResumeAbsent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// claudeResumeCollection is what collectClaudeTranscriptCopies found.
type claudeResumeCollection struct {
	targetDir string
	dirs      []string
	knownKeys []string
	copies    []claudeTranscriptCopy
	probes    []claudeResumeProbe
}

// collectClaudeTranscriptCopies finds every exact <sid>.jsonl in every
// candidate dir. It probes the known keys in each dir and, with sweepAllKeys,
// also lists projects/ and probes every other key. A copy must be a regular
// file that is not a symlink. A symlinked key dir is followed, and copies
// reached twice are deduped by real path. An I/O error other than absence is
// returned with the partial collection: a copy may hide behind it.
func collectClaudeTranscriptCopies(cfg *UserConfig, inst *Instance, sid string, sweepAllKeys bool, extras ...string) (*claudeResumeCollection, error) {
	if inst == nil {
		return nil, errors.New("collect Claude transcript copies: nil instance")
	}
	if err := validateExactSessionID(sid); err != nil {
		return nil, err
	}
	fileName, err := conversationPathComponent(sid + ".jsonl")
	if err != nil {
		return nil, err
	}
	col := &claudeResumeCollection{
		targetDir: claudeResumeTargetDir(cfg, inst),
		dirs:      claudeResumeCandidateDirs(cfg, inst, extras...),
		knownKeys: claudeResumeKnownKeys(inst),
	}
	known := make(map[string]bool, len(col.knownKeys))
	for _, k := range col.knownKeys {
		known[k] = true
	}
	accounts := claudeResumeAccountNames(cfg, col.dirs)
	realTarget := resolveRealPath(col.targetDir)
	wd := inst.EffectiveWorkingDir()
	resolvedWd := resolveRealPath(wd)
	seen := map[string]bool{}
	var firstErr error
	note := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	consider := func(dir string, inTarget bool, key string, isKnown bool) {
		path, err := containedConversationPath(filepath.Join(dir, "projects"), key, fileName)
		if err != nil {
			return
		}
		probe, info, err := probeClaudeResumePath(path)
		if err != nil {
			note(fmt.Errorf("inspect %s: %w", path, err))
			return
		}
		if isKnown {
			col.probes = append(col.probes, probe)
		}
		if info == nil || !info.Mode().IsRegular() {
			return
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			note(fmt.Errorf("resolve %s: %w", path, err))
			return
		}
		real = filepath.Clean(real)
		if seen[real] {
			return
		}
		seen[real] = true
		if !isKnown {
			col.probes = append(col.probes, probe)
		}
		col.copies = append(col.copies, claudeTranscriptCopy{
			ConfigDir: dir,
			Account:   accounts[dir],
			Key:       key,
			Path:      path,
			RealPath:  real,
			Size:      info.Size(),
			ModTime:   info.ModTime(),
			InTarget:  inTarget,
			SameCwd:   encodesSameWorkingDir(key, wd, resolvedWd),
		})
	}
	for _, dir := range col.dirs {
		inTarget := resolveRealPath(dir) == realTarget
		for _, key := range col.knownKeys {
			consider(dir, inTarget, key, true)
		}
		if !sweepAllKeys {
			continue
		}
		projects := filepath.Join(dir, "projects")
		entries, err := os.ReadDir(projects)
		if err != nil {
			if !claudeResumeAbsent(err) {
				note(fmt.Errorf("list %s: %w", projects, err))
			}
			continue
		}
		for _, e := range entries {
			if !known[e.Name()] {
				consider(dir, inTarget, e.Name(), false)
			}
		}
	}
	return col, firstErr
}

// claudeTopLevelRecordUUID returns the top-level uuid of one transcript line,
// or "" when the line has none or is a suppressed record type.
func claudeTopLevelRecordUUID(line []byte) string {
	if !bytes.Contains(line, claudeResumeUUIDKey) {
		return ""
	}
	var rec struct {
		Type string `json:"type"`
		UUID string `json:"uuid"`
	}
	if json.Unmarshal(line, &rec) != nil || isSuppressedResumeRecordType(rec.Type) {
		return ""
	}
	return rec.UUID
}

// claudeLastRecord returns the last line of path's first size bytes that
// carries a top-level uuid on a non-suppressed record, and that uuid.
func claudeLastRecord(path string, size int64) (off int64, line []byte, uuid string, err error) {
	off, line, err = lastJSONLLine(path, size, func(l []byte) bool {
		u := claudeTopLevelRecordUUID(l)
		if u == "" {
			return false
		}
		uuid = u
		return true
	})
	if err != nil || line == nil {
		uuid = ""
	}
	return off, line, uuid, err
}

// claudeCopyHoldsLastRecord reports whether holder has, as the top-level uuid
// of a conversation record, the uuid of other's last conversation record: the
// containment rule superset selection installs by. It holds for copies whose
// bytes differ, such as an import that dropped some record types. False when
// other has no such record, or when either file can't be read or scanned.
func claudeCopyHoldsLastRecord(holder, other string) bool {
	otherInfo, err := os.Lstat(other)
	if err != nil || !otherInfo.Mode().IsRegular() {
		return false
	}
	holderInfo, err := os.Lstat(holder)
	if err != nil || !holderInfo.Mode().IsRegular() {
		return false
	}
	_, line, uuid, err := claudeLastRecord(other, otherInfo.Size())
	if err != nil || line == nil || uuid == "" {
		return false
	}
	found, sawAny, err := scanTopLevelUUIDs(holder, holderInfo.Size(), map[string]bool{uuid: true})
	return err == nil && sawAny && found[uuid]
}

// claudeCopyHolds reports whether the Claude transcript copy holder holds
// other: the same bytes, other as a strict prefix of holder's, or, when their
// bytes differ, other's last conversation record by uuid
// (claudeCopyHoldsLastRecord). Any error, or anything but two regular files,
// is false.
func claudeCopyHolds(holder, other string) bool {
	holderInfo, err := os.Lstat(holder)
	if err != nil || !holderInfo.Mode().IsRegular() {
		return false
	}
	otherInfo, err := os.Lstat(other)
	if err != nil || !otherInfo.Mode().IsRegular() {
		return false
	}
	if holderInfo.Size() == otherInfo.Size() {
		a, errA := sha256File(holder)
		b, errB := sha256File(other)
		if errA == nil && errB == nil && a == b {
			return true
		}
	} else if held, err := strictBytePrefix(other, holder); err == nil && held {
		return true
	}
	return claudeCopyHoldsLastRecord(holder, other)
}

// readClaudeCopyTail fills HasData and the Last* fields. A read error leaves
// tailErr set and HasData true, so the copy can never be judged a stub and
// silently replaced.
func readClaudeCopyTail(c *claudeTranscriptCopy) {
	off, line, uuid, err := claudeLastRecord(c.RealPath, c.Size)
	if err != nil {
		c.tailErr = err
	} else if line != nil {
		c.LastUUID, c.LastOff, c.LastSum, c.LastLen = uuid, off, sha256.Sum256(line), len(line)
		if bytes.Contains(line, claudeResumeSessionIDKey) {
			c.HasData = true
			return
		}
	}
	has, err := resumeScanFileContains(c.RealPath, c.Size, claudeResumeSessionIDKey)
	if err != nil {
		if c.tailErr == nil {
			c.tailErr = err
		}
		c.HasData = true
		return
	}
	c.HasData = has
}

// claudeResumeTargetInfo says which file the resume would read, mirroring
// sessionHasConversationData: the primary path when it exists, else the first
// sorted real key dir in the target account holding <sid>.jsonl, but only
// when that key is a spelling of the working dir.
type claudeResumeTargetInfo struct {
	readPath      string // file the resume would read ("" when none)
	readReal      string // EvalSymlinks(readPath)
	foreignShadow string // fallback hit under another project's key (makes the resume start fresh)
	err           error
}

func resolveClaudeResumeTarget(inst *Instance, targetDir, sid string) claudeResumeTargetInfo {
	var ti claudeResumeTargetInfo
	primary, err := claudePrimaryTranscriptPath(inst, targetDir, sid)
	if err != nil {
		ti.err = err
		return ti
	}
	if _, err := os.Stat(primary); err == nil {
		ti.readPath = primary
	} else if !os.IsNotExist(err) {
		// sessionHasConversationData would go on to read this path.
		ti.err = fmt.Errorf("inspect %s: %w", primary, err)
		return ti
	} else if hit := claudeResumeFallbackHit(targetDir, sid); hit != "" {
		wd := inst.EffectiveWorkingDir()
		resolved := wd
		if r, err := filepath.EvalSymlinks(wd); err == nil {
			resolved = r
		}
		if encodesSameWorkingDir(filepath.Base(filepath.Dir(hit)), wd, resolved) {
			ti.readPath = hit
		} else {
			ti.foreignShadow = hit
		}
	}
	if ti.readPath != "" {
		real, err := filepath.EvalSymlinks(ti.readPath)
		if err != nil {
			ti.err = fmt.Errorf("resolve %s: %w", ti.readPath, err)
			return ti
		}
		ti.readReal = filepath.Clean(real)
	}
	return ti
}

// claudeResumeFallbackHit mirrors findSessionFileInAllProjects for one config
// dir: the first sorted real (non-symlink) key dir holding <sid>.jsonl.
func claudeResumeFallbackHit(configDir, sid string) string {
	projects := filepath.Join(configDir, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(projects, e.Name(), sid+".jsonl")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// claudeResumeGroup is the set of copies that share one last uuid.
type claudeResumeGroup struct {
	uuid      string
	members   []*claudeTranscriptCopy
	rep       *claudeTranscriptCopy // the target when it is a member, else the first member
	hasTarget bool
}

// selectClaudeResumeSource is the selection procedure for the resume, import
// and locate paths. It is pure: it reads every exact copy of sid in every
// candidate config dir (claudeResumeCandidateDirs, from the cfg it is given)
// and returns a plan without writing anything. Its verdicts:
//
//   - NoCopies: no exact copy, or the transcript is not local (--ssh).
//   - NoData: only stubs (no "sessionId" line anywhere).
//   - Undecidable: the copies cannot be compared. Callers keep today's
//     behaviour and log a warning.
//   - TargetCurrent: the copy the resume reads already contains every other.
//   - Install: another copy (Superset) contains every other copy, and the
//     resume reads a stale copy or none. InstallPath (or InstallErr) says
//     where it goes.
//   - Divergent: no copy contains all the others. Refuse with
//     plan.divergenceError().
//
// A copy contains another when it holds, as a top-level record of a
// non-suppressed type, the other copy's last record uuid. An O(1) aligned
// probe settles verbatim and append-only copies; otherwise one streaming scan
// per candidate settles it, largest candidate first.
func selectClaudeResumeSource(cfg *UserConfig, inst *Instance, sid string, extras ...string) (*claudeResumeSourcePlan, error) {
	if inst == nil {
		return nil, errors.New("select Claude resume source: nil instance")
	}
	sid = strings.TrimSpace(sid)
	plan := &claudeResumeSourcePlan{SessionID: sid, Missing: map[string][]string{}, cfg: cfg, extras: append([]string(nil), extras...)}
	if !inst.TranscriptIsResolvableLocally() {
		return plan.decide(resumeSourceNoCopies, "transcript_not_local"), nil
	}
	if sid == "" {
		return plan.decide(resumeSourceNoCopies, "no_session_id"), nil
	}
	start := time.Now()
	col, collectErr := collectClaudeTranscriptCopies(cfg, inst, sid, true, extras...)
	if col == nil {
		return nil, fmt.Errorf("select Claude resume source: %w", collectErr)
	}
	plan.TargetDir, plan.dirs, plan.knownKeys, plan.probes, plan.Copies = col.targetDir, col.dirs, col.knownKeys, col.probes, col.copies
	for idx := range plan.Copies {
		readClaudeCopyTail(&plan.Copies[idx])
	}
	defer func() {
		sessionLog.Debug("claude_resume_source_selected",
			slog.String("session_id", logging.SanitizeValue(sid)),
			slog.String("verdict", plan.Verdict.String()),
			slog.String("reason", logging.SanitizeValue(plan.Reason)),
			slog.Int("copies", len(plan.Copies)),
			slog.Int64("claude_resume_source_collect_ms", time.Since(start).Milliseconds()))
	}()

	if collectErr != nil {
		return plan.decide(resumeSourceUndecidable, "collect_failed: "+collectErr.Error()), nil
	}
	if len(plan.Copies) == 0 {
		return plan.decide(resumeSourceNoCopies, "no_copies"), nil
	}
	anyData := false
	for _, c := range plan.Copies {
		anyData = anyData || c.HasData
	}
	if !anyData {
		return plan.decide(resumeSourceNoData, "stubs_only"), nil
	}

	ti := resolveClaudeResumeTarget(inst, plan.TargetDir, sid)
	if ti.err != nil {
		return plan.decide(resumeSourceUndecidable, "target_unreadable: "+ti.err.Error()), nil
	}
	var target *claudeTranscriptCopy
	if ti.readReal != "" {
		for idx := range plan.Copies {
			if plan.Copies[idx].RealPath == ti.readReal {
				target = &plan.Copies[idx]
				break
			}
		}
		if target == nil {
			// The resume reads a symlinked or special file that is not a
			// candidate copy: nothing can be compared with it or replaced.
			return plan.decide(resumeSourceUndecidable, "target_not_a_copy: "+ti.readPath), nil
		}
	}
	plan.Target = target
	for _, c := range plan.Copies {
		if c.HasData && c.tailErr != nil {
			return plan.decide(resumeSourceUndecidable, "copy_unreadable: "+c.tailErr.Error()), nil
		}
	}
	if target != nil && target.HasData && target.LastUUID == "" {
		return plan.decide(resumeSourceUndecidable, "target_without_uuid"), nil
	}

	// Data copies without any uuid hold no conversation record, so they add
	// no constraint and are never chosen. Only the target's lack of one
	// (checked above) blocks a decision.
	var groups []*claudeResumeGroup
	byUUID := map[string]*claudeResumeGroup{}
	for idx := range plan.Copies {
		c := &plan.Copies[idx]
		if !c.HasData || c.LastUUID == "" {
			continue
		}
		g := byUUID[c.LastUUID]
		if g == nil {
			g = &claudeResumeGroup{uuid: c.LastUUID}
			byUUID[c.LastUUID] = g
			groups = append(groups, g)
		}
		g.members = append(g.members, c)
		if c == target {
			g.hasTarget = true
		}
	}
	if len(groups) == 0 {
		return plan.decide(resumeSourceUndecidable, "no_uuids"), nil
	}
	for _, g := range groups {
		g.rep = g.members[0]
		if g.hasTarget {
			g.rep = target
		}
	}

	winner, uncertain := pickClaudeResumeSuperset(plan, groups)
	if winner == nil {
		if uncertain {
			return plan.decide(resumeSourceUndecidable, "scan_undecidable"), nil
		}
		return plan.decide(resumeSourceDivergent, "diverged"), nil
	}
	plan.Superset = winner.rep
	if winner.hasTarget {
		return plan.decide(resumeSourceTargetCurrent, "target_is_superset"), nil
	}
	plan.InstallPath, plan.InstallErr = claudeResumeInstallPath(inst, plan, ti)
	return plan.decide(resumeSourceInstall, "superset_elsewhere"), nil
}

// pickClaudeResumeSuperset returns the group whose representative contains
// every other group's last uuid. Aligned probes go first, for every group
// (the target's group first). Then streaming scans run, largest representative
// first, until one wins. Size only orders the work; it never decides. A losing
// scan records its missing uuids in plan.Missing. uncertain reports that some
// scan could not judge its file.
func pickClaudeResumeSuperset(plan *claudeResumeSourcePlan, groups []*claudeResumeGroup) (*claudeResumeGroup, bool) {
	if len(groups) == 1 {
		return groups[0], false
	}
	probeOrder := append([]*claudeResumeGroup(nil), groups...)
	sort.SliceStable(probeOrder, func(a, b int) bool {
		if probeOrder[a].hasTarget != probeOrder[b].hasTarget {
			return probeOrder[a].hasTarget
		}
		return probeOrder[a].rep.Size > probeOrder[b].rep.Size
	})
	need := make(map[*claudeResumeGroup]map[string]bool, len(groups))
	for _, g := range probeOrder {
		want := map[string]bool{}
		for _, h := range groups {
			if h != g && !claudeGroupAlignedIn(g.rep, h) {
				want[h.uuid] = true
			}
		}
		if len(want) == 0 {
			return g, false
		}
		need[g] = want
	}
	scanOrder := append([]*claudeResumeGroup(nil), groups...)
	sort.SliceStable(scanOrder, func(a, b int) bool { return scanOrder[a].rep.Size > scanOrder[b].rep.Size })
	uncertain := false
	for _, g := range scanOrder {
		found, sawAny, err := scanTopLevelUUIDs(g.rep.RealPath, g.rep.Size, need[g])
		if err != nil || !sawAny {
			uncertain = true
			sessionLog.Debug("claude_resume_source_scan_undecidable",
				slog.String("path", logging.SanitizeValue(g.rep.RealPath)),
				slog.String("error", logging.SanitizeValue(fmt.Sprintf("%v", err))))
			continue
		}
		var missing []string
		for u := range need[g] {
			if !found[u] {
				missing = append(missing, u)
			}
		}
		if len(missing) == 0 {
			return g, false
		}
		sort.Strings(missing)
		plan.Missing[g.rep.RealPath] = missing
	}
	return nil, uncertain
}

// claudeGroupAlignedIn reports whether r holds, byte for byte and at the same
// offset, the last record line of some member of h.
func claudeGroupAlignedIn(r *claudeTranscriptCopy, h *claudeResumeGroup) bool {
	for _, x := range h.members {
		if x.LastLen > 0 && alignedLineProbeSum(r.RealPath, r.Size, x.LastOff, x.LastSum, x.LastLen) {
			return true
		}
	}
	return false
}

// claudeResumeInstallPath picks the file an Install writes. It is the copy the
// resume reads when there is one. Otherwise it is a new file under the
// superset's key when that key is a spelling of the launch working dir and
// nothing in the target account shadows it (claude.exe keys by the Windows
// spelling, so the file must sit where the launched binary looks), else
// under the primary key. The path must resolve to
// <real target dir>/projects/<one key>/<sid>.jsonl. A link that leaves the
// account is refused with an error naming it.
func claudeResumeInstallPath(inst *Instance, plan *claudeResumeSourcePlan, ti claudeResumeTargetInfo) (string, error) {
	realProjects := filepath.Join(resolveExistingPath(plan.TargetDir), "projects")
	if info, err := os.Lstat(realProjects); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("refusing to install Claude conversation %s through %s: it is not the account's own projects directory", plan.SessionID, realProjects)
		}
	} else if !claudeResumeAbsent(err) {
		return "", fmt.Errorf("inspect %s: %w", realProjects, err)
	}
	if t := plan.Target; t != nil {
		if filepath.Dir(filepath.Dir(t.RealPath)) != realProjects {
			return "", fmt.Errorf("refusing to replace Claude conversation %s through %s: it resolves to %s, outside %s", plan.SessionID, ti.readPath, t.RealPath, realProjects)
		}
		return t.RealPath, nil
	}
	primaryKey := claudePrimaryProjectKey(inst)
	keys := []string{primaryKey}
	if s := plan.Superset; s != nil && ti.foreignShadow == "" && s.SameCwd && s.Key != primaryKey {
		keys = []string{s.Key, primaryKey}
	}
	for _, key := range keys {
		keyDir := filepath.Join(realProjects, key)
		if real, err := filepath.EvalSymlinks(keyDir); err == nil {
			real = filepath.Clean(real)
			if filepath.Dir(real) != realProjects {
				return "", fmt.Errorf("refusing to install Claude conversation %s through %s: it resolves to %s, outside %s", plan.SessionID, keyDir, real, realProjects)
			}
			keyDir = real
		} else if !claudeResumeAbsent(err) {
			return "", fmt.Errorf("resolve %s: %w", keyDir, err)
		}
		dst := filepath.Join(keyDir, plan.SessionID+".jsonl")
		if plan.Superset != nil && dst == plan.Superset.RealPath {
			continue // the superset already sits here, unread by the resume
		}
		return dst, nil
	}
	return "", fmt.Errorf("no install path for Claude conversation %s apart from its source %s", plan.SessionID, plan.Superset.RealPath)
}

// resolveExistingPath resolves the symlinks of p's longest existing prefix and
// re-appends the rest.
func resolveExistingPath(p string) string {
	p = filepath.Clean(p)
	var rest []string
	for cur := p; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{real}, rest...)...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

// claudeLocateFromPlan maps a plan to LocateConversationConfigDir's answer
// (configDir, sessionID, size) for the sid branch, plan A section 2e:
// Install/TargetCurrent give the superset's dir and size. Divergent gives the
// copy in ownDir (GetClaudeConfigDirForInstance), or nothing. NoData/NoCopies
// give nothing. Undecidable returns legacy=true: run today's largest-copy
// loop. The superset may sit under a project key other than ProjectPath's.
// Callers that migrate from the returned dir must use plan.Superset.RealPath,
// not re-derive the path from ProjectPath.
func claudeLocateFromPlan(plan *claudeResumeSourcePlan, ownDir string) (configDir, sessionID string, size int64, legacy bool) {
	if plan == nil {
		return "", "", 0, true
	}
	switch plan.Verdict {
	case resumeSourceInstall, resumeSourceTargetCurrent:
		if plan.Superset == nil {
			return "", "", 0, true
		}
		return plan.Superset.ConfigDir, plan.SessionID, plan.Superset.Size, false
	case resumeSourceDivergent:
		own := resolveRealPath(filepath.Clean(ownDir))
		if t := plan.Target; t != nil && t.HasData && resolveRealPath(t.ConfigDir) == own {
			return t.ConfigDir, plan.SessionID, t.Size, false
		}
		for _, c := range plan.Copies {
			if c.HasData && resolveRealPath(c.ConfigDir) == own {
				return c.ConfigDir, plan.SessionID, c.Size, false
			}
		}
		return "", "", 0, false
	case resumeSourceUndecidable:
		return "", "", 0, true
	default:
		return "", "", 0, false
	}
}

// Memo: one plan per instance and conversation. The map is package-level so
// Instance gains no field. An entry is reused only inside its TTL, when the
// target dir, candidate dirs and known keys are unchanged, and when every
// probed path has the same Lstat state as at selection. A new copy under a
// foreign key is not probed, so the guard, which runs first in every start,
// restart and native switch, drops the entry and selects fresh: the memo only
// serves the steps of that same operation (restart's fast-path decision, the
// import). Reconcile and the install never use the memo.
type claudeResumeMemoEntry struct {
	plan *claudeResumeSourcePlan
	at   time.Time
}

var (
	claudeResumeMemoMu sync.Mutex
	claudeResumeMemo   = map[string]claudeResumeMemoEntry{}
)

func claudeResumeMemoKey(instanceID, sid string) string { return instanceID + "\x00" + sid }

func claudeResumeMemoForget(instanceID, sid string) {
	claudeResumeMemoMu.Lock()
	delete(claudeResumeMemo, claudeResumeMemoKey(instanceID, sid))
	claudeResumeMemoMu.Unlock()
}

func claudeResumeMemoStore(key string, plan *claudeResumeSourcePlan) {
	claudeResumeMemoMu.Lock()
	defer claudeResumeMemoMu.Unlock()
	if len(claudeResumeMemo) >= claudeResumeMemoMaxEntries {
		now := time.Now()
		for k, e := range claudeResumeMemo {
			if now.Sub(e.at) >= claudeResumeMemoTTL {
				delete(claudeResumeMemo, k)
			}
		}
		for k := range claudeResumeMemo {
			if len(claudeResumeMemo) < claudeResumeMemoMaxEntries {
				break
			}
			delete(claudeResumeMemo, k)
		}
	}
	claudeResumeMemo[key] = claudeResumeMemoEntry{plan: plan, at: time.Now()}
}

// claudeResumePlan is the memoized selection for the spawn path. It passes
// LoadUserConfig(). The returned plan is shared and must not be modified.
func (i *Instance) claudeResumePlan(sid string) (*claudeResumeSourcePlan, error) {
	if i == nil {
		return nil, errors.New("claude resume plan: nil instance")
	}
	sid = strings.TrimSpace(sid)
	cfg, _ := LoadUserConfig()
	key := claudeResumeMemoKey(i.ID, sid)
	claudeResumeMemoMu.Lock()
	entry, ok := claudeResumeMemo[key]
	claudeResumeMemoMu.Unlock()
	if ok && time.Since(entry.at) < claudeResumeMemoTTL && claudeResumePlanStillValid(cfg, i, entry.plan) {
		return entry.plan, nil
	}
	plan, err := selectClaudeResumeSource(cfg, i, sid)
	if err != nil {
		return nil, err
	}
	claudeResumeMemoStore(key, plan)
	return plan, nil
}

func claudeResumePlanStillValid(cfg *UserConfig, inst *Instance, plan *claudeResumeSourcePlan) bool {
	if plan == nil || plan.TargetDir == "" {
		return false
	}
	if claudeResumeTargetDir(cfg, inst) != plan.TargetDir ||
		!equalClaudeResumeStrings(claudeResumeCandidateDirs(cfg, inst, plan.extras...), plan.dirs) ||
		!equalClaudeResumeStrings(claudeResumeKnownKeys(inst), plan.knownKeys) {
		return false
	}
	for _, want := range plan.probes {
		got, _, err := probeClaudeResumePath(want.path)
		if err != nil || got != want {
			return false
		}
	}
	return true
}

func equalClaudeResumeStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for n := range a {
		if a[n] != b[n] {
			return false
		}
	}
	return true
}

// claudeResumeGuardSID returns the conversation the guard protects, or "" when
// the guard does not apply. It applies to a Claude-compatible tool with a local
// transcript, a recorded and verified session id (an id adopted from a disk
// scan is never resumed, see resumeIdentityAllowed), and no fork awaiting start.
func (i *Instance) claudeResumeGuardSID() string {
	if i == nil || i.IsForkAwaitingStart || !IsClaudeCompatible(i.Tool) || !i.TranscriptIsResolvableLocally() {
		return ""
	}
	return i.recordedClaudeSessionID()
}

// guardClaudeResumeSource is the Claude twin of guardCodexRecovery. It runs
// before the spawn lock, and again under it when a start finds the pane may
// still run or a restart has restored an orphaned backup. It never writes a
// conversation copy. It returns nil unless the
// conversation's copies have diverged. Then it records the prepare failure
// (recordPrepareFailure, so callers must not record it again) and returns a
// *ClaudeResumeDivergenceError that wraps ErrClaudeResumeSourceDivergent.
func (i *Instance) guardClaudeResumeSource() error {
	sid := i.claudeResumeGuardSID()
	if sid == "" {
		return nil
	}
	start := time.Now()
	// Fresh for each operation; see the memo's comment.
	claudeResumeMemoForget(i.ID, sid)
	plan, err := i.claudeResumePlan(sid)
	if err != nil {
		i.logClaudeResumeUndecidable(sid, err.Error())
		return nil
	}
	if plan.Verdict == resumeSourceDivergent {
		derr := plan.divergenceError()
		i.recordPrepareFailure("claude --resume "+sid, derr)
		i.logClaudeResumeRefused(derr)
		return derr
	}
	if plan.Verdict == resumeSourceUndecidable {
		i.logClaudeResumeUndecidable(sid, plan.Reason)
	}
	attrs := []any{
		slog.String("instance_id", logging.SanitizeValue(i.ID)),
		slog.String("session_id", logging.SanitizeValue(sid)),
		slog.String("verdict", plan.Verdict.String()),
		slog.Int("copies", len(plan.Copies)),
		slog.Int64("duration_ms", time.Since(start).Milliseconds()),
	}
	if plan.Superset != nil {
		attrs = append(attrs, slog.String("superset", logging.SanitizeValue(plan.Superset.RealPath)))
	}
	if plan.InstallPath != "" {
		attrs = append(attrs, slog.String("install_path", logging.SanitizeValue(plan.InstallPath)))
	}
	sessionLog.Info("claude_resume_source_planned", attrs...)
	return nil
}

// claudeResumeInstallPending reports whether the memoized plan for the
// guarded conversation is Install. Restart uses it to skip the respawn fast
// paths, which would install while the old process still runs.
func (i *Instance) claudeResumeInstallPending() bool {
	sid := i.claudeResumeGuardSID()
	if sid == "" {
		return false
	}
	plan, err := i.claudeResumePlan(sid)
	return err == nil && plan.Verdict == resumeSourceInstall
}

// reconcileClaudeResumeSource installs the superset into the file the resume
// of sid will read. The caller must hold the instance spawn lock and must have
// confirmed that no process of this instance is alive. It selects afresh, with
// no memo:
//
//   - Install: installClaudeResumeSource. A failure is returned, and recorded.
//   - Divergent: the failure is recorded, and the divergence error is returned.
//   - Undecidable: a warning, and nil (today's behaviour).
//   - Any other verdict: nil, and nothing is touched.
//
// sid may be a resume-mode id. It is acted on only when resumeIdentityAllowed
// accepts it, so another session's conversation is never imported.
func (i *Instance) reconcileClaudeResumeSource(sid string) error {
	sid = strings.TrimSpace(sid)
	if i == nil || sid == "" || i.IsForkAwaitingStart || !IsClaudeCompatible(i.Tool) || !i.TranscriptIsResolvableLocally() {
		return nil
	}
	if d := i.resumeIdentityAllowed(sid); !d.Allow {
		sessionLog.Debug("claude_resume_source_reconcile_skipped",
			slog.String("instance_id", logging.SanitizeValue(i.ID)),
			slog.String("session_id", logging.SanitizeValue(sid)),
			slog.String("reason", d.Reason))
		return nil
	}
	defer claudeResumeMemoForget(i.ID, sid)
	cfg, _ := LoadUserConfig()
	plan, err := selectClaudeResumeSource(cfg, i, sid)
	if err != nil {
		i.logClaudeResumeUndecidable(sid, err.Error())
		return nil
	}
	switch plan.Verdict {
	case resumeSourceDivergent:
		derr := plan.divergenceError()
		i.recordPrepareFailure("claude --resume "+sid, derr)
		i.logClaudeResumeRefused(derr)
		return derr
	case resumeSourceUndecidable:
		i.logClaudeResumeUndecidable(sid, plan.Reason)
		return nil
	case resumeSourceInstall:
	default:
		return nil
	}
	if _, err := installClaudeResumeSource(i, plan); err != nil {
		var derr *ClaudeResumeDivergenceError
		if errors.As(err, &derr) {
			i.logClaudeResumeRefused(derr)
		} else {
			sessionLog.Warn("claude_resume_source_install_failed",
				slog.String("instance_id", logging.SanitizeValue(i.ID)),
				slog.String("session_id", logging.SanitizeValue(sid)),
				slog.String("error", logging.SanitizeValue(err.Error())))
		}
		i.recordPrepareFailure("claude --resume "+sid, err)
		return err
	}
	return nil
}

func (i *Instance) logClaudeResumeRefused(derr *ClaudeResumeDivergenceError) {
	paths := make([]string, 0, len(derr.Copies))
	for _, c := range derr.Copies {
		paths = append(paths, c.RealPath)
	}
	sessionLog.Warn("claude_resume_source_refused_divergent",
		slog.String("instance_id", logging.SanitizeValue(i.ID)),
		slog.String("session_id", logging.SanitizeValue(derr.SessionID)),
		slog.String("paths", logging.SanitizeValue(strings.Join(paths, ";"))))
}

func (i *Instance) logClaudeResumeUndecidable(sid, reason string) {
	sessionLog.Warn("claude_resume_source_undecidable",
		slog.String("instance_id", logging.SanitizeValue(i.ID)),
		slog.String("session_id", logging.SanitizeValue(sid)),
		slog.String("reason", logging.SanitizeValue(reason)),
		slog.String("action", "legacy_resume"))
}

// installClaudeResumeSource writes plan.Superset over plan.InstallPath. It
// takes the destination's .switch-install lock (bounded wait) and re-selects
// under it before writing. If the answer is no longer Install, nothing is
// written. If the install path moved, it retries. If the copies have diverged
// since, it returns the divergence error. The existing file is backed up to
// <dst>.pre-resume-<unixnanos> first, and the copy is written through a temp
// file and a rename, dropping suppressed records as today's import does.
// No file other than the destination (and its sidecar dir) is ever opened for
// writing. The sidecar dir is merged after the copy verifies: a sidecar file
// that differs is backed up to <file>.pre-resume-<stamp> and replaced, and a
// failed verification never touches it.
func installClaudeResumeSource(inst *Instance, plan *claudeResumeSourcePlan) (string, error) {
	if inst == nil || plan == nil || plan.Verdict != resumeSourceInstall || plan.Superset == nil {
		return "", errors.New("install Claude resume source: not an install plan")
	}
	start := time.Now()
	for attempt := 0; attempt < claudeResumeInstallAttempts; attempt++ {
		if plan.InstallErr != nil {
			return "", plan.InstallErr
		}
		dst := plan.InstallPath
		dir := filepath.Dir(dst)
		if err := ensureNoSymlinkPath(dir); err != nil {
			return "", fmt.Errorf("unsafe install path for Claude conversation %s: %w", plan.SessionID, err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("create %s: %w", dir, err)
		}
		cleanupStaleSwitchInstallLocks(dir)
		lock, err := AcquireConfigFileLockTimeout(dst+".switch-install", claudeResumeInstallLockWait)
		if err != nil {
			return "", fmt.Errorf("lock %s: %w", dst, err)
		}
		fresh, err := selectClaudeResumeSource(plan.cfg, inst, plan.SessionID, plan.extras...)
		switch {
		case err != nil:
			lock.Release()
			return "", err
		case fresh.Verdict == resumeSourceDivergent:
			lock.Release()
			return "", fresh.divergenceError()
		case fresh.Verdict != resumeSourceInstall:
			lock.Release()
			sessionLog.Info("claude_resume_source_install_skipped",
				slog.String("session_id", logging.SanitizeValue(plan.SessionID)),
				slog.String("verdict", fresh.Verdict.String()))
			return "", nil
		case fresh.InstallErr != nil || fresh.InstallPath != dst:
			lock.Release()
			plan = fresh
			continue
		}
		backup, err := installClaudeResumeSourceLocked(inst, fresh)
		lock.Release()
		if err == nil {
			sessionLog.Info("claude_resume_source_installed",
				slog.String("instance_id", logging.SanitizeValue(inst.ID)),
				slog.String("session_id", logging.SanitizeValue(fresh.SessionID)),
				slog.String("superset", logging.SanitizeValue(fresh.Superset.RealPath)),
				slog.String("target", logging.SanitizeValue(dst)),
				slog.String("backup", logging.SanitizeValue(backup)),
				slog.Int64("duration_ms", time.Since(start).Milliseconds()))
		}
		return backup, err
	}
	return "", fmt.Errorf("install Claude conversation %s: the install path kept changing", plan.SessionID)
}

func installClaudeResumeSourceLocked(inst *Instance, plan *claudeResumeSourcePlan) (string, error) {
	dst, src := plan.InstallPath, plan.Superset.RealPath
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	backup := ""
	if info, err := os.Lstat(dst); err == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("refusing to replace %s: not a regular file", dst)
		}
		if backup, err = snapshotClaudeResumeTarget(dst); err != nil {
			return "", err
		}
	} else if !claudeResumeAbsent(err) {
		return "", fmt.Errorf("inspect %s: %w", dst, err)
	}
	written, err := copyConversationStripped(src, dst)
	if err != nil {
		return backup, fmt.Errorf("install Claude conversation %s from %s: %w", dst, src, err)
	}
	if err := syncRegularFile(dst); err != nil {
		sessionLog.Warn("claude_resume_source_sync_failed", slog.String("path", logging.SanitizeValue(dst)), slog.String("error", logging.SanitizeValue(err.Error())))
	}
	fsyncDir(filepath.Dir(dst))
	if verr := verifyClaudeResumeInstall(inst, plan.TargetDir, plan.SessionID, dst, plan.Superset.LastUUID); verr != nil {
		return backup, rollbackClaudeResumeInstall(dst, backup, written, verr)
	}
	// The sidecar dir is merged only after the transcript passed verification,
	// because the rollback above restores the transcript and nothing else.
	srcSide, dstSide := strings.TrimSuffix(src, ".jsonl"), strings.TrimSuffix(dst, ".jsonl")
	if info, err := os.Lstat(srcSide); err == nil && info.IsDir() {
		if err := mergeClaudeSidecarDir(srcSide, dstSide, stamp); err != nil {
			sessionLog.Warn("claude_resume_source_sidecar_merge_failed",
				slog.String("source", logging.SanitizeValue(srcSide)),
				slog.String("target", logging.SanitizeValue(dstSide)),
				slog.String("error", logging.SanitizeValue(err.Error())))
		}
	}
	return backup, nil
}

// verifyClaudeResumeInstall checks that dst now ends at the superset's last
// record and that the resume reads dst itself: a primary-key copy that appears
// during the install, or one in another project folder, would be read first.
func verifyClaudeResumeInstall(inst *Instance, targetDir, sid, dst, wantUUID string) error {
	info, err := os.Lstat(dst)
	if err != nil {
		return err
	}
	_, _, got, err := claudeLastRecord(dst, info.Size())
	if err != nil {
		return err
	}
	if got != wantUUID {
		return fmt.Errorf("installed copy ends at record %q, want %q", got, wantUUID)
	}
	ti := resolveClaudeResumeTarget(inst, targetDir, sid)
	if ti.err != nil {
		return ti.err
	}
	want := filepath.Clean(dst)
	if real, err := filepath.EvalSymlinks(dst); err == nil {
		want = filepath.Clean(real)
	}
	if ti.readReal != want {
		return fmt.Errorf("the resume would read %q, not %s", ti.readReal, dst)
	}
	if !sessionHasConversationData(inst, sid) {
		return fmt.Errorf("the resume would not read %s", dst)
	}
	return nil
}

// rollbackClaudeResumeInstall undoes a failed install, but only while dst
// still holds exactly the bytes the install wrote. Otherwise it keeps both
// files and says where they are.
func rollbackClaudeResumeInstall(dst, backup string, written int64, cause error) error {
	info, err := os.Lstat(dst)
	if err != nil || !info.Mode().IsRegular() || info.Size() != written {
		if backup != "" {
			return fmt.Errorf("installed Claude conversation %s failed verification (%v) and has changed since; kept it, and the previous copy at %s", dst, cause, backup)
		}
		return fmt.Errorf("installed Claude conversation %s failed verification (%v) and has changed since; kept it", dst, cause)
	}
	if backup == "" {
		if err := os.Remove(dst); err != nil {
			return fmt.Errorf("installed Claude conversation %s failed verification (%v), and removing it failed: %w", dst, cause, err)
		}
		return fmt.Errorf("installed Claude conversation %s failed verification (%v); removed it", dst, cause)
	}
	if err := os.Rename(backup, dst); err != nil {
		return fmt.Errorf("installed Claude conversation %s failed verification (%v), and restoring %s failed: %w", dst, cause, backup, err)
	}
	fsyncDir(filepath.Dir(dst))
	return fmt.Errorf("installed Claude conversation %s failed verification (%v); restored the previous copy", dst, cause)
}

// snapshotClaudeResumeTarget copies dst to <dst>.pre-resume-<unixnanos>,
// reserved with O_EXCL, synced and checked by sha256 against the original.
// The live file never disappears. The name keeps backups out of
// RestoreOrphanedConversationBackup's .bak- glob, Claude's *.jsonl listing and
// the collector's exact-name match.
func snapshotClaudeResumeTarget(dst string) (string, error) {
	want, err := sha256File(dst)
	if err != nil {
		return "", fmt.Errorf("hash %s: %w", dst, err)
	}
	for n := 0; n < 100; n++ {
		suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
		if n > 0 {
			suffix += "-" + strconv.Itoa(n)
		}
		backup := dst + claudeResumeBackupInfix + suffix
		f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reserve backup %s: %w", backup, err)
		}
		if err := f.Close(); err != nil {
			return "", err
		}
		if err := copyFileVerified(dst, backup); err != nil {
			_ = os.Remove(backup)
			return "", fmt.Errorf("back up %s: %w", dst, err)
		}
		if err := syncRegularFile(backup); err != nil {
			return "", fmt.Errorf("sync backup %s: %w", backup, err)
		}
		fsyncDir(filepath.Dir(backup))
		got, err := sha256File(backup)
		if err != nil {
			return "", err
		}
		if got != want {
			return "", fmt.Errorf("%s changed while it was backed up; kept the snapshot at %s and refused to replace it", dst, backup)
		}
		return backup, nil
	}
	return "", fmt.Errorf("no free backup name for %s", dst)
}

// mergeClaudeSidecarDir adds the superset's sidecar files (<sid>/subagents,
// <sid>/tool-results, ...) to the target's sidecar dir. A missing file is
// copied. An identical file is skipped. A different file is backed up to
// <file>.pre-resume-<stamp> and then replaced. Links and special files are
// skipped, and nothing is ever deleted.
func mergeClaudeSidecarDir(srcDir, dstDir, stamp string) error {
	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			if err := ensureNoSymlinkPath(target); err != nil {
				return err
			}
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := os.Lstat(target)
		switch {
		case err == nil:
			if !info.Mode().IsRegular() {
				return fmt.Errorf("refusing to replace %s: not a regular file", target)
			}
			same, err := claudeResumeSameFile(path, target)
			if err != nil {
				return err
			}
			if same {
				return nil
			}
			if err := claudeResumeCopyAtomic(target, target+claudeResumeBackupInfix+stamp); err != nil {
				return err
			}
		case !claudeResumeAbsent(err):
			return err
		}
		return claudeResumeCopyAtomic(path, target)
	})
}

func claudeResumeSameFile(a, b string) (bool, error) {
	ia, err := os.Lstat(a)
	if err != nil {
		return false, err
	}
	ib, err := os.Lstat(b)
	if err != nil {
		return false, err
	}
	if ia.Size() != ib.Size() {
		return false, nil
	}
	ha, err := sha256File(a)
	if err != nil {
		return false, err
	}
	hb, err := sha256File(b)
	if err != nil {
		return false, err
	}
	return ha == hb, nil
}

// claudeResumeCopyAtomic copies src to dst through a synced temp file in dst's
// directory and a rename, so dst is never left partial.
func claudeResumeCopyAtomic(src, dst string) error {
	if err := ensureNoSymlinkPath(filepath.Dir(dst)); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	n, copyErr := io.Copy(tmp, in)
	if copyErr == nil {
		copyErr = tmp.Sync()
	}
	if closeErr := tmp.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr == nil && n != info.Size() {
		copyErr = fmt.Errorf("size mismatch copying %s: wrote %d of %d bytes", src, n, info.Size())
	}
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return copyErr
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
