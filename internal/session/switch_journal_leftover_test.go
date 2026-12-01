package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Stuck switch journals. A switch saved its journal as "prepared" before it
// read its source, and a failed read returned without closing it. The account,
// title, group, command, start time and target are all part of a request, so
// the next request rarely matched that journal and was refused: "unresolved
// prior operation". Such a session could never switch accounts again.

const leftoverSID = "41414141-2222-3333-4444-555555555555"

type switchLeftoverFixture struct {
	cfg           *UserConfig
	home, project string
	running       bool
	stops         int
	onStop        func()
}

// newSwitchLeftoverFixture configures three Claude accounts in a temp HOME and
// replaces the tmux lifecycle with counters.
func newSwitchLeftoverFixture(t *testing.T) *switchLeftoverFixture {
	t.Helper()
	home := withTempAgentDeckHome(t, twoAccountConfig+`
[profiles.spare.claude]
config_dir = "~/.claude-spare"
`)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	cfg, err := LoadUserConfig()
	require.NoError(t, err)
	f := &switchLeftoverFixture{cfg: cfg, home: home, project: filepath.Join(home, "project")}
	oldRunning, oldStop, oldStart := nativeSwitchRunning, nativeSwitchStop, nativeSwitchStart
	nativeSwitchRunning = func(*Instance) bool { return f.running }
	nativeSwitchStop = func(*Instance) error {
		f.stops++
		if f.onStop != nil {
			f.onStop()
		}
		return nil
	}
	nativeSwitchStart = func(*Instance) error { return nil }
	t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStop, nativeSwitchStart = oldRunning, oldStop, oldStart })
	return f
}

func (f *switchLeftoverFixture) claude(id, account string) *Instance {
	return &Instance{ID: id, Title: id, ProjectPath: f.project, Tool: "claude", Command: "claude",
		Account: account, ClaudeSessionID: leftoverSID, Status: StatusStopped, CreatedAt: time.Now()}
}

func (f *switchLeftoverFixture) transcript(t *testing.T, account, project string) string {
	t.Helper()
	return writeAccountTranscript(t, f.home, account, project, leftoverSID,
		`{"sessionId":"`+leftoverSID+`","type":"user","timestamp":"2026-12-01T03:00:00.000Z","message":"context"}`+"\n")
}

// codex binds a Codex session to one rollout in its default home, and
// configures "work" as the account it can switch to.
func (f *switchLeftoverFixture) codex(t *testing.T, id string) *Instance {
	t.Helper()
	const sid = "51515151-4444-5555-6666-777777777777"
	sourceHome := filepath.Join(f.home, "codex-source")
	t.Setenv("CODEX_HOME", sourceHome)
	rollout := filepath.Join(sourceHome, "sessions", "2026", "12", "01", "rollout-20261201-"+sid+".jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(rollout), 0o700))
	require.NoError(t, os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"`+sid+`"}}`+"\n"), 0o600))
	f.cfg = &UserConfig{Profiles: map[string]ProfileSettings{
		"work": {Codex: ProfileCodexSettings{ConfigDir: filepath.Join(f.home, "codex-work")}},
	}}
	return &Instance{ID: id, Title: id, ProjectPath: f.project, Tool: "codex", Command: "codex", CodexSessionID: sid}
}

// onJournalSave runs fn each time a journal in the given state is about to be
// made durable, and fails that save with the error fn returns.
func onJournalSave(t *testing.T, state string, fn func() error) {
	t.Helper()
	t.Cleanup(SetFsyncHookForTest(func(file *os.File) error {
		if data, err := os.ReadFile(file.Name()); err == nil && strings.Contains(string(data), `"state": "`+state+`"`) {
			if err := fn(); err != nil {
				return err
			}
		}
		return file.Sync()
	}))
}

// switchErrorsBeforeTheStop are the errors a switch can hit after it saves its
// journal and before it stops its source. Each returns part of its error.
var switchErrorsBeforeTheStop = map[string]func(*testing.T, *Instance) string{
	"staging root": func(t *testing.T, _ *Instance) string {
		root, err := runtimeDataPath("harness-switch-staging")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(root), 0o700))
		require.NoError(t, os.WriteFile(root, nil, 0o600)) // a file where the folder belongs
		return "not a directory"
	},
	"staging folder": func(t *testing.T, inst *Instance) string {
		if os.Geteuid() == 0 {
			t.Skip("root ignores folder permissions")
		}
		root, err := switchStageRoot(inst.ID)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(root, 0o700))
		require.NoError(t, os.Chmod(root, 0o500))
		t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
		return "permission denied"
	},
	"staged save": func(t *testing.T, _ *Instance) string {
		onJournalSave(t, switchStaged, func() error { return errors.New("injected staged save failure") })
		return "injected staged save failure"
	},
}

// switchJournalsOf returns every request journal of one session, archived ones
// included, by file name.
func switchJournalsOf(t *testing.T, id string) map[string]*switchJournal {
	t.Helper()
	root, err := runtimeDataPath("harness-switch")
	require.NoError(t, err)
	paths, err := filepath.Glob(filepath.Join(root, switchOperationID(id)+"-*.json"))
	require.NoError(t, err)
	journals := make(map[string]*switchJournal, len(paths))
	for _, path := range paths {
		journals[filepath.Base(path)] = loadedSwitchJournal(t, path)
	}
	return journals
}

func loadedSwitchJournal(t *testing.T, path string) *switchJournal {
	t.Helper()
	journal, err := loadSwitchJournal(path)
	require.NoError(t, err)
	require.NotNil(t, journal, "%s is gone", path)
	return journal
}

// seedSwitchJournal writes the "prepared" journal that inst's request to switch
// to target would have saved, after edit.
func seedSwitchJournal(t *testing.T, inst *Instance, target string, edit func(*switchJournal)) string {
	t.Helper()
	request := switchRequestGeneration(identityForInstance(inst), SwitchPreviewTarget{Harness: inst.Tool, Account: target}, true)
	path, err := switchJournalPathForRequest(inst.ID, request)
	require.NoError(t, err)
	journal := &switchJournal{Version: switchJournalVersion, OperationID: switchOperationIDForRequest(inst.ID, request), State: switchPrepared,
		Source: identityForInstance(inst), Target: targetIdentityFor(inst, &SwitchPreview{TargetHarness: inst.Tool, TargetAccount: target}),
		NoStart: true, RequestGeneration: request}
	if edit != nil {
		edit(journal)
	}
	require.NoError(t, writeSwitchJournal(path, journal))
	return path
}

// savedByAnotherBuild rewrites a journal the way upstream's builds save it:
// without codex_detected_at.
func savedByAnotherBuild(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	for _, side := range []string{"source", "target"} {
		identity := raw[side].(map[string]any)
		require.Contains(t, identity, "codex_detected_at", "this fork's builds always write it")
		delete(identity, "codex_detected_at")
	}
	data, err = json.MarshalIndent(raw, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func inState(state string) func(*switchJournal) {
	return func(j *switchJournal) { j.State = state }
}

func TestSwitchLeftover_RefusedPreflightSavesNoJournal(t *testing.T) {
	for name, tc := range map[string]struct {
		account string
		seed    func(*testing.T, *switchLeftoverFixture)
		want    string
	}{
		"no transcript": {account: "work", want: "no exact context artifact"},
		"ambiguous transcript": {account: "work", want: "ambiguous exact context artifact", seed: func(t *testing.T, f *switchLeftoverFixture) {
			f.transcript(t, "work", f.project+"-wt-a")
			f.transcript(t, "work", f.project+"-wt-b")
		}},
		"transcript keyed elsewhere": {account: "work", want: "keyed to projects/", seed: func(t *testing.T, f *switchLeftoverFixture) {
			f.transcript(t, "work", f.project+"-wt-a")
		}},
		"another session's transcript": {account: "work", want: "exact source preflight failed", seed: func(t *testing.T, f *switchLeftoverFixture) {
			writeAccountTranscript(t, f.home, "work", f.project, leftoverSID,
				`{"sessionId":"99999999-2222-3333-4444-555555555555","type":"user","message":"foreign"}`+"\n")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			if tc.seed != nil {
				tc.seed(t, f)
			}
			inst := f.claude("refused", tc.account)

			_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
			require.ErrorContains(t, err, tc.want)
			require.Empty(t, switchJournalsOf(t, inst.ID), "a refused preflight must not save a journal")
		})
	}
}

// A running session without a Claude ID is refused before any journal is saved,
// so it never reaches the guard that refuses to stop from "prepared".
func TestSwitchLeftover_RunningSessionWithoutAnIDSavesNoJournal(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.running = true
	inst := f.claude("no-id", "work")
	inst.ClaudeSessionID = ""

	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{})
	require.ErrorContains(t, err, "without an exact Claude session ID")
	require.Zero(t, f.stops)
	require.Empty(t, switchJournalsOf(t, inst.ID))
}

// The reported sequence: the preflight was refused because the record named
// the wrong account, the record was corrected, and every later switch was
// still refused.
func TestSwitchLeftover_SwitchWorksOnceARefusedPreflightIsFixed(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	inst := f.claude("wrong-then-fixed", "spare")
	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.ErrorContains(t, err, "no exact context artifact")

	inst.Account = "work"
	_, err = SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)
}

// The source is read before the journal is saved. A session that writes during
// that save must still switch, as it did when the order was the other way.
func TestSwitchLeftover_AWriteDuringTheJournalSaveDoesNotFailTheSwitch(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	source := f.transcript(t, "work", f.project)
	inst := f.claude("live-write", "work")
	wrote := false
	onJournalSave(t, switchPrepared, func() error {
		if wrote {
			return nil
		}
		wrote = true
		file, err := os.OpenFile(source, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = file.WriteString(`{"sessionId":"` + leftoverSID + `","type":"assistant","message":"still typing"}` + "\n")
		return err
	})

	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.True(t, wrote)
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)
}

// File times can be too coarse to show two quick writes, so the size alone must
// be enough.
func TestSwitchLeftover_AWriteThatKeepsTheFileTimeIsCheckedAgain(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	source := f.transcript(t, "work", f.project)
	inst := f.claude("same-time", "work")
	before, err := os.Stat(source)
	require.NoError(t, err)
	wrote := false
	onJournalSave(t, switchPrepared, func() error {
		if wrote {
			return nil
		}
		wrote = true
		file, err := os.OpenFile(source, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, err = file.WriteString(`{"sessionId":"` + leftoverSID + `","type":"assistant","message":"still typing"}` + "\n")
		return errors.Join(err, file.Close(), os.Chtimes(source, before.ModTime(), before.ModTime()))
	})

	_, err = SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.True(t, wrote)
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)
}

// A changed source gets the whole check again, not just a new hash: another
// session's transcript is refused before the source is stopped.
func TestSwitchLeftover_AnotherTranscriptDuringTheJournalSaveIsRefusedBeforeTheStop(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	source := f.transcript(t, "work", f.project)
	f.running = true
	inst := f.claude("replaced", "work")
	onJournalSave(t, switchPrepared, func() error {
		return os.WriteFile(source, []byte(`{"sessionId":"99999999-2222-3333-4444-555555555555","type":"user","message":"another session, longer"}`+"\n"), 0o600)
	})

	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{})
	require.ErrorContains(t, err, "exact source preflight failed")
	require.Zero(t, f.stops, "the source must keep running")
	for _, journal := range switchJournalsOf(t, inst.ID) {
		require.Equal(t, switchFailed, journal.State)
	}
}

// Older builds kept one journal per session. Once such a failed journal is
// archived, the new one belongs at its own request's place.
func TestSwitchLeftover_AFailedOldStyleJournalIsArchivedAndTheSwitchWorks(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	inst := f.claude("old-style", "work")
	old, err := switchJournalPath(inst.ID)
	require.NoError(t, err)
	require.NoError(t, writeSwitchJournal(old, &switchJournal{Version: 2, State: switchFailed, Failure: "seeded failure", NoStart: true,
		Source: identityForInstance(inst), Target: targetIdentityFor(inst, &SwitchPreview{TargetHarness: "claude", TargetAccount: "personal"}), RequestGeneration: "old"}))

	_, err = SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)
	require.NoFileExists(t, old, "it is archived")
	path := activeSwitchJournal(t, inst.ID)
	place, err := switchJournalPathForRequest(inst.ID, loadedSwitchJournal(t, path).RequestGeneration)
	require.NoError(t, err)
	require.Equal(t, place, path)
}

// The size doesn't show every change: a transcript can be replaced by one that
// is exactly as long. The same session's must still switch. Another session's
// must be refused before anything is copied, even if its file has the same time.
func TestSwitchLeftover_ASameSizeChangeDuringTheJournalSaveIsCheckedAgain(t *testing.T) {
	const other = "99999999-2222-3333-4444-555555555555"
	require.Len(t, other, len(leftoverSID))
	rewrite := func(source, data string, _ os.FileInfo) error { return os.WriteFile(source, []byte(data), 0o600) }
	replace := func(source, data string, before os.FileInfo) error {
		next := source + ".next"
		return errors.Join(os.WriteFile(next, []byte(data), 0o600), os.Chtimes(next, before.ModTime(), before.ModTime()), os.Rename(next, source))
	}
	for name, tc := range map[string]struct {
		old, new string
		change   func(source, data string, before os.FileInfo) error
		want     string
	}{
		"same session, rewritten":                   {"context", "CONTEXT", rewrite, ""},
		"same session, new file with the same time": {"context", "CONTEXT", replace, ""},
		"another session, rewritten":                {leftoverSID, other, rewrite, "exact source preflight failed"},
		"another session, new file, same time":      {leftoverSID, other, replace, "exact source preflight failed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			source := f.transcript(t, "work", f.project)
			f.running = true
			inst := f.claude("same-size", "work")
			// So old that a write now can't get the same file time.
			hourAgo := time.Now().Add(-time.Hour)
			require.NoError(t, os.Chtimes(source, hourAgo, hourAgo))
			before, err := os.Stat(source)
			require.NoError(t, err)
			changed := false
			onJournalSave(t, switchPrepared, func() error {
				if changed {
					return nil
				}
				changed = true
				data, err := os.ReadFile(source)
				if err != nil {
					return err
				}
				return tc.change(source, strings.ReplaceAll(string(data), tc.old, tc.new), before)
			})

			_, err = SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{})
			require.True(t, changed)
			after, statErr := os.Stat(source)
			require.NoError(t, statErr)
			require.Equal(t, before.Size(), after.Size(), "the size must not show this change")
			if tc.want == "" {
				require.NoError(t, err)
				require.Equal(t, "personal", inst.Account)
				return
			}
			require.ErrorContains(t, err, tc.want)
			require.Zero(t, f.stops, "the source must keep running")
			requireNothingStaged(t, inst.ID)
		})
	}
}

// failedCopies makes a switch's copy of source fail. state is what its journal
// says when the switch first saves it. Each returns part of the error.
var failedCopies = map[string]func(t *testing.T, source, state string) string{
	"transcript": func(t *testing.T, source, state string) string {
		if os.Geteuid() == 0 {
			t.Skip("root ignores file permissions")
		}
		onJournalSave(t, state, func() error { return os.Chmod(source, 0) })
		t.Cleanup(func() { _ = os.Chmod(source, 0o600) })
		return "permission denied"
	},
	"sidecar": func(t *testing.T, source, _ string) string {
		if os.Geteuid() == 0 {
			t.Skip("root ignores file permissions")
		}
		agent := filepath.Join(filepath.Dir(source), leftoverSID, "subagents", "agent-1.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(agent), 0o700))
		require.NoError(t, os.WriteFile(agent, []byte("subagent"), 0o600))
		require.NoError(t, os.Chmod(agent, 0))
		return "permission denied"
	},
	"check": func(t *testing.T, source, state string) string {
		before, err := os.Stat(source)
		require.NoError(t, err)
		onJournalSave(t, state, func() error { // the size, the file and its time don't show this change
			data, err := os.ReadFile(source)
			if err != nil {
				return err
			}
			return errors.Join(os.WriteFile(source, []byte(strings.Replace(string(data), "context", "CONTEXT", 1)), 0o600),
				os.Chtimes(source, before.ModTime(), before.ModTime()))
		})
		return "does not match"
	},
}

// A copy that fails closes our own journals, and any that are past "prepared".
// At "prepared", another build's source may already be stopped, so a journal it
// saved must keep blocking.
func TestSwitchLeftover_AFailedCopyLeavesAnotherBuildsPreparedJournalAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		state       string
		otherBuilds bool
		want        string
	}{
		"ours":                   {switchPrepared, false, switchFailed},
		"ours, staged":           {switchStaged, false, switchFailed},
		"another build's":        {switchPrepared, true, switchPrepared},
		"another build's staged": {switchStaged, true, switchFailed},
	} {
		for failure, inject := range failedCopies {
			t.Run(name+"/"+failure, func(t *testing.T) {
				f := newSwitchLeftoverFixture(t)
				source := f.transcript(t, "work", f.project)
				inst := f.claude("failed-copy", "work")
				path := seedSwitchJournal(t, inst, "personal", inState(tc.state))
				if tc.otherBuilds {
					savedByAnotherBuild(t, path)
				}
				want := inject(t, source, tc.state)

				_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
				require.ErrorContains(t, err, want)
				journal := loadedSwitchJournal(t, path)
				require.Equal(t, tc.want, journal.State)
				if tc.otherBuilds {
					require.True(t, journal.SavedByOtherBuild)
				}
				if tc.want == switchPrepared {
					root, err := switchStageRoot(inst.ID)
					require.NoError(t, err)
					left, err := os.ReadDir(root)
					require.NoError(t, err)
					require.Empty(t, left, "no journal names this copy, so nothing else would remove it")
				}
			})
		}
	}
}

// An error after the journal is saved, but before the source is stopped, must
// close the journal. Claude and Codex have the same steps there.
func TestSwitchLeftover_ErrorBeforeTheStopClosesTheJournal(t *testing.T) {
	tools := map[string]func(*testing.T, *switchLeftoverFixture) (*Instance, func() error){
		"claude": func(t *testing.T, f *switchLeftoverFixture) (*Instance, func() error) {
			f.transcript(t, "work", f.project)
			inst := f.claude("claude-before-stop", "work")
			return inst, func() error {
				_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{})
				return err
			}
		},
		"codex": func(t *testing.T, f *switchLeftoverFixture) (*Instance, func() error) {
			inst := f.codex(t, "codex-before-stop")
			return inst, func() error {
				_, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}})
				return err
			}
		},
	}
	for tool, build := range tools {
		for failure, inject := range switchErrorsBeforeTheStop {
			t.Run(tool+"/"+failure, func(t *testing.T) {
				f := newSwitchLeftoverFixture(t)
				f.running = true
				inst, run := build(t, f)
				want := inject(t, inst)

				require.ErrorContains(t, run(), want)
				require.Zero(t, f.stops, "this error happens before the source is stopped")
				journals := switchJournalsOf(t, inst.ID)
				require.Len(t, journals, 1)
				for name, journal := range journals {
					require.Equal(t, switchFailed, journal.State, "%s must not block a later switch", name)
					require.Contains(t, journal.Failure, want)
				}
			})
		}
	}
}

// A retry resumes its own journal. If its preflight fails, the journal is
// closed only when the earlier run cannot have stopped the source.
func TestSwitchLeftover_FailedRetryClosesOnlyAJournalThatStoppedNothing(t *testing.T) {
	for before, after := range map[string]string{
		switchPrepared:  switchFailed,
		switchStaged:    switchStaged,
		switchInstalled: switchInstalled,
	} {
		t.Run(before, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst := f.claude("retry", "work") // no transcript, so the preflight fails
			path := seedSwitchJournal(t, inst, "personal", inState(before))

			_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
			require.ErrorContains(t, err, "exact source preflight failed")
			require.Equal(t, after, loadedSwitchJournal(t, path).State)
		})
	}
}

// The same holds for an error after the retry has saved its journal. A Codex
// journal is never closed by a retry: a fresh Codex session is stopped while
// its journal still says "prepared".
func TestSwitchLeftover_ErrorInARetryKeepsAJournalThatMayHaveStopped(t *testing.T) {
	for failure, inject := range switchErrorsBeforeTheStop {
		for _, state := range []string{switchStaged, switchInstalled} {
			t.Run("claude/"+state+"/"+failure, func(t *testing.T) {
				f := newSwitchLeftoverFixture(t)
				f.transcript(t, "work", f.project)
				inst := f.claude("claude-retry", "work")
				path := seedSwitchJournal(t, inst, "personal", inState(state))
				want := inject(t, inst)

				_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
				require.ErrorContains(t, err, want)
				require.Equal(t, state, loadedSwitchJournal(t, path).State)
			})
		}
		t.Run("codex/prepared/"+failure, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst := f.codex(t, "codex-retry")
			path := seedSwitchJournal(t, inst, "work", nil)
			want := inject(t, inst)

			_, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}, NoStart: true})
			require.ErrorContains(t, err, want)
			require.Equal(t, switchPrepared, loadedSwitchJournal(t, path).State)
		})
	}
}

// The source is checked again once the journal is saved. If it is gone by then,
// the same rules apply.
func TestSwitchLeftover_SourceGoneAfterTheSave(t *testing.T) {
	for name, tc := range map[string]struct{ resumed, want string }{
		"new request":    {want: switchFailed},
		"resumed staged": {resumed: switchStaged, want: switchStaged},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			source := f.transcript(t, "work", f.project)
			inst := f.claude("source-gone", "work")
			saved := switchPrepared
			if tc.resumed != "" {
				seedSwitchJournal(t, inst, "personal", inState(tc.resumed))
				saved = tc.resumed
			}
			onJournalSave(t, saved, func() error { return os.Remove(source) })

			_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
			require.ErrorContains(t, err, "no exact context artifact")
			journals := switchJournalsOf(t, inst.ID)
			require.Len(t, journals, 1)
			for _, journal := range journals {
				require.Equal(t, tc.want, journal.State)
			}
		})
	}
}

// Leftovers an earlier build saved: a new request closes and archives every one
// that proves nothing was stopped or installed, then goes ahead. Nothing is
// deleted, and the archive says when the leftover was last saved.
func TestSwitchLeftover_NewSwitchArchivesInertPreparedJournals(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	inst := f.claude("blocked-session", "")
	blank := seedSwitchJournal(t, inst, "work", nil) // saved while the account was blank
	inst.Account = "work"
	otherTarget := seedSwitchJournal(t, inst, "spare", nil) // same session, another target
	seeded := map[string]*switchJournal{blank: loadedSwitchJournal(t, blank), otherTarget: loadedSwitchJournal(t, otherTarget)}

	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)

	for path, before := range seeded {
		require.NoFileExists(t, path)
		archived, err := filepath.Glob(strings.TrimSuffix(path, ".json") + ".failed-*.json")
		require.NoError(t, err)
		require.Len(t, archived, 1, "the leftover is archived, not deleted")
		journal := loadedSwitchJournal(t, archived[0])
		require.Equal(t, switchFailed, journal.State)
		require.Contains(t, journal.Failure, "superseded")
		require.Contains(t, journal.Failure, before.UpdatedAt.UTC().Format(time.RFC3339), "the archive keeps when it was last saved")
		require.True(t, sameSwitchIdentity(before.Source, journal.Source), "the archive keeps its source")
		require.True(t, sameSwitchIdentity(before.Target, journal.Target), "the archive keeps its target")
	}
}

// Everything that may have stopped its source or installed something keeps
// blocking, byte for byte.
func TestSwitchLeftover_NewSwitchStillRefusesEveryOtherJournal(t *testing.T) {
	for name, edit := range map[string]func(*switchJournal){
		"staged":                                inState(switchStaged),
		"installed":                             inState(switchInstalled),
		"committed":                             inState(switchCommitted),
		"prepared without a Claude ID":          func(j *switchJournal) { j.Source.ClaudeID, j.Source.SessionID = "", "" },
		"prepared with a destination":           func(j *switchJournal) { j.Destination = "/target/projects/x.jsonl" },
		"prepared with a ready destination":     func(j *switchJournal) { j.DestinationReady = true },
		"prepared with an observed target":      func(j *switchJournal) { j.TargetObserved = true },
		"prepared Claude to Codex":              func(j *switchJournal) { j.Target.Tool = "codex" },
		"prepared Codex":                        func(j *switchJournal) { j.Source.Tool, j.Target.Tool = "codex", "codex" },
		"prepared with another journal version": func(j *switchJournal) { j.Version = switchJournalVersion - 1 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			f.transcript(t, "work", f.project)
			inst := f.claude("held", "")
			path := seedSwitchJournal(t, inst, "spare", edit)
			inst.Account = "work"
			requireSwitchBlockedBy(t, f, inst, path)
		})
	}
}

// Upstream's shared-store switch (v1.16.29 and later) stops a Claude session
// from "prepared", with the same journal version, and both builds can share one
// data folder. So a journal another build saved always blocks, a failed retry
// leaves it alone, and resuming it does not make it look like one of ours.
func TestSwitchLeftover_AnotherBuildsJournalIsNeverClosed(t *testing.T) {
	t.Run("another request", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		f.transcript(t, "work", f.project)
		inst := f.claude("foreign", "work")
		path := seedSwitchJournal(t, inst, "spare", nil)
		savedByAnotherBuild(t, path)
		requireSwitchBlockedBy(t, f, inst, path)
	})
	t.Run("named like the field our builds write", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		f.transcript(t, "work", f.project)
		inst := f.claude("foreign-named", "work")
		inst.Title = "codex_detected_at"
		path := seedSwitchJournal(t, inst, "spare", nil)
		savedByAnotherBuild(t, path)
		requireSwitchBlockedBy(t, f, inst, path)
	})
	t.Run("failed retry", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst := f.claude("foreign-retry", "work") // no transcript, so the preflight fails
		path := seedSwitchJournal(t, inst, "personal", nil)
		savedByAnotherBuild(t, path)

		_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
		require.ErrorContains(t, err, "exact source preflight failed")
		require.Equal(t, switchPrepared, loadedSwitchJournal(t, path).State)
	})
	t.Run("resumed, saved again and left at prepared", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		f.transcript(t, "work", f.project)
		inst := f.claude("foreign-resumed", "work")
		path := seedSwitchJournal(t, inst, "personal", nil)
		savedByAnotherBuild(t, path)
		t.Run("crash", func(t *testing.T) {
			onJournalSave(t, switchStaged, func() error { panic("the process died") })
			require.Panics(t, func() { _, _ = SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true}) })
		})
		saved, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Contains(t, string(saved), "codex_detected_at", "this build saved it again")

		inst.Title = "renamed"
		requireSwitchBlockedBy(t, f, inst, path)
	})
}

// requireSwitchBlockedBy switches inst to "personal" and requires a refusal
// that leaves the journal at path unchanged.
func requireSwitchBlockedBy(t *testing.T, f *switchLeftoverFixture, inst *Instance, path string) {
	t.Helper()
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	account := inst.Account

	_, err = SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.ErrorContains(t, err, "unresolved prior operation")
	require.ErrorContains(t, err, path)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after), "a blocking journal is never changed")
	require.Equal(t, account, inst.Account)
}

// An inert leftover is no way around a blocking one. The scan goes in file-name
// order, so pick an ID whose inert journal comes first.
func TestSwitchLeftover_AnInertJournalDoesNotHideABlockingOne(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	var inst *Instance
	var inert, blocking string
	for i := 0; inert == "" || inert > blocking; i++ {
		inst = f.claude("inert-and-blocking-"+strconv.Itoa(i), "")
		inert = seedSwitchJournal(t, inst, "work", nil)
		inst.Account = "work"
		blocking = seedSwitchJournal(t, inst, "spare", inState(switchInstalled))
	}

	requireSwitchBlockedBy(t, f, inst, blocking)
	require.NoFileExists(t, inert)
	require.Len(t, switchJournalsOf(t, inst.ID), 2, "the inert journal is archived, not deleted")
}

// Two blocking journals never block each other's own retries: that would leave
// no way out.
func TestSwitchLeftover_ABlockingJournalsOwnRetryIsNeverBlocked(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	inst := f.claude("two-blocking", "work")
	seedSwitchJournal(t, inst, "spare", inState(switchInstalled))
	seedSwitchJournal(t, inst, "personal", inState(switchStaged))

	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)
}

// Nor is the request's own inert journal: a retry of it is refused while
// another request's journal may have stopped the source. That one can still be
// retried, and then the inert one no longer matters.
func TestSwitchLeftover_AnInertRetryDoesNotGoAroundABlockingOne(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	inst := f.claude("inert-retry", "work")
	blocking := seedSwitchJournal(t, inst, "spare", inState(switchStaged))
	own := seedSwitchJournal(t, inst, "personal", nil)

	requireSwitchBlockedBy(t, f, inst, blocking)
	require.Equal(t, switchPrepared, loadedSwitchJournal(t, own).State)
	_, err := SwitchAccount(f.cfg, inst, "spare", AccountSwitchOptions{NoRestart: true})
	require.NoError(t, err)
	require.Equal(t, "spare", inst.Account)
}

func TestSwitchLeftover_ALoneInertJournalIsStillRetried(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	inst := f.claude("lone-inert", "work")
	own := seedSwitchJournal(t, inst, "personal", nil)

	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)
	require.Equal(t, switchCommitted, loadedSwitchJournal(t, own).State, "the retry resumed its own journal")
	require.Len(t, switchJournalsOf(t, inst.ID), 1)
}

// Nor is the request's own failed journal. Without this, closing a failed
// journal lets its retry switch the account while another request's journal
// may have stopped the source. That journal could then never be resumed, and
// it would block every later switch.
func TestSwitchLeftover_AFailedJournalDoesNotHideABlockingOne(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	inst := f.claude("failed-and-blocking", "work")
	blocking := seedSwitchJournal(t, inst, "spare", inState(switchInstalled))
	own := seedSwitchJournal(t, inst, "personal", inState(switchFailed))

	requireSwitchBlockedBy(t, f, inst, blocking)
	require.FileExists(t, own)
}

// The same through real runs: one request fails before its stop, another dies
// after its stop, and the first one's retry must not go around it.
func TestSwitchLeftover_ARetryDoesNotGoAroundACrashAfterTheStop(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	f.transcript(t, "work", f.project)
	f.running = true
	inst := f.claude("retry-after-crash", "work")
	t.Run("first request fails its staged save", func(t *testing.T) {
		want := switchErrorsBeforeTheStop["staged save"](t, inst)
		_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{})
		require.ErrorContains(t, err, want)
	})
	f.onStop = func() { panic("the process died as it stopped the source") }
	require.Panics(t, func() { _, _ = SwitchAccount(f.cfg, inst, "spare", AccountSwitchOptions{}) })
	f.running, f.onStop = false, nil

	_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{})
	require.ErrorContains(t, err, "unresolved prior operation")
	require.Equal(t, "work", inst.Account)

	// It is not a dead end: retrying the switch that died resumes it.
	_, err = SwitchAccount(f.cfg, inst, "spare", AccountSwitchOptions{})
	require.NoError(t, err)
	require.Equal(t, "spare", inst.Account)
}

// A process that dies leaves its journal behind. It blocks a different request
// only if the source may have been stopped.
func TestSwitchLeftover_ACrashBlocksOnlyOnceTheSourceMayBeStopped(t *testing.T) {
	for name, tc := range map[string]struct {
		crash  func(*testing.T, *switchLeftoverFixture)
		left   string
		blocks bool
	}{
		"while staged is saved": {left: switchPrepared, crash: func(t *testing.T, _ *switchLeftoverFixture) {
			onJournalSave(t, switchStaged, func() error { panic("the process died") })
		}},
		"as the source stops": {left: switchStaged, blocks: true, crash: func(_ *testing.T, f *switchLeftoverFixture) {
			f.onStop = func() { panic("the process died") }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			f.transcript(t, "work", f.project)
			f.running = true
			inst := f.claude("crashed", "work")
			t.Run("crash", func(t *testing.T) {
				tc.crash(t, f)
				require.Panics(t, func() { _, _ = SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{}) })
			})
			f.onStop = nil
			for _, journal := range switchJournalsOf(t, inst.ID) {
				require.Equal(t, tc.left, journal.State)
			}

			inst.Title = "renamed" // a different request, as after any edit or restart
			_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{})
			if tc.blocks {
				require.ErrorContains(t, err, "unresolved prior operation")
				return
			}
			require.NoError(t, err)
			require.Equal(t, "personal", inst.Account)
		})
	}
}

// switchJournalInert treats a "prepared" journal with a Claude ID as having
// stopped and installed nothing. That holds only while a native Claude switch
// saves "staged" before it stops the source, including when both accounts
// share one projects store. If this fails, tighten switchJournalInert first:
// upstream's shared-store switch (v1.16.29 and later) skips staging.
func TestSwitchLeftover_ClaudeSavesStagedBeforeItStopsTheSource(t *testing.T) {
	for _, shared := range []bool{false, true} {
		name := map[bool]string{false: "separate stores", true: "shared store"}[shared]
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			source := f.transcript(t, "work", f.project)
			target := filepath.Join(f.home, ".claude-personal", "projects")
			if shared {
				require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o700))
				require.NoError(t, os.Symlink(filepath.Dir(filepath.Dir(source)), target))
			}
			f.running = true
			inst := f.claude("order", "work")
			installed := filepath.Join(target, ConvertToClaudeDirName(f.project), leftoverSID+".jsonl")
			var states []string
			f.onStop = func() {
				for _, journal := range switchJournalsOf(t, inst.ID) {
					states = append(states, journal.State)
				}
				if !shared {
					require.NoFileExists(t, installed, "nothing may be installed before the source is stopped")
				}
			}

			_, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{})
			if !shared { // a shared store is refused later, by the install
				require.NoError(t, err)
				require.FileExists(t, installed)
			}
			require.Equal(t, 1, f.stops)
			require.Equal(t, []string{switchStaged}, states)
		})
	}
}

// The order above is also enforced where the source is stopped, so a new path
// that skips staging is refused and its source keeps running.
func TestSwitchLeftover_NeverStopsASourceWhoseJournalIsStillPrepared(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	inst := f.claude("guard", "work")
	require.ErrorContains(t, stopNativeClaudeSource(&switchJournal{State: switchPrepared}, inst), "still \"prepared\"")
	require.Zero(t, f.stops)

	require.NoError(t, stopNativeClaudeSource(&switchJournal{State: switchStaged}, inst))
	require.Equal(t, 1, f.stops)
}

func TestSwitchLeftover_FailedSaveOfAFailureIsReported(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-folder")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	cause := errors.New("staging failed")

	_, err := switchFailedNative(filepath.Join(file, "journal.json"), &switchJournal{State: switchPrepared}, cause)
	require.ErrorIs(t, err, cause)
	require.ErrorContains(t, err, "failed to persist switch failure")
}
