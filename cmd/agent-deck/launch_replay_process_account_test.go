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
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The keyed replay helper process of runKeyedReplay reads the verdict its probe
// gives (mismatch, env or unknown, or lockcheck: unknown, after a check of the
// profile's registration lock) and the launch arguments (joined by \x1f) from
// these variables.
const (
	keyedReplayVerdictEnv = "AGENT_DECK_KEYED_REPLAY_PA_VERDICT"
	keyedReplayArgsEnv    = "AGENT_DECK_KEYED_REPLAY_PA_ARGS"
)

// runKeyedReplay runs `agent-deck launch args...` in its own process, because
// a replay that fails ends with os.Exit, with the probe giving verdict. It
// returns the launch's JSON, its stderr and its exit code.
func runKeyedReplay(t *testing.T, home, verdict string, args []string) (map[string]any, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestKeyedReplayProcessAccountHelperProcess$")
	cmd.Env = append(agentDeckTestEnv(home, nil),
		// TestMain keeps this HOME and XDG instead of making new ones.
		"AGENT_DECK_TASK6_HELPER_PROCESS=1",
		keyedReplayVerdictEnv+"="+verdict,
		keyedReplayArgsEnv+"="+strings.Join(args, "\x1f"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run the launch: %v\nstderr: %s", err, stderr.String())
		}
		exit = exitErr.ExitCode()
	}
	// The JSON comes first; a helper that returns adds the test binary's PASS.
	text := stdout.String()
	start := strings.Index(text, "{")
	var out map[string]any
	if start < 0 || json.NewDecoder(strings.NewReader(text[start:])).Decode(&out) != nil {
		t.Fatalf("launch exit %d printed no JSON\nstdout: %s\nstderr: %s", exit, text, stderr.String())
	}
	return out, stderr.String(), exit
}

// keyedReplayVerdict is the verdict of the given kind, under home:
//   - mismatch: the process runs on personal although it was launched for work;
//   - env: the same, but the expected dir came from this process's own
//     CLAUDE_CONFIG_DIR;
//   - unknown: no Claude process was found.
func keyedReplayVerdict(home, kind string) session.ProcessAccountVerdict {
	work, personal := filepath.Join(home, "accounts", "work"), filepath.Join(home, "accounts", "personal")
	if kind == "unknown" {
		return session.ProcessAccountVerdict{Reason: session.ProcessAccountNoClaudeProcess, ExpectedConfigDir: work, ExpectedSource: "account"}
	}
	v := session.ProcessAccountVerdict{Known: true, PID: 4242,
		ExpectedConfigDir: work, ExpectedSource: "account", ExpectedAccounts: []string{"work"},
		EffectiveConfigDir: personal, EffectiveSource: session.ProcessAccountEffectiveFromEnv, EffectiveAccounts: []string{"personal"}}
	if kind == "env" {
		v.ExpectedSource = "env"
	}
	return v
}

// TestKeyedReplayProcessAccountHelperProcess is the launch of runKeyedReplay.
// Its probe prints each session it looks at and gives the keyedReplayVerdict
// the test asked for. A lockcheck probe first prints whether the profile's
// registration lock is free during the look (printRegistrationLockDuringLook),
// then gives the unknown verdict.
func TestKeyedReplayProcessAccountHelperProcess(t *testing.T) {
	kind := os.Getenv(keyedReplayVerdictEnv)
	if kind == "" {
		return
	}
	if kind != "mismatch" && kind != "env" && kind != "unknown" && kind != "lockcheck" {
		t.Fatalf("unknown verdict %q", kind)
	}
	t.Setenv("AGENTDECK_PROFILE", "ch_support_test")
	lockcheck := kind == "lockcheck"
	if lockcheck {
		kind = "unknown"
	}
	v := keyedReplayVerdict(os.Getenv("HOME"), kind)
	restore := session.SetProcessAccountProbeForTest(func(inst *session.Instance, wait time.Duration) session.ProcessAccountVerdict {
		fmt.Fprintf(os.Stderr, "probed %s wait=%s\n", inst.ID, wait)
		if lockcheck {
			printRegistrationLockDuringLook("ch_support_test")
		}
		return v
	})
	defer restore()
	handleLaunch("ch_support_test", strings.Split(os.Getenv(keyedReplayArgsEnv), "\x1f"))
}

// printRegistrationLockDuringLook prints whether profile's registration lock,
// which every add, launch and rename in the profile waits for, can be taken
// from another goroutine within 2s. That goroutine drops the lock as soon as
// it has it, even after the 2s.
func printRegistrationLockDuringLook(profile string) {
	taken := make(chan error, 1)
	go func() {
		lock, err := session.AcquireRegistrationLock(profile)
		if err == nil {
			lock.Release()
		}
		taken <- err
	}()
	select {
	case err := <-taken:
		if err != nil {
			fmt.Fprintf(os.Stderr, "registration lock error: %v\n", err)
			return
		}
		fmt.Fprintln(os.Stderr, "registration lock free during the look")
	case <-time.After(2 * time.Second):
		fmt.Fprintln(os.Stderr, "registration lock held during the look")
	}
}

// keyedReplayWantText is the error that a keyed replay reports when the look
// at its session's process finds verdict: built from the session as the replay
// loads it, with that verdict observed, by the constructor the replay reports
// through. held is the error that held the launch's message, or nil.
func keyedReplayWantText(t *testing.T, verb string, verdict session.ProcessAccountVerdict, held error) string {
	t.Helper()
	sessions := launchedSessions(t)
	if len(sessions) != 1 {
		t.Fatalf("rows = %d, want the saved launch", len(sessions))
	}
	restore := session.SetProcessAccountProbeForTest(func(*session.Instance, time.Duration) session.ProcessAccountVerdict {
		return verdict
	})
	defer restore()
	session.ObserveProcessAccount(sessions[0])
	ce := core.ProcessAccountFailure(verb, sessions[0], held)
	if ce == nil {
		t.Fatalf("no mismatch reported for the verdict %+v", verdict)
	}
	return ce.Message
}

// keyedRetryWithoutMessage is the retry, with the same key, of the launch
// savedKeyedLaunch saved, made without a message: the launch that fails with
// PROCESS_ACCOUNT_MISMATCH itself when its Claude process runs on another
// account.
func keyedRetryWithoutMessage(inst *session.Instance) []string {
	return []string{inst.ProjectPath, "-t", inst.Title, "-c", "claude", "--no-parent", "--no-wait",
		"--idempotency-key", inst.LaunchIdempotencyKey, "--json"}
}

// keyedRetryWithMessage is the retry, with the same key, of the launch with a
// message that savedKeyedLaunch saved (retry, without its leading "launch").
func keyedRetryWithMessage(retry []string) []string {
	return append(append([]string(nil), retry[1:]...), "--json")
}

// A launch whose Claude process runs on another account than the one it was
// launched with exits 1 with PROCESS_ACCOUNT_MISMATCH and keeps its session,
// and its caller may retry it with the same key. The retry looks at the
// session's process once and fails with that code, as a launch, still naming
// the session, instead of handing it back as a launch that went well.
func TestLaunchIdempotencyKeyReplayReportsAProcessAccountMismatch(t *testing.T) {
	home, inst, _ := savedKeyedLaunch(t)
	mismatch := keyedReplayVerdict(home, "mismatch")
	wantText := keyedReplayWantText(t, "launch", mismatch, nil)

	out, stderr, exit := runKeyedReplay(t, home, "mismatch", keyedRetryWithoutMessage(inst))
	if exit != 1 || out["success"] != false || out["code"] != ErrCodeProcessAccountMismatch {
		t.Fatalf("exit %d, output %v; want exit 1 and code %s\nstderr: %s", exit, out, ErrCodeProcessAccountMismatch, stderr)
	}
	if out["id"] != inst.ID || out["session_id"] != inst.ID || out["replayed"] != true || out["started"] != true {
		t.Errorf("output %v; want the session %s, replayed and started", out, inst.ID)
	}
	if out["error"] != wantText {
		t.Errorf("error %q; want %q", out["error"], wantText)
	}
	verdict, _ := out["process_account"].(map[string]any)
	if verdict == nil || verdict["known"] != true || verdict["match"] != false || verdict["effective_config_dir"] != mismatch.EffectiveConfigDir {
		t.Errorf("process_account = %v; want the mismatched verdict", out["process_account"])
	}
	if probes := strings.Count(stderr, "probed "+inst.ID+" wait=0s"); probes != 1 {
		t.Errorf("the replay looked at %s %d time(s) without waiting; want once:\n%s", inst.ID, probes, stderr)
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Errorf("rows = %d, want 1 (no twin)", n)
	}
}

// A retry whose look at the session's process finds no mismatch replays the
// launch as before: when the check cannot tell (no Claude process found), and
// when the expected dir came from the retry's own CLAUDE_CONFIG_DIR, which says
// nothing about what the launch it replays exported.
func TestLaunchIdempotencyKeyReplayWithoutAKnownMismatchSucceeds(t *testing.T) {
	for _, verdict := range []string{"unknown", "env"} {
		t.Run(verdict, func(t *testing.T) {
			home, inst, _ := savedKeyedLaunch(t)
			out, stderr, exit := runKeyedReplay(t, home, verdict, keyedRetryWithoutMessage(inst))
			if exit != 0 || out["success"] != true || out["replayed"] != true || out["session_id"] != inst.ID {
				t.Fatalf("exit %d, output %v; want a successful replay of %s\nstderr: %s", exit, out, inst.ID, stderr)
			}
			if probes := strings.Count(stderr, "probed "+inst.ID+" wait=0s"); probes != 1 {
				t.Errorf("the replay looked at %s %d time(s) without waiting; want once:\n%s", inst.ID, probes, stderr)
			}
			if n := len(launchedSessions(t)); n != 1 {
				t.Errorf("rows = %d, want 1 (no twin)", n)
			}
		})
	}
}

// A keyed launch with a message, whose Claude process ran on another account,
// held its message, exited 1 with PROCESS_ACCOUNT_MISMATCH and kept its
// session; its row records that the message was not sent. Its retry looks at
// the process first: still on another account, the retry fails with that code
// too, not with the DELIVERY_FAILED of a stopped message, and says that the
// message was not sent, still naming the session.
func TestLaunchIdempotencyKeyReplayOfAHeldMessageReportsAProcessAccountMismatch(t *testing.T) {
	home, inst, retry := savedKeyedLaunch(t)
	recordMessageNotSent(t, inst.ID)

	out, stderr, exit := runKeyedReplay(t, home, "mismatch", keyedRetryWithMessage(retry))
	if exit != 1 || out["success"] != false || out["code"] != ErrCodeProcessAccountMismatch {
		t.Fatalf("exit %d, output %v; want exit 1 and code %s\nstderr: %s", exit, out, ErrCodeProcessAccountMismatch, stderr)
	}
	if out["id"] != inst.ID || out["session_id"] != inst.ID || out["replayed"] != true || out["started"] != true ||
		out["running"] != true || out["message_sent"] != false {
		t.Errorf("output %v; want the session %s, replayed, started, running and message_sent false", out, inst.ID)
	}
	if text, _ := out["error"].(string); text == "" {
		t.Errorf("output %v; want an error", out)
	}
	verdict, _ := out["process_account"].(map[string]any)
	if verdict == nil || verdict["known"] != true || verdict["match"] != false {
		t.Errorf("process_account = %v; want the mismatched verdict", out["process_account"])
	}
	if probes := strings.Count(stderr, "probed "+inst.ID+" wait=0s"); probes != 1 {
		t.Errorf("the replay looked at %s %d time(s) without waiting; want once:\n%s", inst.ID, probes, stderr)
	}
	if n := len(launchedSessions(t)); n != 1 {
		t.Errorf("rows = %d, want 1 (no twin)", n)
	}
}

// The retry of a launch whose message was held looks at the session's process
// first, also when that finds no mismatch: the check cannot tell, or the
// expected dir came from the retry's own CLAUDE_CONFIG_DIR. The retry then
// fails as before, with DELIVERY_FAILED: started, message not sent.
func TestLaunchIdempotencyKeyReplayOfAHeldMessageWithoutAKnownMismatchFailsDelivery(t *testing.T) {
	for _, verdict := range []string{"unknown", "env"} {
		t.Run(verdict, func(t *testing.T) {
			home, inst, retry := savedKeyedLaunch(t)
			recordMessageNotSent(t, inst.ID)

			out, stderr, exit := runKeyedReplay(t, home, verdict, keyedRetryWithMessage(retry))
			if exit != 1 || out["success"] != false || out["code"] != ErrCodeDeliveryFailed {
				t.Fatalf("exit %d, output %v; want exit 1 and code %s\nstderr: %s", exit, out, ErrCodeDeliveryFailed, stderr)
			}
			if out["session_id"] != inst.ID || out["replayed"] != true || out["started"] != true || out["message_sent"] != false {
				t.Errorf("output %v; want the session %s, replayed, started and message_sent false", out, inst.ID)
			}
			if probes := strings.Count(stderr, "probed "+inst.ID+" wait=0s"); probes != 1 {
				t.Errorf("the replay looked at %s %d time(s) without waiting; want once, before its message check:\n%s", inst.ID, probes, stderr)
			}
			if n := len(launchedSessions(t)); n != 1 {
				t.Errorf("rows = %d, want 1 (no twin)", n)
			}
		})
	}
}

// A retry looks at its session's process only after it has found the
// session's row, and nothing it does after the look writes to the profile's
// sessions. So it must not hold the profile's registration lock across the
// look: every add, launch and rename in the profile waits for that lock with
// no time limit, and a look that hangs would hold all of them.
func TestLaunchIdempotencyKeyReplayLooksWithoutTheRegistrationLock(t *testing.T) {
	home, inst, _ := savedKeyedLaunch(t)
	out, stderr, exit := runKeyedReplay(t, home, "lockcheck", keyedRetryWithoutMessage(inst))
	if exit != 0 || out["success"] != true || out["replayed"] != true {
		t.Fatalf("exit %d, output %v; want a successful replay\nstderr: %s", exit, out, stderr)
	}
	if strings.Contains(stderr, "registration lock held during the look") {
		t.Fatalf("the replay looked at the session's process while holding the profile's registration lock:\n%s", stderr)
	}
	if !strings.Contains(stderr, "registration lock free during the look") {
		t.Fatalf("the look did not find the profile's registration lock free:\n%s", stderr)
	}
}
