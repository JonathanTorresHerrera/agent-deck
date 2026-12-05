package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// CI only. The directory-read seam retargets a synthetic project symlink at
// the exact scan boundary; no scheduling race, process or live pane is used.
func TestClaudeRecoveryChecksCapturedDirectoryAfterProjectRetarget(t *testing.T) {
	for _, state := range []Status{StatusRunning, StatusStopped} {
		t.Run(string(state), func(t *testing.T) {
			for _, mode := range []string{"peer_id", "peer_alias", "distinct_candidate"} {
				t.Run(mode, func(t *testing.T) {
					fx := newClaudePeerRecoveryFixture(t, true)
					fx.peer.Status = state
					projectA := fx.target.ProjectPath
					projectB := filepath.Join(filepath.Dir(projectA), "replacement-project-bravo")
					require.NoError(t, os.MkdirAll(projectB, 0700))
					projectLink := filepath.Join(filepath.Dir(projectA), "observed-project-link")
					require.NoError(t, os.Symlink(projectA, projectLink))
					fx.target.ProjectPath = projectLink
					capturedDir := fx.target.claudeTranscriptDir()
					require.Equal(t, fx.dir, capturedDir)
					replacementDir := filepath.Join(GetClaudeConfigDir(), "projects", ConvertToClaudeDirName(projectB))
					require.NotEqual(t, capturedDir, replacementDir, "escaped project names must still identify different storage directories")
					require.NoError(t, os.MkdirAll(replacementDir, 0700))

					peerPath := fx.peer.GetJSONLPath()
					// Stamp the captured A cwd so the later cwd filter cannot hide
					// the wrong-file read. A stopped peer retains the same ownership.
					peerBody := fmt.Sprintf(`{"type":"assistant","sessionId":%q,"cwd":%q,"message":{"role":"assistant","content":"synthetic peer response"}}`+"\n", fx.peer.ClaudeSessionID, projectA)
					require.NoError(t, os.WriteFile(peerPath, []byte(peerBody), 0600))
					mustChtime(t, peerPath, fx.started.Add(-time.Second))
					candidateID := fx.peer.ClaudeSessionID
					if mode != "peer_id" {
						candidateID = "33333333-3333-4333-8333-333333333333"
					}
					candidatePath := filepath.Join(capturedDir, candidateID+".jsonl")
					if mode == "peer_alias" {
						require.NoError(t, os.Link(peerPath, candidatePath))
					} else if mode == "distinct_candidate" {
						writeAssistantTranscript1400(t, projectA, candidateID, "synthetic own response")
					}
					mustChtime(t, candidatePath, fx.started.Add(time.Second))
					candidateInfo, err := os.Stat(candidatePath)
					require.NoError(t, err)
					peerInfo, err := os.Stat(peerPath)
					require.NoError(t, err)
					require.Equal(t, mode != "distinct_candidate", os.SameFile(candidateInfo, peerInfo))
					before := map[string][]byte{}
					for _, path := range []string{peerPath, candidatePath} {
						body, err := os.ReadFile(path)
						require.NoError(t, err)
						before[path] = body
					}
					originalID, detectedAt := fx.target.ClaudeSessionID, fx.target.ClaudeDetectedAt
					fx.target.markClaudeSessionIDFromDiskScan(originalID)

					oldReadDir := claudeRecoveryReadDir
					t.Cleanup(func() { claudeRecoveryReadDir = oldReadDir })
					reads := 0
					claudeRecoveryReadDir = func(dir string) ([]os.DirEntry, error) {
						reads++
						require.Equal(t, 1, reads, "one captured directory scan, without retry")
						require.Equal(t, capturedDir, dir)
						entries, err := oldReadDir(dir)
						require.NoError(t, err)
						// Replace only this test's symlink after A was captured.
						replacement := projectLink + ".next"
						require.NoError(t, os.Symlink(projectB, replacement))
						require.NoError(t, os.Rename(replacement, projectLink))
						require.Equal(t, replacementDir, fx.target.claudeTranscriptDir())
						require.NotEqual(t, dir, fx.target.claudeTranscriptDir())
						return entries, nil
					}

					response, err := fx.target.GetLastResponseBestEffortChecked([]*Instance{fx.target, fx.peer})
					require.NoError(t, err)
					require.Equal(t, 1, reads)
					require.NotNil(t, response)
					if mode != "distinct_candidate" {
						require.Empty(t, response.Content, "the peer veto must inspect the actual A candidate, not the replacement B directory")
						require.Equal(t, originalID, fx.target.ClaudeSessionID)
						require.Equal(t, detectedAt, fx.target.ClaudeDetectedAt)
						assertClaudeRecoveryBindingPersists(t, fx.target, originalID)
					} else {
						require.Equal(t, "synthetic own response", response.Content)
						require.Equal(t, candidateID, fx.target.ClaudeSessionID)
						require.True(t, fx.target.claudeSessionIDIsUnverified())
						storage := newTestStorage(t)
						require.NoError(t, storage.Save([]*Instance{fx.target}))
						rows, _, err := storage.LoadLite()
						require.NoError(t, err)
						require.Len(t, rows, 1)
						require.Equal(t, candidateID, rows[0].ClaudeSessionID)
						require.True(t, rows[0].ClaudeSessionIDUnverified)
					}
					for path, body := range before {
						after, err := os.ReadFile(path)
						require.NoError(t, err)
						require.Equal(t, body, after, "recovery must preserve every source transcript")
					}
				})
			}
		})
	}
}
