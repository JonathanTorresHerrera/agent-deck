package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Comparing a large transcript takes seconds. A source can be lost or rewritten
// in that time, after its own check, and then the staged copy may be all that is
// left. So any change to a source during the comparison keeps the copy, even
// growth: a file that was rewritten can end up longer too. Linux can also give
// a recreated file its old inode number, so being the same file isn't enough.
func TestSwitchStaging_AnyChangeDuringTheComparisonKeepsTheCopy(t *testing.T) {
	rewrite := func(t *testing.T, path, content string) {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	read := func(t *testing.T, path string) string {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(data)
	}
	for name, change := range map[string]func(t *testing.T, s stagingSwitch, sidecar string){
		"transcript deleted": func(t *testing.T, s stagingSwitch, _ string) { require.NoError(t, os.Remove(s.source)) },
		"transcript cut short": func(t *testing.T, s stagingSwitch, _ string) {
			require.NoError(t, os.Truncate(s.source, 10))
		},
		"transcript replaced by an identical file": func(t *testing.T, s stagingSwitch, _ string) {
			info, err := os.Stat(s.source)
			require.NoError(t, err)
			rewrite(t, s.source+".new", read(t, s.source))
			require.NoError(t, os.Chtimes(s.source+".new", info.ModTime(), info.ModTime()))
			require.NoError(t, os.Rename(s.source+".new", s.source))
		},
		"transcript overwritten, same size": func(t *testing.T, s stagingSwitch, _ string) {
			rewrite(t, s.source, strings.Repeat("x", len(read(t, s.source))))
		},
		"transcript rewritten, longer": func(t *testing.T, s stagingSwitch, _ string) {
			rewrite(t, s.source, strings.Repeat("x", len(read(t, s.source))+100))
		},
		"transcript grew, same modified time": func(t *testing.T, s stagingSwitch, _ string) {
			info, err := os.Stat(s.source)
			require.NoError(t, err)
			s.write(t, s.line("a running session writes"))
			require.NoError(t, os.Chtimes(s.source, info.ModTime(), info.ModTime()))
		},
		"sidecar deleted": func(t *testing.T, _ stagingSwitch, sidecar string) { require.NoError(t, os.Remove(sidecar)) },
		"sidecar overwritten, same size": func(t *testing.T, _ stagingSwitch, sidecar string) {
			rewrite(t, sidecar, strings.Repeat("x", len(read(t, sidecar))))
		},
		"sidecar deleted and recreated, same size": func(t *testing.T, _ stagingSwitch, sidecar string) {
			size := len(read(t, sidecar))
			require.NoError(t, os.Remove(sidecar))
			rewrite(t, sidecar, strings.Repeat("x", size))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "race")
			sidecar := filepath.Join(filepath.Dir(s.source), leftoverSID, "subagents", "agent-1.jsonl")
			_, failed := s.failAfterStaging(t)
			before := folder(t, failed.StageDir)
			for _, path := range []string{s.source, sidecar} {
				written := time.Now().Add(-time.Hour) // so that any write shows
				require.NoError(t, os.Chtimes(path, written, written))
			}

			calls := 0
			old := afterStageCompare
			t.Cleanup(func() { afterStageCompare = old })
			afterStageCompare = func() {
				calls++
				change(t, s, sidecar)
			}

			_ = s.run()
			requireArchived(t, s.inst.ID, 1)
			require.Equal(t, 1, calls, "the change must come after the comparison")
			require.Equal(t, before, folder(t, failed.StageDir))
		})
	}
}

// The folder that was compared is the only one that may be removed. Another
// folder that has taken its path, directly or through a link, must stay.
func TestSwitchStaging_AFolderSwappedDuringTheComparisonIsNotRemoved(t *testing.T) {
	for name, swap := range map[string]func(t *testing.T, stage, elsewhere string){
		"for another folder": func(t *testing.T, stage, elsewhere string) {
			require.NoError(t, os.Rename(stage, stage+"-moved"))
			require.NoError(t, os.Rename(filepath.Join(elsewhere, filepath.Base(stage)), stage))
		},
		"through a link to another staging folder": func(t *testing.T, stage, elsewhere string) {
			root := filepath.Dir(stage)
			require.NoError(t, os.Rename(root, root+"-moved"))
			require.NoError(t, os.Symlink(elsewhere, root))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "swapped")
			_, failed := s.failAfterStaging(t)
			// Next to the staging folder, so that it can be renamed into place.
			elsewhere := filepath.Join(filepath.Dir(filepath.Dir(failed.StageDir)), "elsewhere")
			other := filepath.Join(elsewhere, filepath.Base(failed.StageDir), "not-this-copy.jsonl")
			require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o700))
			require.NoError(t, os.WriteFile(other, []byte("kept\n"), 0o600))

			old := afterStageCompare
			t.Cleanup(func() { afterStageCompare = old })
			afterStageCompare = func() { swap(t, failed.StageDir, elsewhere) }

			_ = s.run()
			requireArchived(t, s.inst.ID, 1)
			require.FileExists(t, filepath.Join(failed.StageDir, "not-this-copy.jsonl"))
		})
	}
}
