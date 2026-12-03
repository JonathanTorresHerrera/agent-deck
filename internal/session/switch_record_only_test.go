package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// WO-DECK-RESUME-STALE-01, item 3. A switch request that a completed or
// committed journal stands in for moves only the session record. It may do so
// only when the copy that journal installed provably holds the whole
// conversation, and a running session provably runs on it. Otherwise the
// request runs as a real switch, or is refused. Either way storage never names
// an account whose copy lacks something the session wrote.

// recordOnlyStoredRow is the session storage holds for id, freshly loaded.
func recordOnlyStoredRow(t *testing.T, storage *Storage, id string) *Instance {
	t.Helper()
	rows, err := storage.Load()
	require.NoError(t, err)
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("storage holds no session %s", id)
	return nil
}

func recordOnlyTarget(account string) SwitchPreviewTarget {
	return SwitchPreviewTarget{Harness: "claude", Account: account}
}

// requireSameRecordedFile checks that got names the file want names.
func requireSameRecordedFile(t *testing.T, want, got string) {
	t.Helper()
	wantInfo, err := os.Stat(want)
	require.NoError(t, err)
	gotInfo, err := os.Stat(got)
	require.NoError(t, err, "the recorded path %s", got)
	require.True(t, os.SameFile(wantInfo, gotInfo), "the record names %s, not %s", got, want)
}

// A1: whatever happens to the session after a switch whose record update was
// lost, the next request leaves storage naming the target only when the
// target's copy holds everything the source has.
func TestSwitchRecordOnly_PendingReceiptNeverMovesTheAccountWithoutTheCopy(t *testing.T) {
	type outcome struct {
		recordOnly bool   // only the record moved
		installed  bool   // a real switch installed the conversation
		err        error  // the request fails with this
		step       string // the step its receipt names
		stops      int    // how many more times the source was stopped
	}
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, journalPath, work string)
		archive bool
		want    outcome
	}{
		"the journal names no source, and the session wrote since": {
			prepare: func(t *testing.T, journalPath, work string) {
				editSavedSwitchJournal(t, journalPath, func(j *switchJournal) { j.SourcePath, j.SourceSHA256 = "", "" })
				appendTurn(t, work, sessionTurn("written on work since"))
			},
			archive: true,
			want:    outcome{installed: true, step: "verifying", stops: 1},
		},
		"the journal holds no source hash, and the session wrote since": {
			prepare: func(t *testing.T, journalPath, work string) {
				editSavedSwitchJournal(t, journalPath, func(j *switchJournal) { j.SourceSHA256 = "" })
				appendTurn(t, work, sessionTurn("written on work since"))
			},
			archive: true,
			want:    outcome{installed: true, step: "verifying", stops: 1},
		},
		"the session runs, and its pane does not show where": {
			prepare: func(t *testing.T, _, _ string) {
				restore := nativeSwitchPaneConfigDir
				t.Cleanup(func() { nativeSwitchPaneConfigDir = restore })
				nativeSwitchPaneConfigDir = func(*Instance) (string, bool) { return "", false }
			},
			// The copy holds the source, but nothing shows the running
			// session writes it: a real switch stops it and copies again.
			// The turn it wrote on personal is archived, as asked.
			archive: true,
			want:    outcome{installed: true, step: "verifying", stops: 1},
		},
		"the session runs on the target": {
			want: outcome{recordOnly: true, step: "record_repair"},
		},
		"a committed journal, and the session wrote since": {
			prepare: func(t *testing.T, journalPath, work string) {
				editSavedSwitchJournal(t, journalPath, func(j *switchJournal) { j.State = switchCommitted })
				appendTurn(t, work, sessionTurn("written on work since"))
			},
			want: outcome{err: ErrRecordRepairRefused, step: "preflight"},
		},
		"the source deleted, its copy intact": {
			prepare: func(t *testing.T, _, work string) { require.NoError(t, os.Remove(work)) },
			want:    outcome{recordOnly: true, step: "record_repair"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "record-only", "")
			storage := newTestStorage(t)
			require.NoError(t, storage.Save([]*Instance{inst}))
			before := mustReadSwitchFixture(t, work)
			if tc.prepare != nil {
				tc.prepare(t, journalPath, work)
			}
			if data, err := os.ReadFile(work); err == nil {
				before = data // what the session wrote, as of the request
			}
			copied, journal := mustReadSwitchFixture(t, personal), mustReadSwitchFixture(t, journalPath)
			receipts, stops := len(readSwitchAttempts(t, f.home)), f.stops

			result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"),
				NoStart: !f.running, Storage: storage, Trigger: "rotator", ArchiveDestination: tc.archive})

			// The invariant: storage names personal only while personal's copy
			// holds every byte the session wrote.
			stored := recordOnlyStoredRow(t, storage, inst.ID).Account
			if stored == "personal" {
				require.True(t, bytes.HasPrefix(mustReadSwitchFixture(t, personal), before),
					"storage names personal, whose copy lacks what the session wrote")
			} else {
				require.Equal(t, "work", stored)
				require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)), "nothing was copied")
			}
			rows := readSwitchAttempts(t, f.home)
			require.Len(t, rows, receipts+1, "one attempt, one receipt")
			receipt := rows[len(rows)-1]
			require.Equal(t, "rotator", receipt.Trigger)
			require.Equal(t, stored == "personal", receipt.AccountCommitted)
			require.Equal(t, tc.want.recordOnly, receipt.RecordOnly)
			require.Equal(t, tc.want.installed, receipt.TranscriptInstalled)
			require.Equal(t, tc.want.step, receipt.Step)
			require.Equal(t, stops+tc.want.stops, f.stops)

			switch {
			case tc.want.err != nil:
				require.ErrorIs(t, err, tc.want.err)
				require.Equal(t, "work", stored)
				require.Equal(t, "failed", receipt.Outcome)
				requireJournalInPlace(t, journalPath, journal)
			case tc.want.recordOnly:
				require.NoError(t, err)
				require.True(t, result.RecordOnly)
				require.False(t, result.TranscriptInstalled)
				require.Equal(t, "personal", stored)
				require.Equal(t, "pending", receipt.Outcome, "a Claude switch never asserts readiness")
				require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)), "a record repair copies nothing")
				require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)), "the journal is used as it is")
			default:
				require.NoError(t, err)
				require.False(t, result.RecordOnly)
				require.True(t, result.TranscriptInstalled)
				require.Equal(t, "personal", stored)
				require.Equal(t, string(before), string(mustReadSwitchFixture(t, personal)), "the newest conversation is installed")
				requireKeptAsHistory(t, journalPath, journal)
			}
		})
	}
}

// A2: the executor commits the repair itself; the caller's own commit of the
// same result only confirms it, instead of failing on the source it moved.
func TestSwitchRecordOnly_ASecondCommitOfTheSameResultConfirms(t *testing.T) {
	f := newSwitchLeftoverFixture(t)
	inst, journalPath, work, personal := switchThenLoseTheRecord(t, f, "confirm", "")
	require.NoError(t, os.Remove(work))
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{inst}))
	copied, journal := mustReadSwitchFixture(t, personal), mustReadSwitchFixture(t, journalPath)
	receipts, stops := len(readSwitchAttempts(t, f.home)), f.stops

	result, err := SwitchAccount(f.cfg, inst, "personal", AccountSwitchOptions{Storage: storage, Trigger: "rotator"})
	require.NoError(t, err)
	require.True(t, result.RecordOnly)
	require.True(t, result.AccountCommitted)
	require.False(t, result.TranscriptInstalled)
	require.Empty(t, result.MigratedPath, "a record repair installs nothing")
	require.NoError(t, CommitAccountSwitch(storage, inst, result))
	require.True(t, result.AccountCommitted)

	require.Equal(t, "personal", recordOnlyStoredRow(t, storage, inst.ID).Account)
	require.Equal(t, stops, f.stops)
	require.Equal(t, string(copied), string(mustReadSwitchFixture(t, personal)))
	require.Equal(t, string(journal), string(mustReadSwitchFixture(t, journalPath)))
	rows := readSwitchAttempts(t, f.home)
	require.Len(t, rows, receipts+1)
	require.Equal(t, result.AttemptID, rows[len(rows)-1].ID)
	require.True(t, rows[len(rows)-1].RecordOnly)
	require.True(t, rows[len(rows)-1].AccountCommitted)
}

// A3: a receipt names the step the attempt reached, not the first one.
func TestSwitchRecordOnly_TheReceiptNamesTheStepReached(t *testing.T) {
	type want struct {
		outcome, step                    string
		installed, committed, recordOnly bool
		err                              error
	}
	request := func(f *switchLeftoverFixture, inst *Instance, storage *Storage, account string) error {
		_, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget(account), NoStart: true, Storage: storage, Trigger: "rotator"})
		return err
	}
	for name, tc := range map[string]struct {
		run  func(t *testing.T, f *switchLeftoverFixture, storage *Storage) error
		want want
	}{
		"an account that is not configured": {
			run: func(t *testing.T, f *switchLeftoverFixture, storage *Storage) error {
				f.transcript(t, "work", f.project)
				inst := f.claude("steps", "work")
				require.NoError(t, storage.Save([]*Instance{inst}))
				return request(f, inst, storage, "nobody")
			},
			want: want{outcome: "failed", step: "preflight"},
		},
		"no transcript for the session's ID": {
			run: func(t *testing.T, f *switchLeftoverFixture, storage *Storage) error {
				inst := f.claude("steps", "work")
				require.NoError(t, storage.Save([]*Instance{inst}))
				return request(f, inst, storage, "personal")
			},
			want: want{outcome: "failed", step: "resolve_session_id"},
		},
		"the staged journal can't be saved": {
			run: func(t *testing.T, f *switchLeftoverFixture, storage *Storage) error {
				f.transcript(t, "work", f.project)
				inst := f.claude("steps", "work")
				require.NoError(t, storage.Save([]*Instance{inst}))
				onJournalSave(t, switchStaged, func() error { return errors.New("injected staged save failure") })
				return request(f, inst, storage, "personal")
			},
			want: want{outcome: "failed", step: "copying"},
		},
		"a newer conversation in the target": {
			run: func(t *testing.T, f *switchLeftoverFixture, storage *Storage) error {
				f.transcript(t, "work", f.project)
				writeAccountTranscript(t, f.home, "personal", f.project, leftoverSID,
					`{"sessionId":"`+leftoverSID+`","type":"user","timestamp":"2026-12-02T03:00:00.000Z","message":"newer"}`+"\n")
				inst := f.claude("steps", "work")
				require.NoError(t, storage.Save([]*Instance{inst}))
				return request(f, inst, storage, "personal")
			},
			want: want{outcome: "failed", step: "installing", err: ErrSwitchDestinationDivergent},
		},
		"a lost record update": {
			run: func(t *testing.T, f *switchLeftoverFixture, storage *Storage) error {
				f.transcript(t, "work", f.project)
				inst := f.claude("steps", "work")
				first := newTestStorage(t)
				require.NoError(t, first.Save([]*Instance{inst}))
				done, err := switchToPersonal(f, inst)
				require.NoError(t, err)
				require.NoError(t, first.CommitNativeHarnessSwitch(inst, done))
				inst.Account, inst.ClaudeTranscriptPath = "work", "" // the record update is lost
				require.NoError(t, storage.Save([]*Instance{inst}))
				return request(f, inst, storage, "personal")
			},
			want: want{outcome: "pending", step: "record_repair", committed: true, recordOnly: true},
		},
		"a switch of a stopped session": {
			run: func(t *testing.T, f *switchLeftoverFixture, storage *Storage) error {
				f.transcript(t, "work", f.project)
				inst := f.claude("steps", "work")
				require.NoError(t, storage.Save([]*Instance{inst}))
				return request(f, inst, storage, "personal")
			},
			want: want{outcome: "pending", step: "switching_account", installed: true, committed: true},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			storage := newTestStorage(t)
			err := tc.run(t, f, storage)
			if tc.want.outcome == "failed" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if tc.want.err != nil {
				require.ErrorIs(t, err, tc.want.err)
			}
			rows := readSwitchAttempts(t, f.home)
			receipt := rows[len(rows)-1]
			require.Equal(t, "rotator", receipt.Trigger)
			require.Equal(t, tc.want.outcome, receipt.Outcome)
			require.Equal(t, tc.want.step, receipt.Step)
			require.Equal(t, tc.want.installed, receipt.TranscriptInstalled)
			require.Equal(t, tc.want.committed, receipt.AccountCommitted)
			require.Equal(t, tc.want.recordOnly, receipt.RecordOnly)
			require.False(t, receipt.FinishedAt.IsZero())
			require.NotEmpty(t, receipt.OperationID)
		})
	}
}

// A5: Claude's hook names the transcript the session writes. When that lies
// under another account than the record names, the record's account holds a
// stale copy, and a switch would carry it on.
func TestSwitchRecordOnly_TheRecordAndTheLiveTranscriptDisagree(t *testing.T) {
	t.Run("a switch refuses before it reads anything", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		stale := f.transcript(t, "personal", f.project)
		work := f.transcript(t, "work", f.project)
		appendTurn(t, work, sessionTurn("written on work")) // where the session writes
		storage := newTestStorage(t)
		inst := f.claude("hook-elsewhere", "personal")
		inst.ClaudeTranscriptPath = work
		require.NoError(t, storage.Save([]*Instance{inst}))
		staleBytes := mustReadSwitchFixture(t, stale)

		_, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("spare"), NoStart: true, Storage: storage})
		require.ErrorIs(t, err, ErrRecordAccountMismatch)
		require.ErrorContains(t, err, "the hook says this session writes")
		require.ErrorContains(t, err, "under account work, but the record says personal")
		require.NoDirExists(t, filepath.Join(f.home, ".claude-spare", "projects"), "nothing is staged or installed")
		require.Empty(t, switchJournalsOf(t, inst.ID))
		require.Equal(t, "personal", inst.Account)
		require.Equal(t, "personal", recordOnlyStoredRow(t, storage, inst.ID).Account)
		require.Equal(t, string(staleBytes), string(mustReadSwitchFixture(t, stale)))
		require.Zero(t, f.stops)
	})

	// The hook path is left behind by a switch made before the path moved with
	// the account. The record's copy holds everything it names, so the switch
	// goes on and exports the record's copy.
	t.Run("a hook path whose copy the record's copy holds does not refuse", func(t *testing.T) {
		for _, tc := range []struct {
			id    string
			ahead bool
		}{{"hook-behind-same", false}, {"hook-behind-ahead", true}} {
			t.Run(tc.id, func(t *testing.T) {
				f := newSwitchLeftoverFixture(t)
				own := f.transcript(t, "personal", f.project)
				work := f.transcript(t, "work", f.project)
				if tc.ahead {
					appendTurn(t, own, sessionTurn("written on personal after the switch"))
				}
				storage := newTestStorage(t)
				inst := f.claude(tc.id, "personal")
				inst.ClaudeTranscriptPath = work
				require.NoError(t, storage.Save([]*Instance{inst}))
				workBytes := mustReadSwitchFixture(t, work)

				result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("spare"), NoStart: true, Storage: storage})
				require.NoError(t, err)
				require.True(t, result.TranscriptInstalled)
				require.Equal(t, "spare", recordOnlyStoredRow(t, storage, inst.ID).Account)
				if tc.ahead {
					require.Contains(t, string(mustReadSwitchFixture(t, result.DestinationPath)), "written on personal after the switch", "the record's copy is the one that moved")
				}
				require.Equal(t, string(workBytes), string(mustReadSwitchFixture(t, work)), "the copy the hook named is untouched")
			})
		}
	})

	// The record's copy holds the hook copy's last message, but not its bytes
	// (an import dropped a record type on the way). Selection's own rule
	// decides, so the stopped session switches.
	t.Run("a hook path whose last message the record's copy holds, in other bytes, does not refuse", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		own := f.transcript(t, "personal", f.project)
		work := f.transcript(t, "work", f.project)
		turn := func(uuid, clock string) string {
			return `{"sessionId":"` + leftoverSID + `","type":"user","uuid":"` + uuid + `","timestamp":"2026-12-01T` + clock + `.000Z","message":"turn ` + uuid + `"}` + "\n"
		}
		suppressed := `{"sessionId":"` + leftoverSID + `","type":"history-suppression","uuid":"s-1"}` + "\n"
		require.NoError(t, os.WriteFile(own, []byte(turn("u1", "03:00:00")+suppressed+turn("u2", "03:01:00")), 0o600))
		require.NoError(t, os.WriteFile(work, []byte(turn("u1", "03:00:00")+turn("u2", "03:01:00")), 0o600))
		storage := newTestStorage(t)
		inst := f.claude("hook-held-by-uuid", "personal")
		inst.ClaudeTranscriptPath = work
		require.NoError(t, storage.Save([]*Instance{inst}))
		workBytes := mustReadSwitchFixture(t, work)

		result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("spare"), NoStart: true, Storage: storage})
		require.NoError(t, err)
		require.True(t, result.TranscriptInstalled)
		require.Equal(t, "spare", recordOnlyStoredRow(t, storage, inst.ID).Account)
		require.Contains(t, string(mustReadSwitchFixture(t, result.DestinationPath)), turn("u2", "03:01:00"), "the record's copy moved")
		require.Equal(t, string(workBytes), string(mustReadSwitchFixture(t, work)), "the copy the hook named is untouched")
	})

	// Same copies, but the session runs: it may write to the hook's copy
	// between this check and the stop, after which the switch exports the
	// record's copy again. So it refuses before it stops anything.
	t.Run("a running session whose hook names another account refuses, whatever the copies hold", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		f.running = true
		f.transcript(t, "personal", f.project)
		work := f.transcript(t, "work", f.project)
		storage := newTestStorage(t)
		inst := f.claude("hook-live-elsewhere", "personal")
		inst.ClaudeTranscriptPath = work
		require.NoError(t, storage.Save([]*Instance{inst}))

		_, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("spare"), NoStart: true, Storage: storage})
		require.ErrorIs(t, err, ErrRecordAccountMismatch)
		require.Zero(t, f.stops, "nothing was stopped")
		require.NoDirExists(t, filepath.Join(f.home, ".claude-spare", "projects"), "nothing is staged or installed")
		require.Equal(t, "personal", recordOnlyStoredRow(t, storage, inst.ID).Account)
	})

	t.Run("a switch records where it put the conversation", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		work := f.transcript(t, "work", f.project)
		storage := newTestStorage(t)
		inst := f.claude("hook-moves", "work")
		inst.ClaudeTranscriptPath = work
		require.NoError(t, storage.Save([]*Instance{inst}))

		first, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), NoStart: true, Storage: storage})
		require.NoError(t, err)
		require.True(t, first.TranscriptInstalled)
		require.Equal(t, first.DestinationPath, inst.ClaudeTranscriptPath, "memory names the copy")
		require.Equal(t, first.DestinationPath, recordOnlyStoredRow(t, storage, inst.ID).ClaudeTranscriptPath, "storage names the copy, in the same commit")

		// No hook has run on personal yet. A second switch right away must not
		// take the path the first one left for the session writing elsewhere.
		second, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("spare"), NoStart: true, Storage: storage})
		require.NoError(t, err)
		require.True(t, second.TranscriptInstalled)
		stored := recordOnlyStoredRow(t, storage, inst.ID)
		require.Equal(t, "spare", stored.Account)
		require.Equal(t, second.DestinationPath, stored.ClaudeTranscriptPath)
	})

	t.Run("a failed start puts the source's path back", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		f.running = true
		work := f.transcript(t, "work", f.project)
		storage := newTestStorage(t)
		inst := f.claude("hook-rollback", "work")
		inst.ClaudeTranscriptPath = work
		require.NoError(t, storage.Save([]*Instance{inst}))
		nativeSwitchStart = func(i *Instance) error { // the fixture restores it
			if i.Account == "personal" {
				return errors.New("injected target start failure")
			}
			return nil
		}

		result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), Storage: storage})
		require.ErrorContains(t, err, "injected target start failure")
		require.NotNil(t, result)
		require.False(t, result.AccountCommitted, "the rollback took the account back")
		stored := recordOnlyStoredRow(t, storage, inst.ID)
		require.Equal(t, "work", stored.Account)
		require.Equal(t, "work", inst.Account)
		requireSameRecordedFile(t, work, stored.ClaudeTranscriptPath)
		requireSameRecordedFile(t, work, inst.ClaudeTranscriptPath)
	})
}

// A6, F4b: a full save writes every field from memory. A Claude or Codex
// account set in memory and saved used to move without its conversation.
func TestSaveWithGroups_RefusesAnAccountChangeWithoutProof(t *testing.T) {
	withTempHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	storage := newTestStorage(t)
	project := t.TempDir()
	seed := func(id, tool string) *Instance {
		return &Instance{ID: id, Title: id, ProjectPath: project, GroupPath: "test", Tool: tool, Command: tool, Account: "acct-a", Status: StatusStopped, CreatedAt: time.Now()}
	}
	require.NoError(t, storage.Save([]*Instance{seed("sess-1", "claude"), seed("sess-2", "codex"), seed("sess-3", "gemini")}), "a new row may carry any account")
	loaded, err := storage.Load()
	require.NoError(t, err)
	byID := map[string]*Instance{}
	for _, inst := range loaded {
		byID[inst.ID] = inst
	}
	claude, codex, gemini := byID["sess-1"], byID["sess-2"], byID["sess-3"]
	account := func(id string) string { return recordOnlyStoredRow(t, storage, id).Account }

	// A Claude account change refuses the whole save.
	claude.Account, gemini.Title = "acct-b", "renamed"
	err = storage.Save(loaded)
	require.ErrorIs(t, err, ErrAccountChangeUnproven)
	require.ErrorContains(t, err, "must go through the switch executor")
	require.Equal(t, "acct-a", account("sess-1"))
	require.Equal(t, "sess-3", recordOnlyStoredRow(t, storage, "sess-3").Title, "nothing of a refused save is written")

	// So does a Codex one.
	claude.Account, codex.Account = "acct-a", "acct-b"
	require.ErrorIs(t, storage.Save(loaded), ErrAccountChangeUnproven)
	require.Equal(t, "acct-a", account("sess-2"))

	// Another tool's account names no conversation, and saves.
	codex.Account, gemini.Account = "acct-a", "acct-b"
	require.NoError(t, storage.Save(loaded))
	require.Equal(t, "acct-b", account("sess-3"))
	require.Equal(t, "renamed", recordOnlyStoredRow(t, storage, "sess-3").Title)

	// A permission for that account lets the next save write it, once.
	require.NoError(t, AllowAccountChangeOnNextSave(claude, "acct-b", ProofSameConfigDir))
	claude.Account = "acct-b"
	require.NoError(t, storage.Save(loaded))
	require.Equal(t, "acct-b", account("sess-1"))
	require.False(t, accountChangePermitted(claude, "acct-b"), "the save used the permission up")
	require.NoError(t, storage.Save(loaded), "saved, the account is no change any more")
	claude.Account = "acct-c"
	require.ErrorIs(t, storage.Save(loaded), ErrAccountChangeUnproven)

	// A permission names one account, and a refused save keeps it.
	require.NoError(t, AllowAccountChangeOnNextSave(claude, "acct-d", ProofBlankRecord))
	require.ErrorIs(t, storage.Save(loaded), ErrAccountChangeUnproven, "acct-c was not permitted")
	claude.Account, codex.Account = "acct-d", "acct-b"
	require.ErrorIs(t, storage.Save(loaded), ErrAccountChangeUnproven, "the Codex change was not permitted")
	require.True(t, accountChangePermitted(claude, "acct-d"), "a refused save keeps the permission")
	require.Equal(t, "acct-b", account("sess-1"))
	ForgetAccountChangePermission(claude)
	require.False(t, accountChangePermitted(claude, "acct-d"))

	// Only a record-only proof is accepted.
	for _, proof := range []AccountChangeProof{{}, proofInstalled, proofFresh, proofRecordRepairVerified, proofRollback, proofAck, proofIDRepair} {
		require.ErrorIs(t, AllowAccountChangeOnNextSave(claude, "acct-d", proof), ErrAccountChangeUnproven, "proof %q", proof)
	}
	require.Error(t, AllowAccountChangeOnNextSave(nil, "acct-d", ProofSameConfigDir))
}

// The scoped record-only commit: the account and, when given, the transcript
// path move in one compare-and-swap bound to the identity the caller read.
func TestCommitRecordOnlyAccountChange_MovesOnlyTheRecord(t *testing.T) {
	withTempHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	storage := newTestStorage(t)
	const sid = "11111111-2222-3333-4444-555555555555"
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	recorded := filepath.Join(root, "acct-a", "projects", "p", sid+".jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(recorded), 0o700))
	require.NoError(t, os.WriteFile(recorded, []byte("{}\n"), 0o600))
	inst := &Instance{ID: "sess-1", Title: "sess-1", ProjectPath: t.TempDir(), GroupPath: "test", Tool: "claude", Command: "claude",
		Account: "acct-a", ClaudeSessionID: sid, Status: StatusStopped, CreatedAt: time.Now()}
	require.NoError(t, storage.Save([]*Instance{inst}))
	// A full save never writes the transcript path; the hook's writer does.
	hook, err := storage.RecordClaudeTranscriptLocation(inst.ID, sid, recorded, "")
	require.NoError(t, err)
	require.True(t, hook.Recorded)

	_, err = storage.CommitRecordOnlyAccountChange(inst, "acct-b", proofInstalled, "")
	require.ErrorIs(t, err, ErrAccountChangeUnproven, "only a record-only proof is accepted")
	require.Equal(t, "acct-a", inst.Account)
	require.Equal(t, "acct-a", recordOnlyStoredRow(t, storage, inst.ID).Account)

	result, err := storage.CommitRecordOnlyAccountChange(inst, "acct-b", ProofSameConfigDir, "")
	require.NoError(t, err)
	require.True(t, result.RecordOnly)
	require.True(t, result.AccountCommitted)
	require.False(t, result.TranscriptInstalled)
	require.Equal(t, "acct-b", inst.Account)
	stored := recordOnlyStoredRow(t, storage, inst.ID)
	require.Equal(t, "acct-b", stored.Account)
	require.Equal(t, recorded, stored.ClaudeTranscriptPath, "an empty path leaves the recorded one")

	moved := "/acct-c/projects/p/" + sid + ".jsonl"
	_, err = storage.CommitRecordOnlyAccountChange(inst, "acct-c", ProofVerifiedSuperset, "")
	require.ErrorIs(t, err, ErrAccountChangeUnproven, "a verified superset names the copy it verified")
	require.Equal(t, "acct-b", recordOnlyStoredRow(t, storage, inst.ID).Account)
	_, err = storage.CommitRecordOnlyAccountChange(inst, "acct-c", ProofVerifiedSuperset, moved)
	require.NoError(t, err)
	stored = recordOnlyStoredRow(t, storage, inst.ID)
	require.Equal(t, "acct-c", stored.Account)
	require.Equal(t, moved, stored.ClaudeTranscriptPath, "the path moves in the same commit")
	require.Equal(t, moved, inst.ClaudeTranscriptPath)
	require.NoError(t, storage.Save([]*Instance{inst}), "a full save afterwards changes no account")

	other := recordOnlyStoredRow(t, storage, inst.ID)
	_, err = storage.CommitRecordOnlyAccountChange(other, "acct-d", ProofBlankRecord, "")
	require.NoError(t, err)
	_, err = storage.CommitRecordOnlyAccountChange(inst, "acct-e", ProofSameConfigDir, "")
	require.ErrorContains(t, err, "identity conflict", "another writer moved the record since")
	require.Equal(t, "acct-d", recordOnlyStoredRow(t, storage, inst.ID).Account)

	shell := &Instance{ID: "sess-2", Title: "sess-2", ProjectPath: t.TempDir(), GroupPath: "test", Tool: "shell", Command: "sh", Account: "acct-a", Status: StatusStopped, CreatedAt: time.Now()}
	require.NoError(t, storage.Save([]*Instance{shell}))
	_, err = storage.CommitRecordOnlyAccountChange(shell, "acct-b", ProofSameConfigDir, "")
	require.ErrorContains(t, err, "names no conversation")
}

// `session set … account` moves only a stopped session's conversation:
// RequireStopped refuses a running one before anything is read or saved.
func TestSwitchRequireStopped_RefusesARunningSessionBeforeAnything(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		f.running = true
		work := f.transcript(t, "work", f.project)
		personal := filepath.Join(f.home, ".claude-personal", "projects", ConvertToClaudeDirName(f.project), leftoverSID+".jsonl")
		storage := newTestStorage(t)
		inst := f.claude("set-running", "work")
		require.NoError(t, storage.Save([]*Instance{inst}))
		source := mustReadSwitchFixture(t, work)

		result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), NoStart: true,
			Storage: storage, Trigger: "session-set", RequireStopped: true})
		require.ErrorIs(t, err, ErrSwitchSourceRunning)
		require.Nil(t, result)
		require.ErrorContains(t, err, "agent-deck session switch-account set-running personal")
		require.Zero(t, f.stops)
		require.Equal(t, "work", inst.Account)
		require.Equal(t, "work", recordOnlyStoredRow(t, storage, inst.ID).Account)
		require.NoFileExists(t, personal)
		require.Empty(t, switchJournalsOf(t, inst.ID), "no journal is saved")
		require.Equal(t, string(source), string(mustReadSwitchFixture(t, work)))
		rows := readSwitchAttempts(t, f.home)
		require.Len(t, rows, 1)
		require.Equal(t, SwitchAttemptID(err), rows[0].ID)
		require.Equal(t, "failed", rows[0].Outcome)
		require.Equal(t, "session-set", rows[0].Trigger)
		require.Equal(t, "preflight", rows[0].Step)
		require.False(t, rows[0].AccountCommitted)
	})

	t.Run("the check waits for the switch lock", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		f.running = true
		f.transcript(t, "work", f.project)
		inst := f.claude("set-locked", "work")
		lock, err := AcquireSwitchSourceLock(inst.ID)
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() {
			_, callErr := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), NoStart: true,
				Trigger: "session-set", RequireStopped: true})
			done <- callErr
		}()
		select {
		case <-done:
			lock.Release()
			t.Fatal("the running check did not wait for the switch lock")
		case <-time.After(50 * time.Millisecond):
		}
		lock.Release()
		select {
		case err = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the queued request did not finish")
		}
		require.ErrorIs(t, err, ErrSwitchSourceRunning)
		require.Zero(t, f.stops)
		_, err = AcquireSwitchSourceLock("../not-a-session")
		require.Error(t, err)
	})

	t.Run("stopped", func(t *testing.T) {
		f := newSwitchLeftoverFixture(t)
		work := f.transcript(t, "work", f.project)
		storage := newTestStorage(t)
		inst := f.claude("set-stopped", "work")
		require.NoError(t, storage.Save([]*Instance{inst}))

		result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), NoStart: true,
			Storage: storage, Trigger: "session-set", RequireStopped: true})
		require.NoError(t, err)
		require.True(t, result.TranscriptInstalled)
		require.Equal(t, string(mustReadSwitchFixture(t, work)), string(mustReadSwitchFixture(t, result.DestinationPath)))
		require.Equal(t, "personal", recordOnlyStoredRow(t, storage, inst.ID).Account)
		require.Zero(t, f.stops)
	})
}
