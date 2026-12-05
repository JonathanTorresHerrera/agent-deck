package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// NewHome runs the startup log maintenance on its own goroutine, and that
// goroutine reads HOME and the XDG dirs. A test that builds a Home must not
// leave it running: it would read the environment after the test restored
// it. Under test, the maintenance has run when NewHome returns.
func TestNewHome_WaitsForTheStartupLogMaintenanceUnderTest(t *testing.T) {
	home := setXDGTestHome(t)
	// NewHome makes its database the global one when none is set: put the
	// global back before this test's home is removed.
	prevDB := statedb.GetGlobal()
	t.Cleanup(func() { statedb.SetGlobal(prevDB) })
	writeXDGTestConfig(t, home, "[logs]\nmax_size_mb = 1\nmax_lines = 10\nremove_orphans = false\n")
	logDir := tmux.LogDir()
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A million short lines: truncating them takes far longer than the rest
	// of NewHome.
	big := filepath.Join(logDir, "big.log")
	if err := os.WriteFile(big, []byte(strings.Repeat("line\n", 1<<20)), 0o600); err != nil {
		t.Fatal(err)
	}

	h := NewHome()
	t.Cleanup(func() {
		if h.storage != nil {
			_ = h.storage.Close()
		}
	})
	info, err := os.Stat(big)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() >= 1<<20 {
		t.Errorf("NewHome returned before its startup log maintenance ran: the log is still %d bytes", info.Size())
		// Let the maintenance finish before the test restores the environment.
		tuiWaitFor(t, "the startup log maintenance to truncate the log", func() bool {
			fi, err := os.Stat(big)
			return err == nil && fi.Size() < 1<<20
		})
	}
}
