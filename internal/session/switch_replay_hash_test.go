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

// switchThenLoseTheRecord switches a running session from work to personal and
// lets it write there. Then its record update is lost: a stale save names work
// again, so the session's next request to switch to personal is the first
// one's exact retry, which is what a completed journal stands in for. It
// returns the session, the first switch's journal, and the source and
// destination transcripts.
func switchThenLoseTheRecord(t *testing.T, f *switchLeftoverFixture, id string) (*Instance, string, string, string) {
	t.Helper()
	f.running = true
	work := f.transcript(t, "work", f.project)
	personal := filepath.Join(f.home, ".claude-personal", "projects", ConvertToClaudeDirName(f.project), leftoverSID+".jsonl")
	storage := newTestStorage(t)
	inst := f.claude(id, "work")
	require.NoError(t, storage.Save([]*Instance{inst}))
	first, err := switchToPersonal(f, inst)
	require.NoError(t, err)
	require.NoError(t, storage.CommitNativeHarnessSwitch(inst, first))
	require.Equal(t, switchCompleted, loadedSwitchJournal(t, first.nativeJournalPath).State)
	appendTurn(t, personal, sessionTurn("written on personal"))
	inst.Account = "work"
	return inst, first.nativeJournalPath, work, personal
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
			archived, err := filepath.Glob(strings.TrimSuffix(first.nativeJournalPath, ".json") + ".superseded-*.json")
			require.NoError(t, err)
			require.Len(t, archived, 1, "the first switch's journal is kept as history, not deleted")
			require.Equal(t, string(firstJournal), string(mustReadSwitchFixture(t, archived[0])))
		})
	}
}

// What a completed journal is still for: the switch finished, the session went
// on writing on personal, and the record update was lost. The source is as the
// switch left it, so the retry still repairs only the record. The copy has
// changed since, so the check must read the source, not the copy.
func TestSwitchStandInSourceHash_AnUnchangedSourceStillStandsIn(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	inst, journalPath, _, personal := switchThenLoseTheRecord(t, f, "unchanged")
	journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, personal), f.stops

	result, err := switchToPersonal(f, inst)
	require.NoError(t, err)
	require.True(t, result.Committed)
	require.Contains(t, result.Conversation, "recovered from completed journal")
	require.Equal(t, stops, f.stops, "a record repair stops nothing")
	require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)), "a record repair copies nothing")
	require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)), "the journal is used as it is")
	require.Equal(t, "work", inst.Account, "only the record repair may move the account, and only in storage")
}

// A source that is gone or can't be read can't show that nothing happened
// since, so its journal doesn't stand in. Gone counts as moved: Claude moves a
// transcript when a session enters or leaves a worktree, and the conversation
// goes on from the other folder. That journal is history, and the new switch
// looks for its source before it stops anything, so it fails and says why. A
// source that is there but can't be read shows neither, so the switch is
// refused before a new one starts, and the journal stays where it is until the
// source can be read again.
func TestSwitchStandInSourceHash_ASourceThatCantBeReadDoesNotStandIn(t *testing.T) {
	for name, tc := range map[string]struct {
		lose func(*testing.T, string)
		want []string
		kept bool
	}{
		"gone": {want: []string{"no exact context artifact"}, lose: func(t *testing.T, work string) {
			require.NoError(t, os.Remove(work))
		}},
		"unreadable": {want: []string{"permission denied", "that journal is kept"}, kept: true, lose: func(t *testing.T, work string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads any file")
			}
			require.NoError(t, os.Chmod(work, 0o000))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "lost-source")
			journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, personal), f.stops
			tc.lose(t, work)

			_, err := switchToPersonal(f, inst)
			for _, want := range tc.want {
				require.ErrorContains(t, err, want)
			}
			require.Equal(t, stops, f.stops, "nothing is stopped before the source is read")
			require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)), "nothing is copied")
			require.Equal(t, "work", inst.Account)
			archived, err := filepath.Glob(strings.TrimSuffix(journalPath, ".json") + ".superseded-*.json")
			require.NoError(t, err)
			if tc.kept {
				require.Empty(t, archived, "a journal whose source can't be read isn't history yet")
				require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)), "the journal stays where it is")
				return
			}
			require.NoFileExists(t, journalPath)
			require.Len(t, archived, 1, "the completed journal is kept as history, not deleted")
			require.Equal(t, string(journal), string(mustReadSwitchFixture(t, archived[0])))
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
	inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "unfinished")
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
	require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)))
	archived, err := filepath.Glob(strings.TrimSuffix(journalPath, ".json") + ".superseded-*.json")
	require.NoError(t, err)
	require.Empty(t, archived)
}

// A changed source makes the completed journal history. When it can't be kept
// as history, the switch is refused before it stops anything, the error says
// what changed and what failed, and the journal stays where it is.
func TestSwitchStandInSourceHash_AJournalThatCantBeKeptAsHistoryRefusesTheSwitch(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into any folder")
	}
	f := newSwitchLeftoverFixture(t)
	inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "no-history")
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

// A journal that recorded no source, such as a fresh session's, can't tell, so
// only the save times decide for it, as before: with no switch saved after it,
// it stands in although the source has changed.
func TestSwitchStandInSourceHash_AJournalWithoutItsSourceStandsInAsBefore(t *testing.T) {
	for name, forget := range map[string]func(*switchJournal){
		"no source hash": func(j *switchJournal) { j.SourceSHA256 = "" },
		"no source path": func(j *switchJournal) { j.SourcePath = "" },
		"neither":        func(j *switchJournal) { j.SourcePath, j.SourceSHA256 = "", "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "no-source")
			editSavedSwitchJournal(t, journalPath, forget)
			appendTurn(t, work, sessionTurn("written on work since"))
			journal, copied, stops := mustReadSwitchFixture(t, journalPath), mustReadSwitchFixture(t, personal), f.stops

			result, err := switchToPersonal(f, inst)
			require.NoError(t, err)
			require.True(t, result.Committed)
			require.Contains(t, result.Conversation, "recovered from completed journal")
			require.Equal(t, stops, f.stops)
			require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)))
			require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)))
		})
	}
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
