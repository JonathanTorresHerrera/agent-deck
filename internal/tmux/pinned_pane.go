package tmux

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ErrAgentPaneUnconfirmed refuses a send to a Claude-compatible session when
// tmux can't confirm the pane Claude runs in: the first pane of the session's
// first window, still alive. Or it can't read that pane's screen, which may show
// a dialog. Nothing was typed, so the send is safe to repeat.
// The error returned wraps it with the reason. Its text doesn't say that the
// message was not sent, because every caller already says so.
var ErrAgentPaneUnconfirmed = errors.New("can't confirm the session's Claude pane")

// PinnedPane is a Session during one send. For a Claude-compatible tool it is
// pinned to Claude's pane, confirmed when the send began: everything the send
// types and everything it reads, the status included, uses that pane and no
// other, so a window or pane that a person opens or focuses meanwhile can't
// make the send check one pane and type into another. For other tools
// PinForSend pins nothing; PinActivePane pins all but the status. Everything
// else is still the Session's.
type PinnedPane struct {
	*Session
	target string
	// judge reads the pane's screens for the pinned status: a Session made
	// only for that, with the tool and patterns the Session's status reads a
	// screen with, taken when the send began. It keeps what GetStatus keeps
	// between calls for as long as the pin, so the pinned status reads its
	// pane the way GetStatus would.
	judge *Session
}

// SendPinner is a pane that a send can be pinned to. *Session and *PinnedPane
// are both SendPinners.
type SendPinner interface {
	PinForSend() (*PinnedPane, error)
}

// PinForSend starts a send. For a Claude-compatible tool (the trust-prompt
// guard is on) it asks tmux once for Claude's pane, the first pane of the
// session's first window, and pins the send to it. If tmux fails, names no
// pane, or reports that pane dead, it returns an error wrapping
// ErrAgentPaneUnconfirmed instead, and the send must stop there: nothing has
// been typed. For other tools it never fails and pins nothing, so the send uses
// the session's active pane at each step, as before.
func (s *Session) PinForSend() (*PinnedPane, error) {
	if !s.claudeTrustGuard.Load() {
		return &PinnedPane{Session: s, target: s.Name}, nil
	}
	paneID, err := s.firstLivePane(s.primaryWindowTarget())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return &PinnedPane{
		Session: s,
		target:  paneID,
		judge: &Session{
			DisplayName:      s.DisplayName,
			detectedTool:     inferToolFromSessionFields(s.detectedTool, s.customToolName, s.Command),
			resolvedPatterns: s.resolvedPatterns,
		},
	}, nil
}

// PinActivePane pins a send to the pane that is the session's active one now.
// It is for a tool PinForSend doesn't pin: the send then reads and types in one
// pane, even if a person opens or focuses another one meanwhile. The status is
// still the Session's. If tmux can't name the pane, nothing may be typed.
func (s *Session) PinActivePane() (*PinnedPane, error) {
	paneID, err := s.resolvePaneID(s.Name)
	if err == nil && !strings.HasPrefix(paneID, "%") {
		// For a session that is gone, tmux names no pane and reports no error.
		_, err = s.runBoundedOutput("has-session", "-t", s.Name)
	}
	if captureGoneFromErr(err) {
		return nil, fmt.Errorf("can't tell which pane is active: %s: %w", tmuxErrorText(err), ErrCaptureGone)
	}
	if err != nil {
		return nil, fmt.Errorf("can't tell which pane is active: %s", tmuxErrorText(err))
	}
	if !strings.HasPrefix(paneID, "%") {
		return nil, errors.New("can't tell which pane is active: tmux named none")
	}
	return &PinnedPane{Session: s, target: paneID}, nil
}

// sendTarget is where a text send made on the Session itself goes: Claude's
// pane for a Claude-compatible tool, confirmed for this send alone, or the
// session's active pane for any other tool.
func (s *Session) sendTarget() (string, error) {
	if !s.claudeTrustGuard.Load() {
		return s.Name, nil
	}
	return s.firstLivePane(s.primaryWindowTarget())
}

// firstLivePane returns the ID of the first pane of window, from one tmux call
// on the session's socket. If tmux fails, lists no pane, or that pane is dead,
// it returns an error wrapping ErrAgentPaneUnconfirmed.
func (s *Session) firstLivePane(window string) (string, error) {
	out, err := s.runBoundedOutput("list-panes", "-t", window, "-F", tmuxFmt("#{pane_id}", "#{pane_dead}"))
	if err != nil {
		return "", fmt.Errorf("%w: tmux list-panes -t %s failed: %s", ErrAgentPaneUnconfirmed, window, tmuxErrorText(err))
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	paneID, dead, _ := strings.Cut(strings.TrimSpace(first), tmuxFieldSep)
	if !strings.HasPrefix(paneID, "%") {
		return "", fmt.Errorf("%w: tmux listed no pane in %s", ErrAgentPaneUnconfirmed, window)
	}
	if dead == "1" {
		return "", fmt.Errorf("%w: pane %s of %s has exited", ErrAgentPaneUnconfirmed, paneID, window)
	}
	return paneID, nil
}

// tmuxErrorText is tmux's own message for err, which exec keeps in the
// error's Stderr rather than in its text.
func tmuxErrorText(err error) string {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
			return msg
		}
	}
	return err.Error()
}

// pinPane returns the ID of the pane target stands for now. It returns target
// unchanged if that is already a pane ID, or if tmux can't say. Sends to other
// tools use it for payloads large enough to need the transport probe (issue
// #1793); a send to Claude is pinned by PinForSend or sendTarget instead, and
// refused when its pane can't be confirmed.
func (s *Session) pinPane(target string) string {
	if strings.HasPrefix(target, "%") {
		return target
	}
	if paneID, err := s.resolvePaneID(target); err == nil && paneID != "" {
		return paneID
	}
	return target
}

// PinForSend returns p: a send that is already pinned stays on its pane.
func (p *PinnedPane) PinForSend() (*PinnedPane, error) { return p, nil }

// PinActivePane returns p if it is already pinned to a pane.
func (p *PinnedPane) PinActivePane() (*PinnedPane, error) {
	if strings.HasPrefix(p.target, "%") {
		return p, nil
	}
	return p.Session.PinActivePane()
}

func (p *PinnedPane) CapturePaneFresh() (string, error) {
	return p.capturePaneFreshFrom(p.target)
}

func (p *PinnedPane) CaptureHistoryLines(n int) (string, error) {
	return p.captureHistoryLinesFrom(p.target, n)
}

func (p *PinnedPane) PaneLineCapacity() (int, bool) {
	return p.paneLineCapacityOf(p.target)
}

func (p *PinnedPane) SendKeysAndEnter(keys string) error {
	return p.sendKeysAndEnterCheckedToTarget(p.target, keys, nil, nil, false)
}

func (p *PinnedPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check PostPasteCheck) error {
	return p.sendKeysAndEnterCheckedToTarget(p.target, keys, capture, check, false)
}

func (p *PinnedPane) SendKeysChunked(content string) error {
	return p.sendTextOnlyToTarget(p.target, content)
}

// SendEnter presses Enter in the pane, to submit text that was typed before. At
// Claude's folder-trust prompt it presses nothing at all, not even the Escape
// that puts a vim-mode composer in insert mode, and returns
// ErrClaudeTrustPrompt: either key would answer the prompt. At one of Claude's
// menus it returns ErrClaudeMenuAfterText, and if the screen can't be read,
// ErrClaudeScreenUnreadAfterText.
func (p *PinnedPane) SendEnter() error {
	return p.pressEnter(false)
}

// AnswerMenuWithEnter is SendEnter for a menu whose selected option the caller
// has read and wants. It is refused at the account dialog, as AnswerMenu is.
func (p *PinnedPane) AnswerMenuWithEnter() error {
	return p.pressEnter(true)
}

func (p *PinnedPane) pressEnter(answersMenu bool) error {
	if err := p.refuseAtClaudeDialog(p.target, answersMenu, true); errors.Is(err, ErrClaudeTrustPrompt) {
		return err
	} else if err != nil {
		return afterText(err)
	}
	p.ensureInsertModeOnTarget(p.target)
	return p.sendEnterRawToTarget(p.target)
}

// SendNamedKey sends a tmux key name to the pane.
func (p *PinnedPane) SendNamedKey(key string) error {
	p.invalidateCache()
	return runSendKeysBounded(keySenderExec(p.SocketName, "send-keys", "-t", p.target, key))
}

// SendCtrlC sends Ctrl+C to the pane.
func (p *PinnedPane) SendCtrlC() error {
	p.invalidateCache()
	return runSendKeysBounded(p.tmuxCmd("send-keys", "-t", p.target, "C-c"))
}

// GetStatus judges the pane alone: "inactive" once it has exited or is gone,
// "active" while its title shows Claude's working spinner, otherwise what its
// own screen shows ("active", "error", "waiting", or "idle" when the screen
// carries no cue), read with the history kept across this pin's calls, as the
// Session's status keeps it (see judgeFrame). The Session's status reads the
// session's active pane, so it can describe a pane other than the one the
// send types into. This one never reports "starting". Without a judge, so for
// every tool but Claude, it is the Session's status.
func (p *PinnedPane) GetStatus() (string, error) {
	if p.judge == nil {
		return p.Session.GetStatus()
	}
	out, err := p.runBoundedOutput("display-message", "-t", p.target, "-p", tmuxFmt("#{pane_dead}", "#{pane_title}"))
	if err != nil {
		if captureGoneFromErr(err) {
			return "inactive", nil
		}
		return "", fmt.Errorf("failed to read pane %s: %w", p.target, err)
	}
	// The title is free text, so it comes last and keeps any separator in it.
	dead, title, _ := strings.Cut(strings.TrimSpace(string(out)), tmuxFieldSep)
	if dead == "1" {
		return "inactive", nil
	}
	// The Session's status reads the title first too: the screen alone can
	// miss a turn in progress.
	if AnalyzePaneTitle(title, "") == TitleStateWorking {
		p.judge.markWorking()
		return "active", nil
	}
	content, err := p.capturePaneFreshFrom(p.target)
	if err != nil {
		if errors.Is(err, ErrCaptureGone) {
			return "inactive", nil
		}
		return "", err
	}
	return p.judge.judgeFrame(content), nil
}

// MoveOwnershipDown can only navigate the verified Claude pane, never a
// session name whose selected window could have changed since capture.
func (p *PinnedPane) MoveOwnershipDown() error {
	if p.judge == nil || !strings.HasPrefix(p.target, "%") {
		return ErrAgentPaneUnconfirmed
	}
	p.invalidateCache()
	return runSendKeysBounded(p.tmuxCmd("send-keys", "-t", p.target, "Down"))
}
