package session

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClaudeRecoveryPeerAlias(t *testing.T) {
	for _, tc := range []struct {
		name string
		pane bool
		link bool
	}{
		{"disk_link", false, true},
		{"pane_link", true, true},
		{"disk_distinct", false, false},
		{"pane_distinct", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newClaudePeerRecoveryFixture(t, true)
			const candidateID = "33333333-3333-4333-8333-333333333333"
			candidate := filepath.Join(fx.dir, candidateID+".jsonl")
			peerPath := fx.peer.GetJSONLPath()
			if tc.link {
				if err := os.Link(peerPath, candidate); err != nil {
					t.Fatal(err)
				}
			} else {
				writeAssistantTranscript1400(t, fx.target.ProjectPath, candidateID, "separate own response")
			}
			mustChtime(t, candidate, fx.started.Add(time.Second))
			candidateInfo, err := os.Stat(candidate)
			if err != nil {
				t.Fatal(err)
			}
			peerInfo, err := os.Stat(peerPath)
			if err != nil {
				t.Fatal(err)
			}
			if candidateID == fx.peer.ClaudeSessionID || os.SameFile(candidateInfo, peerInfo) != tc.link {
				t.Fatal("fixture must use distinct IDs and the intended file identity")
			}
			before, err := os.ReadFile(peerPath)
			if err != nil {
				t.Fatal(err)
			}
			originalID, detectedAt := fx.target.ClaudeSessionID, fx.target.ClaudeDetectedAt
			fx.target.markClaudeSessionIDFromDiskScan(originalID)
			peers := []*Instance{fx.target, fx.peer}
			var response *ResponseOutput
			if tc.pane {
				response = fx.target.recoverClaudeResponseFromOwnPane(candidateID, peers)
			} else {
				response, err = fx.target.GetLastResponseBestEffortChecked(peers)
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.link {
				if response != nil && response.Content != "" {
					t.Fatal("peer alias exposed a foreign response")
				}
				if fx.target.ClaudeSessionID != originalID || !fx.target.ClaudeDetectedAt.Equal(detectedAt) {
					t.Fatal("peer alias changed target identity or detection time")
				}
				assertClaudeRecoveryBindingPersists(t, fx.target, originalID)
			} else if response == nil || response.Content != "separate own response" || fx.target.ClaudeSessionID != candidateID {
				t.Fatal("separate unclaimed file must retain recovery")
			}
			after, err := os.ReadFile(peerPath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("recovery changed the peer transcript")
			}
		})
	}
}
