package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A completed journal stands in for a request only while nothing has happened
// to the session since, and a switch saved after it shows that the session
// moved. Save times can't always show it: a clock that steps back, as a VM's or
// WSL's can after sleep, stamps the switch back earlier than the switch it
// undid. Then the first switch's journal stood in again: the record moved, but
// nothing was stopped, copied or restarted. The source can show it. A switch
// away from a source leaves its transcript as it was, so a source that changed
// means the session came back to it.

// editSavedSwitchJournal changes a saved journal in place. Unlike
// writeSwitchJournal, it keeps the time the journal says it was saved unless
// edit changes it, which is how a clock that stepped back is reproduced.
func editSavedSwitchJournal(t *testing.T, path string, edit func(*switchJournal)) {
	t.Helper()
	journal := loadedSwitchJournal(t, path)
	edit(journal)
	data, err := json.MarshalIndent(journal, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

// switchToPersonal asks to switch inst to the personal account, and to restart
// it there when the fixture's session runs.
func switchToPersonal(f *switchLeftoverFixture, inst *Instance) (*HarnessSwitchResult, error) {
	return ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "personal"}, NoStart: !f.running})
}

// switchCodexToWork asks to switch a Codex session to the work account, and to
// restart it there when the fixture's session runs.
func switchCodexToWork(f *switchLeftoverFixture, inst *Instance) (*HarnessSwitchResult, error) {
	return ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}, NoStart: !f.running})
}

// codexTurn is a line a Codex session adds to its rollout.
func codexTurn(text string) string {
	return `{"type":"event_msg","payload":{"type":"agent_message","message":"` + text + `"}}` + "\n"
}

// switchThenLoseTheRecord switches a running session from work to personal and
// lets it write there. Then its record update is lost: a stale save names work
// again, so the session's next request to switch to personal is the first
// one's exact retry, which is what a completed journal stands in for. Unless
// atStop is empty, the session writes it to its transcript as it stops. Its
// pane runs on personal, which is what lets a running session's journal stand
// in. The lost record holds no transcript path, so nothing shows where the
// session writes but the pane. It returns the session, the first switch's
// journal, and the source and destination transcripts.
func switchThenLoseTheRecord(t *testing.T, f *switchLeftoverFixture, id, atStop string) (*Instance, string, string, string) {
	t.Helper()
	f.running = true
	work := f.transcript(t, "work", f.project)
	personal := filepath.Join(f.home, ".claude-personal", "projects", ConvertToClaudeDirName(f.project), leftoverSID+".jsonl")
	if atStop != "" {
		f.onStop = func() { appendTurn(t, work, sessionTurn(atStop)) }
	}
	storage := newTestStorage(t)
	inst := f.claude(id, "work")
	require.NoError(t, storage.Save([]*Instance{inst}))
	first, err := switchToPersonal(f, inst)
	require.NoError(t, err)
	f.onStop = nil
	require.NoError(t, storage.CommitNativeHarnessSwitch(inst, first))
	require.Equal(t, switchCompleted, loadedSwitchJournal(t, first.nativeJournalPath).State)
	appendTurn(t, personal, sessionTurn("written on personal"))
	inst.Account, inst.ClaudeTranscriptPath = "work", ""
	moveStoredAccount(t, storage, inst.ID, "work") // the stale save
	paneRunsOn(t, filepath.Join(f.home, ".claude-personal"))
	return inst, first.nativeJournalPath, work, personal
}

// paneRunsOn makes every session's pane report dir as the CLAUDE_CONFIG_DIR
// the deck launched it with, until the test ends.
func paneRunsOn(t *testing.T, dir string) {
	t.Helper()
	restore := nativeSwitchPaneConfigDir
	t.Cleanup(func() { nativeSwitchPaneConfigDir = restore })
	nativeSwitchPaneConfigDir = func(*Instance) (string, bool) { return dir, true }
}

// codexSwitchThenLoseTheRecord does the same for a running Codex session, which
// switches to the work account. Loaded again, its record names the source
// account and pins no Codex home (the switch pinned the destination's). It
// returns the session, the switch's journal, and the rollout and its copy.
func codexSwitchThenLoseTheRecord(t *testing.T, f *switchLeftoverFixture, id, atStop string) (*Instance, string, string, string) {
	t.Helper()
	f.running = true
	inst := f.codex(t, id)
	rollout := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "12", "01", "rollout-20261201-"+inst.CodexSessionID+".jsonl")
	if atStop != "" {
		f.onStop = func() { appendTurn(t, rollout, codexTurn(atStop)) }
	}
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{inst}))
	first, err := switchCodexToWork(f, inst)
	require.NoError(t, err)
	f.onStop = nil
	require.NoError(t, storage.CommitNativeHarnessSwitch(inst, first))
	require.Equal(t, switchCompleted, loadedSwitchJournal(t, first.nativeJournalPath).State)
	inst.Account, inst.runtimeCodexHome = "", ""
	moveStoredAccount(t, storage, inst.ID, "")
	return inst, first.nativeJournalPath, rollout, first.DestinationPath
}

// requireStandsIn runs a request that a completed journal must stand in for:
// only the record is repaired, so nothing is stopped or copied, and the journal
// is used as it is.
func requireStandsIn(t *testing.T, f *switchLeftoverFixture, journalPath, destination string, request func() (*HarnessSwitchResult, error)) {
	t.Helper()
	journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, destination), f.stops
	result, err := request()
	require.NoError(t, err)
	require.True(t, result.Committed)
	require.True(t, result.RecordOnly, "a stand-in repairs only the record")
	require.False(t, result.TranscriptInstalled, "a stand-in installs nothing")
	require.Equal(t, proofRecordRepairVerified, result.transcriptProof, "a stand-in moves the account only once its copy is proven")
	require.Contains(t, result.Conversation, "recovered from completed journal")
	require.Equal(t, stops, f.stops, "a record repair stops nothing")
	require.Equal(t, string(copied), string(mustReadSwitchFixture(t, destination)), "a record repair copies nothing")
	require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)), "the journal is used as it is")
}

// requireKeptAsHistory checks that a completed journal was renamed as history,
// as it was, and not deleted. A new switch of the same request saves its own
// journal where that one was.
func requireKeptAsHistory(t *testing.T, journalPath string, journal []byte) {
	t.Helper()
	archived, err := filepath.Glob(strings.TrimSuffix(journalPath, ".json") + ".superseded-*.json")
	require.NoError(t, err)
	require.Len(t, archived, 1, "the completed journal is kept as history, not deleted")
	require.Equal(t, string(journal), string(mustReadSwitchFixture(t, archived[0])))
}

// requireJournalInPlace checks that a completed journal is still where it was,
// as it was, and not history.
func requireJournalInPlace(t *testing.T, journalPath string, journal []byte) {
	t.Helper()
	archived, err := filepath.Glob(strings.TrimSuffix(journalPath, ".json") + ".superseded-*.json")
	require.NoError(t, err)
	require.Empty(t, archived, "the journal isn't history yet")
	require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)), "the journal stays where it is")
}

// The reported sequence, A to B, B to A, then A to B again, with a clock that
// stepped back before the switch back was saved.
func TestSwitchStandInSourceHash_ASwitchBackSavedEarlierStillMovesTheNewestConversation(t *testing.T) {
	for name, running := range map[string]bool{"running": true, "stopped": false} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			f.running = running
			work := f.transcript(t, "work", f.project)
			personal := filepath.Join(f.home, ".claude-personal", "projects", ConvertToClaudeDirName(f.project), leftoverSID+".jsonl")
			storage := newTestStorage(t)
			inst := f.claude("clock-"+name, "work")
			require.NoError(t, storage.Save([]*Instance{inst}))
			switchTo := func(account string) *HarnessSwitchResult {
				t.Helper()
				result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: account}, NoStart: !running})
				require.NoError(t, err)
				require.True(t, result.Committed)
				require.NoError(t, storage.CommitNativeHarnessSwitch(inst, result))
				require.Equal(t, account, inst.Account)
				return result
			}

			first := switchTo("personal")
			firstJournal := mustReadSwitchFixture(t, first.nativeJournalPath)
			firstSaved := loadedSwitchJournal(t, first.nativeJournalPath).UpdatedAt
			appendTurn(t, personal, sessionTurn("written on personal"))
			back := switchTo("work")
			editSavedSwitchJournal(t, back.nativeJournalPath, func(j *switchJournal) { j.UpdatedAt = firstSaved.Add(-time.Hour) })
			later, err := laterSwitchJournalPath(inst.ID, first.nativeJournalPath, loadedSwitchJournal(t, first.nativeJournalPath))
			require.NoError(t, err)
			require.Empty(t, later, "the switch back looks older than the first switch, so save times can't show it")
			appendTurn(t, work, sessionTurn("written on work after coming back"))
			stops := f.stops

			switchTo("personal")
			require.Equal(t, string(mustReadSwitchFixture(t, work)), string(mustReadSwitchFixture(t, personal)),
				"the account the record names must hold the newest conversation")
			if running {
				require.Equal(t, stops+1, f.stops, "a repeated switch stops its source like any other")
			}
			requireKeptAsHistory(t, first.nativeJournalPath, firstJournal)
		})
	}
}

// What a completed journal is still for: the switch finished, the session went
// on writing on personal, and the record update was lost. The source is as the
// switch left it, so the retry still repairs only the record. The copy has
// changed since, so the check must read the source, not the copy.
func TestSwitchStandInSourceHash_AnUnchangedSourceStillStandsIn(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	inst, journalPath, _, personal := switchThenLoseTheRecord(t, f, "unchanged", "")

	requireStandsIn(t, f, journalPath, personal, func() (*HarnessSwitchResult, error) { return switchToPersonal(f, inst) })
	require.Equal(t, "work", inst.Account, "only the record repair may move the account, and only in storage")
}

// A session writes to its transcript as it exits, so the copy is taken again
// after the stop, and the hash a completed journal records is of the source as
// the stop left it. Kept from before the stop, every completed journal would
// look changed, and a retry would run a new switch instead of repairing the
// record.
func TestSwitchStandInSourceHash_TheHashIsOfTheSourceAsTheStopLeftIt(t *testing.T) {
	for harness, switchThenLose := range map[string]func(*testing.T, *switchLeftoverFixture, string, string) (*Instance, string, string, string){
		"claude": switchThenLoseTheRecord,
		"codex":  codexSwitchThenLoseTheRecord,
	} {
		t.Run(harness, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst, journalPath, _, copied := switchThenLose(t, f, "written-at-stop", "written as the session stopped")
			require.Contains(t, string(mustReadSwitchFixture(t, copied)), "written as the session stopped", "the copy is taken after the stop")

			requireStandsIn(t, f, journalPath, copied, func() (*HarnessSwitchResult, error) {
				if harness == "codex" {
					stubCodexPaneOpenPaths(t, []string{copied}, nil) // it runs on its copy
					return switchCodexToWork(f, inst)
				}
				return switchToPersonal(f, inst)
			})
		})
	}
}

// A source that is gone is looked for in the other project folders of the
// account it was copied from. From the switch on, the session runs on the
// copy, so only a session that came back can move its source, as Claude does
// when a session enters or leaves a worktree. Found elsewhere, the journal is
// history, and the new switch takes the source from there or says why it
// can't. Found nowhere, the source was deleted, and the session almost
// certainly no longer runs on it. Its journal still stands in: a new switch
// would find no source, so it is the only repair left. When the other folders
// can't be searched, the switch is refused and the journal stays where it is,
// as for a source that can't be read.
func TestSwitchStandInSourceHash_AGoneSourceStandsInUnlessItMoved(t *testing.T) {
	for name, tc := range map[string]struct {
		lose func(t *testing.T, f *switchLeftoverFixture, work string)
		want []string // empty: the journal stands in
		kept bool     // the journal stays where it is
	}{
		"deleted": {lose: func(t *testing.T, _ *switchLeftoverFixture, work string) {
			require.NoError(t, os.Remove(work))
		}},
		"its folder replaced by a file": {lose: func(t *testing.T, _ *switchLeftoverFixture, work string) {
			require.NoError(t, os.RemoveAll(filepath.Dir(work)))
			require.NoError(t, os.WriteFile(filepath.Dir(work), nil, 0o600))
		}},
		"moved to another folder of its account": {want: []string{"keyed to projects/"}, lose: func(t *testing.T, f *switchLeftoverFixture, work string) {
			moved := filepath.Join(filepath.Dir(filepath.Dir(work)), ConvertToClaudeDirName(f.project+"-wt-a"), filepath.Base(work))
			require.NoError(t, os.MkdirAll(filepath.Dir(moved), 0o700))
			require.NoError(t, os.Rename(work, moved))
		}},
		"deleted, beside a folder that can't be searched": {want: []string{"permission denied", "that journal is kept"}, kept: true, lose: func(t *testing.T, _ *switchLeftoverFixture, work string) {
			if os.Geteuid() == 0 {
				t.Skip("root searches any folder")
			}
			require.NoError(t, os.Remove(work))
			locked := filepath.Join(filepath.Dir(filepath.Dir(work)), "another-project")
			require.NoError(t, os.Mkdir(locked, 0o700))
			require.NoError(t, os.Chmod(locked, 0o000))
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "gone-source", "")
			journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, personal), f.stops
			tc.lose(t, f, work)
			if len(tc.want) == 0 {
				requireStandsIn(t, f, journalPath, personal, func() (*HarnessSwitchResult, error) { return switchToPersonal(f, inst) })
				return
			}

			_, err := switchToPersonal(f, inst)
			for _, want := range tc.want {
				require.ErrorContains(t, err, want)
			}
			require.Equal(t, stops, f.stops, "nothing is stopped")
			require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)), "nothing is copied")
			require.Equal(t, "work", inst.Account)
			if tc.kept {
				requireJournalInPlace(t, journalPath, journal)
				return
			}
			require.NoFileExists(t, journalPath, "the new switch failed before it saved anything")
			requireKeptAsHistory(t, journalPath, journal)
		})
	}
}

// A multi-repo session runs in a folder of its own, and a copy keyed to its
// display path is a stale neighbour that a switch never takes as its source
// (locateExactClaudeSource). So such a copy doesn't show that the source moved.
func TestSwitchStandInSourceHash_AStaleCopyUnderAMultiRepoDisplayPathIsNotAMove(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	launch := filepath.Join(f.home, "multi-repo")
	work := f.transcript(t, "work", launch)
	f.transcript(t, "work", f.project) // the stale neighbour
	personal := filepath.Join(f.home, ".claude-personal", "projects", ConvertToClaudeDirName(launch), leftoverSID+".jsonl")
	inst := f.claude("multi-repo", "work")
	inst.MultiRepoEnabled, inst.MultiRepoTempDir = true, launch
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{inst}))
	first, err := switchToPersonal(f, inst)
	require.NoError(t, err)
	require.NoError(t, storage.CommitNativeHarnessSwitch(inst, first))
	require.Equal(t, switchCompleted, loadedSwitchJournal(t, first.nativeJournalPath).State)
	require.FileExists(t, personal)
	inst.Account, inst.ClaudeTranscriptPath = "work", "" // the record update is lost
	moveStoredAccount(t, storage, inst.ID, "work")
	require.NoError(t, os.Remove(work))

	requireStandsIn(t, f, first.nativeJournalPath, personal, func() (*HarnessSwitchResult, error) { return switchToPersonal(f, inst) })
}

// A source that is there but can't be read shows neither that the session
// came back nor that it didn't. A new switch would save its journal over this
// one, so the switch is refused before anything starts, and the journal stays
// where it is until the source can be read again.
func TestSwitchStandInSourceHash_ASourceThatCantBeReadDoesNotStandIn(t *testing.T) {
	for name, tc := range map[string]struct {
		lose func(*testing.T, string)
		want string
	}{
		"unreadable": {want: "permission denied", lose: func(t *testing.T, work string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads any file")
			}
			require.NoError(t, os.Chmod(work, 0o000))
		}},
		"a folder in its place": {want: "is a directory", lose: func(t *testing.T, work string) {
			require.NoError(t, os.Remove(work))
			require.NoError(t, os.Mkdir(work, 0o700))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "lost-source", "")
			journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, personal), f.stops
			tc.lose(t, work)

			_, err := switchToPersonal(f, inst)
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "that journal is kept")
			require.Equal(t, stops, f.stops, "nothing is stopped before the source is read")
			require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)), "nothing is copied")
			require.Equal(t, "work", inst.Account)
			requireJournalInPlace(t, journalPath, journal)
		})
	}
}

// A switch saved after a completed journal decides by itself: the journal is
// history whatever its source holds, so the source isn't read. Read anyway, a
// source that can't be read would refuse a request that is a new switch.
func TestSwitchStandInSourceHash_ALaterSwitchDecidesWithoutTheSource(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "later-switch", "")
	seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchCompleted)) // saved after it
	journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, personal), f.stops
	require.NoError(t, os.Remove(work))
	require.NoError(t, os.Mkdir(work, 0o700)) // there, but it can't be read

	_, err := switchToPersonal(f, inst)
	require.ErrorContains(t, err, "no exact context artifact", "the new switch looks for its source, and says why it found none")
	require.NotContains(t, err.Error(), "that journal is kept")
	require.Equal(t, stops, f.stops)
	require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)))
	require.NoFileExists(t, journalPath, "the new switch failed before it saved anything")
	requireKeptAsHistory(t, journalPath, journal)
}

// An archived journal keeps the time it was last saved. After a clock stepped
// back, the journal that a completed one superseded can read as saved after
// it. That shows no switch after it, so the completed journal still stands in.
// An active journal saved after it still shows one.
func TestSwitchStandInSourceHash_AnArchivedJournalIsNoLaterSwitch(t *testing.T) {
	for name, activeLater := range map[string]bool{"only the archive": false, "and an active switch saved later": true} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "archived-later", "")
			saved := loadedSwitchJournal(t, journalPath).UpdatedAt
			superseded := strings.TrimSuffix(journalPath, ".json") + ".superseded-20261201-120000.json"
			require.NoError(t, os.WriteFile(superseded, mustReadSwitchFixture(t, journalPath), 0o600))
			editSavedSwitchJournal(t, superseded, func(j *switchJournal) { j.UpdatedAt = saved.Add(time.Hour) })
			if !activeLater {
				requireStandsIn(t, f, journalPath, personal, func() (*HarnessSwitchResult, error) { return switchToPersonal(f, inst) })
				return
			}
			seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchCompleted))
			journal, stops := mustReadSwitchFixture(t, journalPath), f.stops
			require.NoError(t, os.Remove(work))
			require.NoError(t, os.Mkdir(work, 0o700)) // so the new switch fails before it stops anything

			_, err := switchToPersonal(f, inst)
			require.ErrorContains(t, err, "no exact context artifact")
			require.Equal(t, stops, f.stops)
			require.NoFileExists(t, journalPath, "the active switch saved later makes the journal history")
			archived, err := filepath.Glob(strings.TrimSuffix(journalPath, ".json") + ".superseded-*.json")
			require.NoError(t, err)
			require.Len(t, archived, 2)
			kept := []string{string(mustReadSwitchFixture(t, archived[0])), string(mustReadSwitchFixture(t, archived[1]))}
			require.Contains(t, kept, string(journal), "the completed journal is kept as history, as it was")
		})
	}
}

// A changed source decides as a later switch does. While another switch is
// unfinished, the request is refused as any new switch would be, and the
// completed journal stays where it is, because that switch may still fail.
// That one was saved before the completed journal, so only the source shows
// that the session moved.
func TestSwitchStandInSourceHash_AnUnfinishedSwitchIsRefusedFirst(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "unfinished", "")
	firstSaved := loadedSwitchJournal(t, journalPath).UpdatedAt
	unfinished := seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchStaged))
	editSavedSwitchJournal(t, unfinished, func(j *switchJournal) { j.UpdatedAt = firstSaved.Add(-time.Hour) })
	appendTurn(t, work, sessionTurn("written on work since"))
	journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, personal), f.stops

	_, err := switchToPersonal(f, inst)
	require.ErrorContains(t, err, "unresolved prior operation")
	require.ErrorContains(t, err, filepath.Base(unfinished))
	require.Equal(t, stops, f.stops)
	require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)))
	require.FileExists(t, journalPath, "the unfinished switch may still fail, so the completed journal must stay where it is")
	requireJournalInPlace(t, journalPath, journal)
}

// A changed source makes the completed journal history. When it can't be kept
// as history, the switch is refused before it stops anything, the error says
// what changed and what failed, and the journal stays where it is.
func TestSwitchStandInSourceHash_AJournalThatCantBeKeptAsHistoryRefusesTheSwitch(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into any folder")
	}
	f := newSwitchLeftoverFixture(t)
	inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "no-history", "")
	appendTurn(t, work, sessionTurn("written on work since"))
	journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, personal), f.stops
	// The journals' folder takes no new names, so the journal can't be renamed
	// as history. The lock files in it are there since the first switch, so
	// they still open.
	folder := filepath.Dir(journalPath)
	info, err := os.Stat(folder)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(folder, 0o500))
	t.Cleanup(func() { _ = os.Chmod(folder, info.Mode().Perm()) })

	_, err = switchToPersonal(f, inst)
	require.ErrorContains(t, err, "changed or is gone since the completed switch")
	require.ErrorContains(t, err, "keeping that one as history failed")
	require.Equal(t, stops, f.stops, "nothing is stopped")
	require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)), "nothing is copied")
	require.Equal(t, "work", inst.Account)
	require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)), "the journal stays where it is")
}

// A journal that recorded no source hash can't show by it that the session
// came back. It used to stand in on save times alone, although the source had
// changed: the record moved and the newest conversation stayed behind. Now it
// stands in only while its copy holds everything the source has. A source that
// grew since, or a conversation a journal with no source never copied, makes
// it history, and a new switch moves the newest conversation.
func TestSwitchStandInSourceHash_AJournalWithoutItsSourceStandsInOnlyWhileItsCopyHoldsEverything(t *testing.T) {
	t.Run("no source hash, the source as the stop left it", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, _, personal := switchThenLoseTheRecord(t, f, "no-hash", "")
		editSavedSwitchJournal(t, journalPath, func(j *switchJournal) { j.SourceSHA256 = "" })

		requireStandsIn(t, f, journalPath, personal, func() (*HarnessSwitchResult, error) { return switchToPersonal(f, inst) })
	})
	for name, forget := range map[string]func(*switchJournal){
		"no source hash": func(j *switchJournal) { j.SourceSHA256 = "" },
		"no source path": func(j *switchJournal) { j.SourcePath = "" },
		"neither":        func(j *switchJournal) { j.SourcePath, j.SourceSHA256 = "", "" },
	} {
		t.Run(name+", the source written since", func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "no-source", "")
			editSavedSwitchJournal(t, journalPath, forget)
			journal := mustReadSwitchFixture(t, journalPath)
			appendTurn(t, work, sessionTurn("written on work since"))
			stops := f.stops

			// Both copies grew apart, so the new switch must archive the
			// destination it can't prove stale.
			result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "personal"}, ArchiveDestination: true})
			require.NoError(t, err)
			require.False(t, result.RecordOnly, "the journal can't stand in for a conversation its copy doesn't hold")
			require.True(t, result.TranscriptInstalled)
			require.Equal(t, stops+1, f.stops, "a new switch stops its source")
			require.Equal(t, string(mustReadSwitchFixture(t, work)), string(mustReadSwitchFixture(t, personal)), "the newest conversation is installed")
			requireKeptAsHistory(t, journalPath, journal)
		})
	}
}

// A Codex switch's completed journal follows the same rule. A Codex switch
// finds a rollout by its session ID in any day folder of its home
// (exactCodexRolloutMatches), so a gone one is looked for the same way: another
// or renamed rollout with the session's ID means it moved. A journal that
// recorded no ID, which no build writes, is looked for by the name it recorded.
func TestSwitchStandInSourceHash_ACodexJournalFollowsTheSameRule(t *testing.T) {
	t.Run("changed", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, rollout, copied := codexSwitchThenLoseTheRecord(t, f, "codex-changed", "")
		journal, stops := mustReadSwitchFixture(t, journalPath), f.stops
		appendTurn(t, rollout, codexTurn("written after coming back"))

		_, err := switchCodexToWork(f, inst)
		require.NoError(t, err)
		require.Equal(t, stops+1, f.stops, "a new switch stops its source like any other")
		require.Equal(t, string(mustReadSwitchFixture(t, rollout)), string(mustReadSwitchFixture(t, copied)), "the newest rollout is installed")
		requireKeptAsHistory(t, journalPath, journal)
	})
	t.Run("deleted", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, rollout, copied := codexSwitchThenLoseTheRecord(t, f, "codex-deleted", "")
		require.NoError(t, os.Remove(rollout))
		stubCodexPaneOpenPaths(t, []string{copied}, nil) // it runs on its copy

		requireStandsIn(t, f, journalPath, copied, func() (*HarnessSwitchResult, error) { return switchCodexToWork(f, inst) })
	})
	t.Run("elsewhere in its home", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, rollout, _ := codexSwitchThenLoseTheRecord(t, f, "codex-elsewhere", "")
		journal := mustReadSwitchFixture(t, journalPath)
		sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(rollout))))
		moved := filepath.Join(sessions, "2026", "11", "30", filepath.Base(rollout))
		require.NoError(t, os.MkdirAll(filepath.Dir(moved), 0o700))
		require.NoError(t, os.Rename(rollout, moved))

		result, err := switchCodexToWork(f, inst)
		require.NoError(t, err)
		require.Equal(t, string(mustReadSwitchFixture(t, moved)), string(mustReadSwitchFixture(t, result.DestinationPath)),
			"the new switch takes the rollout from where it is")
		requireKeptAsHistory(t, journalPath, journal)
	})
	t.Run("another rollout with its ID", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, rollout, _ := codexSwitchThenLoseTheRecord(t, f, "codex-another", "")
		journal, stops := mustReadSwitchFixture(t, journalPath), f.stops
		another := filepath.Join(filepath.Dir(rollout), "rollout-20261202-"+inst.CodexSessionID+".jsonl")
		require.NoError(t, os.Rename(rollout, another))

		result, err := switchCodexToWork(f, inst)
		require.NoError(t, err)
		require.Equal(t, stops+1, f.stops, "the journal is history, so a new switch stops its source")
		require.Equal(t, string(mustReadSwitchFixture(t, another)), string(mustReadSwitchFixture(t, result.DestinationPath)),
			"the new switch takes the rollout with the session's ID")
		requireKeptAsHistory(t, journalPath, journal)
	})
	t.Run("elsewhere in its home, with no ID recorded", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, rollout, _ := codexSwitchThenLoseTheRecord(t, f, "codex-no-id", "")
		editSavedSwitchJournal(t, journalPath, func(j *switchJournal) { j.Source.CodexID = "" })
		journal := mustReadSwitchFixture(t, journalPath)
		sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(rollout))))
		moved := filepath.Join(sessions, "2026", "11", "30", filepath.Base(rollout))
		require.NoError(t, os.MkdirAll(filepath.Dir(moved), 0o700))
		require.NoError(t, os.Rename(rollout, moved))

		result, err := switchCodexToWork(f, inst)
		require.NoError(t, err)
		require.Equal(t, string(mustReadSwitchFixture(t, moved)), string(mustReadSwitchFixture(t, result.DestinationPath)),
			"the name the journal recorded is found where it is now")
		requireKeptAsHistory(t, journalPath, journal)
	})
	t.Run("deleted with its whole home", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, _, copied := codexSwitchThenLoseTheRecord(t, f, "codex-home-gone", "")
		require.NoError(t, os.RemoveAll(os.Getenv("CODEX_HOME")))
		stubCodexPaneOpenPaths(t, []string{copied}, nil) // it runs on its copy

		requireStandsIn(t, f, journalPath, copied, func() (*HarnessSwitchResult, error) { return switchCodexToWork(f, inst) })
	})
	t.Run("deleted, beside a file among its folders", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, rollout, copied := codexSwitchThenLoseTheRecord(t, f, "codex-stray-file", "")
		require.NoError(t, os.Remove(rollout))
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(filepath.Dir(rollout)), "notes.txt"), nil, 0o600))
		stubCodexPaneOpenPaths(t, []string{copied}, nil) // it runs on its copy

		requireStandsIn(t, f, journalPath, copied, func() (*HarnessSwitchResult, error) { return switchCodexToWork(f, inst) })
	})
	// A day folder that can't be read may hold the rollout, so whether it
	// moved is unknown: the switch is refused, as for a Claude account that
	// can't be searched.
	t.Run("deleted, beside a day folder that can't be read", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads any folder")
		}
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, rollout, copied := codexSwitchThenLoseTheRecord(t, f, "codex-unreadable-day", "")
		journal, before, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, copied), f.stops
		require.NoError(t, os.Remove(rollout))
		locked := filepath.Join(filepath.Dir(filepath.Dir(rollout)), "02")
		require.NoError(t, os.Mkdir(locked, 0o700))
		require.NoError(t, os.Chmod(locked, 0o000))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

		_, err := switchCodexToWork(f, inst)
		require.ErrorContains(t, err, "permission denied")
		require.ErrorContains(t, err, "that journal is kept")
		require.Equal(t, stops, f.stops, "nothing is stopped")
		require.Equal(t, string(before), string(mustReadSwitchFixture(t, copied)), "nothing is copied")
		requireJournalInPlace(t, journalPath, journal)
	})
	// The home's own path is no pattern: in a glob, "[1]" matches "1", not
	// "[1]". The switch's journal recorded that path.
	t.Run("elsewhere in a home with a bracket in its path", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		inst, journalPath, rollout, _ := codexSwitchThenLoseTheRecord(t, f, "codex-bracket", "")
		home := os.Getenv("CODEX_HOME")
		bracketed := filepath.Join(filepath.Dir(home), "accounts[1]")
		require.NoError(t, os.Rename(home, bracketed))
		t.Setenv("CODEX_HOME", bracketed)
		rel, err := filepath.Rel(home, rollout)
		require.NoError(t, err)
		editSavedSwitchJournal(t, journalPath, func(j *switchJournal) {
			j.SourcePath, j.Source.CodexHome = filepath.Join(bracketed, rel), bracketed
		})
		journal := mustReadSwitchFixture(t, journalPath)
		moved := filepath.Join(bracketed, "sessions", "2026", "11", "30", filepath.Base(rollout))
		require.NoError(t, os.MkdirAll(filepath.Dir(moved), 0o700))
		require.NoError(t, os.Rename(filepath.Join(bracketed, rel), moved))

		// What the new switch does next isn't this test's concern: its own
		// search reads the home's path as a pattern too (exactCodexRolloutMatches).
		// The journal is history before that.
		_, _ = switchCodexToWork(f, inst)
		requireKeptAsHistory(t, journalPath, journal)
	})
}

// olderJournalLayout is where a build before journal version 3 saved a
// journal, and the version it saved.
type olderJournalLayout struct {
	version int
	place   func(*Instance) (string, error)
}

// olderJournalLayouts are those builds' two layouts: first one journal per
// session, then one per request, which a request found by a scan.
var olderJournalLayouts = map[string]olderJournalLayout{
	"one per session": {version: 1, place: func(inst *Instance) (string, error) { return switchJournalPath(inst.ID) }},
	"one per request": {version: 2, place: func(inst *Instance) (string, error) {
		return switchJournalPathForRequest(inst.ID, "legacy-request")
	}},
}

// seedOlderCompletedJournal saves, as such a build would, a completed switch of
// inst from work to personal that recorded source as the transcript it copied,
// and returns where.
func seedOlderCompletedJournal(t *testing.T, inst *Instance, layout olderJournalLayout, source string) string {
	t.Helper()
	copied, err := sha256File(source)
	require.NoError(t, err)
	from := identityForInstance(inst)
	from.StorageTool = "" // builds before version 3 did not save it
	to := from
	to.Account = "personal"
	path, err := layout.place(inst)
	require.NoError(t, err)
	require.NoError(t, writeSwitchJournal(path, &switchJournal{Version: layout.version, OperationID: "legacy-completed", State: switchCompleted,
		Source: from, Target: to, SourcePath: source, SourceSHA256: copied, NoStart: true, RequestGeneration: "legacy-request"}))
	return path
}

// An older build's completed journal stands in, as a current one does, while
// its source holds what it copied, and also once its source was deleted.
func TestSwitchStandInSourceHash_AnOlderBuildsJournalStandsInWhileItsSourceIsAsItLeftIt(t *testing.T) {
	for name, layout := range olderJournalLayouts {
		for change, lose := range map[string]func(*testing.T, string){
			"unchanged": func(*testing.T, string) {},
			"deleted":   func(t *testing.T, work string) { require.NoError(t, os.Remove(work)) },
		} {
			t.Run(name+"/"+change, func(t *testing.T) {
				f := newSwitchLeftoverFixture(t)
				work := f.transcript(t, "work", f.project)
				personal := f.transcript(t, "personal", f.project) // that build's switch to personal left this copy
				inst := f.claude("legacy-stand-in", "work")
				legacyPath := seedOlderCompletedJournal(t, inst, layout, work)
				lose(t, work)

				requireStandsIn(t, f, legacyPath, personal, func() (*HarnessSwitchResult, error) { return switchToPersonal(f, inst) })
				require.Equal(t, "work", inst.Account)
			})
		}
	}
}

// The same rule holds for a completed journal of an older build that recorded
// its source.
func TestSwitchStandInSourceHash_AnOlderBuildsJournalIsHistoryOnceItsSourceChanged(t *testing.T) {
	for name, layout := range olderJournalLayouts {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			work := f.transcript(t, "work", f.project)
			personal := f.transcript(t, "personal", f.project) // that build's switch to personal left this copy
			inst := f.claude("legacy-clock", "work")
			legacyPath := seedOlderCompletedJournal(t, inst, layout, work)
			legacy := mustReadSwitchFixture(t, legacyPath)
			legacySaved := loadedSwitchJournal(t, legacyPath).UpdatedAt
			// The session then came back to work with this build, under a clock
			// that had stepped back, and wrote more there.
			back := seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchCompleted))
			editSavedSwitchJournal(t, back, func(j *switchJournal) { j.UpdatedAt = legacySaved.Add(-time.Hour) })
			appendTurn(t, work, sessionTurn("written on work after coming back"))

			result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "personal"}, NoStart: true})
			require.NoError(t, err)
			require.True(t, result.Committed)
			require.Equal(t, string(mustReadSwitchFixture(t, work)), string(mustReadSwitchFixture(t, personal)), "the newest conversation must be installed")
			require.Equal(t, string(legacy), string(mustReadSwitchFixture(t, legacyPath)), "that build's journal stays as it was")
		})
	}
}

// Nor can an older build's completed journal whose source is there but can't
// be read show whether the session went back to it. It isn't used, the new
// switch fails before it copies anything, and the journal stays as it was.
func TestSwitchStandInSourceHash_AnOlderBuildsJournalWithAnUnreadableSourceIsKept(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	for name, layout := range olderJournalLayouts {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			work := f.transcript(t, "work", f.project)
			personal := f.transcript(t, "personal", f.project)
			inst := f.claude("legacy-unreadable", "work")
			legacyPath := seedOlderCompletedJournal(t, inst, layout, work)
			legacy, copied := mustReadSwitchFixture(t, legacyPath), mustReadSwitchFixture(t, personal)
			require.NoError(t, os.Chmod(work, 0o000))

			_, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "personal"}, NoStart: true})
			require.ErrorContains(t, err, "permission denied")
			require.Equal(t, "work", inst.Account)
			require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)), "nothing is copied")
			require.Equal(t, string(legacy), string(mustReadSwitchFixture(t, legacyPath)), "that build's journal stays as it was")
		})
	}
}
