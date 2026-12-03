package tmux

import (
	"strings"
	"testing"
	"time"
)

// A pinned send reads its pane's status again and again while it waits for
// Claude's turn to end. Each screen is read with the history the Session's
// status keeps between calls: the spinner's grace, and the hold on a prompt
// that comes just after work.

// judgeInputBox is Claude at rest: its input box, empty.
var judgeInputBox = strings.Repeat("─", 40) + "\n❯ \n" + strings.Repeat("─", 40) + "\n  ⏵⏵ bypass permissions on\n"

// judgeWorking is Claude in a turn: its spinner line above the input box.
var judgeWorking = "✳ Meandering… (28s · ↓ 1.5k tokens)\n\n" + judgeInputBox

// newJudge is a Session made only to judge Claude's screens.
func newJudge() *Session { return &Session{DisplayName: "judge", detectedTool: "claude"} }

// endGrace makes the spinner's grace period run out, as if the spinner had
// been gone for a minute.
func endGrace(t *testing.T, s *Session) {
	t.Helper()
	if s.stateTracker == nil || s.stateTracker.spinnerTracker == nil {
		t.Fatal("no spinner tracker: nothing has been judged yet")
	}
	s.stateTracker.spinnerTracker.lastBusyTime = time.Now().Add(-time.Minute)
}

// Between two tool calls Claude's spinner can be gone for a poll. Within the
// spinner's grace period that screen is still a turn in progress.
func TestJudgeFrame_SpinnerGraceCoversAGapBetweenTools(t *testing.T) {
	s := newJudge()
	for i, frame := range []string{judgeWorking, judgeInputBox, judgeWorking} {
		if got := s.judgeFrame(frame); got != "active" {
			t.Errorf("poll %d = %q, want active", i+1, got)
		}
	}
}

// Once the grace has run out, a prompt right after work is held active for
// two more polls, as the Session's status holds it, and only then is waiting.
func TestJudgeFrame_HoldsAPromptJustAfterWork(t *testing.T) {
	s := newJudge()
	if got := s.judgeFrame(judgeWorking); got != "active" {
		t.Fatalf("working = %q, want active", got)
	}
	endGrace(t, s)
	for i, want := range []string{"active", "active", "waiting", "waiting"} {
		if got := s.judgeFrame(judgeInputBox); got != want {
			t.Errorf("poll %d after the work = %q, want %q", i+1, got, want)
		}
	}
}

// More work clears the hold: a prompt after the next burst of work is held
// for two polls again, however much of the hold the last prompt used.
func TestJudgeFrame_MoreWorkStartsTheHoldAgain(t *testing.T) {
	s := newJudge()
	if got := s.judgeFrame(judgeWorking); got != "active" {
		t.Fatalf("working = %q, want active", got)
	}
	endGrace(t, s)
	if got := s.judgeFrame(judgeInputBox); got != "active" {
		t.Fatalf("the first prompt after the work = %q, want active", got)
	}
	if got := s.judgeFrame(judgeWorking); got != "active" {
		t.Fatalf("working again = %q, want active", got)
	}
	endGrace(t, s)
	for i, want := range []string{"active", "active", "waiting"} {
		if got := s.judgeFrame(judgeInputBox); got != want {
			t.Errorf("poll %d after more work = %q, want %q", i+1, got, want)
		}
	}
}

// The hold is only for a prompt that follows work: with none before it, a
// prompt is waiting at once.
func TestJudgeFrame_PromptWithNoWorkBeforeItIsWaiting(t *testing.T) {
	if got := newJudge().judgeFrame(judgeInputBox); got != "waiting" {
		t.Errorf("status = %q, want waiting", got)
	}
}

// The pane's title can show the turn when the screen doesn't. Work seen there
// starts the grace and the hold too, as it does for the Session's status.
func TestJudgeFrame_WorkInTheTitleCounts(t *testing.T) {
	s := newJudge()
	s.markWorking()
	if got := s.judgeFrame(judgeInputBox); got != "active" {
		t.Errorf("a screen without a spinner, right after the title showed work = %q, want active", got)
	}
	endGrace(t, s)
	for i, want := range []string{"active", "active", "waiting"} {
		if got := s.judgeFrame(judgeInputBox); got != want {
			t.Errorf("poll %d after the grace = %q, want %q", i+1, got, want)
		}
	}
}
