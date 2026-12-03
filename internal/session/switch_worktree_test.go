package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Claude's EnterWorktree tool moves the conversation into a worktree. When that
// session exits, Claude moves it back to the folder it started in. The switch
// looked for it in the worktree, so it had to leave the session stopped. Now a
// switch looks for this before it stops anything, and leaves the session running.

// Claude writes these records again and again. Only the newest one counts.
const (
	inWorktreeRecord = `{"type":"worktree-state","worktreeSession":{"originalCwd":"/repo","worktreePath":"/repo/w","enteredExisting":true},"sessionId":"` + leftoverSID + `"}` + "\n"
	leftWorktree     = `{"type":"worktree-state","worktreeSession":null,"sessionId":"` + leftoverSID + `"}` + "\n"
)

// longWorktreeRecord is a well-formed record, but longer than the 1 MB buffer
// that reads a transcript. Claude never writes one like that. It's a line of
// something else that quotes a record.
var longWorktreeRecord = `{"type":"worktree-state","worktreeSession":{"pad":"` + strings.Repeat("x", 2<<20) + `"}}`

func writeWorktreeTranscript(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func appendWorktreeTranscript(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = file.WriteString(text)
	require.NoError(t, errors.Join(err, file.Close()))
}

func TestClaudeInWorktree_TheNewestRecordCounts(t *testing.T) {
	message := func(text string) string {
		line, err := json.Marshal(map[string]string{"type": "user", "message": text})
		require.NoError(t, err)
		return string(line) + "\n"
	}
	long := message(strings.Repeat("x", 3<<20))
	for _, tt := range []struct {
		name, transcript string
		want             bool
		err              string // part of the error, if it can't tell
	}{
		{"an empty transcript", "", false, ""},
		{"no record", message("hello"), false, ""},
		{"in one", message("hello") + inWorktreeRecord + message("bye"), true, ""},
		{"in one, between long lines", long + inWorktreeRecord + long, true, ""},
		{"left it", inWorktreeRecord + inWorktreeRecord + leftWorktree, false, ""},
		{"left one and entered another", inWorktreeRecord + leftWorktree + inWorktreeRecord, true, ""},
		{"with spaces", `{ "type" : "worktree-state" , "worktreeSession" : { "worktreePath" : "/repo/w" } }` + "\n", true, ""},
		{"without the worktree", inWorktreeRecord + `{"type":"worktree-state"}` + "\n", false, ""},
		{"no line break after the last record", leftWorktree + strings.TrimSuffix(inWorktreeRecord, "\n"), true, ""},
		{"a half-written last line", inWorktreeRecord + leftWorktree[:len(leftWorktree)/2], false, "still being written"},
		{"a half-written enter record after a left one", leftWorktree + inWorktreeRecord[:len(inWorktreeRecord)/2], false, "still being written"},
		{"a half-written line that is no record", leftWorktree + `{"type":"progress","da`, false, ""},
		{"a finished line that doesn't parse is skipped", inWorktreeRecord + `{"type":"worktree-state","worktreeSession":{` + "\n", true, ""},
		{"a record longer than the buffer is no record", leftWorktree + longWorktreeRecord + "\n", false, ""},
		{"a long line whose last part is a record", leftWorktree + strings.Repeat(" ", worktreeLineMax) + inWorktreeRecord, false, ""},
		{"a message that quotes a record", leftWorktree + message(inWorktreeRecord), false, ""},
		{"a record inside another one", leftWorktree + `{"type":"progress","data":` + strings.TrimSpace(inWorktreeRecord) + "}\n", false, ""},
		{"another kind of record", leftWorktree + `{"type":"progress","about":"worktree-state","worktreeSession":{"worktreePath":"/repo/w"}}` + "\n", false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := writeWorktreeTranscript(t, tt.transcript)
			got, err := claudeInWorktree(path)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}

	t.Run("a transcript that can't be read", func(t *testing.T) {
		_, err := claudeInWorktree(filepath.Join(t.TempDir(), "missing.jsonl"))
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = claudeInWorktree(t.TempDir()) // a folder can be opened, but not read
		require.Error(t, err)
	})
}

// It is refused before anything is saved or copied. Otherwise each automatic
// retry would copy the whole conversation again for nothing.
func TestSwitchWorktree_ASessionInAWorktreeIsLeftRunning(t *testing.T) {
	s := stagingSwitches["claude"](t, "in-worktree")
	s.f.running = true
	onSwitchWait(t, func() error { return nil })
	s.write(t, inWorktreeRecord)

	for range 2 {
		require.ErrorContains(t, s.run(), "entered itself")
		requireNothingStaged(t, s.inst.ID)
		require.Empty(t, switchJournalsOf(t, s.inst.ID), "nothing was started, so there is nothing to record")
	}
	require.Zero(t, s.f.stops, "the session must keep running")
	require.Equal(t, "work", s.inst.Account)

	s.write(t, leftWorktree)
	require.NoError(t, s.run())
	require.Equal(t, 1, s.f.stops)
	require.Equal(t, s.target, s.inst.Account)
}

func TestSwitchWorktree_OneThatWasEnteredWhileTheJournalWasSaved(t *testing.T) {
	s := stagingSwitches["claude"](t, "enters-worktree")
	s.f.running = true
	onSwitchWait(t, func() error { return nil })
	onJournalSave(t, switchPrepared, func() error { s.write(t, inWorktreeRecord); return nil })

	require.ErrorContains(t, s.run(), "entered itself")
	require.Zero(t, s.f.stops, "the session must keep running")
	require.Equal(t, "work", s.inst.Account)
	requireNothingStaged(t, s.inst.ID)
	require.Equal(t, switchFailed, loadedSwitchJournal(t, activeSwitchJournal(t, s.inst.ID)).State)
}

// A stopped session has no exit left that could move its conversation. If it
// was killed in a worktree, the conversation is still there.
func TestSwitchWorktree_AStoppedSessionIsSwitched(t *testing.T) {
	for _, tt := range []struct {
		name    string
		running bool
	}{
		{"before the switch", false},
		{"during the wait", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "stopped-in-worktree")
			s.write(t, inWorktreeRecord)
			s.f.running = tt.running
			onSwitchWait(t, func() error { s.f.running = false; return nil })

			require.NoError(t, s.run())
			require.Zero(t, s.f.stops, "it had already stopped")
			require.Equal(t, s.target, s.inst.Account)
		})
	}
}

// stopOnPane runs the real stop on a fake pane. Its agent never exits, so
// nothing is torn down.
func stopOnPane(t *testing.T, inst *Instance, pane *scriptedSwitchPane, tool string) error {
	t.Helper()
	source, alive := switchSource, switchExitAlive
	t.Cleanup(func() { switchSource, switchExitAlive = source, alive })
	switchSource = func(*Instance) (switchWaitPane, string, error) { return pane, tool, nil }
	switchExitAlive = func(int) bool { return true }
	return gracefulSwitchStop(inst)
}

// A session can also enter a worktree later, during the copy or while the stop
// waits for it. So the stop itself looks right before it presses the exit keys.
// That protects every switch that stops a Claude session.
func TestSwitchWorktree_TheStopLooksRightBeforeTheExitKeys(t *testing.T) {
	for _, tt := range []struct {
		name    string
		change  func(*testing.T, stagingSwitch)
		waiting string // what the session adds while the stop waits for it
		refused string
	}{
		{"not in one", func(*testing.T, stagingSwitch) {}, "", ""},
		{"in one", func(t *testing.T, s stagingSwitch) { s.write(t, inWorktreeRecord) }, "", "entered itself"},
		{"left it", func(t *testing.T, s stagingSwitch) { s.write(t, inWorktreeRecord+leftWorktree) }, "", ""},
		{"entered one during the wait", func(*testing.T, stagingSwitch) {}, inWorktreeRecord, "entered itself"},
		{"left it during the wait", func(t *testing.T, s stagingSwitch) { s.write(t, inWorktreeRecord) }, leftWorktree, ""},
		{"no conversation yet", func(_ *testing.T, s stagingSwitch) { s.inst.ClaudeSessionID = "" }, "", ""},
		{"its transcript is gone", func(t *testing.T, s stagingSwitch) { require.NoError(t, os.Remove(s.source)) }, "", "whether Claude is in a worktree"},
		{"half of an enter record", func(*testing.T, stagingSwitch) {}, inWorktreeRecord[:len(inWorktreeRecord)/2], "whether Claude is in a worktree"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "stop-in-worktree")
			tt.change(t, s)
			generation := s.inst.spawnGen.Load()
			pane := &scriptedSwitchPane{frames: []string{claudeSwitchFrame("a draft"), claudeSwitchFrame("")}}
			fastSwitchClock(t)
			sleep := switchExitSleep
			switchExitSleep = func(d time.Duration) {
				if tt.waiting != "" && pane.exitKeys == 0 {
					s.write(t, tt.waiting)
				}
				sleep(d)
			}

			err := stopOnPane(t, s.inst, pane, "claude")
			if tt.refused == "" {
				require.ErrorContains(t, err, "did not exit within")
				require.Equal(t, 1, pane.exitKeys)
				return
			}
			require.ErrorContains(t, err, tt.refused)
			require.Zero(t, pane.exitKeys, "the session must keep running")
			require.Empty(t, pane.typed)
			require.Empty(t, pane.keys)
			var stopErr *switchStopError
			require.True(t, errors.As(err, &stopErr))
			require.False(t, stopErr.ExitSubmitted || stopErr.Terminated)
			// The check comes before the spawn generation is bumped and the MCP
			// children are discovered: those freeze the session's watchers.
			require.Equal(t, generation, s.inst.spawnGen.Load(), "a refusal must not touch the session")
		})
	}
}

// A session whose exit dialog is already open is refused too, and nothing is
// pressed: Enter would confirm the exit.
func TestSwitchWorktree_TheStopLooksWithTheExitDialogOpen(t *testing.T) {
	s := stagingSwitches["claude"](t, "dialog-in-worktree")
	s.write(t, inWorktreeRecord)
	pane := &scriptedSwitchPane{frames: []string{claudeBackgroundExitFrame(1)}}
	fastSwitchClock(t)

	require.ErrorContains(t, stopOnPane(t, s.inst, pane, "claude"), "entered itself")
	require.Zero(t, pane.exitKeys)
	require.Empty(t, pane.keys, "no Enter, or the exit would be confirmed")
	require.Empty(t, pane.typed)
}

// The preflight scan reads the transcript, and remembers where it stopped. The
// stop then reads only what Claude added since. A transcript can be hundreds of
// megabytes, and the stop reads it between its last idle check and the exit keys.

func TestClaudeWorktreeScan_ReadsOnlyWhatWasAdded(t *testing.T) {
	first := leftWorktree + `{"type":"user","message":"hello"}` + "\n"
	path := writeWorktreeTranscript(t, first)
	before, err := scanClaudeWorktree(path, nil)
	require.NoError(t, err)
	require.False(t, before.in)
	require.Equal(t, int64(len(first)), before.offset)
	require.Equal(t, int64(len(first)), before.read)

	again, err := scanClaudeWorktree(path, &before)
	require.NoError(t, err)
	require.False(t, again.in)
	require.Equal(t, int64(len(first)), again.offset)
	require.Zero(t, again.read, "nothing was added")

	appendWorktreeTranscript(t, path, inWorktreeRecord)
	after, err := scanClaudeWorktree(path, &before)
	require.NoError(t, err)
	require.True(t, after.in)
	require.Equal(t, int64(len(first)+len(inWorktreeRecord)), after.offset)
	require.Equal(t, int64(len(inWorktreeRecord)), after.read)
}

func TestClaudeWorktreeScan_CarriesTheStateAtTheOffset(t *testing.T) {
	path := writeWorktreeTranscript(t, inWorktreeRecord)
	before, err := scanClaudeWorktree(path, nil)
	require.NoError(t, err)
	require.True(t, before.in)
	require.True(t, before.atOffset)

	appendWorktreeTranscript(t, path, `{"type":"user","message":"hello"}`+"\n")
	after, err := scanClaudeWorktree(path, &before)
	require.NoError(t, err)
	require.True(t, after.in, "it is still in the worktree it was in at the offset")

	appendWorktreeTranscript(t, path, leftWorktree)
	left, err := scanClaudeWorktree(path, &after)
	require.NoError(t, err)
	require.False(t, left.in)
	require.False(t, left.atOffset)
}

// An unfinished last line is read again next time, whole. The offset stays
// before it, and so does the state that is remembered with it.
func TestClaudeWorktreeScan_TheOffsetStopsBeforeAnUnfinishedLine(t *testing.T) {
	finished := leftWorktree + `{"type":"user","message":"hello"}` + "\n"
	unfinished := strings.TrimSuffix(inWorktreeRecord, "\n")
	path := writeWorktreeTranscript(t, finished+unfinished)
	before, err := scanClaudeWorktree(path, nil)
	require.NoError(t, err)
	require.True(t, before.in, "the line is a whole record, even without its line break")
	require.Equal(t, int64(len(finished)), before.offset)
	require.False(t, before.atOffset)

	appendWorktreeTranscript(t, path, "\n")
	after, err := scanClaudeWorktree(path, &before)
	require.NoError(t, err)
	require.True(t, after.in)
	require.Equal(t, int64(len(finished)+len(inWorktreeRecord)), after.offset)
	require.True(t, after.atOffset)
	require.Equal(t, int64(len(inWorktreeRecord)), after.read)
}

func TestClaudeWorktreeScan_ALongLineIsSkippedAndTheOffsetPassesIt(t *testing.T) {
	finished := leftWorktree + longWorktreeRecord + "\n"
	path := writeWorktreeTranscript(t, finished)
	scan, err := scanClaudeWorktree(path, nil)
	require.NoError(t, err)
	require.False(t, scan.in)
	require.Equal(t, int64(len(finished)), scan.offset)

	// An unfinished long line is no record either, and doesn't move the offset.
	path = writeWorktreeTranscript(t, leftWorktree+longWorktreeRecord)
	scan, err = scanClaudeWorktree(path, nil)
	require.NoError(t, err)
	require.False(t, scan.in)
	require.Equal(t, int64(len(leftWorktree)), scan.offset)
}

// The bytes before the offset are only trusted for the same file. A move into
// another folder keeps the file, and its path can change.
func TestClaudeWorktreeScan_AnotherFileIsReadWhole(t *testing.T) {
	older := writeWorktreeTranscript(t, leftWorktree+strings.Repeat("x", 2000)+"\n")
	prior, err := scanClaudeWorktree(older, nil)
	require.NoError(t, err)

	newer := inWorktreeRecord + strings.Repeat("y", 3000) + "\n"
	path := writeWorktreeTranscript(t, newer)
	scan, err := scanClaudeWorktree(path, &prior)
	require.NoError(t, err)
	require.True(t, scan.in, "the record is before the old offset, in a file that is not the old one")
	require.Equal(t, int64(len(newer)), scan.read)
}

func TestClaudeWorktreeScan_AShorterFileIsReadWhole(t *testing.T) {
	path := writeWorktreeTranscript(t, leftWorktree+strings.Repeat("x", 2000)+"\n")
	prior, err := scanClaudeWorktree(path, nil)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte(inWorktreeRecord), 0o600)) // the same file, cut short
	scan, err := scanClaudeWorktree(path, &prior)
	require.NoError(t, err)
	require.True(t, scan.in, "the old offset is past the end of the file")
	require.Equal(t, int64(len(inWorktreeRecord)), scan.read)
}

// scanEntry stores what a preflight would remember about the session's transcript.
func scanEntry(t *testing.T, s stagingSwitch, offset int64) {
	t.Helper()
	info, err := os.Stat(s.source)
	require.NoError(t, err)
	worktreeScans.Store(s.inst.ID, worktreeScan{info: info, offset: offset, atOffset: false})
	t.Cleanup(func() { worktreeScans.Delete(s.inst.ID) })
}

func TestSwitchWorktree_ThePreflightRemembersAndTheStopTakesIt(t *testing.T) {
	s := stagingSwitches["claude"](t, "remember-scan")
	s.f.running = true
	t.Cleanup(func() { worktreeScans.Delete(s.inst.ID) })

	_, err := provenClaudeSource(s.f.cfg, s.inst)
	require.NoError(t, err)
	entry, ok := worktreeScans.Load(s.inst.ID)
	require.True(t, ok, "the preflight scan is remembered for the stop")
	info, err := os.Stat(s.source)
	require.NoError(t, err)
	remembered := entry.(worktreeScan)
	require.True(t, os.SameFile(remembered.info, info), "it is the file the stop will read")
	require.Equal(t, info.Size(), remembered.offset, "it is where the preflight stopped, so the stop reads only what is added after it")

	fastSwitchClock(t)
	pane := &scriptedSwitchPane{frames: []string{claudeSwitchFrame("a draft"), claudeSwitchFrame("")}}
	require.ErrorContains(t, stopOnPane(t, s.inst, pane, "claude"), "did not exit within")
	_, ok = worktreeScans.Load(s.inst.ID)
	require.False(t, ok, "the stop takes it, so nothing later can use it")
}

func TestSwitchWorktree_TheStopTrustsOnlyTheSameFileUpToTheOffset(t *testing.T) {
	for _, tt := range []struct {
		name    string
		entry   func(*testing.T, stagingSwitch) // what the preflight left
		refused bool
	}{
		{"nothing left", func(*testing.T, stagingSwitch) {}, true},
		{"the same file, with the record before the offset", func(t *testing.T, s stagingSwitch) {
			info, err := os.Stat(s.source)
			require.NoError(t, err)
			scanEntry(t, s, info.Size())
		}, false},
		{"the same file, with the offset before the record", func(t *testing.T, s stagingSwitch) { scanEntry(t, s, 0) }, true},
		{"another file", func(t *testing.T, s stagingSwitch) {
			other, err := os.Stat(writeWorktreeTranscript(t, "x"))
			require.NoError(t, err)
			source, err := os.Stat(s.source)
			require.NoError(t, err)
			// The offset is not past the end of the source, so only the file decides.
			worktreeScans.Store(s.inst.ID, worktreeScan{info: other, offset: source.Size()})
			t.Cleanup(func() { worktreeScans.Delete(s.inst.ID) })
		}, true},
		{"a file that is shorter than the offset", func(t *testing.T, s stagingSwitch) {
			info, err := os.Stat(s.source)
			require.NoError(t, err)
			scanEntry(t, s, info.Size()+1<<20)
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "trust-scan")
			s.write(t, inWorktreeRecord)
			tt.entry(t, s)
			fastSwitchClock(t)
			pane := &scriptedSwitchPane{frames: []string{claudeSwitchFrame("a draft"), claudeSwitchFrame("")}}

			err := stopOnPane(t, s.inst, pane, "claude")
			if tt.refused {
				require.ErrorContains(t, err, "entered itself")
				return
			}
			require.ErrorContains(t, err, "did not exit within")
		})
	}
}

// A failed attempt can leave its entry behind, and the TUI runs switches for
// hours. Each preflight starts clean, so an old entry is never used.
func TestSwitchWorktree_AnEntryFromAnEarlierAttemptIsNeverUsed(t *testing.T) {
	for _, tt := range []struct {
		name    string
		running bool
		refused bool
	}{
		{"a session that isn't running", false, false},
		{"a session in a worktree", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "stale-scan")
			s.write(t, inWorktreeRecord)
			info, err := os.Stat(s.source)
			require.NoError(t, err)
			scanEntry(t, s, info.Size()) // as if the record had already been read, and found harmless
			s.f.running = tt.running

			_, err = provenClaudeSource(s.f.cfg, s.inst)
			if tt.refused {
				require.ErrorContains(t, err, "entered itself")
			} else {
				require.NoError(t, err)
			}
			_, ok := worktreeScans.Load(s.inst.ID)
			require.False(t, ok, "the old entry is gone, and nothing new was stored")
		})
	}
}

// Only Claude moves its conversation like this. A session that now uses another
// tool can still have the ID of an old Claude conversation.
func TestSwitchWorktree_OtherToolsAreNotChecked(t *testing.T) {
	s := stagingSwitches["claude"](t, "codex-after-claude")
	s.write(t, inWorktreeRecord)
	fastSwitchClock(t)
	pane := &scriptedSwitchPane{frames: []string{"› Ask Codex to do anything\n  model footer\n"}}
	// The fake pane doesn't show "/exit" as Codex would, so the stop ends there.
	require.ErrorContains(t, stopOnPane(t, s.inst, pane, "codex"), "send agent exit command")
}
