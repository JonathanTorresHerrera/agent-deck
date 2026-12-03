package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for the Claude resume-source guard (WO-DECK-RESUME-STALE-01). They
// call selection, the guard and reconcile directly: no Start, no tmux, no
// processes. Every fixture is synthetic and lives under a temp HOME with
// CLAUDE_CONFIG_DIR and CODEX_HOME cleared, because the code under test
// writes transcripts.

const crsSID = "sess-1"

type crsFixture struct {
	home    string
	acct    map[string]string // account name -> Claude config dir
	project string
	inst    *Instance
}

// newCRSFixture builds three accounts (acct-a, acct-b, acct-c) with Claude
// config dirs, a project dir, and an instance on acct-a.
func newCRSFixture(t *testing.T) *crsFixture {
	t.Helper()
	home := withTempHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	prev := hostSpellingsEnabled
	hostSpellingsEnabled = func() bool { return false }
	t.Cleanup(func() { hostSpellingsEnabled = prev })

	f := &crsFixture{home: home, acct: map[string]string{}}
	var cfg strings.Builder
	for _, name := range []string{"acct-a", "acct-b", "acct-c"} {
		dir := filepath.Join(home, "accounts", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		f.acct[name] = dir
		fmt.Fprintf(&cfg, "[profiles.%s.claude]\nconfig_dir = %q\n\n", name, dir)
	}
	writeConfig(t, home, cfg.String())
	ClearUserConfigCache()
	f.project = filepath.Join(home, "proj", "rs-app")
	if err := os.MkdirAll(f.project, 0o700); err != nil {
		t.Fatal(err)
	}
	f.inst = &Instance{ID: "rs-1", Title: "rs-1", Tool: "claude", Account: "acct-a", ProjectPath: f.project, ClaudeSessionID: crsSID}
	crsResetMemo()
	t.Cleanup(crsResetMemo)
	return f
}

func crsResetMemo() {
	claudeResumeMemoMu.Lock()
	claudeResumeMemo = map[string]claudeResumeMemoEntry{}
	claudeResumeMemoMu.Unlock()
}

func (f *crsFixture) keyPath(acct, key string) string {
	return filepath.Join(f.acct[acct], "projects", key, crsSID+".jsonl")
}

// path is the copy under the instance's primary key in acct.
func (f *crsFixture) path(acct string) string {
	return f.keyPath(acct, claudePrimaryProjectKey(f.inst))
}

func (f *crsFixture) accounts() string { return filepath.Join(f.home, "accounts") }

// crsRecord renders one record in Claude's field order, with neutral text.
func crsRecord(uuid, parent, typ string, minute int) string {
	rec := struct {
		ParentUUID  *string         `json:"parentUuid"`
		IsSidechain bool            `json:"isSidechain"`
		SessionID   string          `json:"sessionId"`
		Type        string          `json:"type"`
		Message     json.RawMessage `json:"message"`
		UUID        string          `json:"uuid"`
		Timestamp   string          `json:"timestamp"`
	}{SessionID: crsSID, Type: typ, UUID: uuid}
	if parent != "" {
		rec.ParentUUID = &parent
	}
	rec.Message = json.RawMessage(fmt.Sprintf(`{"role":%q,"content":"turn %s"}`, typ, uuid))
	rec.Timestamp = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute).Format(time.RFC3339)
	b, err := json.Marshal(rec)
	if err != nil {
		panic(err)
	}
	return string(b) + "\n"
}

// crsLines renders a chain of records, each the parent of the next, one
// minute apart.
func crsLines(uuids ...string) []string {
	lines := make([]string, len(uuids))
	parent := ""
	for n, u := range uuids {
		typ := "user"
		if n%2 == 1 {
			typ = "assistant"
		}
		lines[n] = crsRecord(u, parent, typ, n+1)
		parent = u
	}
	return lines
}

func crsConv(uuids ...string) string { return strings.Join(crsLines(uuids...), "") }

// crsSuppression renders a record of a type a cross-account copy drops. It
// carries a uuid on purpose: it must still never count as a last record.
func crsSuppression(id string) string {
	return fmt.Sprintf(`{"type":"history-suppression","sessionId":%q,"uuid":%q}`+"\n", crsSID, id)
}

func crsWrite(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func crsRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func crsReal(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func crsGlob(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func crsConfig(t *testing.T) *UserConfig {
	t.Helper()
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func crsSelect(t *testing.T, f *crsFixture) *claudeResumeSourcePlan {
	t.Helper()
	plan, err := selectClaudeResumeSource(crsConfig(t), f.inst, crsSID)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	return plan
}

// crsLastUUID reads the last top-level uuid of a non-suppressed record,
// independently of the code under test.
func crsLastUUID(t *testing.T, path string) string {
	t.Helper()
	lines := strings.Split(strings.TrimRight(crsRead(t, path), "\n"), "\n")
	for n := len(lines) - 1; n >= 0; n-- {
		var rec struct {
			Type string `json:"type"`
			UUID string `json:"uuid"`
		}
		if json.Unmarshal([]byte(lines[n]), &rec) != nil || rec.UUID == "" || rec.Type == "history-suppression" || rec.Type == "bridge-session" {
			continue
		}
		return rec.UUID
	}
	return ""
}

type crsFileState struct {
	mode fs.FileMode
	size int64
	mod  time.Time
	sum  string
	link string
}

// crsSnapshot records every entry under root: mode, and for files size,
// mtime and sha256, and for links their target.
func crsSnapshot(t *testing.T, root string) map[string]crsFileState {
	t.Helper()
	out := map[string]crsFileState{}
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return out
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		st := crsFileState{mode: info.Mode()}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			st.link, _ = os.Readlink(path)
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			st.size, st.mod, st.sum = info.Size(), info.ModTime(), hex.EncodeToString(sum[:])
		}
		out[path] = st
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func crsSameState(a, b crsFileState) bool {
	return a.mode == b.mode && a.size == b.size && a.mod.Equal(b.mod) && a.sum == b.sum && a.link == b.link
}

func crsAssertUnchanged(t *testing.T, before, after map[string]crsFileState) {
	t.Helper()
	for p, b := range before {
		a, ok := after[p]
		switch {
		case !ok:
			t.Errorf("%s disappeared", p)
		case !crsSameState(a, b):
			t.Errorf("%s changed: %+v -> %+v", p, b, a)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("%s appeared", p)
		}
	}
}

func TestClaudeResumeSource_SupersetPick(t *testing.T) {
	l := crsLines("u1", "u2", "u3")
	cases := []struct {
		name      string
		target    string
		wantScans int64
	}{
		// The superset grew from the target by appending: one aligned probe
		// settles it, without a scan.
		{"VerbatimPrefix", strings.Join(l, ""), 0},
		// A suppressed record in the target shifts its offsets, so the probe
		// misses and one streaming scan of the superset settles it.
		{"NonVerbatimSuperset", l[0] + crsSuppression("s-1") + l[1] + l[2], 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCRSFixture(t)
			target := crsWrite(t, f.path("acct-a"), tc.target)
			stale := crsWrite(t, f.path("acct-b"), crsConv("u1", "u2"))
			superset := crsConv("u1", "u2", "u3", "u4", "u5")
			source := crsWrite(t, f.path("acct-c"), superset+crsSuppression("s-9"))
			before := crsSnapshot(t, f.accounts())

			if err := f.inst.guardClaudeResumeSource(); err != nil {
				t.Fatalf("guard: %v", err)
			}
			crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
			if !f.inst.claudeResumeInstallPending() {
				t.Fatal("claudeResumeInstallPending = false, want true")
			}

			scans := resumeScanCount.Load()
			plan := crsSelect(t, f)
			if got := resumeScanCount.Load() - scans; got != tc.wantScans {
				t.Errorf("selection ran %d scans, want %d", got, tc.wantScans)
			}
			if plan.Verdict != resumeSourceInstall {
				t.Fatalf("verdict = %v (%s), want install", plan.Verdict, plan.Reason)
			}
			if plan.Superset == nil || plan.Superset.RealPath != crsReal(t, source) || plan.Superset.LastUUID != "u5" {
				t.Fatalf("superset = %+v, want %s ending at u5", plan.Superset, source)
			}
			if plan.Target == nil || plan.Target.RealPath != crsReal(t, target) || !plan.Target.InTarget || plan.Target.ModTime.IsZero() {
				t.Fatalf("target = %+v, want %s", plan.Target, target)
			}
			if plan.InstallPath != crsReal(t, target) || plan.InstallErr != nil {
				t.Fatalf("install path = %q (%v), want %s", plan.InstallPath, plan.InstallErr, target)
			}

			if err := f.inst.reconcileClaudeResumeSource(crsSID); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			if got := crsRead(t, target); got != superset {
				t.Fatalf("target after reconcile =\n%s\nwant the superset without its suppression record:\n%s", got, superset)
			}
			if got := crsLastUUID(t, target); got != "u5" {
				t.Fatalf("target ends at %q, want u5", got)
			}
			if !sessionHasConversationData(f.inst, crsSID) || !conversationIsResumable(f.inst, crsSID) {
				t.Fatal("the reconciled target is not resumable")
			}
			backups := crsGlob(t, target+".pre-resume-*")
			if len(backups) != 1 || crsRead(t, backups[0]) != tc.target {
				t.Fatalf("backups = %v, want exactly one holding the old target", backups)
			}
			if bak := crsGlob(t, filepath.Join(filepath.Dir(target), "*.bak-*")); len(bak) != 0 {
				t.Fatalf("unexpected .bak- files: %v", bak)
			}
			after := crsSnapshot(t, f.accounts())
			for _, p := range []string{stale, source} {
				if !crsSameState(before[p], after[p]) {
					t.Errorf("%s changed", p)
				}
			}
		})
	}
}

func TestClaudeResumeSource_DivergenceRefuse(t *testing.T) {
	f := newCRSFixture(t)
	shared := crsConv("u1", "u2", "u3")
	// The target holds the newest event (a4, after b5) and is still refused:
	// a resumed stale copy carries the newest events too.
	target := crsWrite(t, f.path("acct-a"), shared+crsRecord("a4", "u3", "assistant", 59))
	other := crsWrite(t, f.path("acct-c"), shared+crsRecord("b4", "u3", "assistant", 4)+crsRecord("b5", "b4", "user", 5))
	before := crsSnapshot(t, f.accounts())

	plan := crsSelect(t, f)
	if plan.Verdict != resumeSourceDivergent {
		t.Fatalf("verdict = %v (%s), want divergent", plan.Verdict, plan.Reason)
	}
	if got := plan.Missing[crsReal(t, target)]; len(got) != 1 || got[0] != "b5" {
		t.Errorf("target missing = %v, want [b5]", got)
	}
	if got := plan.Missing[crsReal(t, other)]; len(got) != 1 || got[0] != "a4" {
		t.Errorf("other missing = %v, want [a4]", got)
	}

	calls := []struct {
		name string
		call func() error
	}{
		{"guard", f.inst.guardClaudeResumeSource},
		{"reconcile", func() error { return f.inst.reconcileClaudeResumeSource(crsSID) }},
	}
	for _, c := range calls {
		err := c.call()
		if !errors.Is(err, ErrClaudeResumeSourceDivergent) {
			t.Fatalf("%s: err = %v, want ErrClaudeResumeSourceDivergent", c.name, err)
		}
		var derr *ClaudeResumeDivergenceError
		if !errors.As(err, &derr) || len(derr.Copies) != 2 {
			t.Fatalf("%s: err = %#v, want a ClaudeResumeDivergenceError with two copies", c.name, err)
		}
		msg := err.Error()
		for _, want := range []string{crsReal(t, target), crsReal(t, other), "account acct-a", "account acct-c", "missing b5", "missing a4", crsSID + ".jsonl.diverged-"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: message %q does not contain %q", c.name, msg, want)
			}
		}
	}
	crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
	rec, err := readSpawnFailureRecord(f.inst.ID)
	if err != nil || rec == nil || rec.Reason != "prepare_failed" || !strings.Contains(rec.DyingOutput, "diverged") {
		t.Fatalf("spawn failure record = %+v, %v; want a prepare_failed record naming the divergence", rec, err)
	}
}

func TestClaudeResumeSource_NoOp(t *testing.T) {
	stub := `{"type":"summary","summary":"stub","leafUuid":"u0"}` + "\n"
	cases := []struct {
		name  string
		files map[string]string // account -> content under the primary key
		want  resumeSourceVerdict
	}{
		{"TargetIsSuperset", map[string]string{"acct-a": crsConv("u1", "u2", "u3", "u4", "u5"), "acct-c": crsConv("u1", "u2", "u3")}, resumeSourceTargetCurrent},
		{"IdenticalCopies", map[string]string{"acct-a": crsConv("u1", "u2", "u3"), "acct-b": crsConv("u1", "u2", "u3"), "acct-c": crsConv("u1", "u2", "u3")}, resumeSourceTargetCurrent},
		{"OnlyTarget", map[string]string{"acct-a": crsConv("u1", "u2", "u3")}, resumeSourceTargetCurrent},
		{"NoCopies", map[string]string{}, resumeSourceNoCopies},
		{"StubsOnly", map[string]string{"acct-a": stub, "acct-c": stub}, resumeSourceNoData},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCRSFixture(t)
			for acct, content := range tc.files {
				crsWrite(t, f.path(acct), content)
			}
			before := crsSnapshot(t, f.accounts())
			if plan := crsSelect(t, f); plan.Verdict != tc.want {
				t.Fatalf("verdict = %v (%s), want %v", plan.Verdict, plan.Reason, tc.want)
			}
			if err := f.inst.guardClaudeResumeSource(); err != nil {
				t.Fatalf("guard: %v", err)
			}
			if f.inst.claudeResumeInstallPending() {
				t.Fatal("claudeResumeInstallPending = true, want false")
			}
			if err := f.inst.reconcileClaudeResumeSource(crsSID); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
		})
	}
}

func TestClaudeResumeSource_NestedUUIDNotContainment(t *testing.T) {
	f := newCRSFixture(t)
	crsWrite(t, f.path("acct-a"), crsConv("u1", "u2", "u3"))
	// A tool result that embeds a whole record carrying "uuid":"u3". Only a
	// top-level uuid counts, so this copy does not contain the target.
	nested := fmt.Sprintf(`{"parentUuid":"u2","isSidechain":false,"sessionId":%q,"type":"user","message":{"role":"user","content":"tool output"},"toolUseResult":{"parentUuid":"u2","sessionId":%q,"type":"assistant","uuid":"u3"},"uuid":"t3","timestamp":"2026-01-01T00:03:00Z"}`+"\n", crsSID, crsSID)
	crsWrite(t, f.path("acct-c"), crsConv("u1", "u2")+nested+crsRecord("x4", "t3", "assistant", 4))

	if plan := crsSelect(t, f); plan.Verdict != resumeSourceDivergent {
		t.Fatalf("verdict = %v (%s), want divergent", plan.Verdict, plan.Reason)
	}
	if err := f.inst.guardClaudeResumeSource(); !errors.Is(err, ErrClaudeResumeSourceDivergent) {
		t.Fatalf("guard: err = %v, want ErrClaudeResumeSourceDivergent", err)
	}
}

func TestClaudeResumeSource_IgnoresBackupNames(t *testing.T) {
	f := newCRSFixture(t)
	target := crsWrite(t, f.path("acct-a"), crsConv("u1", "u2", "u3"))
	longer := crsConv("u1", "u2", "u3", "u4", "u5", "u6", "u7", "u8", "u9")
	for _, suffix := range []string{".bak-1", ".pre-resume-1", ".diverged-x", ".pre-switch-1", ".tmp-1"} {
		crsWrite(t, target+suffix, longer)
		crsWrite(t, f.path("acct-c")+suffix, longer)
	}
	before := crsSnapshot(t, f.accounts())

	plan := crsSelect(t, f)
	if plan.Verdict != resumeSourceTargetCurrent || len(plan.Copies) != 1 {
		t.Fatalf("verdict = %v (%s) with %d copies, want target_current with only the target", plan.Verdict, plan.Reason, len(plan.Copies))
	}
	if err := f.inst.guardClaudeResumeSource(); err != nil {
		t.Fatalf("guard: %v", err)
	}
	if err := f.inst.reconcileClaudeResumeSource(crsSID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
}

func TestClaudeResumeSource_JunctionKey(t *testing.T) {
	t.Run("LinkInsideAccount", func(t *testing.T) {
		f := newCRSFixture(t)
		projects := filepath.Join(f.acct["acct-a"], "projects")
		stale := crsWrite(t, f.keyPath("acct-a", "-rs-alt-key"), crsConv("u1", "u2", "u3"))
		link := filepath.Join(projects, claudePrimaryProjectKey(f.inst))
		if err := os.Symlink(filepath.Join(projects, "-rs-alt-key"), link); err != nil {
			t.Skipf("symlink: %v", err)
		}
		crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4", "u5"))

		if err := f.inst.reconcileClaudeResumeSource(crsSID); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if got := crsLastUUID(t, stale); got != "u5" {
			t.Fatalf("real file under the linked key ends at %q, want u5", got)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("key link was replaced: %v %v", info, err)
		}
		if !sessionHasConversationData(f.inst, crsSID) {
			t.Fatal("sessionHasConversationData = false after install through the link")
		}
		if backups := crsGlob(t, stale+".pre-resume-*"); len(backups) != 1 {
			t.Fatalf("backups = %v, want one beside the real file", backups)
		}
	})

	t.Run("LinkOutsideAccount", func(t *testing.T) {
		f := newCRSFixture(t)
		projects := filepath.Join(f.acct["acct-a"], "projects")
		outside := filepath.Join(f.home, "outside", "keydir")
		crsWrite(t, filepath.Join(outside, crsSID+".jsonl"), crsConv("u1", "u2", "u3"))
		if err := os.MkdirAll(projects, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(projects, claudePrimaryProjectKey(f.inst))
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("symlink: %v", err)
		}
		crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4", "u5"))
		beforeAccounts := crsSnapshot(t, f.accounts())
		beforeOutside := crsSnapshot(t, filepath.Dir(outside))

		err := f.inst.reconcileClaudeResumeSource(crsSID)
		if err == nil || !strings.Contains(err.Error(), link) {
			t.Fatalf("reconcile: err = %v, want a refusal naming %s", err, link)
		}
		crsAssertUnchanged(t, beforeAccounts, crsSnapshot(t, f.accounts()))
		crsAssertUnchanged(t, beforeOutside, crsSnapshot(t, filepath.Dir(outside)))
	})
}

func TestClaudeResumeSource_SupersetBeatsLargerStale(t *testing.T) {
	f := newCRSFixture(t)
	var pad strings.Builder
	for n := 0; pad.Len() < 2<<20; n++ {
		fmt.Fprintf(&pad, `{"type":"history-suppression","sessionId":%q,"uuid":"s-%d","note":%q}`+"\n", crsSID, n, strings.Repeat("x", 1000))
	}
	larger := crsWrite(t, f.path("acct-b"), crsConv("u1", "u2", "u3")+pad.String())
	smaller := crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4", "u5"))
	lInfo, _ := os.Stat(larger)
	sInfo, _ := os.Stat(smaller)
	if lInfo.Size() <= sInfo.Size() {
		t.Fatalf("precondition: stale copy (%d bytes) must be larger than the superset (%d bytes)", lInfo.Size(), sInfo.Size())
	}

	plan := crsSelect(t, f)
	if plan.Verdict != resumeSourceInstall || plan.Superset == nil || plan.Superset.ConfigDir != f.acct["acct-c"] || plan.Target != nil {
		t.Fatalf("plan = %v (%s) superset %+v target %+v; want install from acct-c with no target copy", plan.Verdict, plan.Reason, plan.Superset, plan.Target)
	}
	if err := f.inst.reconcileClaudeResumeSource(crsSID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	target := f.path("acct-a")
	if got := crsLastUUID(t, target); got != "u5" {
		t.Fatalf("target ends at %q, want u5", got)
	}
	if backups := crsGlob(t, target+".pre-resume-*"); len(backups) != 0 {
		t.Fatalf("backups = %v, want none (there was no target)", backups)
	}
	if !sessionHasConversationData(f.inst, crsSID) {
		t.Fatal("sessionHasConversationData = false after install")
	}
}

// A failed verification rolls the transcript back and must leave the sidecar
// dir alone: the rollback restores only the transcript.
func TestClaudeResumeSource_FailedVerifyLeavesSidecarsAlone(t *testing.T) {
	f := newCRSFixture(t)
	oldConv := crsConv("u1", "u2")
	target := crsWrite(t, f.path("acct-a"), oldConv)
	source := crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3"))
	dstSide := strings.TrimSuffix(target, ".jsonl")
	sidecar := filepath.Join(dstSide, "tool-results", "t1.txt")
	crsWrite(t, sidecar, "old")
	crsWrite(t, filepath.Join(strings.TrimSuffix(source, ".jsonl"), "tool-results", "t1.txt"), "new")

	plan := crsSelect(t, f)
	if plan.Verdict != resumeSourceInstall || plan.Superset == nil {
		t.Fatalf("plan = %v (%s), want an install", plan.Verdict, plan.Reason)
	}
	bad := *plan
	sup := *plan.Superset
	sup.LastUUID = "absent"
	bad.Superset = &sup
	if _, err := installClaudeResumeSourceLocked(f.inst, &bad); err == nil {
		t.Fatal("install: err = nil, want a verification failure")
	}
	if got := crsRead(t, target); got != oldConv {
		t.Errorf("transcript was not restored: ends at %q", crsLastUUID(t, target))
	}
	if got := crsRead(t, sidecar); got != "old" {
		t.Errorf("sidecar = %q, want it untouched (old)", got)
	}
	if backups := crsGlob(t, sidecar+".pre-resume-*"); len(backups) != 0 {
		t.Errorf("sidecar backups = %v, want none", backups)
	}
}

// Verification must fail unless the file the resume reads is the installed
// file: a primary-key copy that is not dst is read first.
func TestClaudeResumeSource_VerifyRequiresResumeToReadDst(t *testing.T) {
	f := newCRSFixture(t)
	conv := crsConv("u1", "u2")
	targetDir := f.acct["acct-a"]

	dst := crsWrite(t, f.path("acct-a"), conv)
	if err := verifyClaudeResumeInstall(f.inst, targetDir, crsSID, dst, "u2"); err != nil {
		t.Fatalf("verify with dst as the file the resume reads: %v", err)
	}

	// dst sits under another project key while a primary-key copy exists.
	other := crsWrite(t, f.keyPath("acct-a", "other-key"), conv)
	if err := verifyClaudeResumeInstall(f.inst, targetDir, crsSID, other, "u2"); err == nil {
		t.Fatal("verify passed although the resume reads the primary-key copy, not dst")
	}
}

func TestClaudeResumeSource_DivergentImportsNothing(t *testing.T) {
	f := newCRSFixture(t)
	shared := crsConv("u1", "u2")
	crsWrite(t, f.path("acct-b"), shared+crsRecord("b3", "u2", "user", 3))
	crsWrite(t, f.path("acct-c"), shared+crsRecord("c3", "u2", "user", 3))
	before := crsSnapshot(t, f.accounts())

	if plan := crsSelect(t, f); plan.Verdict != resumeSourceDivergent || plan.Target != nil {
		t.Fatalf("verdict = %v (%s), want divergent with no target", plan.Verdict, plan.Reason)
	}
	if err := f.inst.guardClaudeResumeSource(); !errors.Is(err, ErrClaudeResumeSourceDivergent) {
		t.Fatalf("guard: err = %v, want ErrClaudeResumeSourceDivergent", err)
	}
	if err := f.inst.reconcileClaudeResumeSource(crsSID); !errors.Is(err, ErrClaudeResumeSourceDivergent) {
		t.Fatalf("reconcile: err = %v, want ErrClaudeResumeSourceDivergent", err)
	}
	if _, err := os.Lstat(filepath.Join(f.acct["acct-a"], "projects")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("target projects dir was created: %v", err)
	}
	crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
}

// The LocateConversationConfigDir expectation (plan A section 2e), through
// selection with an in-memory config and claudeLocateFromPlan.
func TestClaudeResumeSource_LocatePicksSuperset(t *testing.T) {
	t.Run("Superset", func(t *testing.T) {
		f := newCRSFixture(t)
		crsWrite(t, f.path("acct-b"), crsConv("u1", "u2", "u3")+strings.Repeat(crsSuppression("s-1"), 2000))
		source := crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4", "u5"))
		plan, err := selectClaudeResumeSource(locateTestConfig(f.acct), f.inst, crsSID)
		if err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(source)
		dir, sid, size, legacy := claudeLocateFromPlan(plan, f.acct["acct-a"])
		if dir != f.acct["acct-c"] || sid != crsSID || size != info.Size() || legacy {
			t.Fatalf("locate = (%q, %q, %d, %v), want (%q, %q, %d, false)", dir, sid, size, legacy, f.acct["acct-c"], crsSID, info.Size())
		}
	})
	t.Run("DivergentKeepsOwnCopy", func(t *testing.T) {
		f := newCRSFixture(t)
		own := crsWrite(t, f.path("acct-a"), crsConv("u1", "u2")+crsRecord("a3", "u2", "user", 3))
		crsWrite(t, f.path("acct-c"), crsConv("u1", "u2")+crsRecord("c3", "u2", "user", 3))
		plan, err := selectClaudeResumeSource(locateTestConfig(f.acct), f.inst, crsSID)
		if err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(own)
		dir, sid, size, legacy := claudeLocateFromPlan(plan, f.acct["acct-a"])
		if plan.Verdict != resumeSourceDivergent || dir != f.acct["acct-a"] || sid != crsSID || size != info.Size() || legacy {
			t.Fatalf("locate = %v (%q, %q, %d, %v), want divergent (%q, %q, %d, false)", plan.Verdict, dir, sid, size, legacy, f.acct["acct-a"], crsSID, info.Size())
		}
	})
	t.Run("UndecidableFallsBackToLegacy", func(t *testing.T) {
		f := newCRSFixture(t)
		uuidless := `{"type":"user","sessionId":"` + crsSID + `"}` + "\n"
		crsWrite(t, f.path("acct-a"), uuidless)
		crsWrite(t, f.path("acct-c"), uuidless+uuidless)
		plan, err := selectClaudeResumeSource(locateTestConfig(f.acct), f.inst, crsSID)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, legacy := claudeLocateFromPlan(plan, f.acct["acct-a"]); plan.Verdict != resumeSourceUndecidable || !legacy {
			t.Fatalf("verdict = %v (%s), legacy = %v; want undecidable and legacy", plan.Verdict, plan.Reason, legacy)
		}
	})
}

func TestClaudeResumeSource_Memoized(t *testing.T) {
	f := newCRSFixture(t)
	l := crsLines("u1", "u2", "u3")
	crsWrite(t, f.path("acct-a"), l[0]+crsSuppression("s-1")+l[1]+l[2])
	crsWrite(t, f.path("acct-b"), crsConv("u1", "u2"))
	source := crsWrite(t, f.path("acct-c"), crsConv("u1", "u2", "u3", "u4", "u5"))

	start := resumeScanCount.Load()
	p1, err := f.inst.claudeResumePlan(crsSID)
	if err != nil || p1.Verdict != resumeSourceInstall {
		t.Fatalf("first plan = %+v, %v; want install", p1, err)
	}
	if got := resumeScanCount.Load() - start; got != 1 {
		t.Fatalf("first plan ran %d scans, want 1", got)
	}
	p2, err := f.inst.claudeResumePlan(crsSID)
	if err != nil || p2 != p1 {
		t.Fatalf("second plan = %p, %v; want the memoized %p", p2, err, p1)
	}
	if got := resumeScanCount.Load() - start; got != 1 {
		t.Fatalf("after the memo hit: %d scans, want 1", got)
	}

	fh, err := os.OpenFile(source, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(crsRecord("u6", "u5", "user", 6)); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	p3, err := f.inst.claudeResumePlan(crsSID)
	if err != nil || p3 == p1 || p3.Superset == nil || p3.Superset.LastUUID != "u6" {
		t.Fatalf("plan after an append = %+v, %v; want a fresh plan ending at u6", p3, err)
	}
	if got := resumeScanCount.Load() - start; got != 2 {
		t.Fatalf("after the append: %d scans, want 2", got)
	}
}

// The launch cwd is the repo root (key K1); the only copy sits in the same
// account under a worktree's key (K2). Deck launches Claude in
// EffectiveWorkingDir, never in ClaudeTranscriptCwd, so the copy is installed
// under K1 and K2 is left alone. Once ProjectPath itself has moved to the
// worktree (RecordClaudeTranscriptLocation does that), K2 is what the resume
// reads.
func TestClaudeResumeSource_OtherProjectKeySameAccount(t *testing.T) {
	setup := func(t *testing.T) (f *crsFixture, worktree, k1Path, k2Path string) {
		t.Helper()
		f = newCRSFixture(t)
		worktree = filepath.Join(f.project, ".claude", "worktrees", "wt1")
		if err := os.MkdirAll(worktree, 0o700); err != nil {
			t.Fatal(err)
		}
		k2 := ConvertToClaudeDirName(crsReal(t, worktree))
		k2Path = crsWrite(t, f.keyPath("acct-a", k2), crsConv("u1", "u2", "u3", "u4"))
		return f, worktree, f.path("acct-a"), k2Path
	}

	for _, tc := range []struct {
		name         string
		recordTransc bool
	}{
		{"LaunchCwdIsRoot", false},
		{"RecordedTranscriptCwdIsWorktree", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, worktree, k1Path, k2Path := setup(t)
			if tc.recordTransc {
				f.inst.ClaudeTranscriptCwd, f.inst.ClaudeTranscriptPath = worktree, k2Path
			}
			k2Before := crsSnapshot(t, filepath.Dir(k2Path))

			plan := crsSelect(t, f)
			if plan.Verdict != resumeSourceInstall || plan.Superset == nil || plan.Superset.Path != k2Path || plan.Superset.SameCwd {
				t.Fatalf("plan = %v (%s) superset %+v; want install from the K2 copy", plan.Verdict, plan.Reason, plan.Superset)
			}
			if want := resolveExistingPath(k1Path); plan.InstallPath != want {
				t.Fatalf("install path = %q, want %q", plan.InstallPath, want)
			}
			if err := f.inst.reconcileClaudeResumeSource(crsSID); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			if got := crsLastUUID(t, k1Path); got != crsLastUUID(t, k2Path) || got != "u4" {
				t.Fatalf("K1 target ends at %q, want u4 (K2's last record)", got)
			}
			crsAssertUnchanged(t, k2Before, crsSnapshot(t, filepath.Dir(k2Path)))
			if !sessionHasConversationData(f.inst, crsSID) {
				t.Fatal("sessionHasConversationData = false after install into K1")
			}
		})
	}

	t.Run("ProjectPathMovedToWorktree", func(t *testing.T) {
		f, worktree, _, k2Path := setup(t)
		f.inst.ProjectPath = worktree
		f.inst.ClaudeTranscriptCwd, f.inst.ClaudeTranscriptPath = worktree, k2Path
		before := crsSnapshot(t, f.accounts())
		plan := crsSelect(t, f)
		if plan.Verdict != resumeSourceTargetCurrent || plan.Target == nil || plan.Target.Path != k2Path {
			t.Fatalf("plan = %v (%s) target %+v; want target_current on the K2 copy", plan.Verdict, plan.Reason, plan.Target)
		}
		if err := f.inst.reconcileClaudeResumeSource(crsSID); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		crsAssertUnchanged(t, before, crsSnapshot(t, f.accounts()))
	})
}

// claude.exe keys transcripts by the Windows spelling of the cwd. A superset
// found under that spelling is installed under it, where the launched binary
// looks, and not under the distro spelling, which claude.exe never reads.
func TestClaudeResumeSource_HostSpellingInstallsUnderSupersetKey(t *testing.T) {
	f := newCRSFixture(t)
	hostSpellingsEnabled = func() bool { return true } // the fixture's cleanup restores it
	f.inst.ProjectPath = "/mnt/d/rs-proj/app"
	if got := claudePrimaryProjectKey(f.inst); got != "-mnt-d-rs-proj-app" {
		t.Fatalf("primary key = %q, want -mnt-d-rs-proj-app", got)
	}
	const hostKey = "D--rs-proj-app"
	crsWrite(t, f.keyPath("acct-c", hostKey), crsConv("u1", "u2", "u3"))

	plan := crsSelect(t, f)
	want := resolveExistingPath(f.keyPath("acct-a", hostKey))
	if plan.Verdict != resumeSourceInstall || plan.InstallPath != want {
		t.Fatalf("plan = %v (%s) install path %q; want install at %q", plan.Verdict, plan.Reason, plan.InstallPath, want)
	}
	if err := f.inst.reconcileClaudeResumeSource(crsSID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := crsLastUUID(t, f.keyPath("acct-a", hostKey)); got != "u3" {
		t.Fatalf("host-key target ends at %q, want u3", got)
	}
	if _, err := os.Lstat(filepath.Join(f.acct["acct-a"], "projects", "-mnt-d-rs-proj-app")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("distro-key dir was created: %v", err)
	}
	if !sessionHasConversationData(f.inst, crsSID) {
		t.Fatal("sessionHasConversationData = false after install under the host key")
	}
}

func TestResumeSourceScanPrimitives(t *testing.T) {
	withTempHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	dir := t.TempDir()
	write := func(name, content string) (string, int64) {
		p := crsWrite(t, filepath.Join(dir, name), content)
		return p, int64(len(content))
	}
	all := func([]byte) bool { return true }
	last := func(p string, size int64) (int64, string) {
		t.Helper()
		off, line, err := lastJSONLLine(p, size, all)
		if err != nil {
			t.Fatalf("lastJSONLLine(%s): %v", p, err)
		}
		return off, string(line)
	}

	// A torn final write is skipped; a complete unterminated record counts;
	// size bounds the read.
	p, n := write("torn.jsonl", `{"a":1}`+"\n"+`{"b":2}`+"\n"+`{"c":`)
	if off, line := last(p, n); off != 8 || line != `{"b":2}` {
		t.Errorf("torn tail: (%d, %q), want (8, {\"b\":2})", off, line)
	}
	p, n = write("open.jsonl", `{"a":1}`+"\n"+`{"b":2}`)
	if off, line := last(p, n); off != 8 || line != `{"b":2}` {
		t.Errorf("unterminated record: (%d, %q), want (8, {\"b\":2})", off, line)
	}
	if off, line := last(p, 8); off != 0 || line != `{"a":1}` {
		t.Errorf("bounded read: (%d, %q), want (0, {\"a\":1})", off, line)
	}
	// A final line longer than the first backward window.
	big := `{"big":"` + strings.Repeat("y", 600<<10) + `"}`
	p, n = write("big.jsonl", `{"a":1}`+"\n"+big+"\n")
	if off, line := last(p, n); off != 8 || line != big {
		t.Errorf("long final line: offset %d, length %d; want 8, %d", off, len(line), len(big))
	}

	// The aligned probe accepts whole lines only, at their exact offset.
	p, n = write("probe.jsonl", `{"a":1}`+"\n"+`{"b":2}`+"\n")
	if !alignedLineProbe(p, n, 8, []byte(`{"b":2}`)) {
		t.Error("aligned probe missed a whole line")
	}
	if alignedLineProbe(p, n, 9, []byte(`"b":2}`)) || alignedLineProbe(p, n, 0, []byte(`{"a":1`)) {
		t.Error("aligned probe accepted a partial line")
	}

	want := map[[32]byte]int{sha256.Sum256([]byte(`{"b":2}`)): 7, sha256.Sum256([]byte(`{"z":9}`)): 7}
	found, err := scanForLines(p, n, want)
	if err != nil || !found[sha256.Sum256([]byte(`{"b":2}`))] || found[sha256.Sum256([]byte(`{"z":9}`))] {
		t.Errorf("scanForLines = %v, %v; want only the present line", found, err)
	}

	// Nested and suppressed records never count as a top-level uuid.
	p, n = write("uuids.jsonl", `{"type":"user","uuid":"t1","toolUseResult":{"type":"assistant","uuid":"n1"}}`+"\n"+
		`{"type":"history-suppression","uuid":"s1"}`+"\n"+`{"type":"assistant","uuid":"a1"}`+"\n")
	got, saw, err := scanTopLevelUUIDs(p, n, map[string]bool{"n1": true, "s1": true, "a1": true})
	if err != nil || !saw || len(got) != 1 || !got["a1"] {
		t.Errorf("scanTopLevelUUIDs = %v, saw %v, %v; want only a1", got, saw, err)
	}

	// A file shorter than the size captured for it (it shrank) can't be judged:
	// each scan returns an undecidable error rather than reporting "missing".
	// A wanted record found before the end still counts as found.
	if _, _, err := scanTopLevelUUIDs(p, n+10, map[string]bool{"zz": true}); !errors.Is(err, errResumeScanUndecidable) {
		t.Errorf("scanTopLevelUUIDs past the end: err = %v, want errResumeScanUndecidable", err)
	}
	if got, _, err := scanTopLevelUUIDs(p, n+10, map[string]bool{"a1": true}); err != nil || !got["a1"] {
		t.Errorf("scanTopLevelUUIDs past the end with a hit: %v, %v; want a1 found, no error", got, err)
	}
	if _, err := scanForLines(p, n+10, map[[32]byte]int{sha256.Sum256([]byte(`{"z":9}`)): 7}); !errors.Is(err, errResumeScanUndecidable) {
		t.Errorf("scanForLines past the end: err = %v, want errResumeScanUndecidable", err)
	}
	if _, err := resumeScanFileContains(p, n+10, []byte(`"sessionId"`)); !errors.Is(err, errResumeScanUndecidable) {
		t.Errorf("resumeScanFileContains past the end: err = %v, want errResumeScanUndecidable", err)
	}
	if has, err := resumeScanFileContains(p, n, []byte(`"a1"`)); err != nil || !has {
		t.Errorf("resumeScanFileContains = %v, %v; want a hit with no error", has, err)
	}
}

// The guard runs first in every start, restart and native switch, and selects
// fresh each time: a plan memoized by an earlier operation never probed a
// copy that appeared later under a new project key. The steps of the same
// operation that follow (restart's fast-path decision) reuse its plan.
func TestClaudeResumeSource_GuardSelectsFreshPerOperation(t *testing.T) {
	f := newCRSFixture(t)
	l := crsLines("u1", "u2", "u3")
	// The suppression record shifts acct-a's lines, so no aligned probe can
	// settle the selection: each one costs at least one full scan.
	crsWrite(t, f.path("acct-a"), l[0]+crsSuppression("s-1")+l[1])
	crsWrite(t, f.path("acct-b"), l[0]+l[1]+l[2])

	start := resumeScanCount.Load()
	if err := f.inst.guardClaudeResumeSource(); err != nil {
		t.Fatalf("first guard: %v", err)
	}
	perSelection := resumeScanCount.Load() - start
	if perSelection == 0 {
		t.Fatal("the first guard ran no full scan; the fixture no longer exercises one")
	}
	if err := f.inst.guardClaudeResumeSource(); err != nil {
		t.Fatalf("second guard: %v", err)
	}
	if got := resumeScanCount.Load() - start; got != 2*perSelection {
		t.Fatalf("two guards ran %d scans, want %d: the second must select fresh", got, 2*perSelection)
	}
	if !f.inst.claudeResumeInstallPending() {
		t.Fatal("install pending = false, want true: acct-b holds u3")
	}
	if got := resumeScanCount.Load() - start; got != 2*perSelection {
		t.Fatalf("after the pending check: %d scans, want %d (it reuses the guard's plan)", got, 2*perSelection)
	}
}
