package main

import (
	"os"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// How the commands report a session that started, or restarted, with its
// Claude process on another account than the one its record names
// (Instance.ProcessAccountMismatch). The process is left running and the
// session saved; the command exits 1 with ErrCodeProcessAccountMismatch and
// says that the session is running, so that nobody starts it a second time.

// processAccountMismatchJSON adds to data, the command's own JSON (nil for
// none), the session that is running and the verdict of the account check.
// held is the error that stopped the session's message when pm says one was
// held: the message fields are then the ones a stopped message reports.
func processAccountMismatchJSON(data map[string]interface{}, pm *core.ProcessAccountMismatch, held error) map[string]interface{} {
	if data == nil {
		data = map[string]interface{}{}
	}
	data["id"] = pm.ID
	data["session_id"] = pm.ID
	data["title"] = pm.Title
	if pm.Tmux != "" {
		data["tmux"] = pm.Tmux
	}
	if pm.ClaudeSessionID != "" {
		data["claude_session_id"] = pm.ClaudeSessionID
	}
	if pm.Account != "" {
		data["account"] = pm.Account
	}
	if pm.MessageSent != nil {
		messageNotSentJSON(data, held)
	}
	data["started"] = true
	data["running"] = true
	data["process_account"] = pm.Verdict
	return data
}

// reportProcessAccountMismatch prints that verb (start, restart or launch)
// left inst running on another account, with data merged into the JSON. held
// is the error that stopped the command's message, or nil. It prints nothing
// and returns false when inst has no mismatch; otherwise the caller exits 1.
func reportProcessAccountMismatch(out *CLIOutput, verb string, inst *session.Instance, data map[string]interface{}, held error) bool {
	ce := core.ProcessAccountFailure(verb, inst, held)
	if ce == nil {
		return false
	}
	pm, _ := ce.Data.(*core.ProcessAccountMismatch)
	out.ErrorWithData(ce.Message, ErrCodeProcessAccountMismatch, processAccountMismatchJSON(data, pm, held))
	return true
}

// exitProcessAccountMismatch reports a start that left inst running on another
// account (reportProcessAccountMismatch), journals the message it held, and
// exits 1. Nothing is undone. It returns when inst has no mismatch.
func exitProcessAccountMismatch(out *CLIOutput, profile, verb string, inst *session.Instance, data map[string]interface{}, held error) {
	if !reportProcessAccountMismatch(out, verb, inst, data, held) {
		return
	}
	if held != nil {
		journalTrustPromptStop(profile, inst.ID, held)
	}
	os.Exit(1)
}
