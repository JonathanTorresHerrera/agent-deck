package session

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCodexSwitchReconcileFailureRestoresRuntimeHome(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		name := "unpinned"
		if pinned {
			name = "previously-pinned"
		}
		t.Run(name, func(t *testing.T) {
			inst, configuredHome := newCodexGateInstance(t)
			priorHome := ""
			if pinned {
				priorHome = filepath.Join(filepath.Dir(configuredHome), "prior-runtime")
			}
			inst.runtimeCodexHome = priorHome
			inst.CodexSessionID = uniqueSID(t)
			priorID, priorAccount := inst.CodexSessionID, inst.Account
			liveHome := filepath.Join(filepath.Dir(configuredHome), "live-runtime")
			paths := []string{
				writeRollout(t, liveHome, uniqueSID(t), inst.ProjectPath, "", "", time.Now()),
				writeRollout(t, liveHome, uniqueSID(t), inst.ProjectPath, "", "", time.Now()),
			}
			stubCodexPaneOpenPaths(t, paths, nil)
			require.Equal(t, liveHome, codexProcessHome(inst), "fixture must discover a different runtime home")

			// Both live user rollouts share a home, so reconciliation first
			// installs that home and then refuses the ambiguous identity.
			preview := &SwitchPreview{TargetAccount: "work"}
			result, err := executeNativeCodexSwitch(nil, inst, preview, HarnessSwitchOptions{NoStart: true}, "", nil)
			require.ErrorContains(t, err, "ambiguous Codex session ID")
			require.Nil(t, result)
			require.Equal(t, priorHome, inst.runtimeCodexHome)
			require.Equal(t, priorID, inst.CodexSessionID)
			require.Equal(t, priorAccount, inst.Account)
			// A later launch/export without live evidence must use the original
			// home, rather than the pin from the refused reconciliation.
			stubCodexPaneOpenPaths(t, nil, nil)
			if pinned {
				require.Equal(t, priorHome, inst.ResolvedCodexHome())
			} else {
				require.Equal(t, configuredHome, inst.ResolvedCodexHome())
			}
		})
	}
}
