package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// restartAllAccountHome gives the test its own HOME that configures the
// accounts work and personal, and a stand-in claude that stays up as the only
// claude (in ~/.local/bin, which the spawn adds to PATH). It returns the two
// accounts' config dirs.
func restartAllAccountHome(t *testing.T) (work, personal string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("AGENTDECK_ACCOUNT", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	work, personal = filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	for _, dir := range []string{work, personal, filepath.Join(home, ".agent-deck"), filepath.Join(home, ".local", "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n\n[profiles.personal.claude]\nconfig_dir = %q\n", work, personal)
	if err := os.WriteFile(filepath.Join(home, ".agent-deck", "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	var keep []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || strings.HasPrefix(dir, home) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "claude")); err == nil {
			continue
		}
		keep = append(keep, dir)
	}
	t.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
	if err := os.WriteFile(filepath.Join(home, ".local", "bin", "claude"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return work, personal
}

// restartRowJSON returns a restart --all row as the JSON object a client reads.
func restartRowJSON(t *testing.T, row RestartRow) map[string]any {
	t.Helper()
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

// restart --all restarts a session whose new Claude process runs on another
// account than the one it was launched with and leaves it running, but its row
// fails, with the code and text of a single restart of that session, and so
// does the sweep, as for any failed row. The sweep still boots and judges that
// session like any other, so it still counts toward the in-flight cap and the
// auth breaker.
func TestSessionRestartAllReportsAProcessAccountMismatchAsAFailedRow(t *testing.T) {
	work, personal := restartAllAccountHome(t)
	match := session.NewInstanceWithTool("pm-match", t.TempDir(), "claude")
	mismatch := session.NewInstanceWithTool("pm-mismatch", t.TempDir(), "claude")
	for i, inst := range []*session.Instance{match, mismatch} {
		inst.Account = "work"
		// A Claude session id with no transcript: the spawn does not wait for
		// one to appear.
		inst.ClaudeSessionID = fmt.Sprintf("5b0c3a5e-6f1d-4c2b-9a7e-%012d", i+1)
	}

	// The starts below find both processes on work; restart --all finds the
	// new process of pm-mismatch on personal.
	onWork := session.ProcessAccountVerdict{Known: true, Match: true, PID: 4242,
		ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: work, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"work"}}
	onPersonal := onWork
	onPersonal.Match, onPersonal.EffectiveConfigDir, onPersonal.EffectiveAccounts = false, personal, []string{"personal"}
	var mismatching atomic.Bool
	var probedMu sync.Mutex
	var probed []*session.Instance
	restore := session.SetProcessAccountProbeForTest(func(inst *session.Instance, _ time.Duration) session.ProcessAccountVerdict {
		probedMu.Lock()
		probed = append(probed, inst)
		probedMu.Unlock()
		if mismatching.Load() && inst.ID == mismatch.ID {
			return onPersonal
		}
		return onWork
	})
	t.Cleanup(restore)

	var judged []string
	prevSweep := newRestartAllSweep
	newRestartAllSweep = func() *session.BootSweep {
		sweep := prevSweep()
		sweep.Sleep = func(time.Duration) {}
		judge := sweep.AuthDeathAfterBoot
		sweep.AuthDeathAfterBoot = func(inst *session.Instance) bool {
			judged = append(judged, inst.ID)
			return judge(inst)
		}
		return sweep
	}
	t.Cleanup(func() { newRestartAllSweep = prevSweep })

	profile := fmt.Sprintf("_core_restart_all_pm_%d", time.Now().UnixNano())
	seedStore(t, profile, nil, match, mismatch)
	t.Cleanup(func() {
		for _, stored := range loadStore(t, profile) {
			_ = stored.Kill()
		}
	})
	// The probe is handed the instance that spawned; the test never sees it
	// otherwise, since each start and restart loads its own copy from the
	// store. Its spawn watcher outlives the command, and once the tmux session
	// is gone it writes into this test's HOME unless that very instance was
	// killed first, so every probed instance is killed. Registered after the
	// cleanup above, so it runs first: before the stored copies end the tmux
	// sessions, and long before the test's HOME is removed.
	t.Cleanup(func() {
		probedMu.Lock()
		spawned := append([]*session.Instance(nil), probed...)
		probedMu.Unlock()
		for _, inst := range spawned {
			_ = inst.Kill()
		}
	})
	reg := testRegistry(t, Deps{})
	for _, inst := range []*session.Instance{match, mismatch} {
		res := reg.Run(context.Background(), IDSessionStart, SessionStartIn{Profile: profile, Session: inst.Title, NoWait: true})
		res.Finish()
		if res.Err != nil {
			t.Fatalf("start %s: %v", inst.Title, res.Err)
		}
	}
	// Age the freshness stamps, so the restarts' own stamps show.
	stale := time.Unix(1_000_000_000, 0)
	started := loadStore(t, profile)
	for _, inst := range started {
		inst.LastStartedAt = stale
	}
	seedStore(t, profile, nil, started...)

	mismatching.Store(true)
	var events []Event
	ctx := WithObserver(context.Background(), func(ev Event) { events = append(events, ev) })
	res := reg.Run(ctx, IDSessionRestart, SessionRestartIn{Profile: profile, All: true})
	res.Finish()
	if res.Err != nil {
		t.Fatalf("restart --all: %v", res.Err)
	}
	all := res.Out.(SessionRestartOut).All
	if all == nil {
		t.Fatalf("restart --all returned no summary: %+v", res.Out)
	}

	if all.OK() || all.Total != 2 || all.Restarted != 1 || all.Failed != 1 {
		t.Errorf("total %d, restarted %d, failed %d, ok %v; want 2, 1, 1 and not ok (the CLI exits 1)",
			all.Total, all.Restarted, all.Failed, all.OK())
	}
	rows := map[string]RestartRow{}
	for _, row := range all.Sessions {
		rows[row.ID] = row
	}
	if row := rows[match.ID]; row.Success == nil || !*row.Success || row.Error != "" {
		t.Errorf("row of %s = %+v; want success", match.Title, row)
	}
	failed := rows[mismatch.ID]
	if failed.Success == nil || *failed.Success || failed.Error == "" {
		t.Errorf("row of %s = %+v; want success false and an error", mismatch.Title, failed)
	}
	if code := restartRowJSON(t, failed)["code"]; code != CodeProcessAccountMismatch {
		t.Errorf("row code = %v; want %s", code, CodeProcessAccountMismatch)
	}

	var failedIDs, doneIDs, failedTexts []string
	for _, ev := range events {
		switch ev.Kind {
		case EventRestartFailed:
			failedIDs = append(failedIDs, ev.ID)
			failedTexts = append(failedTexts, ev.Message)
		case EventRestartDone:
			doneIDs = append(doneIDs, ev.ID)
		}
	}
	if fmt.Sprint(failedIDs) != fmt.Sprint([]string{mismatch.ID}) || fmt.Sprint(doneIDs) != fmt.Sprint([]string{match.ID}) {
		t.Errorf("failed events %v, done events %v; want failed for %s only and done for %s only",
			failedIDs, doneIDs, mismatch.ID, match.ID)
	}

	// Both restarts were boots of the sweep: in flight, then judged for auth.
	want := []string{match.ID, mismatch.ID}
	sort.Strings(want)
	sort.Strings(judged)
	if fmt.Sprint(judged) != fmt.Sprint(want) {
		t.Errorf("the sweep judged %v; want both sessions %v", judged, want)
	}

	for _, stored := range loadStore(t, profile) {
		if ts := stored.GetTmuxSession(); ts == nil || !ts.Exists() {
			t.Errorf("%s is not running after restart --all", stored.Title)
		}
		if !stored.LastStartedAt.After(stale) {
			t.Errorf("%s: LastStartedAt %v was not stamped by its restart", stored.Title, stored.LastStartedAt)
		}
	}

	// A single restart of that session fails with the same code, and its
	// error is the row's and the failed event's.
	single := reg.Run(context.Background(), IDSessionRestart, SessionRestartIn{Profile: profile, Session: mismatch.Title, Force: true})
	single.Finish()
	ce := AsError(single.Err)
	if ce == nil || ce.Code != CodeProcessAccountMismatch || ce.Message == "" {
		t.Fatalf("single restart of %s: %v; want %s", mismatch.Title, single.Err, CodeProcessAccountMismatch)
	}
	if failed.Error != ce.Message {
		t.Errorf("row error %q; want the single restart's %q", failed.Error, ce.Message)
	}
	if fmt.Sprint(failedTexts) != fmt.Sprint([]string{ce.Message}) {
		t.Errorf("failed events say %q; want the single restart's %q", failedTexts, ce.Message)
	}
}
