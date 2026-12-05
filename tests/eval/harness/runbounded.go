package harness

import (
	"bytes"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

// RunBounded starts cmd in its own process group, captures combined
// stdout+stderr, and guarantees the process AND its children are killed within
// timeout. It returns captured output and whether the deadline fired, including
// when the parent exited successfully but a child kept an output pipe open.
//
// This exists for invocations that may launch the agent-deck TUI. The TUI
// never exits on its own in a non-PTY harness, so a plain cmd.CombinedOutput()
// blocks until the Go test timeout (default 10m, eval 6m) and then leaks the
// reparented agent-deck process — and any tmux sessions it spawned — past the
// test. Observed in the wild as orphaned `agent-deck -g work --select beta`
// processes lingering from agent-deck-eval-bin temp dirs. Setpgid + a
// group-wide SIGKILL on timeout closes that leak.
func RunBounded(cmd *exec.Cmd, timeout time.Duration) ([]byte, bool) {
	var buf bytes.Buffer
	// Stdout == Stderr (same writer) makes os/exec reuse a single child fd and
	// a single copy goroutine, so concurrent writes can't race the buffer —
	// the same guarantee cmd.CombinedOutput() relies on.
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	// Own process group so we can signal the whole tree (the TUI plus any
	// children it forks) with a single kill(-pgid).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(&buf, "\n[RunBounded] start error: %v", err)
		return buf.Bytes(), false
	}
	// Record only the process this invocation actually started. Never derive a
	// process-group target from an unchecked or subsequently replaced handle.
	spawnedPID := cmd.Process.Pid

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timedOut := false
	select {
	case <-done:
		// Exited on its own before the deadline.
	case <-time.After(timeout):
		timedOut = true
		// SIGKILL the whole process group (negative pid), then reap so the
		// copy goroutine finishes and buf is safe to read.
		if spawnedPID > 1 {
			_ = syscall.Kill(-spawnedPID, syscall.SIGKILL)
		}
		<-done
	}
	return buf.Bytes(), timedOut
}
