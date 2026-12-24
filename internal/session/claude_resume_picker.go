package session

import (
	"context"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// claudeResumePickerCapturer is the minimal pane-read surface needed by the
// auto-handler. *tmux.PinnedPane satisfies it via CapturePaneFresh().
type claudeResumePickerCapturer interface {
	CapturePaneFresh() (string, error)
}

// claudeResumePickerSender is the minimal key-write surface needed by the
// auto-handler. *tmux.PinnedPane satisfies it via SendEnter().
type claudeResumePickerSender interface {
	SendEnter() error
}

// resumePickerPane answers the picker in a pane that refuses every other Enter
// at a menu.
type resumePickerPane struct{ *tmux.PinnedPane }

func (p resumePickerPane) SendEnter() error { return p.AnswerMenuWithEnter() }

// autoResumeOptions tunes how aggressively we sample the pane after spawn.
type autoResumeOptions struct {
	PollInterval time.Duration
	Timeout      time.Duration
}

// claudeResumePickerOptions are how the picker's three options begin, in
// order. Claude has worded their ends differently over time, for example
// "(recommended)" or "(instant, recommended)", and "Don't ask me again" or
// "Don't ask again".
var claudeResumePickerOptions = [...]string{"1. Resume from summary", "2. Resume full session", "3. Don't ask"}

// looksLikeClaudeResumePicker reports whether the pane shows Claude's resume
// picker waiting for an answer, with its first option, "Resume from summary",
// selected, so that Enter chooses it.
//
// The picker has the keyboard only while it is the last thing on screen, so
// from the bottom up the screen must end with its footer, then its three
// options in order with the first one marked. Its text higher up, with an
// input box, a status line or another dialog below it, gets no Enter: the key
// would answer whatever is below, such as Claude's folder-trust prompt. The
// title above the options isn't read, because Claude has changed it.
func looksLikeClaudeResumePicker(pane string) bool {
	var lines []string
	for _, line := range strings.Split(tmux.StripANSI(pane), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	first := len(lines) - 1 - len(claudeResumePickerOptions)
	if first < 0 || lines[len(lines)-1] != "Enter to confirm · Esc to cancel" {
		return false
	}
	for i, option := range claudeResumePickerOptions {
		line := lines[first+i]
		if i == 0 {
			rest, marked := strings.CutPrefix(line, "❯ ")
			if !marked {
				rest, marked = strings.CutPrefix(line, "> ")
			}
			if !marked {
				return false
			}
			line = strings.TrimSpace(rest)
		}
		if !strings.HasPrefix(line, option) {
			return false
		}
	}
	return true
}

// autoResolveClaudeResumePicker polls the pane until the picker is waiting
// with "Resume from summary" selected (see looksLikeClaudeResumePicker) or the
// timeout elapses. When it is, it sends Enter exactly once and returns
// resolved=true.
//
// It presses nothing while Claude's folder-trust prompt is waiting on the
// screen it read: old picker text can still be on screen above that prompt,
// and Enter (or the Escape that vim mode sends first) would answer it. It then
// returns tmux.ErrClaudeTrustPrompt at once, because only a person can answer
// the prompt. cap and send must address the same pane, so that the screen it
// judges is the one the Enter reaches.
//
// If the picker never appears within the budget, returns (false, nil) — the
// common case for fresh sessions and small conversations.
//
// Capture errors propagate immediately so the caller can log and move on
// rather than the conductor sitting frozen.
func autoResolveClaudeResumePicker(
	ctx context.Context,
	cap claudeResumePickerCapturer,
	send claudeResumePickerSender,
	opts autoResumeOptions,
) (bool, error) {
	if opts.PollInterval <= 0 {
		opts.PollInterval = 100 * time.Millisecond
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Second
	}

	deadline := time.Now().Add(opts.Timeout)
	for {
		pane, err := cap.CapturePaneFresh()
		if err != nil {
			return false, err
		}
		if tmux.ClaudeTrustPromptOpen(pane) {
			return false, tmux.ErrClaudeTrustPrompt
		}
		if looksLikeClaudeResumePicker(pane) {
			if sErr := send.SendEnter(); sErr != nil {
				return false, sErr
			}
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(opts.PollInterval):
		}
	}
}
