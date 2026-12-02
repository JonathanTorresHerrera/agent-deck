package session

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Replayed switches. A switch request names the session as it is (account,
// IDs, title, start time) and its target, and a request that found its own
// completed journal returned that journal instead of switching. Restarting a
// session through a switch doesn't change its start time, so a session that
// went from A to B and back to A asked for A to B again with the first
// switch's exact request. The record moved to B, but nothing was stopped,
// copied or restarted. B kept its copy from the first switch, and the next
// real switch carried that stale copy on: the session resumed hours behind.

// sessionTurn is one line of the session's conversation, as Claude appends it
// while the session runs on an account.
func sessionTurn(text string) string {
	return `{"sessionId":"` + leftoverSID + `","type":"assistant","message":"` + text + `"}` + "\n"
}

// The reported sequence, through real runs: A to B, B to A, then A to B again.
func TestSwitchReplay_ARepeatedSwitchMovesTheNewestConversation(t *testing.T) {
	for name, running := range map[string]bool{"running": true, "stopped": false} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			f.running = running
			work := f.transcript(t, "work", f.project)
			personal := filepath.Join(f.home, ".claude-personal", "projects", ConvertToClaudeDirName(f.project), leftoverSID+".jsonl")
			storage := newTestStorage(t)
			inst := f.claude("repeat-"+name, "work")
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
			appendTurn(t, personal, sessionTurn("written on personal"))
			switchTo("work")
			appendTurn(t, work, sessionTurn("written on work after coming back"))
			stops := f.stops

			switchTo("personal")
			require.Equal(t, string(mustReadSwitchFixture(t, work)), string(mustReadSwitchFixture(t, personal)),
				"the account the record names must hold the newest conversation")
			if running {
				require.Equal(t, stops+1, f.stops, "a repeated switch stops its source like any other")
			}
			stored, err := storage.Load()
			require.NoError(t, err)
			require.Len(t, stored, 1)
			require.Equal(t, "personal", stored[0].Account)
			archived, err := filepath.Glob(strings.TrimSuffix(first.nativeJournalPath, ".json") + ".superseded-*.json")
			require.NoError(t, err)
			require.Len(t, archived, 1, "the first switch's journal is kept as history, not deleted")
			require.Equal(t, string(firstJournal), string(mustReadSwitchFixture(t, archived[0])))
		})
	}
}

// What a completed journal is still for: when the switch finished but its
// record update was lost, the retry repairs only the record. It may do that
// only while nothing has happened to the session since. A switch saved after
// it means the session moved, so the request is a new switch and must run as
// one. A later failed switch, or one that had not done anything yet, moved
// nothing. A later switch that is still unfinished decides nothing yet: the
// request is refused as any new switch would be, and the completed journal
// stays where it is, because that switch may still fail. A switch saved
// before it is how the session got here, so it never counts, not even once it
// is kept as history.
func TestSwitchReplay_ACompletedJournalStandsInOnlyUntilTheSessionSwitchesAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		earlier func(*testing.T, *switchLeftoverFixture, *Instance)
		later   func(*testing.T, *switchLeftoverFixture, *Instance)
		stands  bool
		blocked bool
	}{
		"nothing later": {stands: true},
		"a completed switch before it": {stands: true, earlier: func(t *testing.T, f *switchLeftoverFixture, inst *Instance) {
			seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchCompleted))
		}},
		"a switch before it that is kept as history": {stands: true, earlier: func(t *testing.T, f *switchLeftoverFixture, inst *Instance) {
			path := seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchCompleted))
			journal, err := loadSwitchJournal(path)
			require.NoError(t, err)
			_, err = archiveSwitchJournal(path, journal, "superseded")
			require.NoError(t, err)
		}},
		"a failed switch later": {stands: true, later: func(t *testing.T, _ *switchLeftoverFixture, inst *Instance) {
			seedSwitchJournal(t, inst, "spare", inState(switchFailed))
		}},
		"a switch later that had done nothing yet": {stands: true, later: func(t *testing.T, _ *switchLeftoverFixture, inst *Instance) {
			seedSwitchJournal(t, inst, "spare", nil)
		}},
		"a switch back later": {later: func(t *testing.T, f *switchLeftoverFixture, inst *Instance) {
			seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchCompleted))
		}},
		"a switch back later that is still unfinished": {blocked: true, later: func(t *testing.T, f *switchLeftoverFixture, inst *Instance) {
			seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchStaged))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst := f.claude("stands-in", "work") // no transcript, so a new switch is refused at its preflight
			if tc.earlier != nil {
				tc.earlier(t, f, inst)
			}
			path := seedSwitchJournal(t, inst, "personal", inState(switchCompleted))
			before := mustReadSwitchFixture(t, path)
			if tc.later != nil {
				tc.later(t, f, inst)
			}

			result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "personal"}, NoStart: true})
			require.Equal(t, "work", inst.Account, "only the record repair may move the account, and only in storage")
			if tc.stands {
				require.NoError(t, err)
				require.True(t, result.Committed)
				require.Equal(t, string(before), string(mustReadSwitchFixture(t, path)), "the journal is used as it is")
				return
			}
			if tc.blocked {
				require.ErrorContains(t, err, "unresolved prior operation")
				require.FileExists(t, path, "the unfinished switch may still fail, so the completed journal must stay where it is")
				require.Equal(t, string(before), string(mustReadSwitchFixture(t, path)))
				archived, globErr := filepath.Glob(strings.TrimSuffix(path, ".json") + ".superseded-*.json")
				require.NoError(t, globErr)
				require.Empty(t, archived)
				return
			}
			require.ErrorContains(t, err, "no exact context artifact", "a new switch must prove its source first")
			require.NoFileExists(t, path)
			archived, err := filepath.Glob(strings.TrimSuffix(path, ".json") + ".superseded-*.json")
			require.NoError(t, err)
			require.Len(t, archived, 1, "the completed journal is kept as history, not deleted")
			require.Equal(t, string(before), string(mustReadSwitchFixture(t, archived[0])))
		})
	}
}

// Builds before journal version 3 named their journals differently: first one
// per session, then one per request, which a request found by a scan. The same
// rule holds for a completed journal of theirs.
func TestSwitchReplay_AnOlderBuildsCompletedJournalIsHistoryOnceTheSessionSwitchedAgain(t *testing.T) {
	for name, place := range map[string]func(*Instance) (string, error){
		"one per session": func(inst *Instance) (string, error) { return switchJournalPath(inst.ID) },
		"one per request": func(inst *Instance) (string, error) {
			return switchJournalPathForRequest(inst.ID, "v2-legacy-request")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			work := f.transcript(t, "work", f.project)
			personal := f.transcript(t, "personal", f.project) // that build's switch to personal left this copy
			inst := f.claude("legacy-repeat", "work")
			source := identityForInstance(inst)
			source.StorageTool = "" // version 2 did not save it
			target := source
			target.Account = "personal"
			legacyPath, err := place(inst)
			require.NoError(t, err)
			require.NoError(t, writeSwitchJournal(legacyPath, &switchJournal{Version: 2, OperationID: "legacy-completed", State: switchCompleted,
				Source: source, Target: target, NoStart: true, RequestGeneration: "v2-legacy-request"}))
			legacy := mustReadSwitchFixture(t, legacyPath)
			// The session then came back to work with this build, and wrote more there.
			seedSwitchJournal(t, f.claude(inst.ID, "personal"), "work", inState(switchCompleted))
			appendTurn(t, work, sessionTurn("written on work after coming back"))

			result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "personal"}, NoStart: true})
			require.NoError(t, err)
			require.True(t, result.Committed)
			require.Equal(t, string(mustReadSwitchFixture(t, work)), string(mustReadSwitchFixture(t, personal)), "the newest conversation must be installed")
			require.Equal(t, string(legacy), string(mustReadSwitchFixture(t, legacyPath)), "that build's journal stays as it was")
		})
	}
}
