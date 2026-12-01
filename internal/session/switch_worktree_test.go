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
	}{
		{"an empty transcript", "", false},
		{"no record", message("hello"), false},
		{"in one", message("hello") + inWorktreeRecord + message("bye"), true},
		{"in one, between long lines", long + inWorktreeRecord + long, true},
		{"left it", inWorktreeRecord + inWorktreeRecord + leftWorktree, false},
		{"left one and entered another", inWorktreeRecord + leftWorktree + inWorktreeRecord, true},
		{"with spaces", `{ "type" : "worktree-state" , "worktreeSession" : { "worktreePath" : "/repo/w" } }` + "\n", true},
		{"without the worktree", inWorktreeRecord + `{"type":"worktree-state"}` + "\n", false},
		{"no line break after the last record", leftWorktree + strings.TrimSuffix(inWorktreeRecord, "\n"), true},
		{"a half-written last line", inWorktreeRecord + leftWorktree[:len(leftWorktree)/2], true},
		{"a message that quotes a record", leftWorktree + message(inWorktreeRecord), false},
		{"a record inside another one", leftWorktree + `{"type":"progress","data":` + strings.TrimSpace(inWorktreeRecord) + "}\n", false},
		{"another kind of record", leftWorktree + `{"type":"progress","about":"worktree-state","worktreeSession":{"worktreePath":"/repo/w"}}` + "\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript.jsonl")
			require.NoError(t, os.WriteFile(path, []byte(tt.transcript), 0o600))
			got, err := claudeInWorktree(path)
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
// That protects every switch that stops a Claude session, also to another tool.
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
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "stop-in-worktree")
			tt.change(t, s)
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
