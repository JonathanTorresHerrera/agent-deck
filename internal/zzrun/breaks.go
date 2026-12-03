package zzrun

// Deliberate breaks for the send guard (the trust prompt, the pane pin, the
// keyed replay and the pinned status) and for the surfaces it reaches (the web
// command center, remote exec and SSH-backed sessions), in the format of
// internal/zzrun/zzrun.go. Each file is relative to the repo root. Breaks come
// in groups. Each group names the package its tests are in and the -run
// pattern; run each group against that package only.
// Each old string occurs exactly once in its file at the head d01e3859.
// 78 breaks in all.
// Group Tmux: go test ./internal/tmux/ -run patternTmux (9 breaks).
const patternTmux = "^(TestClaudeTrustPromptOpen|TestClassifyPaneFrame_MenuBelowAwaitedAgentDoesNotPanic|TestJudgeFrame_)"

var breaksTmux = []deliberateBreak{
	{"the frame classifier has no state tracker for a menu below an awaited agent", "internal/tmux/frame_classify.go", "\t// markBackgroundWorkActiveLocked needs the tracker, and an open Claude menu\n\t// returns from the busy check before anything else creates it.\n\ts.ensureStateTrackerLocked()\n", ""},
	{"the detector never sees the prompt", "internal/tmux/trust_dialog.go", "return claudeTrustPromptRE.MatchString(strings.Join(strings.Fields(StripANSI(screen)), \"\"))", "return false"},
	{"a prompt quoted above an input box counts as waiting", "internal/tmux/trust_dialog.go", "+ claudeTrustCovered + `)$`", "+ claudeTrustCovered + `)`"},
	{"only the ❯ marker counts", "internal/tmux/trust_dialog.go", "`[❯>]` + claudeTrustNo + claudeTrustYes + `|` + claudeTrustNo + `[❯>]` + claudeTrustYes + `|` +\n\t`[❯>]` + claudeTrustYes + claudeTrustNo + `|` + claudeTrustYes + `[❯>]` + claudeTrustNo +", "`[❯]` + claudeTrustNo + claudeTrustYes + `|` + claudeTrustNo + `[❯]` + claudeTrustYes + `|` +\n\t`[❯]` + claudeTrustYes + claudeTrustNo + `|` + claudeTrustYes + `[❯]` + claudeTrustNo +"},
	{"a message over the key hint hides the prompt", "internal/tmux/trust_dialog.go", "Press.{1,16}againtoexit|` + claudeTrustCovered + `)$`", "Press.{1,16}againtoexit)$`"},
	{"a prompt right after work is not held", "internal/tmux/frame_classify.go", "if verdict == FrameWaiting && s.shouldHoldActiveOnPromptLocked() {", "if false && verdict == FrameWaiting && s.shouldHoldActiveOnPromptLocked() {"},
	{"the hold is not cleared by more work", "internal/tmux/frame_classify.go", "\t\treturn \"active\"\n\t}\n\ts.resetPromptNoBusyHoldLocked()\n\tswitch verdict {", "\t\treturn \"active\"\n\t}\n\tswitch verdict {"},
	{"work on the screen is not remembered for the hold", "internal/tmux/frame_classify.go", "\tcase FrameActive:\n\t\ts.lastStableStatus = \"active\"", "\tcase FrameActive:\n\t\ts.lastStableStatus = \"waiting\""},
	{"work in the title starts no grace", "internal/tmux/frame_classify.go", "\ts.stateTracker.spinnerTracker.MarkBusy()\n\ts.resetPromptNoBusyHoldLocked()\n\ts.lastStableStatus = \"active\"\n}", "\ts.resetPromptNoBusyHoldLocked()\n\ts.lastStableStatus = \"active\"\n}"},
}

// Group Session: go test ./internal/session/ -run patternSession (23 breaks).
// Most of these change internal/tmux; its behaviour is tested from internal/session, on real panes.
const patternSession = "^(TestPinForSend|TestClaudeSend|TestSendMessageWhenReady|TestClaudeTrustPrompt|TestAutoResolveClaudeResumePicker|TestAutoConfirmClaudeResumePicker|TestPersistence_LaunchMessageNotSent)"

var breaksSession = []deliberateBreak{
	{"the send guard is never on", "internal/tmux/trust_dialog.go", "s.claudeTrustGuard.Store(on)", "s.claudeTrustGuard.Store(false && on)"},
	{"the guard never refuses", "internal/tmux/trust_dialog.go", "if err == nil && ClaudeTrustPromptOpen(string(screen)) {", "if false && err == nil && ClaudeTrustPromptOpen(string(screen)) {"},
	{"a screen that cannot be read refuses", "internal/tmux/trust_dialog.go", "if err == nil && ClaudeTrustPromptOpen(string(screen)) {", "if err != nil || ClaudeTrustPromptOpen(string(screen)) {"},
	{"the first key is not checked", "internal/tmux/tmux.go", "\t// Before the insert-mode Escape below, which would also answer the prompt.\n\tif err := s.refuseAtClaudeTrustPrompt(target); err != nil {\n\t\treturn err\n\t}\n", ""},
	{"Enter is not checked again after the text", "internal/tmux/tmux.go", "\tif s.refuseAtClaudeTrustPrompt(target) != nil {\n\t\treturn ErrClaudeTrustPromptAfterText\n\t}\n", ""},
	{"SendKeysChunked is not checked", "internal/tmux/tmux.go", "\tif err := s.refuseAtClaudeTrustPrompt(target); err != nil {\n\t\treturn err\n\t}\n\treturn s.sendKeysChunkedToTarget(target, content)", "\treturn s.sendKeysChunkedToTarget(target, content)"},
	{"PinForSend pins nothing", "internal/tmux/pinned_pane.go", "\tif !s.claudeTrustGuard.Load() {\n\t\treturn &PinnedPane{Session: s, target: s.Name}, nil\n\t}\n\tpaneID, err := s.firstLivePane(s.primaryWindowTarget())", "\tif true {\n\t\treturn &PinnedPane{Session: s, target: s.Name}, nil\n\t}\n\tpaneID, err := s.firstLivePane(s.primaryWindowTarget())"},
	{"a send is pinned to the active window's pane", "internal/tmux/pinned_pane.go", "paneID, err := s.firstLivePane(s.primaryWindowTarget())", "paneID, err := s.firstLivePane(s.Name)"},
	{"sends made on the Session are not pinned", "internal/tmux/pinned_pane.go", "\treturn s.firstLivePane(s.primaryWindowTarget())", "\treturn s.Name, nil"},
	{"a dead pane is confirmed", "internal/tmux/pinned_pane.go", "\tif dead == \"1\" {\n\t\treturn \"\", fmt.Errorf(", "\tif dead == \"dead\" {\n\t\treturn \"\", fmt.Errorf("},
	{"no pane listed falls back to the window", "internal/tmux/pinned_pane.go", "\t\treturn \"\", fmt.Errorf(\"%w: tmux listed no pane in %s\", ErrAgentPaneUnconfirmed, window)", "\t\treturn window, nil"},
	{"a tmux error falls back to the window", "internal/tmux/pinned_pane.go", "\t\treturn \"\", fmt.Errorf(\"%w: tmux list-panes -t %s failed: %s\", ErrAgentPaneUnconfirmed, window, tmuxErrorText(err))", "\t\treturn window, nil"},
	{"a pinned Enter at the prompt presses keys", "internal/tmux/pinned_pane.go", "\tif err := p.refuseAtClaudeTrustPrompt(p.target); err != nil {\n\t\treturn err\n\t}\n\tp.ensureInsertModeOnTarget(p.target)", "\tp.ensureInsertModeOnTarget(p.target)"},
	{"the pinned status reads the session's active pane", "internal/tmux/pinned_pane.go", "\tif p.target == p.Name {", "\tif true {"},
	{"the pinned status ignores the pane's title", "internal/tmux/pinned_pane.go", "if AnalyzePaneTitle(title, \"\") == TitleStateWorking {", "if false && AnalyzePaneTitle(title, \"\") == TitleStateWorking {"},
	{"a pinned capture stands in for the session's", "internal/tmux/tmux.go", "\tif target == s.Name {\n\t\ts.cacheMu.Lock()", "\tif true {\n\t\ts.cacheMu.Lock()"},
	{"a window send is not confirmed on that window's pane", "internal/tmux/tmux.go", "\t\tpaneID, err := s.firstLivePane(target)", "\t\tpaneID, err := target, error(nil)"},
	{"the guard is on for the claude tool only", "internal/session/instance.go", "i.tmuxSession.SetClaudeTrustGuard(IsClaudeCompatible(i.Tool))", "i.tmuxSession.SetClaudeTrustGuard(i.Tool == \"claude\")"},
	{"the resume picker presses Enter at the prompt", "internal/session/claude_resume_picker.go", "\t\tif tmux.ClaudeTrustPromptOpen(pane) {", "\t\tif false && tmux.ClaudeTrustPromptOpen(pane) {"},
	{"the resume picker reads the session, not the pane it presses", "internal/session/instance.go", "_, _ = autoResolveClaudeResumePicker(ctx, pane, pane, autoResumeOptions{", "_, _ = autoResolveClaudeResumePicker(ctx, i.tmuxSession, pane, autoResumeOptions{"},
	{"a stopped keyed launch records nothing", "internal/session/launch_idempotency.go", "\treturn s.db.WriteToolDataExtra(id, toolDataLaunchMessageStatus, raw)", "\t_ = raw\n\treturn nil"},
	{"the pinned status keeps no history", "internal/tmux/pinned_pane.go", "\treturn p.judge.judgeFrame(content), nil", "\treturn (&Session{DisplayName: p.DisplayName, detectedTool: p.judge.detectedTool, resolvedPatterns: p.judge.resolvedPatterns}).judgeFrame(content), nil"},
	{"the pinned status forgets the work its title showed", "internal/tmux/pinned_pane.go", "\t\tp.judge.markWorking()\n", ""},
}

// Group Send: go test ./internal/send/ -run patternSend (9 breaks).
const patternSend = "^(TestWaitForAgentReady|TestNudgeEnter|TestTrustPrompt_|TestGuardComposerDraft_RefusesAtOnce|TestGuardComposerDraft_SettleLook|TestClassify_|TestVerdict_)"

var breaksSend = []deliberateBreak{
	{"the composer guard ignores the prompt", "internal/send/guard.go", "\t\tif tmux.ClaudeTrustPromptOpen(raw) {", "\t\tif false && tmux.ClaudeTrustPromptOpen(raw) {"},
	{"an Enter retry ignores the prompt", "internal/send/attribution.go", "\tif tmux.ClaudeTrustPromptOpen(c.Raw) {", "\tif false && tmux.ClaudeTrustPromptOpen(c.Raw) {"},
	{"the readiness wait passes the prompt while starting", "internal/send/ready.go", "captureErr == nil && tmux.ClaudeTrustPromptOpen(rawContent) {", "captureErr == nil && false && tmux.ClaudeTrustPromptOpen(rawContent) {"},
	{"the readiness wait passes the prompt once ready", "internal/send/ready.go", "if tmux.ClaudeTrustPromptOpen(rawContent) {", "if false && tmux.ClaudeTrustPromptOpen(rawContent) {"},
	{"the prompt's ❯ row counts as an input box", "internal/send/ready.go", "return HasCurrentComposerPrompt(content) && !tmux.ClaudeTrustPromptOpen(content)", "return HasCurrentComposerPrompt(content)"},
	{"the verdict never sees the prompt", "internal/send/outcome.go", "ev.TrustPrompt = tmux.ClaudeTrustPromptOpen(o.last)", "ev.TrustPrompt = false && tmux.ClaudeTrustPromptOpen(o.last)"},
	{"an open menu outranks the prompt", "internal/send/outcome.go", "\tif ev.TrustPrompt {", "\tif ev.TrustPrompt && !ev.MenuOpen {"},
	{"the settle look misses the prompt", "internal/send/guard.go", "\tif err == nil && tmux.ClaudeTrustPromptOpen(raw) {", "\tif false && err == nil && tmux.ClaudeTrustPromptOpen(raw) {"},
	{"the settle look refuses the prompt as a draft", "internal/send/guard.go", "return ComposerGuardResult{Held: time.Since(start), Refused: true, TrustPrompt: true}\n\t}\n\tif err == nil && composerProvenanceFree", "return ComposerGuardResult{Held: time.Since(start), Refused: true}\n\t}\n\tif err == nil && composerProvenanceFree"},
}

// Group Core: go test ./internal/core/ -run patternCore (3 breaks).
const patternCore = "^(TestFailMessage)"

var breaksCore = []deliberateBreak{
	{"an unconfirmed pane fails the start", "internal/core/session_start.go", "return tmux.StoppedAtClaudeTrustPrompt(err) || errors.Is(err, tmux.ErrAgentPaneUnconfirmed)", "return tmux.StoppedAtClaudeTrustPrompt(err)"},
	{"a prompt after the text says nothing was typed", "internal/core/session_start.go", "case errors.Is(err, tmux.ErrClaudeTrustPromptAfterText):\n\t\treturn \"send_failed\", send.CodexDialogTrust", "case errors.Is(err, tmux.ErrClaudeTrustPromptAfterText):\n\t\treturn \"dialog_blocked\", send.CodexDialogTrust"},
	{"an unconfirmed pane has no reason code", "internal/core/session_start.go", "\t\treturn \"composer_blocked\", send.AgentPaneUnconfirmed", "\t\treturn \"composer_blocked\", \"\""},
}

// Group Cmd: go test ./cmd/agent-deck/ -run patternCmd (21 breaks).
const patternCmd = "^(TestSplitTrustPromptStop|TestSplitLaunchSendStop|TestTrustPromptStopNow|TestRestartOutcome_SaysContinueWasNotDelivered|TestContextVerify_|TestExecuteSend_|TestSendWithRetry_|TestSendRetries_|TestLaunchRetry_|TestLaunchIdempotencyKey(Replay|Retry)|TestLegacyErrorCodeMapping|TestLaunchMessage_|TestSessionSendHelp|TestCoreCommandHelpGolden)"

var breaksCmd = []deliberateBreak{
	{"the keyed record is written after the stop is handed on, late again", "cmd/agent-deck/launch_cmd.go", "\tif launchKey != \"\" {\n\t\tif err := storage.SaveLaunchMessageStatus(id, session.LaunchMessageNotSent); err != nil {\n\t\t\tfmt.Fprintf(os.Stderr, \"Warning: could not record that the message was not sent, so a retry with the same key may report this launch as done: %v\\n\", err)\n\t\t}\n\t}\n\tafterLaunchMessageStopped()", "\tafterLaunchMessageStopped()\n\tif launchKey != \"\" {\n\t\tif err := storage.SaveLaunchMessageStatus(id, session.LaunchMessageNotSent); err != nil {\n\t\t\tfmt.Fprintf(os.Stderr, \"Warning: could not record that the message was not sent, so a retry with the same key may report this launch as done: %v\\n\", err)\n\t\t}\n\t}"},
	{"a stopped message fails the start", "cmd/agent-deck/trust_prompt_outcome.go", "\tif core.MessageStopped(err) {\n\t\treturn err, nil", "\tif false && core.MessageStopped(err) {\n\t\treturn err, nil"},
	{"a launch whose pane is gone keeps its session", "cmd/agent-deck/trust_prompt_outcome.go", "if paneGone && errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {", "if false && paneGone && errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {"},
	{"the launch check never looks for the prompt", "cmd/agent-deck/trust_prompt_outcome.go", "case captureErr != nil || !tmux.ClaudeTrustPromptOpen(screen):", "case true || captureErr != nil || !tmux.ClaudeTrustPromptOpen(screen):"},
	{"a stopped message is not journaled", "cmd/agent-deck/trust_prompt_outcome.go", "\tif core.MessageStopped(err) {\n\t\trecordSendEvent(", "\tif false && core.MessageStopped(err) {\n\t\trecordSendEvent("},
	{"an unconfirmed pane is a failed send", "cmd/agent-deck/session_cmd.go", "\t\tif errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {\n\t\t\treturn deliveryComposerBlocked, err", "\t\tif false && errors.Is(err, tmux.ErrAgentPaneUnconfirmed) {\n\t\t\treturn deliveryComposerBlocked, err"},
	{"a prompt after Enter is an open menu", "cmd/agent-deck/session_cmd.go", "\tcase send.FailureTrustPrompt:\n\t\treturn deliverySendFailed, tmux.ErrClaudeTrustPromptAfterText", "\tcase send.FailureTrustPrompt:\n\t\treturn deliveryMenuOpen, errors.New(v.Message)"},
	{"session send types into the unpinned target", "cmd/agent-deck/session_cmd.go", "\t\ttarget = pinned", "\t\t_ = pinned"},
	{"context --verify is not pinned", "cmd/agent-deck/session_context_verify.go", "if pane, ok := sess.(tmux.SendPinner); ok {", "if pane, ok := sess.(tmux.SendPinner); ok && false {"},
	{"a refused continue is not reported", "cmd/agent-deck/restart_outcome.go", "if o.ContinueErr != nil {\n\t\tfmt.Fprintf(w,", "if false {\n\t\tfmt.Fprintf(w,"},
	{"a keyed retry of a stopped launch replays as done", "cmd/agent-deck/launch_account_record.go", "if existing.LaunchMessageStatus == session.LaunchMessageNotSent {", "if false && existing.LaunchMessageStatus == session.LaunchMessageNotSent {"},
	{"the options count in one order only (only the cmd tests show Yes first)", "internal/tmux/trust_dialog.go", "`[❯>]` + claudeTrustYes + claudeTrustNo + `|` + claudeTrustYes + `[❯>]` + claudeTrustNo +", "`[❯>]` + claudeTrustNo + claudeTrustYes + `|` + claudeTrustNo + `[❯>]` + claudeTrustYes +"},
	{"MESSAGE_NOT_SENT is an invalid operation", "cmd/agent-deck/core_cli.go", "\tcase core.CodeMessageNotSent:\n\t\treturn ErrCodeDeliveryFailed, 1", "\tcase core.CodeMessageNotSent:\n\t\treturn ErrCodeInvalidOperation, 1"},
	{"the launch check drops a prompt it finds at once", "cmd/agent-deck/launch_verify_prompt.go", "case promptAtTrustPrompt:\n\t\twarnTrustPrompt(warn)\n\t\treturn tmux.ErrClaudeTrustPromptAfterText\n\t}\n\t// The retry", "case promptAtTrustPrompt:\n\t\twarnTrustPrompt(warn)\n\t\treturn nil\n\t}\n\t// The retry"},
	{"the launch check drops a prompt it finds before the retry", "cmd/agent-deck/launch_verify_prompt.go", "// The check below would blame the composer.\n\t\twarnTrustPrompt(warn)\n\t\treturn tmux.ErrClaudeTrustPromptAfterText", "// The check below would blame the composer.\n\t\twarnTrustPrompt(warn)\n\t\treturn nil"},
	{"the launch check drops a prompt it finds after the retry", "cmd/agent-deck/launch_verify_prompt.go", "\t\twarnTrustPrompt(warn)\n\t\treturn tmux.ErrClaudeTrustPromptAfterText\n\t}\n\tif warn != nil {", "\t\twarnTrustPrompt(warn)\n\t\treturn nil\n\t}\n\tif warn != nil {"},
	{"a launch check it can't confirm stops the launch", "cmd/agent-deck/launch_verify_prompt.go", "session may still be on the welcome screen\")\n\t}\n\treturn nil\n}", "session may still be on the welcome screen\")\n\t}\n\treturn tmux.ErrClaudeTrustPromptAfterText\n}"},
	{"the launch drops what its check found", "cmd/agent-deck/launch_cmd.go", "\t\terr = verifyPromptConsumedAfterLaunchAttributed(", "\t\t_ = verifyPromptConsumedAfterLaunchAttributed("},
	{"session send --help does not say where a Claude send goes", "cmd/agent-deck/session_cmd.go", "\t\tfmt.Println(\"A Claude send that types into the pane uses the first pane of the session's\")\n", ""},
	{"session start --help (legacy) does not say what a refused message leaves", "cmd/agent-deck/session_cmd.go", "\t\tfmt.Println(\"A refused initial message leaves the session started: Claude's folder-trust\")\n", ""},
	{"session start --help (registry) does not say what a refused message leaves", "cmd/agent-deck/core_cli_session.go", "\t\tfmt.Println(\"A refused initial message leaves the session started: Claude's folder-trust\")\n", ""},
}

// Group UI: go test ./internal/ui/ -run patternUI (5 breaks).
const patternUI = "^(TestDeliverToConductorPane_|TestQuickApprove_ShowsARefusal|TestInlinePrompt_ShowsARefusal|TestWatcherEvent_ShowsARefusal|TestHealthAlert_ShowsARefusal|TestHeartbeatFailures_AreShownByTicks|TestFailedSends_WaitForTheErrorOnScreen)"

var breaksUI = []deliberateBreak{
	{"a conductor delivery does not name the prompt", "internal/ui/home.go", "\tif guard.TrustPrompt {\n\t\treturn tmux.ErrClaudeTrustPrompt\n\t}", "\tif false && guard.TrustPrompt {\n\t\treturn tmux.ErrClaudeTrustPrompt\n\t}"},
	{"an unconfirmed pane is delivered to unpinned", "internal/ui/home.go", "\t\tpane, err := pinner.PinForSend()\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tp = pane", "\t\tif pane, err := pinner.PinForSend(); err == nil {\n\t\t\tp = pane\n\t\t}"},
	{"a failed send is never shown", "internal/ui/home.go", "\t\th.setError(h.failedSends[0])\n", ""},
	{"a waiting failure replaces the error on screen", "internal/ui/home.go", "\tif h.err == nil && len(h.failedSends) > 0 {", "\tif len(h.failedSends) > 0 {"},
	{"a conductor delivery times out at a prompt after its text", "internal/ui/home.go", "\t\t\treturn tmux.ErrClaudeTrustPromptAfterText\n\t\tcase send.HasUnsentComposerPrompt(content, msg):", "\t\tcase send.HasUnsentComposerPrompt(content, msg):"},
}

// Group Eval: go test ./tests/eval/session/ -run patternEval (3 breaks).
// Needs -tags eval_smoke; the eval builds the binary itself.
const patternEval = "^TestEval_Session_(LaunchKeepsASessionItsMessageCouldNotReach|StartKeepsASessionItsMessageCouldNotReach)"

var breaksEval = []deliberateBreak{
	{"session.start fails a start whose message was stopped", "internal/core/session_start.go", "\t\tif MessageStopped(err) {\n\t\t\tmessageErr, err = err, nil", "\t\tif false && MessageStopped(err) {\n\t\t\tmessageErr, err = err, nil"},
	{"launch --no-wait rolls back a refused launch", "cmd/agent-deck/launch_cmd.go", "if messageErr, err = splitLaunchSendStop(err, paneGone); err != nil {", "if messageErr, err = nil, err; err != nil {"},
	{"a refused keyed launch records nothing", "cmd/agent-deck/launch_cmd.go", "\tif launchKey != \"\" {\n\t\tif err := storage.SaveLaunchMessageStatus(", "\tif false && launchKey != \"\" {\n\t\tif err := storage.SaveLaunchMessageStatus("},
}

// Group Web: go test ./internal/web/ -run patternWeb (1 breaks).
const patternWeb = "^TestCommandCenterAskReportsARefusedSend$"

var breaksWeb = []deliberateBreak{
	{"a refused send is answered as accepted (202 SEND_OK)", "internal/web/handlers_command_center.go", "writeAPIError(w, http.StatusBadGateway, \"SEND_FAILED\", \"failed to deliver to target\")", "writeAPIError(w, http.StatusAccepted, \"SEND_OK\", \"failed to deliver to target\")"},
}

// Group Remote: go test ./cmd/agent-deck/ -run patternRemote (2 breaks).
// Needs tmux and an OpenSSH client: without either the test skips, and both
// breaks would show as SURVIVED. The test builds the agent-deck binary itself
// (the go build in channelsCLIBinary inherits GOFLAGS, so it sees the overlay),
// and that one binary runs on both ends of the SSH fixture. Groups entry:
// "Remote": {"Remote", "./cmd/agent-deck/", patternRemote, "", "300s", breaksRemote},
const patternRemote = "^TestRemoteTrustPromptRefusalsReachTheCaller$"

var breaksRemote = []deliberateBreak{
	{"remote exec drops the remote exit code", "cmd/agent-deck/remote_exec.go", "return exitErr.ExitCode(), nil // SSH already forwarded the diagnostic.", "return 0, nil // deliberately broken: drops the remote exit code"},
	{"remote exec swallows the remote stderr", "cmd/agent-deck/remote_exec.go", "var stderr io.Writer = os.Stderr", "var stderr io.Writer = io.Discard // deliberately broken: swallows remote stderr"},
}

// Group SSH: go test ./cmd/agent-deck/ -run patternSSH (2 breaks).
// The second is the same replacement as the Session group's "a send is pinned
// to the active window's pane", here run against this test.
const patternSSH = "^TestSessionSend_SSHBackedClaudeRefusesAtTrustPrompt$"

var breaksSSH = []deliberateBreak{
	{"the guard is off for SSH-backed sessions", "internal/session/instance.go", "i.tmuxSession.SetClaudeTrustGuard(IsClaudeCompatible(i.Tool))", "i.tmuxSession.SetClaudeTrustGuard(IsClaudeCompatible(i.Tool) && !i.IsSSH())"},
	{"an SSH send is pinned to the active window's pane", "internal/tmux/pinned_pane.go", "paneID, err := s.firstLivePane(s.primaryWindowTarget())", "paneID, err := s.firstLivePane(s.Name)"},
}
