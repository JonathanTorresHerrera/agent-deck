package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Review finding on WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01: the exact-ID scan can
// find a transcript Claude re-keyed to another dir (a worktree) while the
// record still names the main checkout. A native switch installs the copy
// under THAT dir's key, but the restarted session resumes in
// EffectiveWorkingDir, finds nothing there and starts empty — while the switch
// reports the conversation migrated. Until the record follows the session (its
// next hook event, or an explicit `session set <id> path`), the switch must
// refuse, loudly and before anything is journaled or copied.
func TestSwitchAccountRefusesASourceKeyedOutsideTheResumeDir(t *testing.T) {
	home := withTempAgentDeckHome(t, twoAccountConfig)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	cfg, err := LoadUserConfig()
	require.NoError(t, err)
	project := filepath.Join(home, "project")
	worktree := filepath.Join(home, "project-wt-feature")
	const sid = "21212121-2222-3333-4444-555555555555"
	writeAccountTranscript(t, home, "work", worktree, sid,
		`{"sessionId":"`+sid+`","type":"user","timestamp":"2026-11-28T13:00:00.000Z","message":"worktree context"}`+"\n")

	inst := &Instance{ID: "keyed-elsewhere", Title: "moved", ProjectPath: project, Tool: "claude", Command: "claude",
		Account: "work", ClaudeSessionID: sid, Status: StatusStopped, CreatedAt: time.Now()}
	oldRunning, oldStop, oldStart := nativeSwitchRunning, nativeSwitchStop, nativeSwitchStart
	nativeSwitchRunning = func(*Instance) bool { return false }
	nativeSwitchStop = func(*Instance) error { return nil }
	nativeSwitchStart = func(*Instance) error { return nil }
	t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStop, nativeSwitchStart = oldRunning, oldStop, oldStart })

	result, err := SwitchAccount(cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.Error(t, err)
	require.Nil(t, result, "a refused switch commits nothing")
	require.Contains(t, err.Error(), "keyed to projects/"+ConvertToClaudeDirName(worktree))
	require.Contains(t, err.Error(), "session set "+inst.ID+" path")
	require.Equal(t, "work", inst.Account)
	_, statErr := os.Stat(filepath.Join(home, ".claude-personal", "projects", ConvertToClaudeDirName(worktree), sid+".jsonl"))
	require.True(t, os.IsNotExist(statErr), "nothing may be installed in the target account")

	// Once the record follows the session into the worktree, the same switch
	// migrates the conversation where the restarted session will look.
	inst.ProjectPath = worktree
	result, err = SwitchAccount(cfg, inst, "personal", AccountSwitchOptions{NoRestart: true})
	require.NoError(t, err)
	require.Equal(t, "personal", inst.Account)
	_, statErr = os.Stat(filepath.Join(home, ".claude-personal", "projects", ConvertToClaudeDirName(worktree), sid+".jsonl"))
	require.NoError(t, statErr)
	require.NotNil(t, result)
}
