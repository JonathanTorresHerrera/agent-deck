package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// How the commands report a message that was stopped with nothing wrong with
// its session (core.MessageStopped): Claude's folder-trust prompt stopped it,
// or the session's Claude pane could not be confirmed.

// pinForSend keeps a send on the session's Claude pane (see
// tmux.Session.PinForSend). Its error wraps tmux.ErrAgentPaneUnconfirmed: that
// pane could not be confirmed, nothing was typed, and the send must not go on.
// A target that can't be pinned is returned as it is.
func pinForSend(target sendRetryTarget) (sendRetryTarget, error) {
	pinner, ok := target.(tmux.SendPinner)
	if !ok {
		return target, nil
	}
	pinned, err := pinner.PinForSend()
	if err != nil {
		return nil, err
	}
	return pinned, nil
}

// splitTrustPromptStop separates the errors of a start that leave a good
// session running: they stopped its message (core.MessageStopped). Any other
// error is still a failed start.
func splitTrustPromptStop(err error) (messageErr, startErr error) {
	if core.MessageStopped(err) {
		return err, nil
	}
	return nil, err
}

// splitLaunchSendStop is splitTrustPromptStop for a launch that sends its own
// message (--no-wait), where nothing else checks that the new process is still
// alive. A Claude pane that couldn't be confirmed because the pane is gone is a
// failed start, not a stopped message: the process died.
func splitLaunchSendStop(err error, paneGone bool) (messageErr, startErr error) {
	if paneGone && errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {
		return nil, err
	}
	return splitTrustPromptStop(err)
}

// trustPromptStopNow returns err, or an error that names the prompt if it is on
// screen now. It can come up after the text was typed, and then nothing else
// says that the message didn't get through. An error that already says what
// stopped the message is returned as it is.
func trustPromptStopNow(target sendRetryTarget, err error) error {
	if core.MessageStopped(err) {
		return err
	}
	screen, captureErr := target.CapturePaneFresh()
	switch {
	case captureErr != nil || !tmux.ClaudeTrustPromptOpen(screen):
		return err
	case err == nil:
		return tmux.ErrClaudeTrustPromptAfterText
	default:
		return fmt.Errorf("%w (%v)", tmux.ErrClaudeTrustPromptAfterText, err)
	}
}

// trustPromptResult is the send result for an error that stopped a message:
// the delivery and reason code that `session send` reports for it.
func trustPromptResult(err error) sendDeliveryResult {
	delivery, reasonCode := core.MessageStopDelivery(err)
	return sendDeliveryResult{delivery: delivery, reasonCode: reasonCode, transport: "tmux"}
}

// journalTrustPromptStop logs an error that stopped a message, and ignores any
// other. It uses the session event journal, because CLI commands never open the
// debug log. Call it after the result is printed, as for every send.
func journalTrustPromptStop(profile, sessionID string, err error) {
	if core.MessageStopped(err) {
		recordSendEvent(profile, sessionID, sendEventDetail(trustPromptResult(err), err, time.Now()))
	}
}

// messageNotSentJSON adds to data how a session started without its message.
func messageNotSentJSON(data map[string]interface{}, cause error) map[string]interface{} {
	for field, value := range trustPromptResult(cause).jsonFields() {
		data[field] = value
	}
	data["started"] = true
	data["message_sent"] = false
	return data
}

// startMessageNotSentJSON is that data for session start, from either handler.
func startMessageNotSentJSON(id, title, tmuxName, claudeSessionID string, cause error) map[string]interface{} {
	data := map[string]interface{}{"id": id, "title": title}
	if tmuxName != "" {
		data["tmux"] = tmuxName
	}
	if claudeSessionID != "" {
		data["claude_session_id"] = claudeSessionID
	}
	return messageNotSentJSON(data, cause)
}

// trustPromptWaiting is the one look a Claude send takes before it is queued.
// Stub until the fix.
func trustPromptWaiting(target sendRetryTarget) bool {
	return false
}

// trustPromptRefusal is how `session send` reports a message that Claude's
// folder-trust prompt stopped before anything was typed. Stub until the fix.
func trustPromptRefusal(id, title string, err error) (string, map[string]interface{}) {
	return "", nil
}

// childLeavesJournalToWorker reports whether a queue worker's child leaves a
// refusal for the worker to log. Stub until the fix.
func childLeavesJournalToWorker(queueWorker bool, sendErr error) bool {
	return false
}

// exitMessageNotSent reports a session that is running and saved, but didn't
// get its message. It logs that, and exits 1. Nothing is undone.
func exitMessageNotSent(out *CLIOutput, profile, id, title string, data map[string]interface{}, cause error) {
	out.ErrorWithData(core.MessageNotSentText(id, title, cause), ErrCodeDeliveryFailed, data)
	journalTrustPromptStop(profile, id, cause)
	os.Exit(1)
}
