package session

import "testing"

// Claude starts a turn without a UserPromptSubmit hook when a background task
// or a teammate reports back. The hook on disk is then still the previous
// turn's Stop, which the hook fast path trusts for two minutes. The pane shows
// the running turn: the mode footer carries the interrupt hint.
const claudeLiveTurnAfterStopPane = "● The navigation tests are updated.\n" +
	"\n" +
	"· Levitating… (49s · ↓ 398 tokens)\n" +
	"\n" +
	"──────────────────────────────────────────────────────────── work ─\n" +
	"> \n" +
	"────────────────────────────────────────────────────────────────────\n" +
	"  [p] u@host:/x | [Opus 5.6] ctx:41% in:408.7k out:1.1k\n" +
	"  ⏵⏵ bypass permissions on · esc to interrupt · ← 3 agents\n" +
	"  ● main\n" +
	"  ( ) nav-tests  Navigation and access tests\n"

func TestStopHook_LiveTurnInPaneStaysRunning(t *testing.T) {
	inst, cleanup := startHookLagInstance(t, "live-after-stop", claudeLiveTurnAfterStopPane)
	defer cleanup()
	writeHookLagStopFile(t, inst.ID)
	if status, _ := cliPass(t, inst); status != StatusRunning {
		t.Fatalf("Stop hook + footer with the interrupt hint = %q, want running", status)
	}
}

// The counterpart: the same Stop hook over a finished frame is waiting.
func TestStopHook_FinishedTurnInPaneIsWaiting(t *testing.T) {
	inst, cleanup := startHookLagInstance(t, "idle-after-stop", auditConductorIdlePane)
	defer cleanup()
	writeHookLagStopFile(t, inst.ID)
	if status, _ := cliPass(t, inst); status != StatusWaiting {
		t.Fatalf("Stop hook + finished frame = %q, want waiting", status)
	}
}
