package session

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

const (
	codexInputBoxText = ">_ OpenAI Codex (v0.179.0)\n\n› Ask Codex to do anything\n\n  gpt-5.5 high · ~/scratch\n"

	codexTrustPromptText = "Folder access\n/tmp/scratch\n\n" +
		"Trust this folder? Codex can read, edit, and run files here, subject to your permission settings.\n\n" +
		"› 1. Trust and continue\n  2. Back to Agent Command Center\n\n  enter continue · esc back\n"

	codexUpdatePromptText = ">_ OpenAI Codex (v0.161.0)\n\n  Update available · 0.161.0 → 0.171.0\n\n" +
		"› 1. Update now (runs `npm install -g @openai/codex`)\n  2. Skip\n  3. Skip until next version\n\n" +
		"  enter continue · esc skip\n"
)

// A launch, a fork or a resumed session types its first message into Codex. Its
// trust and update prompts start on an option that says yes, and they look like
// an input box to the wait for a ready agent.
func TestSendMessageWhenReady_Codex(t *testing.T) {
	for name, tc := range map[string]struct{ screen, keys, err string }{
		"input box":                     {codexInputBoxText, "run the tests\r", ""},
		"trust prompt":                  {codexTrustPromptText, "", "dialog"},
		"update prompt that stays open": {codexUpdatePromptText, "\x1b", "dialog"},
	} {
		t.Run(name, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, "codex", tc.screen)
			done := make(chan error, 1)
			go func() { done <- inst.sendMessageWhenReady("run the tests") }()
			var err error
			select {
			case err = <-done:
			case <-time.After(20 * time.Second):
				err = errors.New("still waiting after 20s")
			}
			time.Sleep(300 * time.Millisecond)
			if got := keys(); got != tc.keys {
				t.Errorf("the pane was sent %q, want %q", got, tc.keys)
			}
			if tc.err == "" && err != nil {
				t.Errorf("err = %v", err)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("err = %v, want one that names the %s", err, tc.err)
			}
		})
	}
}

// Escape skips the update prompt. It has to go to the pane that shows it, even
// if a person opened another window since.
func TestCodexPin_NamedKeysStayOnThePane(t *testing.T) {
	inst, keys := startKeyLogPane(t, "codex", codexUpdatePromptText)
	pane, err := inst.tmuxSession.PinActivePane()
	if err != nil {
		t.Fatal(err)
	}
	other := openKeyLogWindow(t, inst.tmuxSession.Name, codexInputBoxText)
	if err := pane.SendNamedKey("Escape"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if keys() != "\x1b" || other() != "" {
		t.Errorf("the pinned pane was sent %q and the new window %q, want one Escape in the pinned pane", keys(), other())
	}
}

// A message can't be typed into a session that is gone, and then the session is
// not kept either.
func TestCodexPin_SaysWhenTheSessionIsGone(t *testing.T) {
	// The other session keeps the tmux server running. Without a server tmux
	// reports an error, but for a session that is gone it only names no pane.
	startKeyLogPane(t, "codex", codexInputBoxText)
	inst, _ := startKeyLogPane(t, "codex", codexInputBoxText)
	if err := inst.tmuxSession.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := send.SendToCodex(inst.tmuxSession, "run the tests", 0, nil); !errors.Is(err, tmux.ErrCaptureGone) {
		t.Errorf("err = %v, want one that says the pane is gone", err)
	}
}
