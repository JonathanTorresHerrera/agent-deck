package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/stretchr/testify/require"
)

// A deterministic link retarget after open, before the peer check/read. No
// process or timing race is used; both recovery entry points take the seam.
func TestClaudeRecoveryRetainsOpenedIdentity(t *testing.T) {
	for _, state := range []Status{StatusRunning, StatusStopped} {
		t.Run(string(state), func(t *testing.T) {
			for _, entry := range []string{"scan", "own_pane"} {
				t.Run(entry, func(t *testing.T) {
					for _, mode := range []string{"retarget_to_peer", "stable_distinct_alias", "ordinary_distinct"} {
						t.Run(mode, func(t *testing.T) {
							fx := newClaudePeerRecoveryFixture(t, true)
							fx.peer.Status = state
							const candidateID = "33333333-3333-4333-8333-333333333333"
							candidate := filepath.Join(fx.dir, candidateID+".jsonl")
							writeAssistantTranscript1400(t, fx.target.ProjectPath, candidateID, "synthetic opened own response")
							ownPath := candidate
							if mode != "ordinary_distinct" {
								ownPath = filepath.Join(t.TempDir(), "distinct-transcript.jsonl")
								require.NoError(t, os.Rename(candidate, ownPath))
								require.NoError(t, os.Symlink(ownPath, candidate))
							}
							mustChtime(t, candidate, fx.started.Add(time.Second))
							peerPath := fx.peer.GetJSONLPath()
							before := map[string][]byte{}
							info := map[string]os.FileInfo{}
							for _, path := range []string{ownPath, peerPath} {
								body, err := os.ReadFile(path)
								require.NoError(t, err)
								before[path] = body
								info[path], err = os.Stat(path)
								require.NoError(t, err)
							}
							originalID, detectedAt := fx.target.ClaudeSessionID, fx.target.ClaudeDetectedAt
							fx.target.markClaudeSessionIDFromDiskScan(originalID)
							oldOpen := claudeRecoveryOpen
							t.Cleanup(func() { claudeRecoveryOpen = oldOpen })
							opens := 0
							claudeRecoveryOpen = func(path string) (*os.File, error) {
								file, err := oldOpen(path)
								if path == candidate && err == nil {
									opens++
									require.Equal(t, 1, opens)
									if mode == "retarget_to_peer" {
										next := candidate + ".next"
										require.NoError(t, os.Symlink(peerPath, next))
										require.NoError(t, os.Rename(next, candidate))
									}
								}
								return file, err
							}
							peers := []*Instance{fx.target, fx.peer}
							var response *ResponseOutput
							if entry == "own_pane" {
								response = fx.target.recoverClaudeResponseFromOwnPane(candidateID, peers)
							} else {
								var err error
								response, err = fx.target.GetLastResponseBestEffortChecked(peers)
								require.NoError(t, err)
							}
							require.Equal(t, 1, opens, "one opened candidate, no pathname reread")
							if mode == "retarget_to_peer" {
								if response != nil {
									require.Empty(t, response.Content)
								}
								require.Equal(t, originalID, fx.target.ClaudeSessionID)
								require.Equal(t, detectedAt, fx.target.ClaudeDetectedAt)
								assertClaudeRecoveryBindingPersists(t, fx.target, originalID)
								reviewAssertClaudeReopen(t, fx.target, originalID)
							} else {
								require.NotNil(t, response)
								require.Equal(t, "synthetic opened own response", response.Content)
								require.Equal(t, candidateID, fx.target.ClaudeSessionID)
								reviewAssertClaudeReopen(t, fx.target, candidateID)
							}
							for path, body := range before {
								after, err := os.ReadFile(path)
								require.NoError(t, err)
								require.Equal(t, body, after)
								afterInfo, err := os.Stat(path)
								require.NoError(t, err)
								require.True(t, os.SameFile(info[path], afterInfo))
							}
						})
					}
				})
			}
		})
	}
}

func TestClaudeRecoveryOpenKeepsPeerVetoAndSSHScope(t *testing.T) {
	for _, mode := range []string{"peer_veto", "ssh_own_hint"} {
		t.Run(mode, func(t *testing.T) {
			fx := newClaudePeerRecoveryFixture(t, true)
			oldOpen := claudeRecoveryOpen
			t.Cleanup(func() { claudeRecoveryOpen = oldOpen })
			claudeRecoveryOpen = func(string) (*os.File, error) {
				t.Fatal("peer veto and SSH hint must not open a local candidate")
				return nil, os.ErrInvalid
			}
			original := fx.target.ClaudeSessionID
			candidate := fx.peer.ClaudeSessionID
			if mode == "ssh_own_hint" {
				fx.target.SSHHost = "synthetic-remote"
				candidate = "33333333-3333-4333-8333-333333333333"
			}
			response := fx.target.recoverClaudeResponseFromOwnPane(candidate, []*Instance{fx.target, fx.peer})
			require.Nil(t, response)
			if mode == "peer_veto" {
				require.Equal(t, original, fx.target.ClaudeSessionID)
			} else {
				require.Equal(t, candidate, fx.target.ClaudeSessionID)
			}
		})
	}
}

func reviewAssertClaudeReopen(t *testing.T, inst *Instance, expected string) {
	t.Helper()
	storage := newTestStorage(t)
	require.NoError(t, storage.Save([]*Instance{inst}))
	require.NoError(t, storage.Close())
	db, err := statedb.Open(storage.dbPath)
	require.NoError(t, err)
	reopened := &Storage{db: db, dbPath: storage.dbPath, profile: storage.profile}
	t.Cleanup(func() { _ = reopened.Close() })
	rows, _, err := reopened.LoadLite()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, inst.ID, rows[0].ID)
	require.Equal(t, expected, rows[0].ClaudeSessionID)
	require.Equal(t, inst.ProjectPath, rows[0].ProjectPath)
}
