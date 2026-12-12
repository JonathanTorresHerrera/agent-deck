package main

import (
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestIssue3416_HookHandlerPreInvocationAndAntigravityShow reproduces the
// #3416 CLI flow: pipe a hook event (UserPromptSubmit / PreInvocation) into
// hook-handler with AGENTDECK_INSTANCE_ID set, then refresh and inspect an
// antigravity session's hook status.
func TestIssue3416_HookHandlerPreInvocationAndAntigravityShow(t *testing.T) {
	if got := mapEventToStatus("PreInvocation"); got != "running" {
		t.Fatalf("mapEventToStatus(PreInvocation) = %q, want %q", got, "running")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AGENT_DECK_HOME", "")

	inst := session.NewInstanceWithTool("agy-status-probe", home, "antigravity")
	t.Setenv("AGENTDECK_INSTANCE_ID", inst.ID)
	t.Setenv("AGENTDECK_TOOL", "antigravity")

	origStdin := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = origStdin })

	if _, err := w.WriteString(`{"hook_event_name":"UserPromptSubmit","session_id":"x"}` + "\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	_ = w.Close()

	handleHookHandler()
	_ = r.Close()

	session.RefreshInstancesForCLIStatus([]*session.Instance{inst})
	hookStatus, fresh := inst.GetHookStatus()
	if hookStatus != "running" || !fresh {
		t.Fatalf("after UserPromptSubmit hook-handler: GetHookStatus() = (%q, %v), want (%q, true)",
			hookStatus, fresh, "running")
	}

	r2, w2, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe 2: %v", err)
	}
	os.Stdin = r2
	if _, err := w2.WriteString(strings.TrimSpace(`{"hook_event_name":"PreInvocation","session_id":"x"}`) + "\n"); err != nil {
		t.Fatalf("write stdin 2: %v", err)
	}
	_ = w2.Close()

	handleHookHandler()
	_ = r2.Close()

	inst2 := session.NewInstanceWithTool("agy-status-probe-2", home, "antigravity")
	inst2.ID = inst.ID
	session.RefreshInstancesForCLIStatus([]*session.Instance{inst2})
	hookStatus2, fresh2 := inst2.GetHookStatus()
	if hookStatus2 != "running" || !fresh2 {
		t.Fatalf("after PreInvocation hook-handler: GetHookStatus() = (%q, %v), want (%q, true)",
			hookStatus2, fresh2, "running")
	}
}
