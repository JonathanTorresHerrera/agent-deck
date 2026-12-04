package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SetPathWithoutClaude sets PATH, for the rest of the test, to the current
// PATH without the directories under home and without any directory that holds
// a claude, so the only claude a spawn can find is the stand-in the test
// installs (in home's ~/.local/bin, which the spawn adds to PATH). A directory
// dropped for its claude may also hold the tmux the test runs, so tmux is first
// linked into a directory of its own, which leads the new PATH.
func SetPathWithoutClaude(t testing.TB, home string) {
	t.Helper()
	var keep []string
	if tmux, err := exec.LookPath("tmux"); err == nil {
		abs, err := filepath.Abs(tmux)
		if err != nil {
			t.Fatalf("resolve tmux %s: %v", tmux, err)
		}
		dir := t.TempDir()
		if err := os.Symlink(abs, filepath.Join(dir, "tmux")); err != nil {
			t.Fatalf("link tmux into a directory of its own: %v", err)
		}
		keep = append(keep, dir)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || strings.HasPrefix(dir, home) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "claude")); err == nil {
			continue
		}
		keep = append(keep, dir)
	}
	t.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
}
