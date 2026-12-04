package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/health"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// coreProcessAccountHome gives the test its own HOME that configures the
// accounts work and personal, and a stand-in claude that stays up as the only
// claude (in ~/.local/bin, which the spawn adds to PATH). It returns the two
// accounts' config dirs.
func coreProcessAccountHome(t *testing.T) (work, personal string) {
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

// A synthetic Claude session id: it has no transcript on disk, which does not
// stop a start or a restart.
const corePMClaudeSessionID = "0f8fad5b-d9cb-469f-a165-70867728950e"

// pmMismatchVerdict is the probe's answer when the process runs on personal
// although the session was launched for work.
func pmMismatchVerdict(work, personal string) session.ProcessAccountVerdict {
	return session.ProcessAccountVerdict{Known: true, PID: 4242,
		ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: personal, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"}}
}

// pmProbe makes every process account probe answer verdict and returns the
// count of probes made so far. The probe is handed the instance that spawned
// the process; the test never sees it otherwise, since each command loads its
// own copy from the store. Its spawn watcher outlives the command, and once
// the tmux session is gone it writes into this test's HOME unless that very
// instance was killed first, so the cleanup kills every probed instance. Call
// it after pmSeed: cleanups run last in, first out, so those instances are
// killed before pmSeed's cleanup ends the tmux sessions, and long before the
// test's HOME is removed.
func pmProbe(t *testing.T, verdict session.ProcessAccountVerdict) *int {
	t.Helper()
	probes := 0
	var spawned []*session.Instance
	restore := session.SetProcessAccountProbeForTest(func(inst *session.Instance, _ time.Duration) session.ProcessAccountVerdict {
		probes++
		spawned = append(spawned, inst)
		return verdict
	})
	t.Cleanup(func() {
		restore()
		for _, inst := range spawned {
			_ = inst.Kill()
		}
	})
	return &probes
}

// pmSeed stores one claude session (account work, a synthetic Claude session
// id) in its own profile, and kills whatever tmux sessions the test started.
func pmSeed(t *testing.T, title string) (profile string, inst *session.Instance) {
	t.Helper()
	profile = fmt.Sprintf("_core_pm_%s_%d", strings.ReplaceAll(title, "-", "_"), time.Now().UnixNano())
	inst = session.NewInstanceWithTool(title, t.TempDir(), "claude")
	inst.Account = "work"
	inst.ClaudeSessionID = corePMClaudeSessionID
	seedStore(t, profile, nil, inst)
	t.Cleanup(func() {
		for _, stored := range loadStore(t, profile) {
			_ = stored.Kill()
		}
	})
	return profile, inst
}

// pmWantRunningMessage checks what the error says about a session left running
// on another account: the full id, the account in its record, the dir it runs
// on, and the remedy.
func pmWantRunningMessage(t *testing.T, label string, ce *Error, inst *session.Instance, work, personal string) {
	t.Helper()
	for _, want := range []string{
		inst.ID,
		"is running on " + personal + " (account personal)",
		"its record says account work",
		work,
		"stop it and start it again",
		"agent-deck session switch-account " + inst.ID + " personal",
	} {
		if !strings.Contains(ce.Message, want) {
			t.Errorf("%s: message %q does not say %q", label, ce.Message, want)
		}
	}
}

// pmErrorData returns the error's Data as the JSON object a client reads.
func pmErrorData(t *testing.T, label string, ce *Error) map[string]any {
	t.Helper()
	raw, err := json.Marshal(ce.Data)
	if err != nil {
		t.Fatalf("%s: marshal data: %v", label, err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("%s: data %s is not a JSON object: %v", label, raw, err)
	}
	return data
}

// pmWantData checks the fields of the error data every mismatch carries.
func pmWantData(t *testing.T, label string, data map[string]any, inst *session.Instance, title string) {
	t.Helper()
	if data["id"] != inst.ID {
		t.Errorf("%s: data id = %v; want %s", label, data["id"], inst.ID)
	}
	if data["title"] != title {
		t.Errorf("%s: data title = %v; want %s", label, data["title"], title)
	}
	if data["account"] != "work" {
		t.Errorf("%s: data account = %v; want work", label, data["account"])
	}
	if data["running"] != true {
		t.Errorf("%s: data running = %v; want true", label, data["running"])
	}
	if data["claude_session_id"] != corePMClaudeSessionID {
		t.Errorf("%s: data claude_session_id = %v; want %s", label, data["claude_session_id"], corePMClaudeSessionID)
	}
	verdict, ok := data["process_account"].(map[string]any)
	if !ok || verdict["known"] != true || verdict["match"] != false {
		t.Errorf("%s: data process_account = %v; want known true, match false", label, data["process_account"])
	}
}

// pmWantAlive checks that the session was saved and left running.
func pmWantAlive(t *testing.T, label, profile, title string) {
	t.Helper()
	stored := findByTitle(loadStore(t, profile), title)
	if stored == nil || stored.GetTmuxSession() == nil || !stored.GetTmuxSession().Exists() {
		t.Fatalf("%s: the session was not saved or not left running: %+v", label, stored)
	}
}

// A start or restart whose new Claude process runs on another account than
// the one it was launched with reports PROCESS_ACCOUNT_MISMATCH. The session
// itself started: it is saved and left running, and nothing is retried.
func TestSessionStartAndRestartReportAProcessAccountMismatch(t *testing.T) {
	work, personal := coreProcessAccountHome(t)
	profile, inst := pmSeed(t, "pm-core")
	probes := pmProbe(t, pmMismatchVerdict(work, personal))
	reg := testRegistry(t, Deps{})

	for _, step := range []struct {
		verb string
		in   any
		id   string
	}{
		{"start", SessionStartIn{Profile: profile, Session: "pm-core", NoWait: true}, IDSessionStart},
		{"restart", SessionRestartIn{Profile: profile, Session: "pm-core", Force: true}, IDSessionRestart},
	} {
		probed := *probes
		res := reg.Run(context.Background(), step.id, step.in)
		res.Finish()

		ce := AsError(res.Err)
		if ce == nil || ce.Code != CodeProcessAccountMismatch {
			t.Fatalf("%s: err = %v; want %s", step.verb, res.Err, CodeProcessAccountMismatch)
		}
		if !errors.Is(res.Err, session.ErrProcessAccountMismatch) {
			t.Fatalf("%s: err = %v; want it to wrap session.ErrProcessAccountMismatch", step.verb, res.Err)
		}
		pmWantRunningMessage(t, step.verb, ce, inst, work, personal)
		if strings.Contains(ce.Message, "left running") {
			t.Errorf("%s: message %q still says \"left running\"", step.verb, ce.Message)
		}
		pmWantData(t, step.verb, pmErrorData(t, step.verb, ce), inst, "pm-core")
		if *probes-probed != 1 {
			t.Fatalf("%s: probed %d time(s); want 1 (no retry)", step.verb, *probes-probed)
		}
		pmWantAlive(t, step.verb, profile, "pm-core")
	}
}

// A start with a message on a mismatch is the same mismatch, not a message
// that was not sent: the code is PROCESS_ACCOUNT_MISMATCH, the data says the
// message was held, and the held message is still journaled.
func TestSessionStartWithMessageReportsAProcessAccountMismatch(t *testing.T) {
	work, personal := coreProcessAccountHome(t)
	profile, inst := pmSeed(t, "pm-core-msg")
	probes := pmProbe(t, pmMismatchVerdict(work, personal))
	reg := testRegistry(t, Deps{})

	res := reg.Run(context.Background(), IDSessionStart,
		SessionStartIn{Profile: profile, Session: "pm-core-msg", Message: "pm-core-message-1", NoWait: true})
	res.Finish()

	ce := AsError(res.Err)
	if ce == nil || ce.Code != CodeProcessAccountMismatch {
		t.Fatalf("err = %v; want %s", res.Err, CodeProcessAccountMismatch)
	}
	if !errors.Is(res.Err, session.ErrProcessAccountMismatch) {
		t.Fatalf("err = %v; want it to wrap session.ErrProcessAccountMismatch", res.Err)
	}
	pmWantRunningMessage(t, "start with message", ce, inst, work, personal)
	if !strings.Contains(ce.Message, "message was not sent") {
		t.Errorf("message %q does not say \"message was not sent\"", ce.Message)
	}
	data := pmErrorData(t, "start with message", ce)
	pmWantData(t, "start with message", data, inst, "pm-core-msg")
	if data["message_sent"] != false {
		t.Errorf("data message_sent = %v; want false", data["message_sent"])
	}
	if data["delivery"] != "composer_blocked" {
		t.Errorf("data delivery = %v; want composer_blocked", data["delivery"])
	}
	if data["reason_code"] != "process_account_mismatch" {
		t.Errorf("data reason_code = %v; want process_account_mismatch", data["reason_code"])
	}
	if *probes != 1 {
		t.Fatalf("probed %d time(s); want 1", *probes)
	}
	pmWantAlive(t, "start with message", profile, "pm-core-msg")

	// The held message is journaled once the command has finished (AfterFunc).
	dir, err := session.HealthLogDir(profile)
	if err != nil {
		t.Fatal(err)
	}
	events, _, err := health.ReadEvents(dir, time.Unix(0, 0), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range events {
		if e.SessionID != inst.ID || e.Kind != health.KindSend {
			continue
		}
		// The journal's outcome for a failed send is health.SendFailed.
		if e.Detail["outcome"] == health.SendFailed && e.Detail["delivery"] == "composer_blocked" && e.Detail["stopped_by"] == "process_account_mismatch" {
			found = true
		}
	}
	if !found {
		t.Errorf("no send event with outcome %q, delivery composer_blocked, stopped_by process_account_mismatch for %s in %s: %+v",
			health.SendFailed, inst.ID, dir, events)
	}
}

// ProcessAccountFailure reports the title and the account the way
// ProcessAccountMismatch read them, under the session's lock: a title sync or
// an account change may write them on another goroutine while a command
// reports the mismatch. Only -race can fail this test.
func TestProcessAccountFailure_ReadsTitleAndAccountUnderTheLock(t *testing.T) {
	work, personal := coreProcessAccountHome(t)
	inst := session.NewInstanceWithTool("pm-core-race", t.TempDir(), "claude")
	inst.Account = "work"
	pmProbe(t, pmMismatchVerdict(work, personal))
	if err := inst.Start(); err != nil {
		t.Fatalf("Start = %v", err)
	}

	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			inst.SetTitleThreadSafe("pm-core-race")
			_, _, _ = session.SetField(inst, session.FieldAccount, "work", nil)
			select {
			case <-quit:
				return
			default:
				runtime.Gosched()
			}
		}
	}()
	defer func() { close(quit); <-done }()
	for n := 0; n < 200; n++ {
		if ce := ProcessAccountFailure("start", inst, nil); ce == nil || ce.Code != CodeProcessAccountMismatch {
			t.Fatalf("ProcessAccountFailure = %v; want %s", ce, CodeProcessAccountMismatch)
		}
	}
}

// A probe that cannot say which account the process runs on is no mismatch: a
// start and a restart succeed and the session is running.
func TestSessionStartAndRestartIgnoreAnUnknownProcessAccount(t *testing.T) {
	work, _ := coreProcessAccountHome(t)
	profile, _ := pmSeed(t, "pm-core-unknown")
	probes := pmProbe(t, session.ProcessAccountVerdict{Reason: session.ProcessAccountNoClaudeProcess, ExpectedConfigDir: work, ExpectedSource: "account"})
	reg := testRegistry(t, Deps{})

	for _, step := range []struct {
		verb string
		in   any
		id   string
	}{
		{"start", SessionStartIn{Profile: profile, Session: "pm-core-unknown", NoWait: true}, IDSessionStart},
		{"restart", SessionRestartIn{Profile: profile, Session: "pm-core-unknown", Force: true}, IDSessionRestart},
	} {
		probed := *probes
		res := reg.Run(context.Background(), step.id, step.in)
		res.Finish()
		if res.Err != nil {
			t.Fatalf("%s: err = %v; want nil for an unknown verdict", step.verb, res.Err)
		}
		if *probes-probed != 1 {
			t.Fatalf("%s: probed %d time(s); want 1", step.verb, *probes-probed)
		}
		pmWantAlive(t, step.verb, profile, "pm-core-unknown")
	}
}
