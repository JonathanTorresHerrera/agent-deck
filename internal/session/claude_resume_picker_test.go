package session

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// fakePaneCapturer feeds canned pane snapshots back to the auto-handler.
// Each Capture pulls the next snapshot from frames; once exhausted the last
// frame is reused so a polling loop sees a steady-state pane.
type fakePaneCapturer struct {
	frames []string
	calls  atomic.Int32
	err    error
}

func (f *fakePaneCapturer) CapturePaneFresh() (string, error) {
	if f.err != nil {
		return "", f.err
	}
	idx := int(f.calls.Add(1)) - 1
	if idx >= len(f.frames) {
		idx = len(f.frames) - 1
	}
	return f.frames[idx], nil
}

type fakeEnterSender struct {
	enters atomic.Int32
	err    error
}

func (f *fakeEnterSender) SendEnter() error {
	f.enters.Add(1)
	return f.err
}

// pickerSnapshot is the exact text the long-running session displays when
// claude --resume is invoked above the ~250k-token threshold.
const pickerSnapshot = `Welcome back!

  Choose how to continue this conversation:
> 1. Resume from summary (recommended)
  2. Resume full session as-is
  3. Don't ask me again

Enter to confirm · Esc to cancel
`

func TestAutoResolveClaudeResumePicker_DetectsAndPressesEnterOnce(t *testing.T) {
	cap := &fakePaneCapturer{frames: []string{pickerSnapshot}}
	send := &fakeEnterSender{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resolved, err := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
		PollInterval: 5 * time.Millisecond,
		Timeout:      200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resolved {
		t.Fatalf("expected resolved=true, got false")
	}
	if got := send.enters.Load(); got != 1 {
		t.Fatalf("expected exactly one Enter, got %d", got)
	}
}

func TestAutoResolveClaudeResumePicker_NoPickerNoEnter(t *testing.T) {
	cap := &fakePaneCapturer{frames: []string{"Just a normal claude prompt, no picker here.\n> "}}
	send := &fakeEnterSender{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resolved, err := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
		PollInterval: 5 * time.Millisecond,
		Timeout:      80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resolved {
		t.Fatalf("expected resolved=false when picker absent")
	}
	if got := send.enters.Load(); got != 0 {
		t.Fatalf("expected no Enter, got %d", got)
	}
}

func TestAutoResolveClaudeResumePicker_PickerAppearsAfterDelay(t *testing.T) {
	// First three frames: still spawning, then picker, then post-Enter normal pane.
	cap := &fakePaneCapturer{frames: []string{
		"loading...",
		"loading...",
		pickerSnapshot,
		"Resumed. Ready.\n> ",
	}}
	send := &fakeEnterSender{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resolved, err := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
		PollInterval: 5 * time.Millisecond,
		Timeout:      300 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resolved {
		t.Fatalf("expected resolved=true, got false")
	}
	if got := send.enters.Load(); got != 1 {
		t.Fatalf("expected exactly one Enter, got %d", got)
	}
}

func TestAutoResolveClaudeResumePicker_PartialMatchIsNotEnough(t *testing.T) {
	// A user message that mentions "Resume from summary" alone must NOT trigger.
	cap := &fakePaneCapturer{frames: []string{
		"> Hey claude, can you Resume from summary mode?\n",
	}}
	send := &fakeEnterSender{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resolved, _ := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
		PollInterval: 5 * time.Millisecond,
		Timeout:      80 * time.Millisecond,
	})
	if resolved {
		t.Fatalf("expected resolved=false on single-marker false positive")
	}
	if got := send.enters.Load(); got != 0 {
		t.Fatalf("expected no Enter, got %d", got)
	}
}

func TestAutoResolveClaudeResumePicker_CaptureErrorPropagates(t *testing.T) {
	cap := &fakePaneCapturer{err: errors.New("boom")}
	send := &fakeEnterSender{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resolved, err := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
		PollInterval: 5 * time.Millisecond,
		Timeout:      40 * time.Millisecond,
	})
	if err == nil {
		t.Fatalf("expected capture error to propagate")
	}
	if resolved {
		t.Fatalf("expected resolved=false on capture error")
	}
	if got := send.enters.Load(); got != 0 {
		t.Fatalf("expected no Enter on capture error, got %d", got)
	}
}

func TestPickerMarkers_MatchEvenWithANSIWrapping(t *testing.T) {
	// CapturePane returns ANSI-rich content (-e flag). The matcher must tolerate
	// SGR sequences interleaved with the marker text. The whole picker is drawn,
	// down to its footer, because only a picker at the bottom of the screen
	// gets the Enter.
	ansi := "\x1b[1m> 1. \x1b[0mResume from summary \x1b[2m(recommended)\x1b[0m\n" +
		"  2. \x1b[1mResume full session\x1b[0m as-is\n" +
		"  3. Don't ask me again\n\n" +
		"\x1b[2mEnter to confirm · Esc to cancel\x1b[0m\n"
	cap := &fakePaneCapturer{frames: []string{ansi}}
	send := &fakeEnterSender{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resolved, err := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
		PollInterval: 5 * time.Millisecond,
		Timeout:      80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resolved {
		t.Fatalf("expected ANSI-wrapped picker to match")
	}
	if got := send.enters.Load(); got != 1 {
		t.Fatalf("expected exactly one Enter, got %d", got)
	}
}

// oldPickerText is picker text left on screen after the picker itself is gone,
// for example by a Claude that ran in the same pane before.
const oldPickerText = " Resume from summary\n Resume full session\n\n"

// Claude's folder-trust prompt can come up below old picker text. Enter would
// answer the prompt, and the "No, exit" it starts on quits Claude, so nothing
// is pressed. The prompt is reported at once: only a person can answer it.
func TestAutoResolveClaudeResumePicker_PressesNothingAtTheTrustPrompt(t *testing.T) {
	for _, tc := range []struct{ name, screen string }{
		{"old picker text, >", oldPickerText + trustPromptText(">")},
		{"old picker text, ❯", oldPickerText + trustPromptText("❯")},
		{"old picker text, hint covered", oldPickerText + coveredTrustPromptText("wait a second, then press again")},
		{"whole picker above it", pickerSnapshot + trustPromptText(">")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cap := &fakePaneCapturer{frames: []string{tc.screen}}
			send := &fakeEnterSender{}

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			resolved, err := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
				PollInterval: 5 * time.Millisecond,
				Timeout:      200 * time.Millisecond,
			})
			if !errors.Is(err, tmux.ErrClaudeTrustPrompt) {
				t.Errorf("err = %v, want tmux.ErrClaudeTrustPrompt", err)
			}
			if resolved {
				t.Error("resolved = true at the trust prompt")
			}
			if got := send.enters.Load(); got != 0 {
				t.Errorf("pressed Enter %d time(s) at the trust prompt", got)
			}
		})
	}
}

// A trust prompt that is not waiting, here one quoted above the live picker,
// does not hold back the picker's Enter.
func TestAutoResolveClaudeResumePicker_ConfirmsBelowAPromptThatIsNotWaiting(t *testing.T) {
	cap := &fakePaneCapturer{frames: []string{trustPromptText(">") + pickerSnapshot}}
	send := &fakeEnterSender{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resolved, err := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
		PollInterval: 5 * time.Millisecond,
		Timeout:      200 * time.Millisecond,
	})
	if err != nil || !resolved {
		t.Fatalf("resolved = %v, err = %v, want the picker confirmed", resolved, err)
	}
	if got := send.enters.Load(); got != 1 {
		t.Fatalf("expected exactly one Enter, got %d", got)
	}
}

// What a start runs, on a real pane: old picker text above the trust prompt
// gets no key at all, not even the Escape that vim mode sends before Enter.
func TestAutoConfirmClaudeResumePicker_PressesNothingAtTheTrustPrompt(t *testing.T) {
	for name, vim := range map[string]bool{"plain": false, "vim mode": true} {
		t.Run(name, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, "claude", oldPickerText+trustPromptText(">"))
			inst.tmuxSession.VimMode = vim
			inst.autoConfirmClaudeResumePicker()
			time.Sleep(300 * time.Millisecond)
			if got := keys(); got != "" {
				t.Errorf("the trust prompt was sent %q", got)
			}
		})
	}
}

// The picker still gets its Enter, and the screen the check reads and the pane
// the Enter goes to are one pane, named by its ID. A session name is looked up
// again by each tmux call, so a window that became active in between would get
// the key while another window was read. The log can also hold other tmux
// calls of this test process, so only calls that name this session or the
// pressed pane count.
func TestAutoConfirmClaudeResumePicker_ReadsAndPressesOnePane(t *testing.T) {
	inst, keys := startKeyLogPane(t, "claude", pickerSnapshot)
	calls := logTmuxCalls(t, "")
	inst.autoConfirmClaudeResumePicker()
	assertKeysArrive(t, keys, "\r")

	ran := calls()
	name := inst.tmuxSession.Name
	if strings.Contains(ran, "capture-pane -t "+name+" ") || strings.Contains(ran, "send-keys -t "+name+" ") {
		t.Errorf("a screen read or a key used the session name %s, not a pane ID:\n%s", name, ran)
	}
	pressed := regexp.MustCompile(`send-keys -t (%\d+) Enter`).FindAllStringSubmatch(ran, -1)
	if len(pressed) != 1 {
		t.Fatalf("want one Enter on a pane ID:\n%s", ran)
	}
	if !strings.Contains(ran, "capture-pane -t "+pressed[0][1]+" ") {
		t.Errorf("Enter went to %s, but that pane's screen was never read:\n%s", pressed[0][1], ran)
	}
}
