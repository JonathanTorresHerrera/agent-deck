package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestClaudeCheckedRecoveryRejectsMovedProjectPeerFile(t *testing.T) {
	for _, state := range []Status{StatusRunning, StatusStopped} {
		t.Run(string(state), func(t *testing.T) {
			fx := newClaudePeerRecoveryFixture(t, true)
			fx.peer.Status = state
			fx.peer.ProjectPath = filepath.Join(filepath.Dir(fx.target.ProjectPath), "moved-peer-project")
			require.NoError(t, os.MkdirAll(fx.peer.ProjectPath, 0o700))
			candidate := filepath.Join(fx.dir, fx.peer.ClaudeSessionID+".jsonl")
			mustChtime(t, candidate, fx.started.Add(time.Second))
			require.NotEqual(t, fx.target.claudeTranscriptDir(), fx.peer.claudeTranscriptDir())
			require.Equal(t, candidate, fx.peer.GetJSONLPath(), "moved peer resolves the candidate through its UUID fallback")
			before, err := os.ReadFile(candidate)
			require.NoError(t, err)
			originalID, detectedAt := fx.target.ClaudeSessionID, fx.target.ClaudeDetectedAt
			fx.target.markClaudeSessionIDFromDiskScan(originalID)

			response, err := fx.target.GetLastResponseBestEffortChecked([]*Instance{fx.target, fx.peer})
			require.NoError(t, err)
			require.NotNil(t, response)
			require.Empty(t, response.Content, "a peer's resolved transcript must never become this session's reply")
			require.Equal(t, originalID, fx.target.ClaudeSessionID)
			require.Equal(t, detectedAt, fx.target.ClaudeDetectedAt)
			assertClaudeRecoveryBindingPersists(t, fx.target, originalID)
			after, err := os.ReadFile(candidate)
			require.NoError(t, err)
			require.Equal(t, before, after, "refusal preserves the peer transcript")
		})
	}
}
