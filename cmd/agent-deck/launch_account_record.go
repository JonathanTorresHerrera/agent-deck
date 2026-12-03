package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// stampCreationAccount gives a new session the account it will really run
// under (WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01) and names where that account
// came from, for the creation JSON:
//
//	"flag"                  --account named it
//	"env:AGENTDECK_ACCOUNT" the caller's AGENTDECK_ACCOUNT named it
//	"resolved:<level>"      stamped from the Claude config dir the session
//	                        will run under (env, group, conductor, profile,
//	                        global, default)
//	""                      no account applies (non-Claude tool, or a config
//	                        dir that is no configured account's home)
func stampCreationAccount(inst *session.Instance, accountFlag string) (string, error) {
	named := strings.TrimSpace(inst.Account)
	stamp, err := session.StampResolvedClaudeAccount(inst)
	if err != nil {
		return "", err
	}
	if stamp.Warning != "" {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", stamp.Warning)
	}
	switch {
	case named != "" && strings.TrimSpace(accountFlag) != "":
		return "flag", nil
	case named != "":
		return "env:AGENTDECK_ACCOUNT", nil
	default:
		return stamp.Source, nil
	}
}

// addAccountJSON reports the recorded account on a creation result. The
// "account" key is always present ("" when none), like `session show --json`.
func addAccountJSON(data map[string]interface{}, inst *session.Instance, source, key string) {
	data["account"] = inst.Account
	if source != "" {
		data["account_source"] = source
	}
	if key != "" {
		data["idempotency_key"] = key
	}
}

// launchReplayAlive reports whether a keyed session can be handed back to a
// retry: it is queued (no tmux session by design) or its tmux session exists.
// The row is inserted before Start(), so a launch that died in between (Start
// failed, or the caller's timeout killed it) leaves a row with neither.
func launchReplayAlive(inst *session.Instance) bool {
	return inst.Status == session.StatusQueued || inst.Exists()
}

// replayKeyedLaunch answers a launch retried with an idempotency key that an
// earlier call already used: it prints that session (with its account) and
// returns true. The same key for a different request (another fingerprint),
// or for a session that is not running, exits with an error. So does a launch
// whose message was stopped (its row records that the message was not sent):
// that error repeats the refusal and still names the session.
// An unused key returns false and the launch proceeds. The caller holds the
// registration lock, so a concurrent first call cannot insert in between.
func replayKeyedLaunch(profile, key, request string, out *CLIOutput) bool {
	storage, instances, _, err := loadSessionData(profile)
	if err != nil {
		out.Error(fmt.Sprintf("idempotency key %s: load sessions: %v", key, err), ErrCodeInvalidOperation)
		os.Exit(1)
	}
	profileName := storage.Profile()
	_ = storage.Close()
	existing := session.FindLaunchByIdempotencyKey(instances, key)
	if existing == nil {
		return false
	}
	if existing.LaunchIdempotencyRequest != "" && existing.LaunchIdempotencyRequest != request {
		out.Error(fmt.Sprintf("idempotency key %s was already used by session %s (%q) for a different launch (its tool, path, branch, additional paths, title, initial message, startup query or resume session differ); use a new key for a different launch",
			key, existing.ID, existing.Title), ErrCodeInvalidOperation)
		os.Exit(1)
	}
	if !launchReplayAlive(existing) {
		out.Error(fmt.Sprintf("idempotency key %s belongs to session %s (%q), which is not running (status %s, no tmux session): its launch did not finish, or it stopped since. Start it with `agent-deck session start %s`, or remove it, then retry; a new key launches a new session",
			key, existing.ID, existing.Title, existing.Status, existing.ID), ErrCodeInvalidOperation)
		os.Exit(1)
	}
	data := map[string]interface{}{
		"success":    true,
		"replayed":   true,
		"id":         existing.ID,
		"session_id": existing.ID,
		"title":      existing.Title,
		"path":       existing.ProjectPath,
		"tool":       existing.Tool,
		"group":      existing.GroupPath,
		"profile":    profileName,
		"status":     string(existing.Status),
	}
	addAccountJSON(data, existing, "recorded", key)
	if existing.ClaudeSessionID != "" {
		data["claude_session_id"] = existing.ClaudeSessionID
	}
	if existing.WorktreePath != "" {
		data["worktree_path"] = existing.WorktreePath
		data["worktree_branch"] = existing.WorktreeBranch
	}
	if existing.LaunchMessageStatus == session.LaunchMessageNotSent {
		// Fail as the refused launch did (exitMessageNotSent): same code, same
		// "started, message not sent", and the fields above, so that the caller
		// finds the session. There is no "delivery": the prompt may have come up
		// after the text was typed. The text never points to a new key, which
		// would launch a twin.
		data["started"] = true
		data["message_sent"] = false
		cause := fmt.Errorf("the session exists, but its launch message was stopped (by Claude's folder-trust prompt, or because its Claude pane could not be confirmed), and a retry does not send it. Check the session, answer the prompt if it is waiting, then use `agent-deck session send %s`", existing.ID)
		out.ErrorWithData(core.MessageNotSentText(existing.ID, existing.Title, cause), ErrCodeDeliveryFailed, data)
		os.Exit(1)
	}
	out.Success(fmt.Sprintf("Launch already done for idempotency key %s: %s", key, existing.Title), data)
	return true
}

// accountMigrationSourceDir is the config dir `session set <id> account`
// copies the conversation FROM: the recorded account's own Claude home.
// A blank account has none. Resolving it from this process's environment is
// exactly the silent default-seat fallback WO-DECK-ACCOUNT-RECORD-PREFLIGHT-01
// removes; worse, the migration's newest-file fallback could then copy a
// neighbouring conversation. Recording a blank session's account is record-only.
func accountMigrationSourceDir(inst *session.Instance) string {
	if inst == nil || inst.Tool != "claude" || strings.TrimSpace(inst.Account) == "" {
		return ""
	}
	return session.GetClaudeConfigDirForInstance(inst)
}
