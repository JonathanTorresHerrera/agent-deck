package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type claudePeerRecoveryFixture struct {
	target, peer *Instance
	dir          string
	started      time.Time
}

func newClaudePeerRecoveryFixture(t *testing.T, ownTranscript bool) claudePeerRecoveryFixture {
	t.Helper()
	home := isolateHome1400(t)
	project := filepath.Join(home, "peer-response-recovery")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	project, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	const targetID = "22222222-2222-4222-8222-222222222222"
	const parentID = "11111111-1111-4111-8111-111111111111"
	target := mkInstance1400("child-response", project, targetID)
	peer := mkInstance1400("parent-response", project, parentID)
	writeAssistantTranscript1400(t, project, parentID, "fixture received: FUNCHECK_PARENT_PING")
	dir := filepath.Dir(peer.GetJSONLPath())
	if ownTranscript {
		writeTranscript(t, dir, targetID, fmt.Sprintf(
			`{"type":"user","sessionId":%q,"message":{"role":"user","content":"FUNCHECK_BUSY"}}`+"\n", targetID))
	}
	// The parent's append predates the child's actual start, but survives the
	// reloaded start-time filter because storage persists whole Unix seconds.
	started := time.Unix(1_700_000_000, 900_000_000).UTC()
	target.LastStartedAt = ReadLastStartedAtFromToolData(WriteLastStartedAtToToolData(nil, started))
	parentModified := time.Unix(1_700_000_000, 500_000_000).UTC()
	mustChtime(t, filepath.Join(dir, parentID+".jsonl"), parentModified)
	if !parentModified.Before(started) || !parentModified.After(target.LastStartedAt) {
		t.Fatal("fixture must cross the actual-versus-persisted start boundary")
	}
	return claudePeerRecoveryFixture{target: target, peer: peer, dir: dir, started: started}
}

func assertClaudeRecoveryBindingPersists(t *testing.T, target *Instance, originalID string) {
	t.Helper()
	if target.ClaudeSessionID != originalID || !target.claudeSessionIDIsUnverified() {
		t.Fatal("denial changed the original binding or its unverified provenance")
	}
	target.claudeSessionIDsFromDiskScanMu.Lock()
	onlyOriginal := len(target.claudeSessionIDsFromDiskScan) == 1 && target.claudeSessionIDsFromDiskScan[originalID]
	target.claudeSessionIDsFromDiskScanMu.Unlock()
	if !onlyOriginal {
		t.Fatal("denial added or removed an identity provenance entry")
	}
	storage := newTestStorage(t)
	instances := []*Instance{target}
	if err := storage.SaveWithGroups(instances, NewGroupTreeWithGroups(instances, nil)); err != nil {
		t.Fatal(err)
	}
	// LoadLite reads the real SQLite boundary without tmux reconnection.
	rows, _, err := storage.LoadLite()
	if err != nil || len(rows) != 1 {
		t.Fatalf("reload denied target: rows=%d err=%v", len(rows), err)
	}
	if rows[0].ID != target.ID || rows[0].ClaudeSessionID != originalID || !rows[0].ClaudeSessionIDUnverified {
		t.Fatal("persisted target binding or provenance changed after denial")
	}
}

func TestClaudeCheckedRecoveryRejectsPeerAfterRoundedStart(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ownTranscript bool
		peerStatus    Status
	}{
		{"live peer with user-only target", true, StatusRunning},
		{"live peer with missing target", false, StatusRunning},
		{"stopped peer with user-only target", true, StatusStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newClaudePeerRecoveryFixture(t, tc.ownTranscript)
			fx.peer.Status = tc.peerStatus
			originalID, detectedAt := fx.target.ClaudeSessionID, fx.target.ClaudeDetectedAt
			fx.target.markClaudeSessionIDFromDiskScan(originalID)
			response, err := fx.target.GetLastResponseBestEffortChecked([]*Instance{nil, fx.target, fx.peer})
			if err != nil || response == nil || response.Content != "" {
				t.Fatalf("foreign recovery must yield no response: response=%+v err=%v", response, err)
			}
			if fx.target.ClaudeSessionID != originalID || !fx.target.ClaudeDetectedAt.Equal(detectedAt) {
				t.Fatal("refused peer recovery changed the target's identity or detection time")
			}
			assertClaudeRecoveryBindingPersists(t, fx.target, originalID)
		})
	}
}

func TestClaudeCheckedRecoveryKeepsOwnResponseAndUnclaimedRollover(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rollover bool
	}{
		{"own exact response", false},
		{"unclaimed rollover behind newer peer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newClaudePeerRecoveryFixture(t, true)
			responseID := fx.target.ClaudeSessionID
			if tc.rollover {
				responseID = "33333333-3333-4333-8333-333333333333"
			}
			writeAssistantTranscript1400(t, fx.target.ProjectPath, responseID, "own response")
			mustChtime(t, filepath.Join(fx.dir, responseID+".jsonl"), fx.started.Add(time.Second))
			mustChtime(t, filepath.Join(fx.dir, fx.peer.ClaudeSessionID+".jsonl"), fx.started.Add(2*time.Second))
			response, err := fx.target.GetLastResponseBestEffortChecked([]*Instance{fx.target, fx.peer})
			if err != nil || response == nil || response.Content != "own response" {
				t.Fatalf("expected own response despite newer peer: response=%+v err=%v", response, err)
			}
			if fx.target.ClaudeSessionID != responseID {
				t.Fatalf("binding = %q, want own response identity %q", fx.target.ClaudeSessionID, responseID)
			}
		})
	}
}

func TestClaudeCheckedRecoveryRejectsOwnPanePeerRebind(t *testing.T) {
	fx := newClaudePeerRecoveryFixture(t, true)
	originalID, detectedAt := fx.target.ClaudeSessionID, fx.target.ClaudeDetectedAt
	fx.target.markClaudeSessionIDFromDiskScan(originalID)
	response := fx.target.recoverClaudeResponseFromOwnPane(fx.peer.ClaudeSessionID, []*Instance{fx.target, fx.peer})
	if response != nil || fx.target.ClaudeSessionID != originalID || !fx.target.ClaudeDetectedAt.Equal(detectedAt) {
		t.Fatalf("peer ID from pane must not be read or adopted: response=%+v id=%q", response, fx.target.ClaudeSessionID)
	}
	assertClaudeRecoveryBindingPersists(t, fx.target, originalID)
	const rolloverID = "33333333-3333-4333-8333-333333333333"
	writeAssistantTranscript1400(t, fx.target.ProjectPath, rolloverID, "own pane rollover")
	response = fx.target.recoverClaudeResponseFromOwnPane(rolloverID, []*Instance{fx.target, fx.peer})
	if response == nil || response.Content != "own pane rollover" || fx.target.ClaudeSessionID != rolloverID {
		t.Fatalf("unclaimed own-pane identity should recover: response=%+v id=%q", response, fx.target.ClaudeSessionID)
	}
}

func TestClaudeCheckedRecoveryScopesPeerIdentityToTranscriptLocation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remote bool
	}{
		{"different project with the same candidate ID", false},
		{"remote project with the same candidate ID", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newClaudePeerRecoveryFixture(t, true)
			if tc.remote {
				fx.peer.SSHHost = "synthetic-peer.invalid"
			} else {
				fx.peer.ProjectPath = filepath.Join(filepath.Dir(fx.target.ProjectPath), "independent-project")
				if err := os.MkdirAll(fx.peer.ProjectPath, 0o700); err != nil {
					t.Fatal(err)
				}
				// A distinct project is a positive only when the peer actually
				// resolves a distinct file, rather than falling back to ours.
				writeAssistantTranscript1400(t, fx.peer.ProjectPath, fx.peer.ClaudeSessionID, "separate peer response")
			}
			// This UUID is assigned to a peer in a different location, while
			// the local candidate belongs to this project's rollover namespace.
			candidateID := fx.peer.ClaudeSessionID
			writeAssistantTranscript1400(t, fx.target.ProjectPath, candidateID, "independent namespace response")
			mustChtime(t, filepath.Join(fx.dir, candidateID+".jsonl"), fx.started.Add(time.Second))
			response, err := fx.target.GetLastResponseBestEffortChecked([]*Instance{fx.target, fx.peer})
			if err != nil || response == nil || response.Content != "independent namespace response" || fx.target.ClaudeSessionID != candidateID {
				t.Fatalf("different transcript location must not exclude a UUID globally: response=%+v err=%v", response, err)
			}
		})
	}
}

func TestClaudeCheckedRecoveryChecksResolvedOwnPanePath(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ownTranscript bool
	}{
		{"missing local candidate refuses global peer fallback", false},
		{"distinct local candidate remains readable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateHome1400(t)
			projects := make([]string, 0, 2)
			for _, name := range []string{"target-project", "peer-project"} {
				project := filepath.Join(home, name)
				if err := os.MkdirAll(project, 0o700); err != nil {
					t.Fatal(err)
				}
				resolved, err := filepath.EvalSymlinks(project)
				if err != nil {
					t.Fatal(err)
				}
				projects = append(projects, resolved)
			}
			const originalID = "22222222-2222-4222-8222-222222222222"
			const candidateID = "11111111-1111-4111-8111-111111111111"
			target := mkInstance1400("own-pane-target", projects[0], originalID)
			peer := mkInstance1400("own-pane-peer", projects[1], candidateID)
			target.markClaudeSessionIDFromDiskScan(originalID)
			targetDir := filepath.Join(GetClaudeConfigDir(), "projects", ConvertToClaudeDirName(target.ProjectPath))
			if err := os.MkdirAll(targetDir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeTranscript(t, targetDir, originalID, fmt.Sprintf(
				`{"type":"user","sessionId":%q,"message":{"role":"user","content":"busy"}}`+"\n", originalID))
			writeAssistantTranscript1400(t, peer.ProjectPath, candidateID, "foreign peer response")
			if tc.ownTranscript {
				writeAssistantTranscript1400(t, target.ProjectPath, candidateID, "independent own response")
			}
			detectedAt := target.ClaudeDetectedAt
			response := target.recoverClaudeResponseFromOwnPane(candidateID, []*Instance{target, peer})
			if tc.ownTranscript {
				if response == nil || response.Content != "independent own response" || target.ClaudeSessionID != candidateID {
					t.Fatalf("distinct local file must remain readable: response=%+v id=%q", response, target.ClaudeSessionID)
				}
			} else {
				if response != nil || target.ClaudeSessionID != originalID || !target.ClaudeDetectedAt.Equal(detectedAt) {
					t.Fatalf("global fallback must not read or adopt peer: response=%+v id=%q", response, target.ClaudeSessionID)
				}
				assertClaudeRecoveryBindingPersists(t, target, originalID)
			}
		})
	}
}

func TestClaudeUncheckedRecoveryRetainsLegacyRolloverContract(t *testing.T) {
	fx := newClaudePeerRecoveryFixture(t, true)
	response, err := fx.target.GetLastResponseBestEffort()
	if err != nil || response == nil || response.Content != "fixture received: FUNCHECK_PARENT_PING" {
		t.Fatalf("unchecked caller has no peer evidence and retains its recovery contract: response=%+v err=%v", response, err)
	}
	if fx.target.ClaudeSessionID != fx.peer.ClaudeSessionID {
		t.Fatal("unchecked recovery did not retain its existing adoption behavior")
	}
}
