package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SetPathWithoutClaude sets PATH, for the rest of the test, to the current
// PATH without the directories under home and without any directory that holds
// a claude, so the only claude a spawn can find is the stand-in the test
// installs (in home's ~/.local/bin, which the spawn adds to PATH).
func SetPathWithoutClaude(t testing.TB, home string) {
	t.Helper()
	var keep []string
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
