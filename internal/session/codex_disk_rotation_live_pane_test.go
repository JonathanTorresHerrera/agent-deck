package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Root cause C, rider side (WO-DECK-CODEX-DELIVERY-01 follow-up). A rider of
// Codex's shared app-server daemon holds none of its threads' files: the
// daemon in the host's pane does. Its identity step therefore always falls
// through to the disk branch, which can only say which user rollout started in
// this project since the launch, not whose pane it runs in.

// riderWithNewerSibling returns a Codex instance bound to own, launched an
// hour ago, and a sibling's user rollout in the same project that started a
// minute ago.
func riderWithNewerSibling(t *testing.T) (inst *Instance, own, sibling string) {
	t.Helper()
	inst, home := newCodexGateInstance(t)
	now := time.Now()
	inst.LastStartedAt = now.Add(-time.Hour)
	own, sibling = uniqueSID(t), uniqueSID(t)
	switchRotationRollout(t, home, own, inst.ProjectPath, now.Add(-48*time.Hour))
	switchRotationRollout(t, home, sibling, inst.ProjectPath, now.Add(-time.Minute))
	inst.CodexSessionID = own
	return inst, own, sibling
}

func TestCodexDiskScan_DoesNotMoveABoundSessionWhileCodexRuns(t *testing.T) {
	inst, own, sibling := riderWithNewerSibling(t)
	// Codex runs in the pane, but it holds no thread files of its own.
	stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 200}}, nil)

	id, err := resolveCurrentCodexIdentity(inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id, "a bound rider must not resolve either its cached thread or unowned newer thread %s", sibling)
	require.Equal(t, own, inst.CodexSessionID)

	inst.UpdateCodexSession(nil)
	require.Equal(t, own, inst.CodexSessionID)
}

func stubCodexPaneExists(t *testing.T, exists bool) {
	t.Helper()
	restore := codexPaneExists
	t.Cleanup(func() { codexPaneExists = restore })
	codexPaneExists = func(*Instance) bool { return exists }
}

func countDiskMoveRefusals(t *testing.T, candidate string) int {
	t.Helper()
	f, err := os.Open(GetSessionIDLifecycleLogPath())
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev SessionIDLifecycleEvent
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Candidate == candidate && ev.Reason == "live_pane_disk_move" {
			n++
		}
	}
	return n
}

func TestCodexDiskScan_RefusalIsLoggedOnce(t *testing.T) {
	inst, own, sibling := riderWithNewerSibling(t)
	stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 200}}, nil)

	for range 3 {
		id, err := resolveCurrentCodexIdentity(inst, nil)
		require.ErrorContains(t, err, "uncertain Codex session ID")
		require.Empty(t, id)
		require.Equal(t, own, inst.CodexSessionID)
	}
	require.Equal(t, 1, countDiskMoveRefusals(t, sibling), "every status pass would log the same refusal")
}

func TestCodexDiskScan_IncompleteProbeOfALivePaneDoesNotMove(t *testing.T) {
	inst, own, sibling := riderWithNewerSibling(t)
	stubCodexPaneProcesses(t, nil, nil)
	stubCodexPaneProcessPIDs(t, nil, errors.New("codex process probe: list tmux panes: exit status 1"))

	stubCodexPaneExists(t, true)
	id, err := resolveCurrentCodexIdentity(inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id)
	require.Equal(t, own, inst.CodexSessionID, "a pane whose process tree could not be read may still run Codex")

	// A failed existence check cannot turn an incomplete process probe into
	// authoritative absence.
	stubCodexPaneExists(t, false)
	id, err = resolveCurrentCodexIdentity(inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id)
	require.Equal(t, own, inst.CodexSessionID)

	// A completed empty process probe permits the original cold disk fallback.
	stubCodexPaneProcessPIDs(t, nil, nil)
	id, err = resolveCurrentCodexIdentity(inst, nil)
	require.NoError(t, err)
	require.Equal(t, sibling, id)
}

func TestCodexDiskScan_StillBootstrapsAnUnboundSession(t *testing.T) {
	inst, _, sibling := riderWithNewerSibling(t)
	inst.CodexSessionID = ""
	stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 200}}, nil)

	// An unbound live pane cannot establish ownership from a recent sibling.
	id, err := resolveCurrentCodexIdentity(inst, nil)
	require.ErrorContains(t, err, "uncertain Codex session ID")
	require.Empty(t, id)
	require.Empty(t, inst.CodexSessionID)

	// The disk branch remains available once absence is established completely.
	stubCodexPaneProcesses(t, nil, nil)
	id, err = resolveCurrentCodexIdentity(inst, nil)
	require.NoError(t, err)
	require.Equal(t, sibling, id)
}

func TestCodexDiskScan_StillFollowsRotationWithoutCodexInThePane(t *testing.T) {
	inst, _, newer := riderWithNewerSibling(t)
	stubCodexPaneProcesses(t, nil, nil)

	id, err := resolveCurrentCodexIdentity(inst, nil)
	require.NoError(t, err)
	require.Equal(t, newer, id, "with no Codex process in the pane the disk branch keeps following rotation")
}

func TestCodexDiskScan_KnownPeerDoesNotMakeCurrentBindingUncertain(t *testing.T) {
	inst, own, sibling := riderWithNewerSibling(t)
	stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 200}}, nil)

	id, err := resolveCurrentCodexIdentity(inst, map[string]bool{sibling: true})
	require.ErrorContains(t, err, "uncertain Codex session ID", "excluding a peer does not establish the pane's current switch identity")
	require.Empty(t, id)
	require.Equal(t, own, inst.CodexSessionID, "status keeps the cached binding without authorizing a switch")
}

func TestCodexDiskScan_UncertainRiderSwitchDoesNotExportCachedThread(t *testing.T) {
	inst, own, newer := riderWithNewerSibling(t)
	// The same disk evidence can be the rider's own /new or a sibling's thread.
	// Neither authorizes exporting the cached thread to another account.
	stubCodexPaneProcesses(t, []codexPaneProcess{{pid: 200}}, nil)
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{inst}))
	sourcePath := codexRolloutPathInHome(own, inst.ResolvedCodexHome())
	sourceBefore, err := os.ReadFile(sourcePath)
	require.NoError(t, err)
	targetHome := filepath.Join(t.TempDir(), "work")
	cfg := &UserConfig{Profiles: map[string]ProfileSettings{"work": {Codex: ProfileCodexSettings{ConfigDir: targetHome}}}}
	oldRunning, oldStop, oldStart := nativeSwitchRunning, nativeSwitchStop, nativeSwitchStart
	t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStop, nativeSwitchStart = oldRunning, oldStop, oldStart })
	starts, stops := 0, 0
	nativeSwitchRunning = func(*Instance) bool { return true }
	nativeSwitchStop = func(*Instance) error { stops++; return nil }
	nativeSwitchStart = func(*Instance) error { starts++; return nil }

	result, err := ExecuteHarnessSwitch(cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}, Storage: storage})
	require.ErrorContains(t, err, "uncertain Codex session ID")
	if result != nil {
		require.False(t, result.Committed)
	}
	require.Zero(t, starts)
	require.Zero(t, stops)
	require.Equal(t, own, inst.CodexSessionID, "must not adopt unowned newer thread %s", newer)
	require.Empty(t, inst.Account)
	rows, err := storage.Load()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, own, rows[0].CodexSessionID)
	require.Empty(t, rows[0].Account)
	sourceAfter, err := os.ReadFile(sourcePath)
	require.NoError(t, err)
	require.Equal(t, sourceBefore, sourceAfter)
	_, err = os.Stat(filepath.Join(targetHome, "sessions"))
	require.True(t, os.IsNotExist(err), "uncertain switch must not install a rollout")
}
