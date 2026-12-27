package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/asheshgoplani/agent-deck/internal/health"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// SessionStartIn is the input of session.start.
type SessionStartIn struct {
	Profile string `json:"profile" doc:"Profile whose store holds the session"`
	Session string `json:"session" doc:"Session id, id prefix, title or path"`
	Message string `json:"message,omitempty" doc:"Initial message to send once the agent is ready"`
	Yolo    bool   `json:"yolo,omitempty" doc:"Enable YOLO mode for Gemini, Codex or Hermes sessions"`
	NoWait  bool   `json:"no_wait,omitempty" doc:"Return once the process is spawned instead of waiting for the tool's session id"`
}

// SessionStartOut is the output of session.start.
type SessionStartOut struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Status is "started", or "queued" when the group is at its concurrency cap.
	Status          string `json:"status" doc:"started or queued"`
	Group           string `json:"group" doc:"Group path of the session"`
	MaxConcurrent   int    `json:"max_concurrent,omitempty" doc:"Group cap that queued the session"`
	Tmux            string `json:"tmux,omitempty" doc:"tmux session name"`
	ClaudeSessionID string `json:"claude_session_id,omitempty"`
	Message         string `json:"message,omitempty" doc:"Initial message that was sent"`
	// Instance is the in-process handle of the started session (for a
	// surface that attaches to it). Never serialized.
	Instance *session.Instance `json:"-"`
}

// Session start statuses.
const (
	StartStatusStarted = "started"
	StartStatusQueued  = "queued"
)

// MessageNotSent is the error data of a start whose message was stopped with
// nothing wrong with the session (see MessageStopped). The session is running
// and saved.
type MessageNotSent struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Tmux            string `json:"tmux,omitempty"`
	ClaudeSessionID string `json:"claude_session_id,omitempty"`
	Started         bool   `json:"started"`
	MessageSent     bool   `json:"message_sent"`
	Delivery        string `json:"delivery"`
	ReasonCode      string `json:"reason_code,omitempty"`
}

// MessageNotSentText is what every surface says about a session that started
// without its message.
func MessageNotSentText(id, title string, cause error) string {
	return fmt.Sprintf("session '%s' (%s): started, message not sent: %v", title, id, cause)
}

// MessageStopped reports whether err stopped a message but left its session
// started: Claude's folder-trust prompt or one of its menus stopped it, the
// session's Claude pane could not be confirmed or read, a look at its Codex pane
// stopped it, or the new Claude process runs on another account than the one it
// was launched with (session.ErrProcessAccountMismatch). A start that fails this
// way keeps its session. If a look finds the pane gone, the session is not
// running either.
func MessageStopped(err error) bool {
	if errors.Is(err, tmux.ErrCaptureGone) {
		return false
	}
	var codexStop *send.CodexStop
	return errors.As(err, &codexStop) || tmux.StoppedAtClaudeTrustPrompt(err) || tmux.StoppedAtClaudeMenu(err) || tmux.StoppedAtUnconfirmedPane(err) ||
		errors.Is(err, session.ErrProcessAccountMismatch)
}

// MessageStopDelivery is the delivery and reason code that `session send`
// reports for an error that stopped a message (see MessageStopped). The reason
// code is also the journal's stopped_by. Only "send_failed" says that the text
// may have been typed; the other deliveries guarantee that nothing was.
func MessageStopDelivery(err error) (delivery, reasonCode string) {
	var codexStop *send.CodexStop
	switch {
	case errors.As(err, &codexStop):
		return codexStop.Delivery, codexStop.ReasonCode
	case errors.Is(err, tmux.ErrClaudeTrustPrompt):
		return "dialog_blocked", send.CodexDialogTrust
	case errors.Is(err, tmux.ErrClaudeMenu):
		return "dialog_blocked", send.ClaudeMenu
	case errors.Is(err, tmux.ErrClaudeMenuAfterText):
		return "send_failed", send.ClaudeMenu
	case errors.Is(err, tmux.ErrClaudeTrustPromptAfterText):
		return "send_failed", send.CodexDialogTrust
	case errors.Is(err, tmux.ErrAgentPaneUnconfirmed):
		return "composer_blocked", send.AgentPaneUnconfirmed
	case errors.Is(err, tmux.ErrClaudeScreenUnreadAfterText):
		return "send_failed", send.AgentPaneUnconfirmed
	case errors.Is(err, session.ErrProcessAccountMismatch):
		return "composer_blocked", send.ProcessAccountMismatch
	}
	return "send_failed", ""
}

// ProcessAccountMismatch is the error data of a start or restart whose new
// Claude process runs on another account than the one its record names. The
// session is started, running and saved: a caller must not start it again.
// MessageSent, Delivery and ReasonCode are set when the start held its
// message because of it.
type ProcessAccountMismatch struct {
	ID              string                        `json:"id"`
	Title           string                        `json:"title"`
	Tmux            string                        `json:"tmux,omitempty"`
	ClaudeSessionID string                        `json:"claude_session_id,omitempty"`
	Account         string                        `json:"account,omitempty"`
	Verb            string                        `json:"verb"`
	Started         bool                          `json:"started"`
	Running         bool                          `json:"running"`
	Verdict         session.ProcessAccountVerdict `json:"process_account"`
	MessageSent     *bool                         `json:"message_sent,omitempty"`
	Delivery        string                        `json:"delivery,omitempty"`
	ReasonCode      string                        `json:"reason_code,omitempty"`
}

// ProcessAccountFailure returns the error every surface reports for a session
// that verb (start, restart or launch) left running and saved on another
// account, or nil when the check after its spawn found no mismatch. held is
// the error that stopped the session's message (see MessageStopped), or nil
// when no message was held. The error wraps held, or else the mismatch.
func ProcessAccountFailure(verb string, inst *session.Instance, held error) *Error {
	var mismatch *session.ProcessAccountMismatchError
	if !errors.As(inst.ProcessAccountMismatch(), &mismatch) {
		return nil
	}
	// The title and the account as the mismatch read them, under the
	// session's lock: other goroutines write them under it.
	data := &ProcessAccountMismatch{
		ID: inst.ID, Title: mismatch.Title, ClaudeSessionID: inst.ClaudeSessionID, Account: mismatch.Account,
		Verb: verb, Started: true, Running: true, Verdict: mismatch.Verdict,
	}
	if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil {
		data.Tmux = tmuxSess.Name
	}
	var cause error = mismatch
	if held != nil {
		sent := false
		data.MessageSent = &sent
		data.Delivery, data.ReasonCode = MessageStopDelivery(held)
		cause = held
	}
	return &Error{
		Code:    CodeProcessAccountMismatch,
		Message: mismatch.Report(verb+"ed", held != nil),
		Data:    data,
		Cause:   cause,
	}
}

// failMessage returns the error for a session that started and was saved, but
// whose message was stopped by cause.
func failMessage(ctx context.Context, profile string, out SessionStartOut, cause error) error {
	delivery, reasonCode := MessageStopDelivery(cause)
	data := &MessageNotSent{
		ID: out.ID, Title: out.Title, Tmux: out.Tmux, ClaudeSessionID: out.ClaudeSessionID,
		Started: true, Delivery: delivery, ReasonCode: reasonCode,
	}
	journalStoppedMessage(ctx, profile, out.ID, cause)
	return &Error{Code: CodeMessageNotSent, Message: MessageNotSentText(out.ID, out.Title, cause), Data: data, Cause: cause}
}

// journalStoppedMessage journals a message that cause stopped (see
// MessageStopped) once the command has finished: after the verdict, like a
// stop.
func journalStoppedMessage(ctx context.Context, profile, id string, cause error) {
	delivery, reasonCode := MessageStopDelivery(cause)
	AfterFunc(ctx, func() {
		detail := map[string]any{"outcome": health.SendFailed, "delivery": delivery, "transport": "tmux"}
		if reasonCode != "" {
			detail["stopped_by"] = reasonCode
		}
		session.RecordSessionEvent(profile, id, health.KindSend, detail)
	})
}

// startFailure is the error of a Start, StartWithMessage or Restart call that
// failed. A session held by an account switch, or by another start or restart,
// gets its own code, so callers can tell "try again later" from a broken session.
func startFailure(verb string, err error) error {
	code := CodeInvalid
	if errors.Is(err, session.ErrSwitchInProgress) {
		code = CodeSwitchInProgress
	}
	return &Error{Code: code, Message: fmt.Sprintf("failed to %s session: %v", verb, err), Cause: err}
}

// sessionStart starts one session. If an account switch committed between
// loading the session and starting it, Start refuses the stale copy with
// session.ErrStaleSessionRecord; it is then loaded again and started once more.
func (deps Deps) sessionStart(ctx context.Context, in SessionStartIn) (SessionStartOut, error) {
	out, err := deps.sessionStartOnce(ctx, in)
	if errors.Is(err, session.ErrStaleSessionRecord) {
		out, err = deps.sessionStartOnce(ctx, in)
	}
	return out, err
}

func (deps Deps) sessionStartOnce(ctx context.Context, in SessionStartIn) (SessionStartOut, error) {
	d, err := loadSessionData(in.Profile)
	if err != nil {
		return SessionStartOut{}, err
	}
	inst, err := deps.resolve(in.Session, d.instances)
	if err != nil {
		return SessionStartOut{}, err
	}
	if inst.Exists() {
		return SessionStartOut{}, Errorf(CodeAlreadyRunning, "session '%s' is already running", inst.Title)
	}
	if deps.ApplyYolo != nil {
		if err := deps.ApplyYolo(inst, in.Yolo); err != nil {
			return SessionStartOut{}, &Error{Code: CodeInvalid, Message: err.Error(), Cause: err}
		}
	}

	out := SessionStartOut{ID: inst.ID, Title: inst.Title, Group: inst.GroupPath, Instance: inst}

	// v1.9.1 group concurrency cap: a group at max_concurrent queues the
	// session instead of starting it; session.stop drains the queue.
	tree := session.NewGroupTreeWithGroups(d.instances, d.groups)
	max := session.GroupMaxConcurrent(tree, inst.GroupPath)
	if session.ShouldQueue(d.instances, inst.GroupPath, max) {
		inst.Status = session.StatusQueued
		if err := d.saveOr("failed to save queued state"); err != nil {
			return SessionStartOut{}, err
		}
		out.Status = StartStatusQueued
		out.MaxConcurrent = max
		return out, nil
	}

	// messageErr is set when the message was stopped with nothing wrong with
	// the session (MessageStopped). The session itself started, so it is still
	// saved.
	var messageErr error
	if in.Message != "" {
		err = inst.StartWithMessage(in.Message)
		if MessageStopped(err) {
			messageErr, err = err, nil
		}
	} else {
		err = inst.Start()
	}
	if err != nil {
		return SessionStartOut{}, startFailure("start", err)
	}
	// #2099: nil from Start only means tmux accepted the spawn.
	if err := inst.VerifySpawned(SpawnVerifyWait); err != nil {
		return SessionStartOut{}, d.failSpawn("start", inst, err)
	}
	if messageErr != nil {
		// Not PostStartSync: to close Claude's resume picker, it can press Enter.
		inst.WaitForClaudeSession(PostStartSyncWait)
	} else if !in.NoWait {
		inst.PostStartSync(PostStartSyncWait)
	}
	if err := d.saveOr("failed to save session state"); err != nil {
		return SessionStartOut{}, err
	}

	out.Status = StartStatusStarted
	if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil {
		out.Tmux = tmuxSess.Name
	}
	out.ClaudeSessionID = inst.ClaudeSessionID
	// Start returns nil, and StartWithMessage holds its message, when the new
	// Claude process runs on another account: the session is running and
	// saved, and this reports it, with the held message if there is one.
	if ce := ProcessAccountFailure("start", inst, messageErr); ce != nil {
		if messageErr != nil {
			journalStoppedMessage(ctx, in.Profile, inst.ID, messageErr)
		}
		return SessionStartOut{}, ce
	}
	if messageErr != nil {
		return SessionStartOut{}, failMessage(ctx, in.Profile, out, messageErr)
	}
	out.Message = in.Message
	return out, nil
}
