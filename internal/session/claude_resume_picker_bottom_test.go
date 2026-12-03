package session

import (
	"context"
	"strings"
	"testing"
	"time"
)

// currentPickerText is the resume picker as Claude 2.1.335 draws it, according
// to the source bundled in that build: a rule, a title with the session's age
// and size, one line of text, three options and the footer, with nothing at
// the sides or below. The option numbered selected is marked.
func currentPickerText(selected int) string {
	options := []string{"1. Resume from summary (instant, recommended)", "2. Resume full session as-is", "3. Don't ask again"}
	for i, option := range options {
		options[i] = "    " + option
		if i+1 == selected {
			options[i] = "  ❯ " + option
		}
	}
	return strings.Repeat("─", 60) + "\n  This session is 3d 4h old and 312.4k tokens.\n\n" +
		"  Resuming the full session uses a lot of your usage limits. Resuming from a summary uses less.\n\n" +
		strings.Join(options, "\n") + "\n\n  Enter to confirm · Esc to cancel\n"
}

// resolvePicker runs the auto-handler on one screen, which it reads again and
// again, and returns whether it resolved the picker and how often it pressed
// Enter.
func resolvePicker(t *testing.T, screen string) (bool, int32) {
	t.Helper()
	cap := &fakePaneCapturer{frames: []string{screen}}
	send := &fakeEnterSender{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	resolved, err := autoResolveClaudeResumePicker(ctx, cap, send, autoResumeOptions{
		PollInterval: 5 * time.Millisecond,
		Timeout:      60 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return resolved, send.enters.Load()
}

func TestAutoResolveClaudeResumePicker_ConfirmsThePickerAtTheBottom(t *testing.T) {
	for name, screen := range map[string]string{
		"current picker":           currentPickerText(1),
		"current picker, > marker": strings.Replace(currentPickerText(1), "❯ ", "> ", 1),
		"earlier picker":           pickerSnapshot,
		"below earlier output":     "● Done.\n\n" + currentPickerText(1),
		"blank rows below it":      currentPickerText(1) + "\n\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			if resolved, enters := resolvePicker(t, screen); !resolved || enters != 1 {
				t.Errorf("resolved = %v, Enter pressed %d times; want true, once", resolved, enters)
			}
		})
	}
}

// Picker text can stay on screen after the picker is gone, for example from a
// Claude that ran in the same pane before, or be quoted in a conversation.
// Enter would then answer whatever is below it, such as a startup dialog that
// asks to approve MCP servers.
func TestAutoResolveClaudeResumePicker_PressesNothingOnPickerTextAboveSomethingElse(t *testing.T) {
	mcpDialog := "  Use the MCP servers in this project?\n\n  ❯ 1. Yes, use them\n    2. No\n\n  Enter to confirm · Esc to cancel\n"
	modelDialog := "Switch model?\n❯ 1. Yes, switch\n  2. No, go back\nEnter to confirm · Esc to cancel\n"
	for name, screen := range map[string]string{
		"current picker above an MCP dialog":  currentPickerText(1) + mcpDialog,
		"earlier picker above an MCP dialog":  pickerSnapshot + mcpDialog,
		"old picker text above an MCP dialog": oldPickerText + mcpDialog,
		"picker above a model dialog":         currentPickerText(1) + modelDialog,
		"picker above the input box":          currentPickerText(1) + claudeSwitchFrame(""),
		"text below the footer":               currentPickerText(1) + "  ? for shortcuts\n",
	} {
		t.Run(name, func(t *testing.T) {
			if resolved, enters := resolvePicker(t, screen); resolved || enters != 0 {
				t.Errorf("resolved = %v, Enter pressed %d times; want false, none", resolved, enters)
			}
		})
	}
}

// Below picker text, Claude's folder-trust prompt is not taken for the picker
// either. So the picker's Enter can't answer the prompt even if the check for
// the prompt that runs first misses a wording Claude has not used yet.
func TestLooksLikeClaudeResumePicker_IsNotTheTrustPromptBelowIt(t *testing.T) {
	for name, screen := range map[string]string{
		"old picker text": oldPickerText + trustPromptText("❯"),
		"earlier picker":  pickerSnapshot + trustPromptText(">"),
		"current picker":  currentPickerText(1) + trustPromptText("❯"),
	} {
		if looksLikeClaudeResumePicker(screen) {
			t.Errorf("%s above the trust prompt was taken for the picker", name)
		}
	}
}

// Enter chooses the selected option. The auto-handler means to choose only the
// first one, "Resume from summary". "Don't ask again" would also change
// Claude's settings.
func TestAutoResolveClaudeResumePicker_PressesNothingWhenAnotherOptionIsSelected(t *testing.T) {
	for _, selected := range []int{2, 3} {
		if resolved, enters := resolvePicker(t, currentPickerText(selected)); resolved || enters != 0 {
			t.Errorf("option %d selected: resolved = %v, Enter pressed %d times; want false, none", selected, resolved, enters)
		}
	}
}

// The picker's own lines decide it: from the bottom up, the footer, then its
// three options in order with the first one marked.
func TestLooksLikeClaudeResumePicker_ReadsOnlyThePickersOwnLines(t *testing.T) {
	options := "  ❯ 1. Resume from summary (instant, recommended)\n    2. Resume full session as-is\n    3. Don't ask again"
	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"no option marked": {strings.Replace(currentPickerText(1), "❯ 1.", "  1.", 1), false},
		"options in another order": {strings.Replace(currentPickerText(1), options,
			"  ❯ 1. Resume from summary (instant, recommended)\n    2. Don't ask again\n    3. Resume full session as-is", 1), false},
		"an option missing": {strings.Replace(currentPickerText(1), "\n    3. Don't ask again", "", 1), false},
		"another footer":    {strings.Replace(currentPickerText(1), "Esc to cancel", "Esc to go back", 1), false},
		"colour codes": {strings.Replace(strings.Replace(currentPickerText(1), "❯ 1. Resume from summary", "\x1b[1m❯ 1. \x1b[0mResume from \x1b[2msummary\x1b[0m", 1),
			"Enter to confirm", "\x1b[2mEnter to confirm", 1), true},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.screen == currentPickerText(1) {
				t.Fatal("the screen was not changed")
			}
			if got := looksLikeClaudeResumePicker(tc.screen); got != tc.want {
				t.Errorf("looksLikeClaudeResumePicker = %v, want %v", got, tc.want)
			}
		})
	}
}
