package session

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// CI-only: synthetic homes and stubbed pane observations, with no live pane.

// A legacy session_meta header without an ID is accepted by the cached
// resolver, status and export. The replacement pane's readiness observer must
// accept the same exact-filename rollout, while a contradictory ID or a child
// header stays refused.
func TestCodexNativeResumeLegacyOmittedID(t *testing.T) {
	for _, mode := range []string{"matching", "omitted_id", "legacy_empty_payload", "contradictory_id", "omitted_id_exec", "omitted_id_subagent"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			id := uniqueSID(t)
			f.inst.CodexSessionID, f.inst.runtimeCodexHome = id, f.home
			var path string
			switch mode {
			case "omitted_id_exec":
				path = writeRolloutSource(t, f.home, id, f.inst.ProjectPath, "", `"exec"`, "", time.Now().Add(-48*time.Hour))
			case "omitted_id_subagent":
				path = f.subagentRollout(t, id, uniqueSID(t))
			default:
				path = f.rollout(t, id)
			}
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			switch mode {
			case "legacy_empty_payload":
				body = []byte("{\"type\":\"session_meta\",\"payload\":{}}\n")
			case "contradictory_id":
				body = []byte(strings.ReplaceAll(string(body), id, uniqueSID(t)))
			case "omitted_id", "omitted_id_exec", "omitted_id_subagent":
				body = []byte(strings.ReplaceAll(string(body), `"id":"`+id+`"`, `"id":""`))
			}
			require.NoError(t, os.WriteFile(path, body, 0o600))
			head, ok := readCodexRolloutHead(path)
			require.True(t, ok)
			if mode != "matching" && mode != "contradictory_id" {
				require.Empty(t, head.ID, "fixture actually omits the legacy identity")
			}
			require.Equal(t, mode == "omitted_id_exec", head.Exec)
			require.Equal(t, mode == "omitted_id_subagent", head.Subagent)
			defer retainCodexReviewFiles(t, path)()
			stubCodexPaneOpenPaths(t, []string{path}, nil)
			want := mode == "matching" || mode == "omitted_id" || mode == "legacy_empty_payload"
			require.Equal(t, want, observeNativeCodexResume(f.inst, id, f.home))
		})
	}
}

// Reconciliation pins the physical home behind a configured alias. Retargeting
// that alias after reconciliation, here while the source stops, must not make
// the final export migrate another home's same-ID rollout.
func TestCodexAliasRetargetAfterReconcileKeepsExportSource(t *testing.T) {
	f := newSharedDaemonFixture(t)
	id, old := uniqueSID(t), uniqueSID(t)
	f.inst.CodexSessionID = old
	first := f.rollout(t, id)
	otherHome := t.TempDir()
	second := writeRollout(t, otherHome, id, f.inst.ProjectPath, "", `{"type":"response_item","payload":{"type":"message","role":"user"}}`, time.Now())
	alias := filepath.Join(t.TempDir(), "seat")
	require.NoError(t, os.Symlink(f.home, alias))
	f.inst.runtimeCodexHome = alias
	firstBody, err := os.ReadFile(first)
	require.NoError(t, err)
	secondBody, err := os.ReadFile(second)
	require.NoError(t, err)
	firstSum, secondSum := sha256.Sum256(firstBody), sha256.Sum256(secondBody)
	require.NotEqual(t, firstSum, secondSum, "the other home holds different bytes under the same session ID")
	defer retainCodexReviewFiles(t, first, second)()
	stubCodexPaneOpenPaths(t, []string{first}, nil)
	stubCodexPaneProcessPIDs(t, []int{100}, nil)
	priorRunning, priorStop := nativeSwitchRunning, nativeSwitchStop
	t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStop = priorRunning, priorStop })
	nativeSwitchRunning = func(*Instance) bool { return true }
	stops := 0
	nativeSwitchStop = func(*Instance) error {
		stops++
		require.Equal(t, id, f.inst.CodexSessionID, "reconciliation completed before the stop")
		require.NoError(t, os.Remove(alias))
		require.NoError(t, os.Symlink(otherHome, alias))
		require.Equal(t, canonicalDir(otherHome), canonicalDir(alias))
		return nil
	}
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{f.inst}))
	targetHome := filepath.Join(t.TempDir(), "target-account")
	cfg := &UserConfig{Profiles: map[string]ProfileSettings{"work": {Codex: ProfileCodexSettings{ConfigDir: targetHome}}}}
	preview := &SwitchPreview{TargetAccount: "work", TargetAccountDir: targetHome}
	result, err := executeNativeCodexSwitch(cfg, f.inst, preview, HarnessSwitchOptions{NoStart: true, Storage: storage}, "", nil)
	require.NoError(t, err)
	require.Equal(t, 1, stops)
	require.Equal(t, hex.EncodeToString(firstSum[:]), result.SourceArtifactSHA256, "the final export must read the home reconciliation paired, not the retargeted alias")
	installed, err := os.ReadFile(result.DestinationPath)
	require.NoError(t, err)
	require.Equal(t, firstBody, installed)
}
