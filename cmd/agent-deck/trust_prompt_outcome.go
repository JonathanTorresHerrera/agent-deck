package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// How the commands report a message that was stopped with nothing wrong with
// its session (core.MessageStopped): Claude's folder-trust prompt stopped it,
// the session's Claude pane could not be confirmed or read, or a look at its
// Codex pane stopped it.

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
// alive. A Claude pane that couldn't be confirmed, or a look that stopped a
// Codex message, because the pane is gone is a failed start, not a stopped
// message: the process died.
func splitLaunchSendStop(err error, paneGone bool) (messageErr, startErr error) {
	var codexStop *send.CodexStop
	if paneGone && (tmux.StoppedAtUnconfirmedPane(err) || errors.As(err, &codexStop)) {
		return nil, err
	}
	return splitTrustPromptStop(err)
}

// trustPromptStopNow returns err, or an error that names the prompt if it is on
// screen now. It can come up after the text was typed, and then nothing else
// says that the message didn't get through. An error that already says what
// stopped the message is returned as it is. If nothing went wrong so far but
// the pane is gone, Claude has ended, and that is the error.
func trustPromptStopNow(target sendRetryTarget, err error) error {
	if core.MessageStopped(err) {
		return err
	}
	screen, captureErr := target.CapturePaneFresh()
	switch {
	case err == nil && send.PaneGone(captureErr):
		return fmt.Errorf("the session's Claude has ended: %w", captureErr)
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

// trustPromptWaiting is the one look a Claude send takes before it is queued:
// it pins the session's Claude pane, reads it once, and reports whether the
// folder-trust prompt is waiting there. It never waits and never types. A pane
// that can't be confirmed or read is not a prompt: the send is queued, and the
// worker's own send pins and looks again when it delivers.
func trustPromptWaiting(target sendRetryTarget) bool {
	pinned, err := pinForSend(target)
	if err != nil {
		return false
	}
	screen, err := pinned.CapturePaneFresh()
	return err == nil && tmux.ClaudeTrustPromptOpen(screen)
}

// trustPromptRefusal is how `session send` reports a message that Claude's
// folder-trust prompt stopped before anything was typed: the error text and
// the --json fields.
func trustPromptRefusal(id, title string, err error) (string, map[string]interface{}) {
	extra := sendDeliveryResult{delivery: deliveryDialogBlocked, reasonCode: reasonTrustPrompt}.jsonFields()
	extra["session_id"] = id
	extra["session_title"] = title
	return fmt.Sprintf("message not delivered to '%s': %v", title, err), extra
}

// refuseAtTrustPrompt prints that refusal, logs it when journal is set, and
// exits 1.
func refuseAtTrustPrompt(out *CLIOutput, profile, id, title string, err error, journal bool) {
	msg, extra := trustPromptRefusal(id, title, err)
	out.ErrorWithData(msg, ErrCodeDeliveryFailed, extra)
	if journal {
		journalTrustPromptStop(profile, id, err)
	}
	os.Exit(1)
}

// childLeavesJournalToWorker reports whether a queue worker's child must not
// log its refusal: Claude's folder-trust prompt stopped it before anything was
// typed, and the worker logs that once, when it ends the queued send.
func childLeavesJournalToWorker(queueWorker bool, sendErr error) bool {
	return queueWorker && errors.Is(sendErr, tmux.ErrClaudeTrustPrompt)
}

// queuedTrustPromptReason is the reason of a queued send that the worker ended
// at Claude's folder-trust prompt. Nothing was typed.
var queuedTrustPromptReason = tmux.ErrClaudeTrustPrompt.Error()

// journalQueuedTrustPromptStop logs, once, a queued send that the worker ended
// because Claude's folder-trust prompt is open.
func journalQueuedTrustPromptStop(profile, sessionID string) {
	journalTrustPromptStop(profile, sessionID, tmux.ErrClaudeTrustPrompt)
}

// exitMessageNotSent reports a session that is running and saved, but didn't
// get its message. It logs that, and exits 1. Nothing is undone.
func exitMessageNotSent(out *CLIOutput, profile, id, title string, data map[string]interface{}, cause error) {
	out.ErrorWithData(core.MessageNotSentText(id, title, cause), ErrCodeDeliveryFailed, data)
	journalTrustPromptStop(profile, id, cause)
	os.Exit(1)
}
