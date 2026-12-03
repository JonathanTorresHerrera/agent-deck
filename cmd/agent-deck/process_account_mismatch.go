package main

import (
	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// How the commands report a session that started, or restarted, with its
// Claude process on another account than the one it was launched with
// (Instance.ProcessAccountMismatch). The process is left running and the
// session saved; the command exits 1 with ErrCodeProcessAccountMismatch.

// processAccountMismatchJSON adds to data that the session started, and the
// verdict of the account check.
func processAccountMismatchJSON(data map[string]interface{}, verdict session.ProcessAccountVerdict) map[string]interface{} {
	data["started"] = true
	data["process_account"] = verdict
	return data
}

// sessionProcessAccountMismatchJSON is that data for session start and
// restart, from either handler.
func sessionProcessAccountMismatchJSON(id, title, tmuxName string, verdict session.ProcessAccountVerdict) map[string]interface{} {
	data := map[string]interface{}{"id": id, "title": title}
	if tmuxName != "" {
		data["tmux"] = tmuxName
	}
	return processAccountMismatchJSON(data, verdict)
}

// instanceProcessAccount returns the verdict kept on inst, or a zero one.
func instanceProcessAccount(inst *session.Instance) session.ProcessAccountVerdict {
	if v := inst.ProcessAccount(); v != nil {
		return *v
	}
	return session.ProcessAccountVerdict{}
}

// reportProcessAccountMismatch prints, for the legacy session handlers, that
// verb (start or restart) left inst running on another account. The caller
// exits 1.
func reportProcessAccountMismatch(out *CLIOutput, verb string, inst *session.Instance, cause error) {
	tmuxName := ""
	if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil {
		tmuxName = tmuxSess.Name
	}
	out.ErrorWithData(core.ProcessAccountMismatchText(verb, inst.ID, inst.Title, cause), ErrCodeProcessAccountMismatch,
		sessionProcessAccountMismatchJSON(inst.ID, inst.Title, tmuxName, instanceProcessAccount(inst)))
}
