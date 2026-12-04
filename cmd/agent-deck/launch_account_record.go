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
// or for a session that is not running, exits with an error. So does a session
// whose Claude process runs on another account than the one it was launched
// with (PROCESS_ACCOUNT_MISMATCH), and then a launch whose message was stopped
// (its row records that the message was not sent): those errors still name
// the session. The caller holds the registration lock while the replay looks
// for the key's row, so a concurrent first call cannot insert in between. An
// unused key returns false, with the lock still held, and the launch proceeds.
// Once the row is found, nothing here writes to the profile's sessions, so the
// replay drops the lock with releaseRegistration, which must be safe to call
// again, before it looks at the session's process: a look that hangs must not
// hold up every other add, launch and rename in the profile.
func replayKeyedLaunch(profile, key, request string, out *CLIOutput, releaseRegistration func()) bool {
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
	// held is why the launch's message was not sent, when its row records that.
	var held error
	if existing.LaunchMessageStatus == session.LaunchMessageNotSent {
		held = fmt.Errorf("the session exists, but its launch message was stopped (by Claude's folder-trust prompt, because its Claude pane could not be confirmed, or because its Claude process runs on another account than the one it was launched with), and a retry does not send it. Check the session, answer the prompt if it is waiting, then use `agent-deck session send %s`", existing.ID)
	}
	// The launch this replays may have failed with PROCESS_ACCOUNT_MISMATCH
	// (its Claude process ran on another account) and kept its session, with
	// or without its message. So the retry first looks at that process, once,
	// without waiting. Found on another account, it fails with that code and
	// the fields above, so that the caller finds the session. A held message
	// adds message_sent false, with a delivery (send_failed) that does not
	// claim that nothing was typed: the row does not say what stopped it.
	// When the process is not on another account, or the look cannot tell,
	// the row decides as before. Nothing below writes to the profile's
	// sessions, so the registration lock is dropped before the look.
	releaseRegistration()
	session.ObserveProcessAccount(existing)
	if reportProcessAccountMismatch(out, "launch", existing, data, held) {
		os.Exit(1)
	}
	if held != nil {
		// Fail as the refused launch did (exitMessageNotSent): same code, same
		// "started, message not sent", and the fields above, so that the caller
		// finds the session. There is no "delivery": the prompt may have come up
		// after the text was typed. The text never points to a new key, which
		// would launch a twin.
		data["started"] = true
		data["message_sent"] = false
		out.ErrorWithData(core.MessageNotSentText(existing.ID, existing.Title, held), ErrCodeDeliveryFailed, data)
		os.Exit(1)
	}
	out.Success(fmt.Sprintf("Launch already done for idempotency key %s: %s", key, existing.Title), data)
	return true
}
