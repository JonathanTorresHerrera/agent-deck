package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startAntigravityPaneInstance(t *testing.T, name string) *Instance {
	t.Helper()
	inst := NewInstanceWithTool(name, t.TempDir(), "shell")
	inst.Command = "sleep 30"
	if err := inst.Start(); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	// Clear startup grace so UpdateStatus evaluates hooks directly.
	inst.mu.Lock()
	inst.lastStartTime = time.Now().Add(-10 * time.Second)
	inst.Tool = "antigravity"
	inst.mu.Unlock()
	return inst
}

// TestIssue3416_AntigravityHookStatus_RegistryAndDebounce verifies that
// antigravity is registered in HookStatusTool, IsAntigravityCompatible,
// tmux-flip debouncing, and terminal hook transitions.
func TestIssue3416_AntigravityHookStatus_RegistryAndDebounce(t *testing.T) {
	for _, variant := range []string{"antigravity", "ANTIGRAVITY", " antigravity "} {
		if !HookStatusTool(variant) {
			t.Errorf("HookStatusTool(%q) = false, want true", variant)
		}
		if !IsAntigravityCompatible(variant) {
			t.Errorf("IsAntigravityCompatible(%q) = false, want true", variant)
		}
	}
	if !shouldDebounceTmuxFlipForTool("antigravity") {
		t.Errorf("shouldDebounceTmuxFlipForTool(%q) = false, want true", "antigravity")
	}

	// Custom tool compatible_with = "antigravity" should inherit compatibility.
	customLookup := func(name string) *ToolDef {
		switch name {
		case "agy-custom":
			return &ToolDef{CompatibleWith: "antigravity", Command: "/opt/bin/custom-agy"}
		case "agy-direct":
			return &ToolDef{Command: "/opt/bin/agy --model fast"}
		default:
			return nil
		}
	}
	if !antigravityCompatible("agy-custom", customLookup) {
		t.Error("antigravityCompatible(agy-custom) = false, want true")
	}
	if !antigravityCompatible("agy-direct", customLookup) {
		t.Error("antigravityCompatible(agy-direct) = false, want true")
	}
	if antigravityCompatible("other", customLookup) {
		t.Error("antigravityCompatible(other) = true, want false")
	}

	now := time.Now()
	for _, ev := range []string{"Stop", "PermissionRequest", "Notification"} {
		cand, ok := terminalHookTransitionCandidate("antigravity", &HookStatus{
			Status:    "waiting",
			Event:     ev,
			UpdatedAt: now,
		})
		if !ok || cand.ToStatus != "waiting" {
			t.Errorf("terminalHookTransitionCandidate(antigravity, %q) = (%+v, %v), want ok waiting", ev, cand, ok)
		}
	}
	if _, ok := terminalHookTransitionCandidate("antigravity", &HookStatus{
		Status:    "waiting",
		Event:     "SessionStart",
		UpdatedAt: now,
	}); ok {
		t.Errorf("terminalHookTransitionCandidate(antigravity, SessionStart) = true, want false")
	}
}

// TestIssue3416_AntigravityLaunchExportsInstanceID verifies that Antigravity's
// launch command exports AGENTDECK_INSTANCE_ID and AGENTDECK_PROFILE before
// execing agy (or a custom wrapper) so lifecycle hooks inherit them even under
// RunCommandAsInitialProcess.
func TestIssue3416_AntigravityLaunchExportsInstanceID(t *testing.T) {
	inst := NewInstanceWithTool("agy-env-3416", t.TempDir(), "antigravity")
	inst.Command = "/opt/bin/antigravity-wrapper --model gemini-4-neon-high"
	cmd := inst.buildAntigravityCommand(inst.Command)
	wantID := "export AGENTDECK_INSTANCE_ID=" + inst.ID + ";"
	if !strings.Contains(cmd, wantID) {
		t.Fatalf("buildAntigravityCommand() = %q, want %q", cmd, wantID)
	}
	if !strings.Contains(cmd, "export AGENTDECK_PROFILE=") {
		t.Fatalf("buildAntigravityCommand() = %q, want AGENTDECK_PROFILE export", cmd)
	}
	if !strings.Contains(cmd, inst.Command) {
		t.Fatalf("buildAntigravityCommand() = %q, want wrapped command %q", cmd, inst.Command)
	}
}

// TestIssue3416_Property_AntigravityHookStatusParityWithClaude is a
// property-style parity test verifying that for every lifecycle hook status,
// acknowledgment state, and freshness state, an antigravity session's cold-load
// and hook fast-path status matches a claude session identically.
func TestIssue3416_Property_AntigravityHookStatusParityWithClaude(t *testing.T) {
	skipIfNoTmuxBinary(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_DECK_HOME", "")
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}

	cases := []struct {
		name         string
		hookStatus   string
		hookEvent    string
		acknowledged bool
		wantStatus   Status
		wantHook     string
		wantFresh    bool
	}{
		{"UserPromptSubmit running", "running", "UserPromptSubmit", false, StatusRunning, "running", true},
		{"PreInvocation running", "running", "PreInvocation", false, StatusRunning, "running", true},
		{"Stop waiting unack", "waiting", "Stop", false, StatusWaiting, "waiting", true},
		{"Stop waiting ack -> idle", "waiting", "Stop", true, StatusIdle, "waiting", true},
		{"SessionStart waiting", "waiting", "SessionStart", false, StatusWaiting, "waiting", true},
		{"SessionEnd dead -> error", "dead", "SessionEnd", false, StatusError, "dead", true},
	}

	inst := startAntigravityPaneInstance(t, "test-agy-hook-3416")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Reset in-memory hook fields to simulate fresh CLI / cold-load read.
			inst.mu.Lock()
			inst.hookStatus = ""
			inst.hookEvent = ""
			inst.hookSessionID = ""
			inst.hookLastUpdate = time.Time{}
			inst.lastIdleCheck = time.Time{}
			inst.Status = StatusIdle
			if tc.acknowledged {
				inst.tmuxSession.Acknowledge()
			} else {
				inst.tmuxSession.ResetAcknowledged()
			}
			inst.mu.Unlock()

			raw, _ := json.Marshal(map[string]any{
				"status":     tc.hookStatus,
				"session_id": "x",
				"event":      tc.hookEvent,
				"ts":         time.Now().Unix(),
			})
			if err := os.WriteFile(filepath.Join(hooksDir, inst.ID+".json"), raw, 0o600); err != nil {
				t.Fatalf("write hook file: %v", err)
			}

			RefreshInstancesForCLIStatus([]*Instance{inst})
			if err := inst.UpdateStatus(); err != nil {
				t.Fatalf("UpdateStatus: %v", err)
			}

			gotHook, gotFresh := inst.GetHookStatus()
			if gotHook != tc.wantHook || gotFresh != tc.wantFresh {
				t.Fatalf("GetHookStatus() = (%q, %v), want (%q, %v)", gotHook, gotFresh, tc.wantHook, tc.wantFresh)
			}
			if got := inst.GetStatusThreadSafe(); got != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", got, tc.wantStatus)
			}
		})
	}
}

// TestAntigravityStopHookWithBackgroundTaskStaysRunning verifies that when an
// Antigravity session emits a Stop hook ("waiting") while its live footer still
// reports running background tasks ("· N task(s) · /tasks"), the hook fast path
// probes BackgroundWorkPending and keeps the session StatusRunning.
func TestAntigravityStopHookWithBackgroundTaskStaysRunning(t *testing.T) {
	skipIfNoTmuxBinary(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AGENT_DECK_HOME", "")
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}

	inst := NewInstanceWithTool("test-agy-bg-task", t.TempDir(), "shell")
	// Print a live Antigravity pane with a running background task and hold open.
	inst.Command = `sh -c 'printf "● [20:57:10] pytest -q... running\n────────────────\n>\n────────────────\n? for shortcuts   auto · Gemini 4 Neon · high · 1 task · /tasks\n"; sleep 30'`
	if err := inst.Start(); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })

	inst.mu.Lock()
	inst.lastStartTime = time.Now().Add(-10 * time.Second)
	inst.Tool = "antigravity"
	inst.tmuxSession.SetAntigravityCompatible(true)
	inst.mu.Unlock()

	// Wait briefly until the printed frame appears in the pane.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pane, err := inst.tmuxSession.CapturePaneFresh(); err == nil && strings.Contains(pane, "1 task") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	raw, _ := json.Marshal(map[string]any{
		"status":     "waiting",
		"session_id": "x",
		"event":      "Stop",
		"ts":         time.Now().Unix(),
	})
	if err := os.WriteFile(filepath.Join(hooksDir, inst.ID+".json"), raw, 0o600); err != nil {
		t.Fatalf("write hook file: %v", err)
	}

	RefreshInstancesForCLIStatus([]*Instance{inst})
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if got := inst.GetStatusThreadSafe(); got != StatusRunning {
		t.Fatalf("Status with Stop hook + 1 background task = %q, want %q", got, StatusRunning)
	}
}
