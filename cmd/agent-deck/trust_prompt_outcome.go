package main

// How the commands report a message that was stopped with nothing wrong with
// its session: Claude's folder-trust prompt stopped it, or the session's
// Claude pane could not be confirmed.
//
// Stubs: the real behaviour comes with the fix. Until then they keep the old
// behaviour: no error counts as a stopped message, nothing extra is reported,
// and nothing is logged.

// splitTrustPromptStop separates the errors of a start that leave a good
// session running: they stopped its message. Any other error is still a
// failed start.
//
// Stub: every error is still a failed start, as before.
func splitTrustPromptStop(err error) (messageErr, startErr error) {
	return nil, err
}

// splitLaunchSendStop is splitTrustPromptStop for a launch that sends its own
// message (--no-wait).
//
// Stub: every error is still a failed start, as before.
func splitLaunchSendStop(err error, paneGone bool) (messageErr, startErr error) {
	return nil, err
}

// trustPromptStopNow returns err, or an error that names the prompt if it is on
// screen now.
//
// Stub: it does not look at the screen, and returns err as it is.
func trustPromptStopNow(target sendRetryTarget, err error) error {
	return err
}

// trustPromptResult is the send result for an error that stopped a message:
// the delivery and reason code that `session send` reports for it.
//
// Stub: no delivery and no reason code.
func trustPromptResult(err error) sendDeliveryResult {
	return sendDeliveryResult{}
}

// journalTrustPromptStop logs an error that stopped a message, and ignores any
// other.
//
// Stub: it logs nothing, as before.
func journalTrustPromptStop(profile, sessionID string, err error) {}

// messageNotSentJSON adds to data how a session started without its message.
//
// Stub: it adds nothing.
func messageNotSentJSON(data map[string]interface{}, cause error) map[string]interface{} {
	return data
}
