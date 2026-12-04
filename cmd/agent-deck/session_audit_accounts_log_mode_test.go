//go:build !windows

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// appendProcessAccountLogNotes appends the line of one audited session to the
// --log file at path, as `session audit-accounts --log <path>` does, and
// returns what the append printed on stderr, then its error.
func appendProcessAccountLogNotes(t *testing.T, path string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	orig := os.Stderr
	func() {
		os.Stderr = w
		defer func() {
			os.Stderr = orig
			_ = w.Close()
		}()
		err = appendProcessAccountLog(path, []session.AccountAuditRow{{ID: "s-1", Account: "work"}}, time.Now())
	}()
	notes, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(notes), err
}

// The --log lines name each session's account and config dirs. An existing
// --log file whose mode is broader than 0600 is made 0600 before anything is
// appended to it, one line on stderr says so, and the lines already in the
// file stay.
func TestProcessAccountLogTightensABroaderExistingFile(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o666, 0o700} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "process-accounts.jsonl")
			if err := os.WriteFile(path, []byte(`{"earlier":true}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			// Chmod, not WriteFile's mode: the umask can narrow that one.
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}

			notes, err := appendProcessAccountLogNotes(t, path)

			if err != nil {
				t.Fatalf("append to a %04o log: %v", mode, err)
			}
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := fi.Mode().Perm(); got != 0o600 {
				t.Errorf("log mode after the append = %04o; want 0600", got)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			if len(lines) != 2 || lines[0] != `{"earlier":true}` || !strings.Contains(lines[1], `"session_id":"s-1"`) {
				t.Errorf("log = %q; want the earlier line, then the new one", data)
			}
			old := fmt.Sprintf("%04o", mode)
			if strings.Count(notes, "\n") != 1 || !strings.HasSuffix(notes, "\n") ||
				!strings.Contains(notes, path) || !strings.Contains(notes, old) || !strings.Contains(notes, "0600") {
				t.Errorf("stderr = %q; want one line that names %s, its mode %s and 0600", notes, path, old)
			}
		})
	}
}

// A --log file whose mode is 0600 or narrower, a new one, and a path that is
// not a regular file (a named pipe here, as a terminal or /dev/stdout would
// be) keep the mode they have, and nothing is printed about them.
func TestProcessAccountLogLeavesOtherModesAlone(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o200} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "process-accounts.jsonl")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}

			notes, err := appendProcessAccountLogNotes(t, path)

			requireProcessAccountLogUntouched(t, path, mode, notes, err)
		})
	}

	t.Run("new file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "process-accounts.jsonl")

		notes, err := appendProcessAccountLogNotes(t, path)

		if err != nil || notes != "" {
			t.Fatalf("append to a new log: error %v, stderr %q; want neither", err, notes)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm&^0o600 != 0 {
			t.Errorf("new log mode = %04o; want 0600 or narrower", perm)
		}
	})

	t.Run("named pipe", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "process-accounts.fifo")
		if err := syscall.Mkfifo(path, 0o644); err != nil {
			t.Skipf("no named pipe on this disk: %v", err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		// A read end that waits for no writer, so the append's open for
		// writing returns at once.
		reader, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Close() }()

		notes, err := appendProcessAccountLogNotes(t, path)

		requireProcessAccountLogUntouched(t, path, 0o644, notes, err)
		// Bounded, in case the append left its write end open.
		_ = reader.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := io.ReadAll(reader)
		if err != nil || !strings.Contains(string(line), `"session_id":"s-1"`) {
			t.Errorf("the named pipe got %q (read error %v); want the session's line", line, err)
		}
	})
}

// requireProcessAccountLogUntouched fails t unless the append returned no
// error, printed nothing on stderr and left path at mode.
func requireProcessAccountLogUntouched(t *testing.T, path string, mode os.FileMode, notes string, err error) {
	t.Helper()
	if err != nil || notes != "" {
		t.Fatalf("append: error %v, stderr %q; want neither", err, notes)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != mode {
		t.Errorf("mode after the append = %04o; want %04o, as it was", got, mode)
	}
}
