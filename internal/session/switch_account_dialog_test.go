package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

// A native Claude switch reported success as soon as the target account's
// Claude was started. If the conversation was started under another login, that
// Claude only asks what to do about it, and the session is at a dialog instead
// of at work.

// jsonFields are the fields a --json caller or a reader of the receipts sees.
func jsonFields(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	fields := map[string]any{}
	require.NoError(t, json.Unmarshal(data, &fields))
	return fields
}

// lastSwitchReceipt is the newest line of switch-attempts.jsonl, as written.
func lastSwitchReceipt(t *testing.T, home string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".agent-deck", "switch-attempts.jsonl"))
	require.NoError(t, err)
	require.NotContains(t, string(data), accountDialogAddress)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	fields := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &fields))
	return fields
}

// With a real pane: the target's Claude comes up at the dialog, so the switch
// fails, stops that Claude without a single key, and starts the session on its
// source account again.
func TestSwitchAccountDialog_FailsAndGoesBackToTheSource(t *testing.T) {
	skipIfNoTmuxBinary(t)
	f := newSwitchLeftoverFixture(t)
	storage := newTestStorage(t)
	inst := storedRunningClaude(t, f, storage, "account-dialog")

	nativeSwitchTargetPane = productionSwitchTargetPane
	t.Cleanup(func() { nativeSwitchTargetPane = func(*Instance) switchTargetPane { return nil } })
	var starts []string
	var target *Instance
	var keys func() string
	sourceRuns := false
	nativeSwitchStart = func(i *Instance) error { // the fixture restores it
		starts = append(starts, i.Account)
		if i.Account == "personal" {
			target, keys = startKeyLogPane(t, "claude", accountDialogScreen(t))
			i.tmuxSession = target.tmuxSession
			tmux.RefreshSessionCache() // as in a long-running process: the target is known to exist
			return nil
		}
		// The record keeps its tmux name, so the source must come back under it.
		name := i.tmuxSession.Name
		require.NoError(t, i.tmuxSession.Start("sleep 60"))
		require.Equal(t, name, i.tmuxSession.Name)
		sourceRuns = true
		return nil
	}

	result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), Storage: storage})
	require.NotNil(t, target, "the target was never started")
	require.Empty(t, keys(), "the dialog belongs to a person")
	require.Error(t, err, "the session is at a dialog, so the switch did not work")
	require.NotContains(t, err.Error(), accountDialogAddress)
	require.False(t, result != nil && result.Committed)

	require.Equal(t, []string{"personal", "work"}, starts)
	require.True(t, sourceRuns)
	screen, captureErr := inst.tmuxSession.CapturePaneFresh()
	require.NoError(t, captureErr)
	require.NotContains(t, screen, "belongs to another account", "the target's Claude must not be left at the dialog")
	require.Equal(t, "work", inst.Account)
	require.Equal(t, "work", recordOnlyStoredRow(t, storage, inst.ID).Account)

	progress := jsonFields(t, HarnessSwitchProgressFor(result, err))
	require.Equal(t, "failed", progress["status"])
	require.Equal(t, "verifying", progress["failed_step"])
	require.Equal(t, "account_dialog", progress["reason_code"])
	require.Equal(t, "source_started", progress["rollback"])
	require.Equal(t, false, progress["account_committed"])
	require.Equal(t, "work", progress["final_account"])

	receipt := lastSwitchReceipt(t, f.home)
	require.Equal(t, "failed", receipt["outcome"])
	require.Equal(t, "verifying", receipt["step"])
	require.Equal(t, "account_dialog", receipt["reason_code"])
	require.Equal(t, "source_started", receipt["rollback"])
	require.Equal(t, false, receipt["account_committed"])
}

// With real panes, too: a target that comes up at its input box, and one whose
// process ends right after its start.
func TestSwitchTargetScreen_RealPanes(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for name, tc := range map[string]struct {
		start    func(t *testing.T, inst *Instance)
		screen   string
		starts   []string
		stored   string
		reason   any
		rollback any
	}{
		"input box": {
			start: func(t *testing.T, inst *Instance) {
				target, _ := startKeyLogPane(t, "claude", claudeSwitchFrame(""))
				inst.tmuxSession = target.tmuxSession
			},
			screen: "input_box", starts: []string{"personal"}, stored: "personal",
		},
		"ended": {
			start: func(t *testing.T, inst *Instance) {
				target := NewInstanceWithTool("target-ends", t.TempDir(), "claude")
				target.tmuxSession.RunCommandAsInitialProcess = true // as Claude runs: the pane ends with it
				require.NoError(t, target.tmuxSession.Start("sleep 1"))
				t.Cleanup(func() { _ = target.tmuxSession.Kill() })
				inst.tmuxSession = target.tmuxSession
			},
			screen: "gone", starts: []string{"personal", "work"}, stored: "work", reason: "target_gone", rollback: "source_started",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSwitchLeftoverFixture(t)
			storage := newTestStorage(t)
			inst := storedRunningClaude(t, f, storage, "real-target")
			nativeSwitchTargetPane = productionSwitchTargetPane
			t.Cleanup(func() { nativeSwitchTargetPane = func(*Instance) switchTargetPane { return nil } })
			var starts []string
			nativeSwitchStart = func(i *Instance) error { // the fixture restores it
				starts = append(starts, i.Account)
				if i.Account == "personal" {
					tc.start(t, i)
					return nil
				}
				return i.tmuxSession.Start("sleep 60")
			}
			result, err := ExecuteHarnessSwitch(f.cfg, inst, HarnessSwitchOptions{Target: recordOnlyTarget("personal"), Storage: storage})
			progress := jsonFields(t, HarnessSwitchProgressFor(result, err))
			require.Equal(t, tc.screen, progress["target_screen"])
			require.Equal(t, tc.reason, progress["reason_code"])
			require.Equal(t, tc.rollback, progress["rollback"])
			require.Equal(t, tc.reason != nil, err != nil)
			require.Equal(t, tc.starts, starts)
			require.Equal(t, tc.stored, recordOnlyStoredRow(t, storage, inst.ID).Account)
		})
	}
}
