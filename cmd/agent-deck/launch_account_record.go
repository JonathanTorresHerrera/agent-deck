package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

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

// replayKeyedLaunch answers a launch retried with an idempotency key that an
// earlier call already used: it prints that session (with its account) and
// returns true. The same key for a different launch exits with an error;
// an unused key returns false and the launch proceeds. The caller holds the
// registration lock, so a concurrent first call cannot insert in between.
func replayKeyedLaunch(profile, key, tool, path, worktreeBranch string, out *CLIOutput) bool {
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
	if conflict := launchIdempotencyConflict(existing, tool, path, worktreeBranch); conflict != "" {
		out.Error(fmt.Sprintf("idempotency key %s was already used by session %s (%q): %s; use a new key for a different launch",
			key, existing.ID, existing.Title, conflict), ErrCodeInvalidOperation)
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

// launchIdempotencyConflict explains why an existing keyed session is not the
// launch now being asked for ("" when it is).
func launchIdempotencyConflict(existing *session.Instance, tool, path, worktreeBranch string) string {
	if tool != "" && existing.Tool != tool {
		return fmt.Sprintf("it launched tool %q, this call asks for %q", existing.Tool, tool)
	}
	if worktreeBranch != "" {
		if existing.WorktreeBranch != worktreeBranch && !strings.HasSuffix(existing.WorktreeBranch, "/"+worktreeBranch) {
			return fmt.Sprintf("it launched worktree branch %q, this call asks for %q", existing.WorktreeBranch, worktreeBranch)
		}
		return ""
	}
	if filepath.Clean(existing.ProjectPath) != filepath.Clean(path) {
		return fmt.Sprintf("it launched in %s, this call asks for %s", existing.ProjectPath, path)
	}
	return ""
}
