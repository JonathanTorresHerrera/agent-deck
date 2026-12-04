package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A host can install claude and tmux in one directory. Dropping that directory
// to hide its claude must not take tmux off PATH: the tests that filter PATH
// this way start their sessions with tmux.
func TestSetPathWithoutClaude_KeepsTmuxThatSharesADirWithClaude(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not available")
	}
	if tmux, err = filepath.EvalSymlinks(tmux); err != nil {
		t.Fatal(err)
	}
	home, shared := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(shared, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tmux, filepath.Join(shared, "tmux")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shared)

	SetPathWithoutClaude(t, home)

	if got, err := exec.LookPath("claude"); err == nil {
		t.Errorf("claude is still found, at %s, on the filtered PATH %q", got, os.Getenv("PATH"))
	}
	got, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatalf("tmux is not on the filtered PATH %q: %v; want it kept", os.Getenv("PATH"), err)
	}
	if resolved, err := filepath.EvalSymlinks(got); err != nil || resolved != tmux {
		t.Errorf("tmux on the filtered PATH is %s (resolves to %q, %v); want the tmux the test runs, %s", got, resolved, err, tmux)
	}
}
