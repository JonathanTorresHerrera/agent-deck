package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Fixtures for the Codex resume-source guard (WO-DECK-RESUME-STALE-01 item 6).
// Everything lives under t.TempDir(): HOME is redirected, CODEX_HOME and
// CLAUDE_CONFIG_DIR are cleared, and the pane process probe is stubbed, so no
// real Codex home is ever searched.

// codexRSID is the fixture conversation id.
const codexRSID = "01a2b3c4-0000-7000-8000-0000000000c1"

// codexRSDay dates the fixture rollout; writeRolloutSource names its day
// directory from it.
var codexRSDay = time.Date(2026, 9, 23, 9, 58, 25, 0, time.Local)

type codexRSFixture struct {
	acctA, acctB, cwd string
	inst              *Instance
}

// newCodexRSFixture configures two accounts with Codex homes and returns an
// instance in acct-a (the target home) bound to codexRSID.
func newCodexRSFixture(t *testing.T) *codexRSFixture {
	t.Helper()
	home := withTempHome(t)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	noPaneProcess(t)
	f := &codexRSFixture{
		acctA: filepath.Join(home, "accounts", "acct-a"),
		acctB: filepath.Join(home, "accounts", "acct-b"),
		cwd:   t.TempDir(),
	}
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".agent-deck"), 0o700))
	require.NoError(t, SaveUserConfig(&UserConfig{Profiles: map[string]ProfileSettings{
		"acct-a": {Codex: ProfileCodexSettings{ConfigDir: f.acctA}},
		"acct-b": {Codex: ProfileCodexSettings{ConfigDir: f.acctB}},
	}}))
	ClearUserConfigCache()
	f.inst = &Instance{ID: "cx-rs", Tool: "codex", Command: "codex", Account: "acct-a", ProjectPath: f.cwd, CodexSessionID: codexRSID}
	t.Cleanup(func() {
		codexResumeMemo.Delete(f.inst.ID)
		codexThreadMetaCache.Delete(codexRSID)
	})
	return f
}

// addAcctC configures a third account, acct-c, and returns its Codex home.
// Profiles are searched in name order, so acct-c comes after acct-b.
func (f *codexRSFixture) addAcctC(t *testing.T) string {
	t.Helper()
	acctC := filepath.Join(filepath.Dir(f.acctB), "acct-c")
	require.NoError(t, SaveUserConfig(&UserConfig{Profiles: map[string]ProfileSettings{
		"acct-a": {Codex: ProfileCodexSettings{ConfigDir: f.acctA}},
		"acct-b": {Codex: ProfileCodexSettings{ConfigDir: f.acctB}},
		"acct-c": {Codex: ProfileCodexSettings{ConfigDir: acctC}},
	}}))
	ClearUserConfigCache()
	return acctC
}

// codexRSLine is one rollout line; tag tells lines apart.
func codexRSLine(tag string) string {
	return `{"timestamp":"2026-09-23T08:00:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + tag + `"}]}}`
}

// writeCodexCopy writes the fixture rollout under home: writeRolloutSource's
// session_meta line for cwd, then lines. Every copy has the same relative path.
func writeCodexCopy(t *testing.T, home, cwd string, lines ...string) string {
	t.Helper()
	p := writeRolloutSource(t, home, codexRSID, cwd, "", `"cli"`, "", codexRSDay)
	appendCodexRSLines(t, p, lines...)
	return p
}

// writeCodexCopyWithHead is writeCodexCopy with an explicit first line.
func writeCodexCopyWithHead(t *testing.T, home, head string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "09", "23")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	p := filepath.Join(dir, "rollout-2026-09-23T09-58-25-"+codexRSID+".jsonl")
	require.NoError(t, os.WriteFile(p, []byte(head+"\n"), 0o644))
	appendCodexRSLines(t, p, lines...)
	return p
}

func appendCodexRSLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if len(lines) == 0 {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	require.NoError(t, err)
	_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

type codexRSFileState struct {
	body  string
	mtime time.Time
}

func codexRSState(t *testing.T, path string) codexRSFileState {
	t.Helper()
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	return codexRSFileState{body: string(body), mtime: info.ModTime()}
}

func requireCodexRSUnchanged(t *testing.T, path string, want codexRSFileState) {
	t.Helper()
	got := codexRSState(t, path)
	require.Equal(t, want.body, got.body, "bytes of %s changed", path)
	require.True(t, want.mtime.Equal(got.mtime), "mtime of %s changed", path)
}

func codexRSBackups(t *testing.T, path string) []string {
	t.Helper()
	matches, err := filepath.Glob(path + ".pre-resume-*")
	require.NoError(t, err)
	return matches
}

// requireNoCodexRSLitter asserts that nothing under roots looks like an
// install's backup, temp file or lock. A root that does not exist holds none;
// any other walk error fails the test, so an unreadable subtree is never
// passed unchecked.
func requireNoCodexRSLitter(t *testing.T, roots ...string) {
	t.Helper()
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == root && errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			for _, marker := range []string{".pre-resume-", ".tmp-", ".bak-", ".switch-install"} {
				if strings.Contains(d.Name(), marker) {
					t.Errorf("unexpected install artifact %s", p)
				}
			}
			return nil
		})
		require.NoError(t, err)
	}
}

func TestCodexResumeSource_SupersetPick(t *testing.T) {
	f := newCodexRSFixture(t)
	target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
	superset := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"), codexRSLine("L3"), codexRSLine("L4"))
	oldTarget, supersetState := codexRSState(t, target), codexRSState(t, superset)
	codexThreadMetaCache.Store(codexRSID, codexThreadMeta{ThreadSource: "stale", valid: true})

	plan, err := f.inst.codexResumePlan(codexRSID)
	require.NoError(t, err)
	require.Equal(t, codexResumeInstall, plan.Verdict)
	require.Equal(t, superset, plan.Superset.Path)
	require.Equal(t, target, plan.InstallPath)
	require.True(t, f.inst.codexResumeInstallPending())
	requireCodexRSUnchanged(t, target, oldTarget) // selection never writes

	require.NoError(t, f.inst.reconcileCodexResumeSource())
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, supersetState.body, string(got))
	backups := codexRSBackups(t, target)
	require.Len(t, backups, 1)
	backup, err := os.ReadFile(backups[0])
	require.NoError(t, err)
	require.Equal(t, oldTarget.body, string(backup))
	requireCodexRSUnchanged(t, superset, supersetState)
	_, cached := codexThreadMetaCache.Load(codexRSID)
	require.False(t, cached, "the install must drop the thread-meta cache entry")
	tmps, err := filepath.Glob(target + ".tmp-*")
	require.NoError(t, err)
	require.Empty(t, tmps)

	// The next spawn finds the target current and writes nothing.
	plan, err = f.inst.codexResumePlan(codexRSID)
	require.NoError(t, err)
	require.Equal(t, codexResumeTargetCurrent, plan.Verdict)
	require.NoError(t, f.inst.reconcileCodexResumeSource())
	require.Len(t, codexRSBackups(t, target), 1)
}

func TestCodexResumeSource_MissingInTargetInstalls(t *testing.T) {
	f := newCodexRSFixture(t)
	source := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
	sourceState := codexRSState(t, source)
	require.Empty(t, codexRolloutPathInHome(codexRSID, f.acctA))
	rel, err := filepath.Rel(f.acctB, source)
	require.NoError(t, err)

	plan, err := f.inst.codexResumePlan(codexRSID)
	require.NoError(t, err, "a rollout in another configured home is recovered, not refused")
	require.Equal(t, codexResumeInstall, plan.Verdict)
	require.Nil(t, plan.Target)
	require.Equal(t, filepath.Join(f.acctA, rel), plan.InstallPath)

	require.NoError(t, f.inst.reconcileCodexResumeSource())
	installed := codexRolloutPathInHome(codexRSID, f.acctA)
	require.Equal(t, filepath.Join(f.acctA, rel), installed)
	got, err := os.ReadFile(installed)
	require.NoError(t, err)
	require.Equal(t, sourceState.body, string(got))
	require.Empty(t, codexRSBackups(t, installed), "the target held no copy to back up")
	requireCodexRSUnchanged(t, source, sourceState)
}

func TestCodexResumeSource_DivergenceRefuse(t *testing.T) {
	f := newCodexRSFixture(t)
	target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"), codexRSLine("L2"), codexRSLine("A3"))
	other := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"), codexRSLine("B3"))
	targetState, otherState := codexRSState(t, target), codexRSState(t, other)

	plan, err := f.inst.codexResumePlan(codexRSID)
	require.True(t, errors.Is(err, ErrCodexResumeSourceDivergent), "got %v", err)
	var div *CodexResumeDivergenceError
	require.True(t, errors.As(err, &div))
	require.Len(t, div.Copies, 2)
	require.Equal(t, codexResumeDivergent, plan.Verdict)
	require.Contains(t, err.Error(), target)
	require.Contains(t, err.Error(), other)
	require.False(t, f.inst.codexResumeInstallPending())

	err = f.inst.reconcileCodexResumeSource()
	require.True(t, errors.Is(err, ErrCodexResumeSourceDivergent), "got %v", err)
	requireCodexRSUnchanged(t, target, targetState)
	requireCodexRSUnchanged(t, other, otherState)
	requireNoCodexRSLitter(t, f.acctA, f.acctB)
}

// Three mutually diverged copies: renaming one still leaves two that conflict,
// so the refusal names all three and asks for every other copy to be renamed.
func TestCodexResumeSource_ThreeWayDivergenceNamesEveryCopy(t *testing.T) {
	f := newCodexRSFixture(t)
	acctC := f.addAcctC(t)
	copies := []string{
		writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"), codexRSLine("A2")),
		writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("B2")),
		writeCodexCopy(t, acctC, f.cwd, codexRSLine("L1"), codexRSLine("C2")),
	}

	_, err := f.inst.codexResumePlan(codexRSID)
	require.True(t, errors.Is(err, ErrCodexResumeSourceDivergent), "got %v", err)
	var div *CodexResumeDivergenceError
	require.True(t, errors.As(err, &div))
	require.Len(t, div.Copies, 3)
	for _, p := range copies {
		require.Contains(t, err.Error(), p)
	}
	require.Contains(t, err.Error(), "rename every other copy listed to <its name>.diverged-<YYYYMMDD-HHMMSS>")
}

func TestCodexResumeSource_HeadMismatchRefuses(t *testing.T) {
	f := newCodexRSFixture(t)
	target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
	other := writeCodexCopy(t, f.acctB, t.TempDir(), codexRSLine("L1"), codexRSLine("L2"))
	targetState, otherState := codexRSState(t, target), codexRSState(t, other)

	_, err := f.inst.codexResumePlan(codexRSID)
	require.True(t, errors.Is(err, ErrCodexResumeSourceDivergent), "got %v", err)
	require.Contains(t, err.Error(), "conflicting session_meta")
	require.Contains(t, err.Error(), target)
	require.Contains(t, err.Error(), other)

	err = f.inst.reconcileCodexResumeSource()
	require.True(t, errors.Is(err, ErrCodexResumeSourceDivergent), "got %v", err)
	requireCodexRSUnchanged(t, target, targetState)
	requireCodexRSUnchanged(t, other, otherState)
	requireNoCodexRSLitter(t, f.acctA, f.acctB)
}

func TestCodexResumeSource_NoOp(t *testing.T) {
	historyBaseHead := func(cwd string) string {
		return fmt.Sprintf(`{"timestamp":"2026-09-23T07:59:36.742Z","type":"session_meta","payload":{"session_id":%q,"id":%q,"cwd":%q,"source":"cli","thread_source":"user","history_mode":"paginated","history_base":{"rollout_id":"01a2b3c4-0000-7000-8000-0000000000c3","ordinal":4}}}`, codexRSID, codexRSID, cwd)
	}
	cases := []struct {
		name    string
		want    codexResumeVerdict
		arrange func(t *testing.T, f *codexRSFixture) []string
	}{
		{"target is the superset", codexResumeTargetCurrent, func(t *testing.T, f *codexRSFixture) []string {
			return []string{
				writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"), codexRSLine("L2"), codexRSLine("L3"), codexRSLine("L4")),
				writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2")),
			}
		}},
		{"identical copies", codexResumeTargetCurrent, func(t *testing.T, f *codexRSFixture) []string {
			return []string{
				writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"), codexRSLine("L2")),
				writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2")),
			}
		}},
		{"only the target holds it", codexResumeTargetCurrent, func(t *testing.T, f *codexRSFixture) []string {
			return []string{writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))}
		}},
		// A thread/revert continuation is not a byte superset of anything, so
		// the longer copy in acct-b must not be installed.
		{"reverted continuation beside the target", codexResumeUndecidable, func(t *testing.T, f *codexRSFixture) []string {
			target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
			newer := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"), codexRSLine("L3"))
			cont := filepath.Join(filepath.Dir(target), "rollout-2026-09-23T10-00-00-"+codexRSID+"_01a2b3c4-0000-7000-8000-0000000000c2.jsonl")
			require.NoError(t, os.WriteFile(cont, []byte(historyBaseHead(f.cwd)+"\n"+codexRSLine("R1")+"\n"), 0o644))
			return []string{target, newer, cont}
		}},
		{"compressed copy in another home", codexResumeUndecidable, func(t *testing.T, f *codexRSFixture) []string {
			target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
			newer := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
			dir := filepath.Join(f.acctB, "sessions", "2026", "09", "22")
			require.NoError(t, os.MkdirAll(dir, 0o755))
			zst := filepath.Join(dir, "rollout-2026-09-22T08-00-00-"+codexRSID+".jsonl.zst")
			require.NoError(t, os.WriteFile(zst, []byte("not decoded"), 0o644))
			return []string{target, newer, zst}
		}},
		{"session_meta names a history_base", codexResumeUndecidable, func(t *testing.T, f *codexRSFixture) []string {
			return []string{
				writeCodexCopyWithHead(t, f.acctA, historyBaseHead(f.cwd), codexRSLine("L1")),
				writeCodexCopyWithHead(t, f.acctB, historyBaseHead(f.cwd), codexRSLine("L1"), codexRSLine("L2")),
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexRSFixture(t)
			files := tc.arrange(t, f)
			states := map[string]codexRSFileState{}
			for _, p := range files {
				states[p] = codexRSState(t, p)
			}

			plan, err := f.inst.codexResumePlan(codexRSID)
			require.NoError(t, err)
			require.Equal(t, tc.want, plan.Verdict)
			require.False(t, f.inst.codexResumeInstallPending())
			require.NoError(t, f.inst.reconcileCodexResumeSource())
			for p, s := range states {
				requireCodexRSUnchanged(t, p, s)
			}
			requireNoCodexRSLitter(t, f.acctA, f.acctB)
		})
	}
}

func TestCodexResumeSource_NowhereKeepsMessage(t *testing.T) {
	f := newCodexRSFixture(t)

	plan, err := f.inst.codexResumePlan(codexRSID)
	require.Error(t, err)
	require.Contains(t, err.Error(), "recorded conversation")
	require.Contains(t, err.Error(), f.acctA)
	require.False(t, errors.Is(err, ErrCodexResumeSourceDivergent))
	require.Equal(t, codexResumeNoCopies, plan.Verdict)

	require.ErrorContains(t, f.inst.reconcileCodexResumeSource(), "recorded conversation")
	requireNoCodexRSLitter(t, f.acctA, f.acctB)
}

func TestCodexResumeSource_ArchivedSupersetRefuses(t *testing.T) {
	f := newCodexRSFixture(t)
	target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
	newer := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
	archive := filepath.Join(f.acctB, "archived_sessions")
	require.NoError(t, os.MkdirAll(archive, 0o700))
	require.NoError(t, os.Rename(newer, filepath.Join(archive, filepath.Base(newer))))
	targetState := codexRSState(t, target)

	plan, err := f.inst.codexResumePlan(codexRSID)
	require.ErrorContains(t, err, "unarchive it first")
	require.Equal(t, codexResumeRefused, plan.Verdict)
	require.Error(t, f.inst.reconcileCodexResumeSource())
	requireCodexRSUnchanged(t, target, targetState)
	requireNoCodexRSLitter(t, f.acctA, f.acctB)
}

// An archived copy in the target home: Codex could resume it instead of a live
// copy installed beside it, so nothing is installed.
func TestCodexResumeSource_ArchivedTargetCopyRefuses(t *testing.T) {
	f := newCodexRSFixture(t)
	old := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
	archive := filepath.Join(f.acctA, "archived_sessions")
	require.NoError(t, os.MkdirAll(archive, 0o700))
	archived := filepath.Join(archive, filepath.Base(old))
	require.NoError(t, os.Rename(old, archived))
	newer := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
	archivedState, newerState := codexRSState(t, archived), codexRSState(t, newer)

	plan, err := f.inst.codexResumePlan(codexRSID)
	require.ErrorContains(t, err, "unarchive it first")
	require.Equal(t, codexResumeRefused, plan.Verdict)
	require.Error(t, f.inst.reconcileCodexResumeSource())
	requireCodexRSUnchanged(t, archived, archivedState)
	requireCodexRSUnchanged(t, newer, newerState)
	require.Empty(t, codexRolloutPathInHome(codexRSID, f.acctA), "nothing is installed beside the archived copy")
	requireNoCodexRSLitter(t, f.acctA, f.acctB)
}

// acct-a holds a short live copy and an archived copy identical to acct-b's
// longer live copy. The live copy is the superset and is installed; recovery
// is not refused until the archived copy is unarchived.
func TestCodexResumeSource_EqualArchivedCopyPrefersLive(t *testing.T) {
	f := newCodexRSFixture(t)
	target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
	live := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
	liveState := codexRSState(t, live)
	archive := filepath.Join(f.acctA, "archived_sessions")
	require.NoError(t, os.MkdirAll(archive, 0o700))
	archived := filepath.Join(archive, filepath.Base(live))
	require.NoError(t, os.WriteFile(archived, []byte(liveState.body), 0o644))
	archivedState := codexRSState(t, archived)

	plan, err := f.inst.codexResumePlan(codexRSID)
	require.NoError(t, err)
	require.Equal(t, codexResumeInstall, plan.Verdict)
	require.Equal(t, live, plan.Superset.Path)
	require.Equal(t, target, plan.InstallPath)

	require.NoError(t, f.inst.reconcileCodexResumeSource())
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, liveState.body, string(got))
	requireCodexRSUnchanged(t, live, liveState)
	requireCodexRSUnchanged(t, archived, archivedState)

	plan, err = f.inst.codexResumePlan(codexRSID)
	require.NoError(t, err)
	require.Equal(t, codexResumeTargetCurrent, plan.Verdict)
}

// A symlink in archived_sessions reaches the same file as a live rollout in a
// later home. Collection keeps both locations, so the live copy is not hidden
// behind the archived link.
func TestCodexResumeSource_ArchivedSymlinkKeepsLiveLocation(t *testing.T) {
	archiveLink := func(t *testing.T, home, live string) string {
		t.Helper()
		archive := filepath.Join(home, "archived_sessions")
		require.NoError(t, os.MkdirAll(archive, 0o700))
		link := filepath.Join(archive, filepath.Base(live))
		if err := os.Symlink(live, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		return link
	}
	t.Run("link in another home", func(t *testing.T) {
		f := newCodexRSFixture(t)
		acctC := f.addAcctC(t)
		target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
		live := writeCodexCopy(t, acctC, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
		archiveLink(t, f.acctB, live)
		liveState := codexRSState(t, live)

		plan, err := f.inst.codexResumePlan(codexRSID)
		require.NoError(t, err, "acct-b's archived link must not hide the live copy in acct-c")
		require.Equal(t, codexResumeInstall, plan.Verdict)
		require.Equal(t, live, plan.Superset.Path)
		require.Equal(t, target, plan.InstallPath)

		require.NoError(t, f.inst.reconcileCodexResumeSource())
		got, err := os.ReadFile(target)
		require.NoError(t, err)
		require.Equal(t, liveState.body, string(got))
		requireCodexRSUnchanged(t, live, liveState)
	})
	t.Run("link in the target home", func(t *testing.T) {
		f := newCodexRSFixture(t)
		live := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
		link := archiveLink(t, f.acctA, live)
		liveState := codexRSState(t, live)

		// Codex could resume the archived link rather than a copy installed
		// beside it, so this still refuses, but it names the live copy rather
		// than reporting the conversation as only archived.
		plan, err := f.inst.codexResumePlan(codexRSID)
		require.ErrorContains(t, err, "is archived in CODEX_HOME=")
		require.NotContains(t, err.Error(), "only in archived_sessions")
		require.Contains(t, err.Error(), link)
		require.Contains(t, err.Error(), live)
		require.Equal(t, codexResumeRefused, plan.Verdict)
		require.Error(t, f.inst.reconcileCodexResumeSource())
		requireCodexRSUnchanged(t, live, liveState)
		require.Empty(t, codexRolloutPathInHome(codexRSID, f.acctA), "nothing is installed beside the archived link")
	})
}

// A writer outside the session touches the target after the copies were
// compared: those bytes are not in the superset, so nothing is replaced.
func TestCodexReplaceRollout_RefusesTargetChangedAfterSelection(t *testing.T) {
	selectInstall := func(t *testing.T, f *codexRSFixture) *codexResumeSourcePlan {
		t.Helper()
		cfg, err := LoadUserConfig()
		require.NoError(t, err)
		plan, err := selectCodexResumeSource(cfg, f.inst, codexRSID)
		require.NoError(t, err)
		require.Equal(t, codexResumeInstall, plan.Verdict)
		return plan
	}
	t.Run("target grew", func(t *testing.T) {
		f := newCodexRSFixture(t)
		target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
		writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"), codexRSLine("L3"))
		plan := selectInstall(t, f)
		require.NotNil(t, plan.Target)

		appendCodexRSLines(t, target, codexRSLine("A2"))
		grown := codexRSState(t, target)
		_, err := codexReplaceRollout(plan.Superset, plan.Target, plan.InstallPath)
		require.ErrorContains(t, err, "changed after the copies were compared")
		requireCodexRSUnchanged(t, target, grown)
		requireNoCodexRSLitter(t, f.acctA, f.acctB)
	})
	t.Run("target appeared", func(t *testing.T) {
		f := newCodexRSFixture(t)
		writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
		plan := selectInstall(t, f)
		require.Nil(t, plan.Target)

		require.NoError(t, os.MkdirAll(filepath.Dir(plan.InstallPath), 0o755))
		require.NoError(t, os.WriteFile(plan.InstallPath, []byte(codexRSLine("other")+"\n"), 0o644))
		appeared := codexRSState(t, plan.InstallPath)
		_, err := codexReplaceRollout(plan.Superset, plan.Target, plan.InstallPath)
		require.ErrorContains(t, err, "appeared after the copies were compared")
		requireCodexRSUnchanged(t, plan.InstallPath, appeared)
		requireNoCodexRSLitter(t, f.acctA, f.acctB)
	})
}

func TestCodexResumeSource_TwoLiveCopiesInOneHomeRefuse(t *testing.T) {
	f := newCodexRSFixture(t)
	writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
	first := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
	body, err := os.ReadFile(first)
	require.NoError(t, err)
	dir := filepath.Join(f.acctB, "sessions", "2026", "09", "24")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	second := filepath.Join(dir, filepath.Base(first))
	require.NoError(t, os.WriteFile(second, body, 0o644))

	_, err = f.inst.codexResumePlan(codexRSID)
	require.True(t, errors.Is(err, ErrCodexResumeSourceDivergent), "got %v", err)
	require.Contains(t, err.Error(), first)
	require.Contains(t, err.Error(), second)
}

// A date directory in another home that cannot be listed may hold the newest
// copy. Reading it as empty would let the older target copy be resumed, so
// selection fails and names the directory.
func TestCodexResumeSource_UnreadableDirRefuses(t *testing.T) {
	f := newCodexRSFixture(t)
	target := writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"), codexRSLine("L2"))
	newer := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"), codexRSLine("L2"), codexRSLine("L3"))
	targetState := codexRSState(t, target)
	day := filepath.Dir(newer)
	lockDirForTest(t, day)
	if _, err := os.ReadDir(day); err == nil {
		t.Skip("this user ignores directory permissions; the unreadable-directory path is not exercisable")
	}

	plan, err := f.inst.codexResumePlan(codexRSID)
	require.Error(t, err)
	require.Nil(t, plan)
	require.Contains(t, err.Error(), day)
	require.False(t, f.inst.codexResumeInstallPending())

	require.ErrorContains(t, f.inst.reconcileCodexResumeSource(), day)
	requireCodexRSUnchanged(t, target, targetState)
	// acct-b stays locked until cleanup, so only acct-a is walked.
	requireNoCodexRSLitter(t, f.acctA)
}

func TestCodexResumePlan_Memoized(t *testing.T) {
	f := newCodexRSFixture(t)
	writeCodexCopy(t, f.acctA, f.cwd, codexRSLine("L1"))
	other := writeCodexCopy(t, f.acctB, f.cwd, codexRSLine("L1"))

	first, err := f.inst.codexResumePlan(codexRSID)
	require.NoError(t, err)
	require.Equal(t, codexResumeTargetCurrent, first.Verdict)
	again, err := f.inst.codexResumePlan(codexRSID)
	require.NoError(t, err)
	require.Same(t, first, again, "an unchanged stat fingerprint reuses the plan")

	appendCodexRSLines(t, other, codexRSLine("L2"))
	fresh, err := f.inst.codexResumePlan(codexRSID)
	require.NoError(t, err)
	require.NotSame(t, first, fresh)
	require.Equal(t, codexResumeInstall, fresh.Verdict)
}

func TestCodexRolloutPathsInHome_Classifies(t *testing.T) {
	home := t.TempDir()
	day := filepath.Join(home, "sessions", "2026", "09", "23")
	archive := filepath.Join(home, "archived_sessions")
	put := func(dir, name string) string {
		require.NoError(t, os.MkdirAll(dir, 0o755))
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte("x\n"), 0o644))
		return p
	}
	exactName := "rollout-2026-09-23T09-58-25-" + codexRSID + ".jsonl"
	exact := put(day, exactName)
	archived := put(archive, "rollout-2026-09-20T09-58-25-"+codexRSID+".jsonl")
	cont := put(day, "rollout-2026-09-23T10-00-00-"+codexRSID+"_01a2b3c4-0000-7000-8000-0000000000c2.jsonl")
	zst := put(archive, "rollout-2026-09-01T09-58-25-"+codexRSID+".jsonl.zst")
	for _, name := range []string{
		exactName + ".bak-1", exactName + ".pre-resume-1", exactName + ".switch-install.lock",
		exactName + ".diverged-20260923-000000", exactName + ".tmp-1",
		"rollout-2026-09-23T09-58-25-01a2b3c4-0000-7000-8000-0000000000c9.jsonl",
	} {
		put(day, name)
	}

	live, arch, uncomparable, err := codexRolloutPathsInHome(codexRSID, home)
	require.NoError(t, err)
	require.Equal(t, []string{exact}, live)
	require.Equal(t, []string{archived}, arch)
	require.ElementsMatch(t, []string{cont, zst}, uncomparable)
}

// The directory walk keeps filepath.Glob's reach: it follows a symlinked date
// directory, and a dangling link or a stray file where a directory is expected
// is skipped, not an error.
func TestCodexRolloutPathsInHome_FollowsSymlinkedDirs(t *testing.T) {
	home := t.TempDir()
	elsewhere := t.TempDir()
	name := "rollout-2026-09-24T09-58-25-" + codexRSID + ".jsonl"
	require.NoError(t, os.WriteFile(filepath.Join(elsewhere, name), []byte("x\n"), 0o644))
	month := filepath.Join(home, "sessions", "2026", "09")
	require.NoError(t, os.MkdirAll(month, 0o755))
	if err := os.Symlink(elsewhere, filepath.Join(month, "24")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	require.NoError(t, os.Symlink(filepath.Join(home, "missing"), filepath.Join(month, "25")))
	require.NoError(t, os.WriteFile(filepath.Join(home, "sessions", ".DS_Store"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(month, "notes"), []byte("x"), 0o644))

	live, arch, uncomparable, err := codexRolloutPathsInHome(codexRSID, home)
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(month, "24", name)}, live)
	require.Empty(t, arch)
	require.Empty(t, uncomparable)
}

func TestCodexRolloutContains(t *testing.T) {
	dir := t.TempDir()
	put := func(name, body string) *codexRolloutCopy {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return &codexRolloutCopy{Path: p, RealPath: p, Size: int64(len(body))}
	}
	full := put("full.jsonl", "meta\nL1\nL2-complete\nL3\n")
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"identical", "meta\nL1\nL2-complete\nL3\n", true},
		{"line-prefix", "meta\nL1\n", true},
		{"torn-last-line", "meta\nL1\nL2-comp", true},
		{"empty", "", true},
		{"fork-same-size", "meta\nL1\nL2-complete\nX3\n", false},
		{"fork-shorter", "meta\nL1\nL9\n", false},
		{"longer", "meta\nL1\nL2-complete\nL3\nL4\n", false},
	} {
		got, err := codexRolloutContains(full, put(tc.name+".jsonl", tc.body))
		require.NoError(t, err)
		require.Equal(t, tc.want, got, tc.name)
	}
}
