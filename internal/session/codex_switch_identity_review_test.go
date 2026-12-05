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
	// Codex appends to its rollout as it exits, after the switch staged a
	// provisional copy. Only the post-stop export carries that flush.
	flush := []byte(`{"type":"response_item","payload":{"type":"message","role":"assistant"}}` + "\n")
	flushedBody := append(append([]byte(nil), firstBody...), flush...)
	flushedSum := sha256.Sum256(flushedBody)
	firstInfo, err := os.Stat(first)
	require.NoError(t, err)
	defer retainCodexReviewFiles(t, second)()
	stubCodexPaneOpenPaths(t, []string{first}, nil)
	stubCodexPaneProcessPIDs(t, []int{100}, nil)
	priorRunning, priorStop := nativeSwitchRunning, nativeSwitchStop
	t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStop = priorRunning, priorStop })
	nativeSwitchRunning = func(*Instance) bool { return true }
	stops := 0
	nativeSwitchStop = func(*Instance) error {
		stops++
		require.Equal(t, id, f.inst.CodexSessionID, "reconciliation completed before the stop")
		out, err := os.OpenFile(first, os.O_WRONLY|os.O_APPEND, 0)
		require.NoError(t, err)
		_, writeErr := out.Write(flush)
		require.NoError(t, writeErr)
		require.NoError(t, out.Close())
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
	require.Equal(t, hex.EncodeToString(flushedSum[:]), result.SourceArtifactSHA256, "the final export must read the flushed rollout in the home reconciliation paired, not the staged copy or the retargeted alias")
	installed, err := os.ReadFile(result.DestinationPath)
	require.NoError(t, err)
	require.Equal(t, flushedBody, installed)
	// The switch copies its source and leaves it as Codex flushed it.
	after, err := os.ReadFile(first)
	require.NoError(t, err)
	require.Equal(t, flushedBody, after)
	afterInfo, err := os.Stat(first)
	require.NoError(t, err)
	require.True(t, os.SameFile(firstInfo, afterInfo))
}

// Reconciliation compares the alias's physical home with the home it pinned,
// then scans that home for rollouts. A retarget between the two must not let
// the scan or the cached-ID lookup read another home: the adopted binding
// would persist even though the switch then fails its source preflight.
func TestCodexAliasRetargetDuringReconcileScansPinnedHome(t *testing.T) {
	f := newSharedDaemonFixture(t)
	old, foreign := uniqueSID(t), uniqueSID(t)
	f.inst.CodexSessionID = old
	f.rollout(t, old)
	otherHome := t.TempDir()
	switchRotationRollout(t, otherHome, foreign, f.inst.ProjectPath, time.Now().Add(-time.Minute))
	alias := filepath.Join(t.TempDir(), "seat")
	require.NoError(t, os.Symlink(f.home, alias))
	f.inst.runtimeCodexHome = alias
	stubCodexPaneOpenPaths(t, nil, nil)
	stubCodexPaneProcessPIDs(t, nil, nil) // a verified cold pane
	prior := codexSwitchUserRollouts
	t.Cleanup(func() { codexSwitchUserRollouts = prior })
	retargets := 0
	codexSwitchUserRollouts = func(home, cwd string, since time.Time, owned map[string]bool) []codexRolloutCandidate {
		retargets++
		// After the pinned-home comparison, before the day-directory scan.
		require.NoError(t, os.Remove(alias))
		require.NoError(t, os.Symlink(otherHome, alias))
		return prior(home, cwd, since, owned)
	}
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{f.inst}))

	require.NoError(t, reconcileCodexSwitchBinding(f.inst, storage))

	require.Equal(t, 1, retargets, "the scan ran after the comparison")
	require.Equal(t, old, f.inst.CodexSessionID, "the other home's rollout was adopted through the retargeted alias")
	rows, err := storage.Load()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, old, rows[0].CodexSessionID)
}

// The cold disk branch lists a candidate from one header read and validates
// its path with a second. A header that changed in between means the listed ID
// was never validated: neither another ID nor an empty one may replace the
// binding.
func TestCodexColdScanBindsOnlyTheValidatedID(t *testing.T) {
	for _, listed := range []string{"other", "omitted"} {
		t.Run(listed, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			old, named := uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = old
			f.rollout(t, old)
			path := switchRotationRollout(t, f.home, named, f.inst.ProjectPath, time.Now().Add(-time.Minute))
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			swapped := ""
			if listed == "other" {
				swapped = uniqueSID(t)
			}
			listedBody := strings.Replace(string(body), `"id":"`+named+`"`, `"id":"`+swapped+`"`, 1)
			require.NotEqual(t, string(body), listedBody)
			require.NoError(t, os.WriteFile(path, []byte(listedBody), 0o600))
			stubCodexPaneOpenPaths(t, nil, nil)
			stubCodexPaneProcessPIDs(t, nil, nil) // a verified cold pane
			prior := codexSwitchUserRollouts
			t.Cleanup(func() { codexSwitchUserRollouts = prior })
			codexSwitchUserRollouts = func(home, cwd string, since time.Time, owned map[string]bool) []codexRolloutCandidate {
				found := prior(home, cwd, since, owned)
				require.Len(t, found, 1)
				require.Equal(t, swapped, found[0].id, "the listing read the changed header")
				// The header matches its filename again before the validating read.
				require.NoError(t, os.WriteFile(path, body, 0o600))
				return found
			}

			id, err := resolveCurrentCodexIdentityInHome(f.inst, nil, "")
			require.NoError(t, err)
			require.Equal(t, old, id, "an ID the validating read never saw replaced the binding")
		})
	}
}
