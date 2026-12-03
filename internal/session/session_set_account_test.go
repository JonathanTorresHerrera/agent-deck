package session

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// WO-DECK-RESUME-STALE-01, item 5: `session set <id> account <name>` for a
// Claude session. The record moves alone only when that provably loses
// nothing; otherwise the real switch moves a stopped session's conversation
// and refuses a running one. A refusal changes nothing, and storage never
// names an account whose copy lacks what the session wrote.

const (
	setAccountSID = "5e7ac0de-1111-4222-8333-944455556666"
	// The deck runs in WSL and Claude as claude.exe, which keys transcripts by
	// the Windows spelling of the working dir.
	setAccountProject = "/mnt/d/src/proj"
)

var (
	setAccountHostKey   = ConvertToClaudeDirName(`D:\src\proj`)     // D--src-proj
	setAccountDistroKey = ConvertToClaudeDirName(setAccountProject) // -mnt-d-src-proj
)

// setAccountFixture is three Claude accounts in a temp HOME, with the tmux
// lifecycle and the pane's config dir replaced by fields.
type setAccountFixture struct {
	home    string
	cfg     *UserConfig
	dirs    map[string]string
	storage *Storage
	running bool
	paneDir string // the pane's CLAUDE_CONFIG_DIR; "" when it doesn't say
	stops   int
	starts  int
}

// newSetAccountFixture configures acct-a, acct-b and acct-c, plus extra
// config, in which {home} stands for the temp HOME. No [claude] config_dir is set, so a blank record resolves to a dir
// that is no account's: a new row stays blank when it is saved.
func newSetAccountFixture(t *testing.T, extra string) *setAccountFixture {
	t.Helper()
	home := withTempHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("AGENTDECK_SEAT_USAGE_REFRESH", "off")
	f := &setAccountFixture{home: home, dirs: map[string]string{}}
	var config strings.Builder
	for _, name := range []string{"acct-a", "acct-b", "acct-c"} {
		f.dirs[name] = filepath.Join(home, "accounts", name)
		fmt.Fprintf(&config, "[profiles.%s.claude]\nconfig_dir = %q\n\n", name, f.dirs[name])
	}
	config.WriteString(strings.ReplaceAll(extra, "{home}", home))
	writeConfig(t, home, config.String())
	ClearUserConfigCache()
	cfg, err := LoadUserConfig()
	require.NoError(t, err)
	f.cfg = cfg

	prevHost, prevServer := hostSpellingsEnabled, tmuxServerPID
	prevRunning, prevWait, prevStop, prevStart, prevPane := nativeSwitchRunning, nativeSwitchWaitIdle, nativeSwitchStop, nativeSwitchStart, nativeSwitchPaneConfigDir
	hostSpellingsEnabled = func() bool { return true }
	tmuxServerPID = func(string) string { return "" }
	nativeSwitchRunning = func(*Instance) bool { return f.running }
	nativeSwitchWaitIdle = func(*Instance) error { return nil }
	nativeSwitchStop = func(*Instance) error { f.stops++; return nil }
	nativeSwitchStart = func(*Instance) error { f.starts++; return nil }
	nativeSwitchPaneConfigDir = func(*Instance) (string, bool) { return f.paneDir, f.paneDir != "" }
	t.Cleanup(func() {
		hostSpellingsEnabled, tmuxServerPID = prevHost, prevServer
		nativeSwitchRunning, nativeSwitchWaitIdle, nativeSwitchStop, nativeSwitchStart, nativeSwitchPaneConfigDir = prevRunning, prevWait, prevStop, prevStart, prevPane
	})
	f.storage = newTestStorage(t)
	return f
}

// --archive-destination has nothing to refuse when the target's Codex home holds
// no rollout of the conversation: the switch installs it there. A rollout the
// target does hold is the install's to judge, and it archives none
// (TestHarnessSwitchFailure_ArchiveOnlyIfHeld).
func TestSessionSetAccount_CodexArchiveDestinationWithoutTargetRollout(t *testing.T) {
	f := newSetAccountFixture(t, `[profiles.cx-a.codex]
config_dir = "{home}/codex-a"

[profiles.cx-b.codex]
config_dir = "{home}/codex-b"
`)
	noPaneProcess(t)
	now := time.Now()
	cwd := t.TempDir()
	const sid = "01a14c0c-85c6-7310-b63a-3e450ab5c59a"
	source := switchRotationRollout(t, filepath.Join(f.home, "codex-a"), sid, cwd, now.Add(-time.Minute))
	inst := &Instance{ID: "codex-move", Title: "codex-move", ProjectPath: cwd, GroupPath: "test", Tool: "codex", Command: "codex",
		Account: "cx-a", CodexSessionID: sid, Status: StatusStopped, CreatedAt: now, LastStartedAt: now.Add(-time.Hour)}
	require.NoError(t, f.storage.Save([]*Instance{inst}))

	result, err := SetAccount(f.cfg, inst, "cx-b", SetAccountOptions{Storage: f.storage, ArchiveDestination: true})
	require.NoError(t, err)
	require.True(t, result.AccountCommitted)
	require.False(t, result.RecordOnly)
	require.Equal(t, "cx-b", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
	rel, err := filepath.Rel(filepath.Join(f.home, "codex-a"), source)
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(f.home, "codex-b", rel))
	require.NoError(t, err, "the rollout is installed in the target's home")
	require.Zero(t, f.stops, "session set never stops a session")
	require.Zero(t, f.starts, "session set never starts a session")
}

// A same-account request is a no-op only while storage still holds that
// account: another process may have moved the record since this copy of the
// session was loaded.
func TestSessionSetAccount_NoOpChecksTheStoredRecord(t *testing.T) {
	f := newSetAccountFixture(t, `[profiles.acct-alias.claude]
config_dir = "{home}/accounts/acct-a"
`)
	f.write(t, "acct-a", setAccountTurn("first", "03:00:00"))
	stale := f.session(t, "noop-stale", "acct-a", "")
	current := loadStoredCopy(t, f.storage, stale.ID)
	moved, err := SetAccount(f.cfg, current, "acct-alias", SetAccountOptions{Storage: f.storage})
	require.NoError(t, err)
	require.Equal(t, "same_config_dir", moved.Proof)
	require.Equal(t, "acct-alias", recordOnlyStoredRow(t, f.storage, current.ID).Account)

	_, err = SetAccount(f.cfg, stale, "acct-a", SetAccountOptions{Storage: f.storage})
	require.ErrorIs(t, err, ErrStaleSessionRecord, "storage holds acct-alias now")
	require.Equal(t, "acct-alias", recordOnlyStoredRow(t, f.storage, current.ID).Account)

	result, err := SetAccount(f.cfg, current, "acct-alias", SetAccountOptions{Storage: f.storage})
	require.NoError(t, err)
	require.True(t, result.NoOp)
	require.Empty(t, result.AttemptID, "a no-op writes no receipt")
}

// A switch that fails after installing the conversation leaves that copy in
// the target account and the record on the old one. The error's progress
// says so, and the same request run again records the move without copying.
func TestSessionSetAccount_FailureAfterInstallKeepsTheCopy(t *testing.T) {
	f := newSetAccountFixture(t, "")
	first, second := setAccountTurn("first", "03:00:00"), setAccountTurn("second", "03:01:00")
	f.write(t, "acct-a", first, second)
	f.write(t, "acct-b", first)
	inst := f.session(t, "fail-after-install", "acct-a", "")

	original := harnessSwitchJournalWrite
	t.Cleanup(func() { harnessSwitchJournalWrite = original })
	harnessSwitchJournalWrite = func(path string, j *switchJournal) error {
		if j.State == switchCommitted {
			return fmt.Errorf("the committed journal write fails in this test")
		}
		return original(path, j)
	}
	_, err := SetAccount(f.cfg, inst, "acct-b", SetAccountOptions{Storage: f.storage})
	require.Error(t, err)
	progress := HarnessSwitchProgressFor(nil, err)
	require.NotNil(t, progress)
	require.True(t, progress.TranscriptInstalled, "the copy was installed before the failure")
	require.False(t, progress.AccountCommitted)
	require.Equal(t, "acct-a", inst.Account)
	require.Equal(t, "acct-a", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
	installed, err := os.ReadFile(f.copyIn("acct-b"))
	require.NoError(t, err)
	require.Equal(t, first+second, string(installed), "the target keeps the installed copy")

	harnessSwitchJournalWrite = original
	result, err := SetAccount(f.cfg, inst, "acct-b", SetAccountOptions{Storage: f.storage})
	require.NoError(t, err)
	require.True(t, result.RecordOnly, "nothing is copied again")
	require.Equal(t, "verified_superset", result.Proof)
	require.Equal(t, "acct-b", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
}

// loadStoredCopy loads a second in-memory copy of a stored session, the way
// another process (the TUI, the web server) holds one. Saving a second new
// Instance under the same id instead is refused as a conflicting insert.
func loadStoredCopy(t *testing.T, storage *Storage, id string) *Instance {
	t.Helper()
	loaded, err := storage.Load()
	require.NoError(t, err)
	for _, inst := range loaded {
		if inst.ID == id {
			return inst
		}
	}
	t.Fatalf("session %s is not in storage", id)
	return nil
}

// session saves and returns a stopped Claude session on account ("" blank).
// A hookPath, when given, is recorded the way Claude's hook records it.
func (f *setAccountFixture) session(t *testing.T, id, account, hookPath string) *Instance {
	t.Helper()
	inst := &Instance{ID: id, Title: id, ProjectPath: setAccountProject, GroupPath: "test", Tool: "claude", Command: "claude",
		Account: account, ClaudeSessionID: setAccountSID, Status: StatusStopped, CreatedAt: time.Now()}
	require.NoError(t, f.storage.Save([]*Instance{inst}))
	require.Equal(t, account, recordOnlyStoredRow(t, f.storage, id).Account, "the fixture row keeps its account")
	if hookPath != "" {
		// A full save never writes the transcript path; the hook's writer does,
		// and only for a path without symlinks (a macOS temp dir has one).
		recorded, err := filepath.EvalSymlinks(hookPath)
		require.NoError(t, err)
		hook, err := f.storage.RecordClaudeTranscriptLocation(id, setAccountSID, recorded, "")
		require.NoError(t, err)
		require.True(t, hook.Recorded, "the hook records %s", recorded)
		inst.ClaudeTranscriptPath = recorded
		require.Equal(t, recorded, recordOnlyStoredRow(t, f.storage, id).ClaudeTranscriptPath, "the fixture row keeps the hook's path")
	}
	return inst
}

// copyIn is account's copy of the conversation, under the key claude.exe uses.
func (f *setAccountFixture) copyIn(account string) string {
	return filepath.Join(f.dirs[account], "projects", setAccountHostKey, setAccountSID+".jsonl")
}

// write gives account a copy of the conversation made of turns.
func (f *setAccountFixture) write(t *testing.T, account string, turns ...string) string {
	t.Helper()
	path := f.copyIn(account)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(turns, "")), 0o600))
	return path
}

// conversations maps every conversation file under the accounts, reached
// through real dirs, to its bytes.
func (f *setAccountFixture) conversations(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(filepath.Join(f.home, "accounts"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() && strings.HasSuffix(path, ".jsonl") {
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			files[path] = string(data)
		}
		return nil
	})
	require.NoError(t, err)
	return files
}

// setAccountTurn is one line of the conversation, stamped at 2026-12-01Tclock.
func setAccountTurn(text, clock string) string {
	return `{"sessionId":"` + setAccountSID + `","type":"user","timestamp":"2026-12-01T` + clock + `.000Z","message":"` + text + `"}` + "\n"
}

// setAccountUUIDTurn is a conversation record with a top-level uuid, stamped
// at 2026-12-01Tclock: the turns superset selection decides by.
func setAccountUUIDTurn(uuid, clock string) string {
	return `{"sessionId":"` + setAccountSID + `","type":"user","uuid":"` + uuid + `","timestamp":"2026-12-01T` + clock + `.000Z","message":"turn ` + uuid + `"}` + "\n"
}

// setAccountSuppressed is a record of a type an import drops, so a copy made
// that way differs in bytes from its source.
func setAccountSuppressed(uuid string) string {
	return `{"sessionId":"` + setAccountSID + `","type":"history-suppression","uuid":"` + uuid + `"}` + "\n"
}

// setAccountReceipts reads the switch receipts, none when there is no file.
func setAccountReceipts(t *testing.T, home string) []SwitchAttempt {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".agent-deck", "switch-attempts.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	var out []SwitchAttempt
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var a SwitchAttempt
		require.NoError(t, json.Unmarshal([]byte(line), &a))
		out = append(out, a)
	}
	return out
}

func requireNoPath(t *testing.T, path string) {
	t.Helper()
	_, err := os.Lstat(path)
	require.True(t, os.IsNotExist(err), "%s must not exist (Lstat: %v)", path, err)
}

// C1: a running session is refused before anything is stopped, copied or
// saved, with one failed receipt that names `session set`.
func TestSessionSetAccount_RefusesARunningSession(t *testing.T) {
	f := newSetAccountFixture(t, "")
	f.running = true
	source := f.write(t, "acct-a", setAccountTurn("first", "03:00:00"))
	inst := f.session(t, "set-running", "acct-a", "")
	before := f.conversations(t)

	result, err := SetAccount(f.cfg, inst, "acct-b", SetAccountOptions{Storage: f.storage})

	require.ErrorIs(t, err, ErrSwitchSourceRunning)
	require.Nil(t, result)
	require.ErrorContains(t, err, "agent-deck session switch-account set-running acct-b")
	require.Zero(t, f.stops)
	require.Zero(t, f.starts)
	require.Equal(t, "acct-a", inst.Account)
	require.Equal(t, "acct-a", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
	require.Equal(t, before, f.conversations(t))
	require.FileExists(t, source)
	requireNoPath(t, f.copyIn("acct-b"))
	require.Empty(t, switchJournalsOf(t, inst.ID))
	rows := setAccountReceipts(t, f.home)
	require.Len(t, rows, 1)
	require.Equal(t, "failed", rows[0].Outcome)
	require.Equal(t, SessionSetAccountTrigger, rows[0].Trigger)
	require.Equal(t, "preflight", rows[0].Step)
	require.Equal(t, "acct-a", rows[0].From)
	require.Equal(t, "acct-b", rows[0].To)
	require.False(t, rows[0].AccountCommitted)
	require.Equal(t, rows[0].ID, SwitchAttemptID(err))
}

// C1, the lock: the decision runs under the switch source lock, so a request
// waits while another switch, start or restart holds the session.
func TestSessionSetAccount_WaitsForTheSwitchLock(t *testing.T) {
	f := newSetAccountFixture(t, "")
	f.running = true
	f.write(t, "acct-a", setAccountTurn("first", "03:00:00"))
	inst := f.session(t, "set-waits", "acct-a", "")
	// Cleanups run last-in first-out: the call's releases the lock and joins
	// it, then the seam is restored.
	attempted := make(chan struct{})
	var once sync.Once
	prevAcquire := setAccountAcquireSourceLock
	setAccountAcquireSourceLock = func(id string) (*ConfigFileLock, error) {
		once.Do(func() { close(attempted) })
		return prevAcquire(id)
	}
	t.Cleanup(func() { setAccountAcquireSourceLock = prevAcquire })
	release := holdSwitchLock(t, inst.ID)

	call := goSwitchLockCall(t, release, func() error {
		_, err := SetAccount(f.cfg, inst, "acct-b", SetAccountOptions{Storage: f.storage})
		return err
	})
	select {
	case <-attempted:
	case <-time.After(10 * time.Second):
		t.Fatal("SetAccount never asked for the switch lock")
	}
	select {
	case <-call.finished:
		t.Fatalf("SetAccount returned while another holder had the switch lock: %v", call.err)
	case <-time.After(300 * time.Millisecond):
	}
	require.Empty(t, setAccountReceipts(t, f.home), "nothing is decided while the lock is held")
	release()
	require.ErrorIs(t, call.result(t), ErrSwitchSourceRunning)
	require.Equal(t, "acct-a", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
}

// C2: a stopped session's conversation moves into the target's real project
// dir. The -mnt-d- entry beside it is a symlink, and stays one.
func TestSessionSetAccount_MovesAStoppedConversationPastASymlinkedKey(t *testing.T) {
	f := newSetAccountFixture(t, "")
	source := f.write(t, "acct-a", setAccountTurn("first", "03:00:00"), setAccountTurn("second", "03:01:00"))
	for _, account := range []string{"acct-a", "acct-b"} {
		projects := filepath.Join(f.dirs[account], "projects")
		require.NoError(t, os.MkdirAll(filepath.Join(projects, setAccountHostKey), 0o700))
		require.NoError(t, os.Symlink(setAccountHostKey, filepath.Join(projects, setAccountDistroKey)))
	}
	inst := f.session(t, "set-stopped", "acct-a", "")

	result, err := SetAccount(f.cfg, inst, "acct-b", SetAccountOptions{Storage: f.storage})

	require.NoError(t, err)
	dest := f.copyIn("acct-b")
	info, err := os.Lstat(dest)
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular(), "the copy is a regular file in the real dir")
	require.Equal(t, string(mustReadSwitchFixture(t, source)), string(mustReadSwitchFixture(t, dest)))
	link := filepath.Join(f.dirs["acct-b"], "projects", setAccountDistroKey)
	linkInfo, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink, "the -mnt-d- entry is still a symlink")
	target, err := os.Readlink(link)
	require.NoError(t, err)
	require.Equal(t, setAccountHostKey, target)

	require.True(t, result.TranscriptInstalled)
	require.False(t, result.RecordOnly)
	require.True(t, result.AccountCommitted)
	require.Equal(t, dest, result.Destination)
	require.Equal(t, "acct-a", result.OldAccount)
	require.Equal(t, "acct-b", result.NewAccount)
	require.NotEmpty(t, result.OperationID)
	require.Zero(t, f.stops)
	require.Zero(t, f.starts, "session set never starts a session")
	stored := recordOnlyStoredRow(t, f.storage, inst.ID)
	require.Equal(t, "acct-b", stored.Account)
	requireSameRecordedFile(t, dest, stored.ClaudeTranscriptPath)
	rows := setAccountReceipts(t, f.home)
	require.Len(t, rows, 1)
	require.Equal(t, result.AttemptID, rows[0].ID)
	require.Equal(t, SessionSetAccountTrigger, rows[0].Trigger)
	require.True(t, rows[0].TranscriptInstalled)
	require.True(t, rows[0].AccountCommitted)
	require.False(t, rows[0].RecordOnly)
}

// C2, contrast: the target's real-looking key is itself a symlink. The
// install refuses it; nothing is written there and the account stays.
func TestSessionSetAccount_RefusesASymlinkedDestinationDir(t *testing.T) {
	f := newSetAccountFixture(t, "")
	f.write(t, "acct-a", setAccountTurn("first", "03:00:00"))
	elsewhere := filepath.Join(f.dirs["acct-b"], "projects", "elsewhere")
	require.NoError(t, os.MkdirAll(elsewhere, 0o700))
	require.NoError(t, os.Symlink("elsewhere", filepath.Join(f.dirs["acct-b"], "projects", setAccountHostKey)))
	inst := f.session(t, "set-unsafe", "acct-a", "")
	before := f.conversations(t)

	result, err := SetAccount(f.cfg, inst, "acct-b", SetAccountOptions{Storage: f.storage})

	require.Error(t, err)
	require.Nil(t, result)
	require.ErrorContains(t, err, "unsafe destination")
	require.Equal(t, "acct-a", inst.Account)
	require.Equal(t, "acct-a", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
	require.Equal(t, before, f.conversations(t))
	entries, err := os.ReadDir(elsewhere)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing is written through the symlink")
	rows := setAccountReceipts(t, f.home)
	require.Len(t, rows, 1)
	require.Equal(t, "failed", rows[0].Outcome)
	require.False(t, rows[0].AccountCommitted)
}

// C3: the recorded account reaches its transcript only through a symlink
// into another account. That is never a source: refused, nothing installed.
func TestSessionSetAccount_ASourceOnlyBehindASymlinkIsRefused(t *testing.T) {
	f := newSetAccountFixture(t, "")
	f.write(t, "acct-b", setAccountTurn("first", "03:00:00"))
	projects := filepath.Join(f.dirs["acct-a"], "projects")
	require.NoError(t, os.MkdirAll(projects, 0o700))
	require.NoError(t, os.Symlink(filepath.Join(f.dirs["acct-b"], "projects", setAccountHostKey), filepath.Join(projects, setAccountDistroKey)))
	inst := f.session(t, "set-borrowed", "acct-a", "")
	before := f.conversations(t)

	result, err := SetAccount(f.cfg, inst, "acct-c", SetAccountOptions{Storage: f.storage})

	require.ErrorIs(t, err, errUnsafeClaudeSource)
	require.Nil(t, result)
	require.Equal(t, "acct-a", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
	require.Equal(t, before, f.conversations(t))
	requireNoPath(t, f.copyIn("acct-c"))
}

// C3b: each record-only proof, and the cases next to it that must not be
// one.
func TestSessionSetAccount_RecordOnlyOnlyWhenProvablyLossless(t *testing.T) {
	first, second := setAccountTurn("first", "03:00:00"), setAccountTurn("second", "03:01:00")
	type want struct {
		recordOnly     bool
		proof          string
		installed      bool
		archived       bool     // the switch archived the target's old copy
		err            error    // the request fails with this
		errContains    []string // and says this
		errNotContains []string // and never this
		account        string   // the account storage holds afterwards
		recorded       string   // whose copy the stored transcript path names; "-" for none
	}
	for name, tc := range map[string]struct {
		extra   string // more config
		running bool
		pane    string // the account the pane shows it runs on
		archive bool   // --archive-destination
		target  string
		setup   func(t *testing.T, f *setAccountFixture) *Instance
		want    want
	}{
		"a blank record, its transcript only under the named account": {
			target: "acct-a",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				return f.session(t, "blank-own", "", "")
			},
			want: want{recordOnly: true, proof: "blank_record", account: "acct-a", recorded: "acct-a"},
		},
		"a blank record, no transcript anywhere": {
			target: "acct-a",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				return f.session(t, "blank-none", "", "")
			},
			want: want{recordOnly: true, proof: "blank_record", account: "acct-a", recorded: "-"},
		},
		"a blank record, its transcript under two accounts": {
			target: "acct-a",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				f.write(t, "acct-b", first, second)
				return f.session(t, "blank-two", "", "")
			},
			want: want{err: ErrClaudeSourceAccountBlank, account: "",
				errContains: []string{"account acct-a (projects/" + setAccountHostKey + ")", "account acct-b (projects/" + setAccountHostKey + ")", "refusing to record account acct-a"}},
		},
		"a blank record, its transcript only under another account": {
			target: "acct-a",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-b", first)
				return f.session(t, "blank-other", "", "")
			},
			want: want{err: ErrClaudeSourceAccountBlank, account: "",
				errContains: []string{"account acct-b (projects/" + setAccountHostKey + ")", "session set blank-other account acct-b"}},
		},
		"a blank record, its transcript behind another account's symlinked project dir": {
			target: "acct-a",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				real := filepath.Join(f.home, "elsewhere", setAccountHostKey)
				require.NoError(t, os.MkdirAll(real, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(real, setAccountSID+".jsonl"), []byte(first+second), 0o600))
				projects := filepath.Join(f.dirs["acct-b"], "projects")
				require.NoError(t, os.MkdirAll(projects, 0o700))
				require.NoError(t, os.Symlink(real, filepath.Join(projects, setAccountHostKey)))
				return f.session(t, "blank-linked", "", "")
			},
			want: want{account: "", errContains: []string{"symlinked project dir", "can't be ruled out"}},
		},
		"a blank record, another account's projects are the target's through a symlink": {
			target: "acct-a",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				require.NoError(t, os.MkdirAll(f.dirs["acct-b"], 0o700))
				require.NoError(t, os.Symlink(filepath.Join(f.dirs["acct-a"], "projects"), filepath.Join(f.dirs["acct-b"], "projects")))
				return f.session(t, "blank-alias", "", "")
			},
			want: want{recordOnly: true, proof: "blank_record", account: "acct-a", recorded: "acct-a"},
		},
		"a blank record whose hook names a file outside the named account": {
			target: "acct-a",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				hook := filepath.Join(f.home, "other-home", "projects", setAccountHostKey, setAccountSID+".jsonl")
				require.NoError(t, os.MkdirAll(filepath.Dir(hook), 0o700))
				require.NoError(t, os.WriteFile(hook, []byte(first+second), 0o600))
				return f.session(t, "blank-hook", "", hook)
			},
			want: want{err: ErrRecordAccountMismatch, account: "", errContains: []string{"other-home"}},
		},
		"a blank record whose pane runs on another account": {
			target: "acct-a", running: true, pane: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				return f.session(t, "blank-pane", "", "")
			},
			want: want{account: "", errContains: []string{"runs on config dir"}},
		},
		"a blank record whose running pane does not say where it runs": {
			target: "acct-a", running: true,
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				return f.session(t, "blank-silent-pane", "", "")
			},
			want: want{err: ErrSwitchSourceRunning, account: "", errContains: []string{"does not show which config dir"}},
		},
		"two accounts with one config dir, while the session runs": {
			extra: "[profiles.acct-alias.claude]\nconfig_dir = \"{home}/accounts/acct-a\"\n", target: "acct-alias", running: true,
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				return f.session(t, "same-dir", "acct-a", "")
			},
			want: want{recordOnly: true, proof: "same_config_dir", account: "acct-alias", recorded: "-"},
		},
		"the target holds the same bytes": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first, second)
				f.write(t, "acct-b", first, second)
				return f.session(t, "superset-equal", "acct-a", "")
			},
			want: want{recordOnly: true, proof: "verified_superset", account: "acct-b", recorded: "acct-b"},
		},
		"the target holds more": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				f.write(t, "acct-b", first, second)
				return f.session(t, "superset-more", "acct-a", "")
			},
			want: want{recordOnly: true, proof: "verified_superset", account: "acct-b", recorded: "acct-b"},
		},
		"the target holds more, and the running pane runs on it": {
			target: "acct-b", running: true, pane: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				f.write(t, "acct-b", first, second)
				return f.session(t, "superset-running", "acct-a", "")
			},
			want: want{recordOnly: true, proof: "verified_superset", account: "acct-b", recorded: "acct-b"},
		},
		"the target holds more, but the running pane does not say where it runs": {
			target: "acct-b", running: true,
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				f.write(t, "acct-b", first, second)
				return f.session(t, "superset-unproven", "acct-a", "")
			},
			want: want{err: ErrSwitchSourceRunning, account: "acct-a",
				errContains: []string{"record-only was not possible", "does not show which config dir"}},
		},
		"the record's account has no copy, and the hook names the target's": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				hook := f.write(t, "acct-b", first, second)
				return f.session(t, "hook-target", "acct-a", hook)
			},
			want: want{recordOnly: true, proof: "verified_superset", account: "acct-b", recorded: "acct-b"},
		},
		"the record names a stale copy, and the hook names the target's newer one": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				hook := f.write(t, "acct-b", first, second)
				return f.session(t, "hook-stale", "acct-a", hook)
			},
			want: want{recordOnly: true, proof: "verified_superset", account: "acct-b", recorded: "acct-b"},
		},
		"the hook names a third account": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first)
				f.write(t, "acct-b", first, second)
				hook := f.write(t, "acct-c", first, second, setAccountTurn("third", "03:02:00"))
				return f.session(t, "hook-third", "acct-a", hook)
			},
			want: want{err: ErrRecordAccountMismatch, account: "acct-a",
				errContains: []string{"record-only was not possible", "under account acct-c"}},
		},
		"the target is behind": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first, second)
				f.write(t, "acct-b", first)
				return f.session(t, "target-behind", "acct-a", "")
			},
			want: want{installed: true, proof: "installed", account: "acct-b", recorded: "acct-b"},
		},
		"the target diverged": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first, setAccountTurn("only here", "03:05:00"))
				f.write(t, "acct-b", first, setAccountTurn("only there", "03:10:00"))
				return f.session(t, "target-diverged", "acct-a", "")
			},
			want: want{err: ErrSwitchDestinationDivergent, account: "acct-a", errContains: []string{"do not archive it"}, errNotContains: []string{"re-run with --archive-destination"}},
		},
		"the target diverged, with --archive-destination": {
			target: "acct-b", archive: true,
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", first, setAccountTurn("only here", "03:05:00"))
				f.write(t, "acct-b", first, setAccountTurn("only there", "03:10:00"))
				return f.session(t, "target-diverged-archive", "acct-a", "")
			},
			want: want{err: ErrSwitchDestinationDivergent, account: "acct-a", errContains: []string{"refusing --archive-destination", "may hold turns the recorded copy lacks", "start it once"}},
		},
		"the target holds the record's last message, in other bytes": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", setAccountUUIDTurn("u1", "03:00:00"), setAccountSuppressed("s-1"), setAccountUUIDTurn("u2", "03:01:00"))
				f.write(t, "acct-b", setAccountUUIDTurn("u1", "03:00:00"), setAccountUUIDTurn("u2", "03:01:00"), setAccountUUIDTurn("u3", "03:02:00"))
				return f.session(t, "superset-by-uuid", "acct-a", "")
			},
			want: want{recordOnly: true, proof: "verified_superset", account: "acct-b", recorded: "acct-b"},
		},
		"the target lacks the record's last message, and its copy is stamped later": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", setAccountUUIDTurn("u1", "03:00:00"), setAccountUUIDTurn("u2", "03:01:00"), setAccountUUIDTurn("u3", "03:02:00"))
				f.write(t, "acct-b", setAccountUUIDTurn("u1", "03:00:00"), setAccountUUIDTurn("u2", "03:30:00"))
				return f.session(t, "held-by-record", "acct-a", "")
			},
			want: want{err: ErrSwitchDestinationDivergent, account: "acct-a", errContains: []string{"re-run with --archive-destination"}},
		},
		"the target lacks the record's last message, with --archive-destination": {
			target: "acct-b", archive: true,
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", setAccountUUIDTurn("u1", "03:00:00"), setAccountUUIDTurn("u2", "03:01:00"), setAccountUUIDTurn("u3", "03:02:00"))
				f.write(t, "acct-b", setAccountUUIDTurn("u1", "03:00:00"), setAccountUUIDTurn("u2", "03:30:00"))
				return f.session(t, "held-by-record-archive", "acct-a", "")
			},
			want: want{installed: true, archived: true, proof: "installed", account: "acct-b", recorded: "acct-b"},
		},
		"the hook names the target's newer copy under another project key": {
			target: "acct-b",
			setup: func(t *testing.T, f *setAccountFixture) *Instance {
				f.write(t, "acct-a", setAccountUUIDTurn("u1", "03:00:00"))
				hook := filepath.Join(f.dirs["acct-b"], "projects", setAccountHostKey+"-worktree", setAccountSID+".jsonl")
				require.NoError(t, os.MkdirAll(filepath.Dir(hook), 0o700))
				require.NoError(t, os.WriteFile(hook, []byte(setAccountUUIDTurn("u1", "03:00:00")+setAccountUUIDTurn("u2", "03:01:00")), 0o600))
				return f.session(t, "hook-other-key", "acct-a", hook)
			},
			want: want{err: ErrRecordAccountMismatch, account: "acct-a",
				errContains:    []string{"under account acct-b", "start it once"},
				errNotContains: []string{"session set"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSetAccountFixture(t, tc.extra)
			inst := tc.setup(t, f)
			f.running = tc.running
			if tc.pane != "" {
				f.paneDir = f.dirs[tc.pane]
			}
			oldAccount, oldPath := inst.Account, inst.ClaudeTranscriptPath
			before := f.conversations(t)

			result, err := SetAccount(f.cfg, inst, tc.target, SetAccountOptions{Storage: f.storage, ArchiveDestination: tc.archive})

			stored := recordOnlyStoredRow(t, f.storage, inst.ID)
			after := f.conversations(t)
			rows := setAccountReceipts(t, f.home)
			require.Len(t, rows, 1, "one request, one receipt")
			receipt := rows[0]
			require.Equal(t, SessionSetAccountTrigger, receipt.Trigger)
			require.Equal(t, inst.ID, receipt.SessionID)
			require.Equal(t, oldAccount, receipt.From)
			require.Equal(t, tc.target, receipt.To)
			require.Equal(t, tc.want.account, stored.Account)
			require.Equal(t, tc.want.account, inst.Account, "memory and storage agree")
			require.Zero(t, f.stops, "session set never stops a session")
			require.Zero(t, f.starts, "session set never starts a session")

			switch {
			case tc.want.err != nil || len(tc.want.errContains) > 0:
				require.Error(t, err)
				require.Nil(t, result)
				if tc.want.err != nil {
					require.ErrorIs(t, err, tc.want.err)
				}
				for _, s := range tc.want.errContains {
					require.ErrorContains(t, err, s)
				}
				for _, s := range tc.want.errNotContains {
					require.NotContains(t, err.Error(), s)
				}
				require.Equal(t, before, after, "a refusal changes no conversation")
				require.Equal(t, oldPath, stored.ClaudeTranscriptPath)
				require.Equal(t, "failed", receipt.Outcome)
				require.False(t, receipt.AccountCommitted)
				require.Equal(t, receipt.ID, SwitchAttemptID(err))
			case tc.want.recordOnly:
				require.NoError(t, err)
				require.True(t, result.RecordOnly)
				require.True(t, result.AccountCommitted)
				require.False(t, result.TranscriptInstalled)
				require.Equal(t, tc.want.proof, result.Proof)
				require.Equal(t, before, after, "a record-only change copies nothing")
				require.Equal(t, "success", receipt.Outcome)
				require.Equal(t, "record_repair", receipt.Step)
				require.True(t, receipt.RecordOnly)
				require.True(t, receipt.AccountCommitted)
				require.False(t, receipt.TranscriptInstalled)
				require.Equal(t, tc.want.proof, receipt.Reason)
				require.Equal(t, result.AttemptID, receipt.ID)
			default:
				require.NoError(t, err)
				require.False(t, result.RecordOnly)
				require.True(t, result.TranscriptInstalled)
				require.True(t, result.AccountCommitted)
				require.Equal(t, tc.want.proof, result.Proof)
				dest := f.copyIn(tc.target)
				require.Equal(t, dest, result.Destination)
				require.Equal(t, before[f.copyIn(oldAccount)], after[dest], "the target holds the source's conversation")
				if tc.want.archived {
					require.NotEmpty(t, result.DestinationArchived)
					require.Equal(t, before[dest], string(mustReadSwitchFixture(t, result.DestinationArchived)), "the target's old copy is archived, not lost")
				}
				for path, data := range before {
					if path != dest {
						require.Equal(t, data, after[path], "only the destination changes: %s", path)
					}
				}
				require.True(t, receipt.TranscriptInstalled)
				require.True(t, receipt.AccountCommitted)
				require.False(t, receipt.RecordOnly)
			}
			switch tc.want.recorded {
			case "":
			case "-":
				require.Equal(t, oldPath, stored.ClaudeTranscriptPath, "the recorded transcript path is kept")
			default:
				requireSameRecordedFile(t, f.copyIn(tc.want.recorded), stored.ClaudeTranscriptPath)
			}
		})
	}
}

// The account the session already has: nothing runs, nothing is written.
func TestSessionSetAccount_TheSameAccountIsANoOp(t *testing.T) {
	f := newSetAccountFixture(t, "")
	f.running = true
	f.write(t, "acct-a", setAccountTurn("first", "03:00:00"))
	inst := f.session(t, "set-same", "acct-a", "")

	result, err := SetAccount(f.cfg, inst, " acct-a ", SetAccountOptions{Storage: f.storage})

	require.NoError(t, err)
	require.True(t, result.NoOp)
	require.False(t, result.RecordOnly)
	require.Equal(t, "acct-a", result.NewAccount)
	require.Empty(t, setAccountReceipts(t, f.home))
	require.Equal(t, "acct-a", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
}

// A request for an account that is not configured is refused, with a receipt.
func TestSessionSetAccount_AnUnknownAccountIsRefused(t *testing.T) {
	f := newSetAccountFixture(t, "")
	f.write(t, "acct-a", setAccountTurn("first", "03:00:00"))
	inst := f.session(t, "set-unknown", "acct-a", "")

	result, err := SetAccount(f.cfg, inst, "nobody", SetAccountOptions{Storage: f.storage})

	require.Error(t, err)
	require.Nil(t, result)
	require.ErrorContains(t, err, "unknown-account")
	require.Equal(t, "acct-a", recordOnlyStoredRow(t, f.storage, inst.ID).Account)
	rows := setAccountReceipts(t, f.home)
	require.Len(t, rows, 1)
	require.Equal(t, "failed", rows[0].Outcome)
}

// Only Claude- and Codex-compatible sessions take this path: for any other
// tool the account is a plain field.
func TestSessionSetAccount_OtherToolsAreNotItsBusiness(t *testing.T) {
	f := newSetAccountFixture(t, "")
	for tool, names := range map[string]bool{"claude": true, "codex": true, "gemini": false, "shell": false} {
		require.Equal(t, names, AccountNamesConversation(tool), tool)
	}
	inst := &Instance{ID: "set-gemini", Title: "set-gemini", ProjectPath: setAccountProject, Tool: "gemini", Command: "gemini"}
	result, err := SetAccount(f.cfg, inst, "acct-a", SetAccountOptions{Storage: f.storage})
	require.Error(t, err)
	require.Nil(t, result)
	require.Empty(t, setAccountReceipts(t, f.home))
}
