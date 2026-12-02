package send

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// claudeTrustPane is Claude's full-screen folder-trust prompt as tmux captures
// it, with "No, exit" selected by marker and blank rows below.
func claudeTrustPane(marker string) string {
	return " Accessing workspace:\n\n /work/project\n\n" +
		" Quick safety check: Is this a project you created or one you trust?\n\n" +
		" " + marker + " No, exit\n   Yes, I trust this folder\n\n" +
		" Enter to confirm · Esc to cancel\n\n\n\n"
}

func claudeInputBox() string {
	border := strings.Repeat("─", 40)
	return border + "\n❯ \n" + border + "\n  ⏵⏵ bypass permissions on\n"
}

// Waiting can never end at the trust prompt: only a person can answer it. The
// wait must stop and say so, not run out its timeout (">" marker) or report
// the "❯ No, exit" row as a ready composer.
func TestWaitForAgentReady_StopsAtClaudeTrustPrompt(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		for _, status := range []string{"starting", "waiting", "idle"} {
			t.Run(marker+" "+status, func(t *testing.T) {
				t.Parallel()
				pane := &paneSequenceChecker{status: status, panes: []string{claudeTrustPane(marker)}}
				start := time.Now()
				err := WaitForAgentReady(pane, "claude", 6*time.Second, PromptGates{ClaudeComposer: true})
				if err == nil || !strings.Contains(err.Error(), "folder-trust prompt") {
					t.Fatalf("err = %v, want a refusal that names the folder-trust prompt", err)
				}
				if elapsed := time.Since(start); elapsed > 5*time.Second {
					t.Fatalf("refused after %v, want well before the 6s timeout", elapsed)
				}
			})
		}
	}
}

func TestWaitForAgentReady_TrustPromptStopsOnlyALiveClaudePrompt(t *testing.T) {
	cases := map[string]struct {
		tool  string
		gates PromptGates
		pane  string
	}{
		"quoted above an input box": {"claude", PromptGates{ClaudeComposer: true}, claudeTrustPane("❯") + claudeInputBox()},
		"another tool":              {"shell", PromptGates{}, claudeTrustPane(">")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pane := &paneSequenceChecker{status: "waiting", panes: []string{tc.pane}}
			if err := WaitForAgentReady(pane, tc.tool, 6*time.Second, tc.gates); err != nil {
				t.Fatalf("a target that can take input was refused: %v", err)
			}
		})
	}
}

type trustEnterCounter struct{ presses int }

func (c *trustEnterCounter) SendEnter() error {
	c.presses++
	return nil
}

// The prompt can come up after the text was typed. A retry Enter would then
// answer it.
func TestNudgeEnter_WithheldAtClaudeTrustPrompt(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			pane := &trustEnterCounter{}
			nudged := EnterAttribution{Message: "run the tests"}.NudgeEnter(pane, Captured(claudeTrustPane(marker)), tmux.StripANSI)
			if nudged || pane.presses != 0 {
				t.Fatalf("pressed Enter %d time(s) at the trust prompt", pane.presses)
			}
		})
	}
}

func TestNudgeEnter_QuotedTrustPromptStillNudges(t *testing.T) {
	pane := &trustEnterCounter{}
	if !(EnterAttribution{}).NudgeEnter(pane, Captured(claudeTrustPane(">")+claudeInputBox()), tmux.StripANSI) || pane.presses != 1 {
		t.Fatalf("a quoted prompt above an empty input box withheld the Enter (%d presses)", pane.presses)
	}
}

// Nothing tells these helpers which tool runs in the pane. A false refusal is
// cheap, and a key that answers the prompt is not, so at the prompt they all
// hold back whatever the tool is.
func TestTrustPrompt_HelpersHoldBackWithoutKnowingTheTool(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			screen := claudeTrustPane(marker)
			guard := GuardComposerDraft(trustGuardPane(screen), ComposerGuardOptions{Strip: tmux.StripANSI})
			if !guard.Refused || !guard.TrustPrompt {
				t.Errorf("the composer guard let a send through: %+v", guard)
			}
			attribution := EnterAttribution{Message: "run the tests"}
			if !attribution.EnterWouldSubmitForeignDraft(Captured(screen), tmux.StripANSI) {
				t.Error("a retry was allowed to type and press Enter")
			}
			pane := &trustEnterCounter{}
			if attribution.NudgeEnter(pane, Captured(screen), tmux.StripANSI) || pane.presses != 0 {
				t.Errorf("a retry pressed Enter %d time(s)", pane.presses)
			}
		})
	}
}

type trustGuardPane string

func (p trustGuardPane) CapturePaneFresh() (string, error) { return string(p), nil }

// The composer guard must refuse at once: a ">" prompt shows it no composer at
// all, and a "❯" one looks like a draft worth holding for.
func TestGuardComposerDraft_RefusesAtOnceAtClaudeTrustPrompt(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			res := GuardComposerDraft(trustGuardPane(claudeTrustPane(marker)), ComposerGuardOptions{
				HoldWait: 2 * time.Second, PollInterval: 10 * time.Millisecond, Strip: tmux.StripANSI,
			})
			if !res.Refused {
				t.Fatal("the guard let a send through to the trust prompt")
			}
			if res.Held > time.Second {
				t.Fatalf("held %v at a prompt that waiting cannot clear", res.Held)
			}
		})
	}
}

// A draft that stays for the guard's whole wait gets one more look once the
// screen has settled. The prompt can be up by then. That look must refuse it
// as the prompt: a ">" prompt shows no composer, so it read as a clear way
// in, and a "❯" one as a draft.
func TestGuardComposerDraft_SettleLookRefusesAtClaudeTrustPrompt(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			pane := &fakeGuardTarget{captures: []string{renderComposer("half-typed message"), claudeTrustPane(marker)}}
			res := GuardComposerDraft(pane, ComposerGuardOptions{Strip: tmux.StripANSI})
			if !res.Refused || !res.TrustPrompt {
				t.Errorf("guard = %+v, want a refusal at the trust prompt", res)
			}
			if pane.captureCalls != 2 {
				t.Errorf("looked %d times, want the draft and then the settle look", pane.captureCalls)
			}
		})
	}
}
