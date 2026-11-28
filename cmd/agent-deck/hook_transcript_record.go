package main

import (
	"log/slog"
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// applyClaudeHookSync runs the per-event record syncs of a Claude hook on one
// storage handle per profile: the declared-path cwd sync (#1729, unchanged) and
// the Claude transcript record (WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01 item 4).
// It stops at the profile that holds the instance. Best-effort: a hook never
// fails because a record could not be written.
func applyClaudeHookSync(instanceID, sessionID, cwd, transcriptPath string) {
	applyClaudeHookSyncWith(instanceID, sessionID, cwd, transcriptPath, true)
}

// applyClaudeHookRecords is the transcript record alone (no cwd sync).
func applyClaudeHookRecords(instanceID, sessionID, cwd, transcriptPath string) {
	applyClaudeHookSyncWith(instanceID, sessionID, cwd, transcriptPath, false)
}

func applyClaudeHookSyncWith(instanceID, sessionID, cwd, transcriptPath string, cwdSync bool) {
	if instanceID == "" {
		return
	}
	doCwd := cwdSync && cwd != ""
	doRecord := strings.TrimSpace(sessionID) != "" && strings.TrimSpace(transcriptPath) != ""
	if !doCwd && !doRecord {
		return
	}
	profiles, err := session.ListProfiles()
	if err != nil || len(profiles) == 0 {
		p := os.Getenv("AGENTDECK_PROFILE")
		if p == "" {
			p = session.DefaultProfile
		}
		profiles = []string{p}
	}
	for _, profile := range profiles {
		storage, err := session.NewStorageWithProfile(profile)
		if err != nil {
			continue
		}
		found := false
		if doCwd {
			found, _ = storage.SyncInstanceCwd(instanceID, cwd)
		}
		if doRecord {
			res, recErr := storage.RecordClaudeTranscriptLocation(instanceID, sessionID, transcriptPath, cwd)
			switch {
			case recErr != nil:
				hookHandlerLog.Warn("claude_transcript_record_failed", slog.String("instance", instanceID), slog.String("error", recErr.Error()))
			case res.MovedFrom != "":
				hookHandlerLog.Info("claude_transcript_record_kept_worktree_path",
					slog.String("instance", instanceID), slog.String("from", res.MovedFrom), slog.String("to", cwd))
			}
			found = found || res.Found
		}
		_ = storage.Close()
		if found {
			return
		}
	}
}
