package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// These tests run the real process-account probe, with none of its seams
// replaced, against a live tmux pane whose process is a real program named
// claude: a copy of sleep, started with the CLAUDE_CONFIG_DIR of an account.

// copiedClaude copies a real program that waits (sleep) to <tmp>/bin/claude
// and returns its path. Run by that path, its argv[0] names claude, which is
// what the probe takes for Claude itself.
func copiedClaude(t *testing.T) string {
	t.Helper()
	src, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary to copy")
	}
	if resolved, err := filepath.EvalSymlinks(src); err == nil {
		src = resolved
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(bin, "claude")
	if err := os.WriteFile(claude, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return claude
}

// startLiveClaudePane starts inst's tmux session with the copied claude as the
// pane's process, given CLAUDE_CONFIG_DIR=configDir. The pane is started
// directly, not through Start, so no spawn path runs and nothing else writes
// the session.
func startLiveClaudePane(t *testing.T, inst *Instance, configDir string) {
	t.Helper()
	skipIfNoTmuxBinary(t)
	if !procFSReadable() {
		t.Skip("reads /proc")
	}
	claude := copiedClaude(t)
	ts := inst.GetTmuxSession()
	ts.RunCommandAsInitialProcess = true
	if err := ts.Start(fmt.Sprintf("exec env CLAUDE_CONFIG_DIR=%q %q 3600", configDir, claude)); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = ts.Kill() })
}

// requireLiveMatch checks a verdict the probe formed by looking at the live
// pane: it found the copied claude, read its environment and compared, and the
// process runs on the account it was started on.
func requireLiveMatch(t *testing.T, v ProcessAccountVerdict, work string) {
	t.Helper()
	if !v.Known || !v.Match || v.PID <= 0 || v.ExpectedConfigDir != work || v.EffectiveConfigDir != work {
		t.Fatalf("verdict = %+v; want a known match on the live claude under %s", v, work)
	}
}

// The probe reads a session's fields only where that is safe: on the goroutine
// that owns the session's unlocked fields, and under the session's lock for
// the fields other goroutines write. The subtests run the real probe against a
// live pane while the fields it reads are written with the values they already
// hold: Tool, Command, Account and Title. Only -race can fail them.
//
// The writers take no lock the probe also takes, and start no process: the
// race detector orders the two goroutines by any lock both take, which would
// hide a read that is not safe.
func TestProcessAccountProbe_ReadsTheSessionOnlyWhereItMay(t *testing.T) {
	home, work, personal := probeAccountsFixture(t, "")
	inst := probeInstance(home, "work")
	startLiveClaudePane(t, inst, work)
	requireLiveMatch(t, ProbeProcessAccount(inst, 5*time.Second), work)
	title, command := inst.Title, inst.Command

	// The TUI's shape: its UI goroutine owns the session. It prepares the
	// probe, then edits the session while Observe looks at the process on
	// another goroutine. SetField writes the tool and the command without the
	// session's lock; the account and the title are written under it.
	t.Run("observe_while_the_owner_edits", func(t *testing.T) {
		for round := 0; round < 3; round++ {
			observed := make(chan ProcessAccountVerdict, 1)
			p := PrepareProcessAccountProbe(inst)
			go func() { observed <- p.Observe(0) }()
			var v ProcessAccountVerdict
			for waiting := true; waiting; {
				for _, edit := range [][2]string{{FieldTool, "claude"}, {FieldCommand, command}} {
					if _, _, err := SetField(inst, edit[0], edit[1], nil); err != nil {
						t.Fatalf("SetField(%s): %v", edit[0], err)
					}
				}
				inst.setAccountThreadSafe("work")
				inst.SetTitleThreadSafe(title)
				select {
				case v = <-observed:
					waiting = false
				case <-time.After(100 * time.Microsecond):
				}
			}
			requireLiveMatch(t, v, work)
		}
	})

	// A spawn's shape: the goroutine that spawned the session probes it while
	// other goroutines write the fields they may write, under the lock.
	t.Run("probe_while_others_write_under_the_lock", func(t *testing.T) {
		stop := writeUnderTheLock(func() {
			inst.SetToolThreadSafe("claude")
			inst.setAccountThreadSafe("work")
			inst.SetTitleThreadSafe(title)
		})
		defer stop()
		for n := 0; n < 3; n++ {
			requireLiveMatch(t, ProbeProcessAccount(inst, 0), work)
		}
	})

	// The check after a spawn logs which tool it checked.
	t.Run("spawn_check_reads_the_tool_under_the_lock", func(t *testing.T) {
		stubProcessAccountProbe(t, func(*Instance) ProcessAccountVerdict { return spawnMismatchVerdict(work, personal) })
		stop := writeUnderTheLock(func() { inst.SetToolThreadSafe("claude") })
		defer stop()
		for n := 0; n < 20; n++ {
			if err := inst.checkProcessAccountAfterSpawn(); !errors.Is(err, ErrProcessAccountMismatch) {
				t.Fatalf("checkProcessAccountAfterSpawn() = %v; want the mismatch", err)
			}
		}
	})
}

// writeUnderTheLock runs write on another goroutine, every 100µs, until the
// returned stop is called.
func writeUnderTheLock(write func()) (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			write()
			select {
			case <-quit:
				return
			case <-time.After(100 * time.Microsecond):
			}
		}
	}()
	return func() { close(quit); <-done }
}
