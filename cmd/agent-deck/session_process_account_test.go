package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/health"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `session start` and `session restart` on a session whose new Claude process
// runs on another account than the one it was launched with. The process is
// left running and the session saved, so the command says that the session is
// RUNNING: exit 1 with code PROCESS_ACCOUNT_MISMATCH, the full id, the account
// in its record, the config dir the process got, and the remedy. Nobody may
// read that exit as "nothing started" and start a second copy. The core
// registry and the legacy handler answer alike. Each command runs in its own
// process, because it ends with os.Exit, against a fake tmux that keeps one
// session's state, with the probe replaced.

const (
	// processAccountSessionArgsEnv carries the arguments of
	// TestProcessAccountSessionHelperProcess, joined by \x1f, and
	// processAccountSessionVerdictEnv what its probe answers.
	processAccountSessionArgsEnv    = "AGENT_DECK_PROCESS_ACCOUNT_SESSION_ARGS"
	processAccountSessionVerdictEnv = "AGENT_DECK_PROCESS_ACCOUNT_SESSION_VERDICT"

	pmSessionTitle    = "pm-session"
	pmClaudeSessionID = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

// processAccountSessionFixture is processAccountLaunchFixture's home with a
// fake tmux that keeps one session's state, as tmux does: new-session makes
// the session exist, kill-session and kill-server end it, and has-session
// answers "can't find session" while it does not exist. Every call is logged.
// It seeds one Claude session on the work account with a Claude session id,
// running when alive is set, and returns the home, the tmux log and the
// seeded session.
func processAccountSessionFixture(t *testing.T, alive bool) (home, tmuxLog string, inst *session.Instance) {
	t.Helper()
	home, project, tmuxLog := processAccountLaunchFixture(t)
	marker := filepath.Join(home, ".fake-tmux-alive")
	binDir := t.TempDir()
	fakeTmux := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %[1]q\ncase \" $* \" in\n"+
		"  *' new-session '*) : > %[2]q ;;\n"+
		"  *' kill-session '*|*' kill-server '*) [ -f %[2]q ] && mv -f %[2]q %[2]q.gone ;;\n"+
		"  *' has-session '*) [ -f %[2]q ] && exit 0; echo \"can't find session: %[3]s\" >&2; exit 1 ;;\n"+
		"esac\nexit 0\n", tmuxLog, marker, pmSessionTitle)
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if alive {
		markLaunchedSessionsAlive(t, home)
	}

	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	inst = session.NewInstanceWithTool(pmSessionTitle, project, "claude")
	inst.Account = "work"
	inst.ClaudeSessionID = pmClaudeSessionID
	storage, err := session.NewStorageWithProfile("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storage.Close() }()
	if err := storage.SaveWithGroups([]*session.Instance{inst}, session.NewGroupTree([]*session.Instance{inst})); err != nil {
		t.Fatal(err)
	}
	return home, tmuxLog, inst
}

// savedSession returns the saved row of the session id, or nil.
func savedSession(t *testing.T, id string) *session.Instance {
	t.Helper()
	for _, row := range launchedSessions(t) {
		if row.ID == id {
			return row
		}
	}
	return nil
}

// runProcessAccountSession runs `agent-deck session args...` in its own
// process, through the core registry or the legacy handler, with the probe
// answering verdict ("mismatch" or "unknown"). It returns the command's JSON
// and its exit code. In the JSON the home, the session's tmux name and its id
// read <home>, <tmux> and <id>, so the two handlers' answers compare.
func runProcessAccountSession(t *testing.T, home, id string, registry bool, verdict string, args ...string) (map[string]any, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProcessAccountSessionHelperProcess$")
	coreRegistry := "0"
	if registry {
		coreRegistry = "1"
	}
	cmd.Env = append(agentDeckTestEnv(home, nil),
		// TestMain keeps this HOME and XDG instead of making new ones.
		"AGENT_DECK_TASK6_HELPER_PROCESS=1",
		"AGENT_DECK_CORE_REGISTRY="+coreRegistry,
		processAccountSessionVerdictEnv+"="+verdict,
		processAccountSessionArgsEnv+"="+strings.Join(args, "\x1f"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run session %v: %v\nstderr: %s", args, err, stderr.String())
		}
		exit = exitErr.ExitCode()
	}
	var pairs []string
	if row := savedSession(t, id); row != nil && row.GetTmuxSession() != nil && row.GetTmuxSession().Name != "" {
		pairs = append(pairs, row.GetTmuxSession().Name, "<tmux>")
	}
	pairs = append(pairs, home, "<home>", id, "<id>")
	text := strings.NewReplacer(pairs...).Replace(stdout.String())
	// The JSON comes first; a command that returns adds the test binary's PASS.
	start := strings.Index(text, "{")
	var out map[string]any
	if start < 0 || json.NewDecoder(strings.NewReader(text[start:])).Decode(&out) != nil {
		t.Fatalf("session %v exit %d printed no JSON\nstdout: %s\nstderr: %s", args, exit, stdout.String(), stderr.String())
	}
	return out, exit
}

// TestProcessAccountSessionHelperProcess is the command of
// runProcessAccountSession. The mismatch verdict says that the new Claude runs
// under the personal account although the session was launched with work.
func TestProcessAccountSessionHelperProcess(t *testing.T) {
	args := os.Getenv(processAccountSessionArgsEnv)
	if args == "" {
		return
	}
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	home := os.Getenv("HOME")
	work, personal := filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	verdict := session.ProcessAccountVerdict{Known: true, PID: 4242,
		ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: personal, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"}}
	if os.Getenv(processAccountSessionVerdictEnv) == "unknown" {
		verdict = session.ProcessAccountVerdict{Reason: session.ProcessAccountNoClaudeProcess, ExpectedConfigDir: work, ExpectedSource: "account"}
	}
	restore := session.SetProcessAccountProbeForTest(func(*session.Instance, time.Duration) session.ProcessAccountVerdict { return verdict })
	defer restore()
	handleSession("ch_support_test", strings.Split(args, "\x1f"))
}

// requireRunningMismatchText checks what a command says about a session it
// left running on another account: the session's full id, that it is
// running, on which dir, what its record says, and both ways out.
func requireRunningMismatchText(t *testing.T, label, text, id, work, personal string) {
	t.Helper()
	if id == "" {
		t.Errorf("%s: no session id to look for in %q", label, text)
	}
	for _, want := range []string{
		"session " + id + " ",
		"is running on " + personal + " (account personal)",
		"its record says account work",
		work,
		"stop it and start it again",
		"agent-deck session switch-account " + id + " personal",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%s: error %q does not contain %q", label, text, want)
		}
	}
}

// requireRunningMismatch checks a session command's answer for a session it
// left running on another account: exit 1, PROCESS_ACCOUNT_MISMATCH, the
// fields a caller parses (the id under both keys, started and running, the
// recorded account, the Claude session id and the verdict), and the text.
func requireRunningMismatch(t *testing.T, label string, out map[string]any, exit int) {
	t.Helper()
	if exit != 1 || out["success"] != false || out["code"] != ErrCodeProcessAccountMismatch {
		t.Fatalf("%s: exit %d, output %v; want exit 1 and code %s", label, exit, out, ErrCodeProcessAccountMismatch)
	}
	for key, want := range map[string]any{
		"id": "<id>", "session_id": "<id>", "title": pmSessionTitle, "tmux": "<tmux>",
		"claude_session_id": pmClaudeSessionID, "account": "work", "started": true, "running": true,
	} {
		if out[key] != want {
			t.Errorf("%s: %s = %v; want %v", label, key, out[key], want)
		}
	}
	verdict, _ := out["process_account"].(map[string]any)
	if verdict == nil || verdict["known"] != true || verdict["match"] != false || verdict["effective_config_dir"] != "<home>/accounts/personal" {
		t.Errorf("%s: process_account = %v; want the mismatched verdict", label, out["process_account"])
	}
	text, _ := out["error"].(string)
	requireRunningMismatchText(t, label, text, "<id>", "<home>/accounts/work", "<home>/accounts/personal")
}

// requireSavedByTheCommand checks that the command saved the session it
// reports as running before it answered: the row keeps its account and Claude
// session id, and carries the start the command stamped, at or after since.
func requireSavedByTheCommand(t *testing.T, label, id string, since time.Time) {
	t.Helper()
	row := savedSession(t, id)
	if row == nil {
		t.Fatalf("%s: session %s is no longer saved", label, id)
	}
	if row.Account != "work" || row.ClaudeSessionID != pmClaudeSessionID || row.LastStartedAt.Before(since) {
		t.Errorf("%s: saved row account %q, Claude session %q, last started %v; want work, %s and a start stamped at or after %v",
			label, row.Account, row.ClaudeSessionID, row.LastStartedAt, pmClaudeSessionID, since)
	}
}

// requireNothingTyped checks the fake tmux's log: nothing was typed or pasted
// into the session, and the message never reached tmux.
func requireNothingTyped(t *testing.T, label, tmuxLog, message string) {
	t.Helper()
	calls, _ := os.ReadFile(tmuxLog)
	for _, typed := range []string{"send-keys", "paste-buffer", "load-buffer", message} {
		if strings.Contains(string(calls), typed) {
			t.Errorf("%s: tmux was asked to type into the session (%q):\n%s", label, typed, calls)
		}
	}
}

// requireHeldMessageJournaled checks the profile's session event journal: one
// send for the session, failed, with nothing typed (composer_blocked), and
// stopped by the process account mismatch.
func requireHeldMessageJournaled(t *testing.T, label, id string) {
	t.Helper()
	session.ClearUserConfigCache()
	dir, err := session.HealthLogDir("ch_support_test")
	if err != nil {
		t.Fatal(err)
	}
	events, _, err := health.ReadEvents(dir, time.Unix(0, 0), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var sends []health.Event
	for _, e := range events {
		if e.SessionID == id && e.Kind == health.KindSend {
			sends = append(sends, e)
		}
	}
	if len(sends) != 1 || sends[0].Detail["outcome"] != health.SendFailed || sends[0].Detail["delivery"] != "composer_blocked" ||
		sends[0].Detail["stopped_by"] != "process_account_mismatch" {
		t.Errorf("%s: send events %+v; want one failed send, composer_blocked, stopped_by process_account_mismatch", label, sends)
	}
}

// Start and restart exit 1 with PROCESS_ACCOUNT_MISMATCH once the session is
// saved, and the core registry and the legacy handler answer alike.
func TestSessionStartAndRestartReportARunningSessionOnAnotherAccount(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alive bool
		args  func(id string) []string
	}{
		{"start", false, func(id string) []string { return []string{"start", id, "--no-wait", "--json"} }},
		{"restart", true, func(id string) []string { return []string{"restart", id, "--force", "--json"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outs := map[bool]map[string]any{}
			for _, registry := range []bool{true, false} {
				label := fmt.Sprintf("%s (core registry %v)", tc.name, registry)
				home, _, inst := processAccountSessionFixture(t, tc.alive)
				since := time.Now().Truncate(time.Second)

				out, exit := runProcessAccountSession(t, home, inst.ID, registry, "mismatch", tc.args(inst.ID)...)

				requireRunningMismatch(t, label, out, exit)
				requireSavedByTheCommand(t, label, inst.ID, since)
				outs[registry] = out
			}
			if !reflect.DeepEqual(outs[true], outs[false]) {
				t.Errorf("%s: the handlers answer differently:\ncore registry: %v\nlegacy:        %v", tc.name, outs[true], outs[false])
			}
		})
	}
}

// With a message, nothing is typed into a session that runs on another
// account. The command still reports the RUNNING session with
// PROCESS_ACCOUNT_MISMATCH, says that the message was not sent, and journals
// the held message.
func TestSessionStartWithAMessageHoldsItForARunningSessionOnAnotherAccount(t *testing.T) {
	const message = "pm-probe-message-5c1d"
	outs := map[bool]map[string]any{}
	for _, registry := range []bool{true, false} {
		label := fmt.Sprintf("start -m (core registry %v)", registry)
		home, tmuxLog, inst := processAccountSessionFixture(t, false)
		since := time.Now().Truncate(time.Second)

		out, exit := runProcessAccountSession(t, home, inst.ID, registry, "mismatch", "start", inst.ID, "--no-wait", "-m", message, "--json")

		requireRunningMismatch(t, label, out, exit)
		if out["message_sent"] != false || out["delivery"] != "composer_blocked" || out["reason_code"] != "process_account_mismatch" {
			t.Errorf("%s: message_sent %v, delivery %v, reason_code %v; want false, composer_blocked, process_account_mismatch",
				label, out["message_sent"], out["delivery"], out["reason_code"])
		}
		if text, _ := out["error"].(string); !strings.Contains(text, "message was not sent") {
			t.Errorf("%s: error %q does not say that the message was not sent", label, text)
		}
		requireNothingTyped(t, label, tmuxLog, message)
		requireSavedByTheCommand(t, label, inst.ID, since)
		requireHeldMessageJournaled(t, label, inst.ID)
		outs[registry] = out
	}
	if !reflect.DeepEqual(outs[true], outs[false]) {
		t.Errorf("the handlers answer differently:\ncore registry: %v\nlegacy:        %v", outs[true], outs[false])
	}
}

// A probe that cannot tell which account the process runs on is never an
// error: start and restart succeed from both handlers.
func TestSessionStartAndRestartSucceedWhenTheProcessAccountIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alive bool
		args  func(id string) []string
	}{
		{"start", false, func(id string) []string { return []string{"start", id, "--no-wait", "--json"} }},
		{"restart", true, func(id string) []string { return []string{"restart", id, "--force", "--json"} }},
	} {
		for _, registry := range []bool{true, false} {
			label := fmt.Sprintf("%s (core registry %v)", tc.name, registry)
			home, _, inst := processAccountSessionFixture(t, tc.alive)

			out, exit := runProcessAccountSession(t, home, inst.ID, registry, "unknown", tc.args(inst.ID)...)

			if exit != 0 || out["success"] != true {
				t.Errorf("%s: exit %d, output %v; an unknown verdict must not fail the command", label, exit, out)
			}
		}
	}
}
