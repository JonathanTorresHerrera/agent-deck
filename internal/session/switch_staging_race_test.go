package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Comparing a large transcript takes seconds. A source can be deleted, replaced
// or cut short in that time, after its own check, and then the staged copy may
// be all that is left. Each source is checked again right before the removal.
func TestSwitchStaging_ASourceLostDuringTheComparisonKeepsTheCopy(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(t *testing.T, source, sidecar string)
		removed bool
	}{
		"transcript deleted": {change: func(t *testing.T, source, _ string) { require.NoError(t, os.Remove(source)) }},
		"sidecar deleted":    {change: func(t *testing.T, _, sidecar string) { require.NoError(t, os.Remove(sidecar)) }},
		"transcript replaced by another file": {change: func(t *testing.T, source, _ string) {
			data, err := os.ReadFile(source)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(source+".new", data, 0o600))
			require.NoError(t, os.Rename(source+".new", source))
		}},
		"transcript cut short": {change: func(t *testing.T, source, _ string) { require.NoError(t, os.Truncate(source, 10)) }},
		"transcript grew":      {change: func(*testing.T, string, string) {}, removed: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := stagingSwitches["claude"](t, "race")
			sidecar := filepath.Join(filepath.Dir(s.source), leftoverSID, "subagents", "agent-1.jsonl")
			_, failed := s.failAfterStaging(t)
			before := folder(t, failed.StageDir)

			calls := 0
			old := afterStageCompare
			t.Cleanup(func() { afterStageCompare = old })
			afterStageCompare = func() {
				calls++
				if tc.removed {
					s.write(t, s.line("a running session writes"))
				} else {
					tc.change(t, s.source, sidecar)
				}
			}

			_ = s.run()
			requireArchived(t, s.inst.ID, 1)
			require.Equal(t, 1, calls, "the copy was compared before this")
			if tc.removed {
				require.NoDirExists(t, failed.StageDir)
			} else {
				require.Equal(t, before, folder(t, failed.StageDir))
			}
		})
	}
}
