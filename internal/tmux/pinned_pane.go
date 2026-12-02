package tmux

import "errors"

// ErrAgentPaneUnconfirmed refuses a send to a Claude-compatible session when
// tmux can't confirm the pane Claude runs in: the first pane of the session's
// first window, still alive. Nothing was typed, so the send is safe to repeat.
var ErrAgentPaneUnconfirmed = errors.New("can't confirm the session's Claude pane")

// PinnedPane is a Session during one send. Stub until the send guard lands:
// nothing is pinned, so everything is still the Session's.
type PinnedPane struct {
	*Session
}

// SendPinner is a pane that a send can be pinned to. *Session and *PinnedPane
// are both SendPinners.
type SendPinner interface {
	PinForSend() (*PinnedPane, error)
}

// PinForSend starts a send. Stub until the send guard lands: it pins nothing
// and never refuses, so the send uses the session's active pane at each step.
func (s *Session) PinForSend() (*PinnedPane, error) {
	return &PinnedPane{Session: s}, nil
}

// PinForSend returns p: a send that is already pinned stays on its pane.
func (p *PinnedPane) PinForSend() (*PinnedPane, error) { return p, nil }
