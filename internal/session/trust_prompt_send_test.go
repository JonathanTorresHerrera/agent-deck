package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// trustPromptText is Claude's full-screen folder-trust prompt, with "No, exit"
// selected by marker.
func trustPromptText(marker string) string {
	return " Accessing workspace:\n\n /work/project\n\n" +
		" Quick safety check: Is this a project you created or one you trust?\n\n" +
		" " + marker + " No, exit\n   Yes, I trust this folder\n\n" +
		" Enter to confirm · Esc to cancel\n"
}

// coveredTrustPromptText is that prompt after Claude dropped a key or ignored
// text: a message covers the key hint.
func coveredTrustPromptText(message string) string {
	return strings.Replace(trustPromptText(">"), "Enter to confirm · Esc to cancel", "Not answered yet · "+message, 1)
}

func claudeInputBoxText() string {
	border := strings.Repeat("─", 40)
	return border + "\n❯ \n" + border + "\n  status line\n"
}

// What a pane from startKeyLogPane runs: show the screen at once, or only
// after the first byte arrives. Both log every byte they are sent.
const (
	screenAtOnce      = `cd "$1" && clear && cat screen && stty raw -echo && exec cat > keys`
	screenOnFirstByte = `cd "$1" && clear && stty raw -echo && : > keys &&
dd bs=1 count=1 >> keys 2>/dev/null && stty opost onlcr && cat screen && exec cat >> keys`
)

// startKeyLogPane opens a real pane on the isolated tmux server that shows
// screen and logs every byte it is sent. Its tmux session is set up for tool
// the way starting or loading a session sets it up.
func startKeyLogPane(t *testing.T, tool, screen string) (*Instance, func() string) {
	t.Helper()
	return startKeyLogPaneRunning(t, tool, screen, screenAtOnce)
}

func startKeyLogPaneRunning(t *testing.T, tool, screen, run string) (*Instance, func() string) {
	t.Helper()
	skipIfNoTmuxBinary(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "pane.sh")
	if err := os.WriteFile(filepath.Join(dir, "screen"), []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(run+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithTool("trust-send", dir, tool)
	inst.Command = tool
	inst.loadCustomPatternsFromConfig()
	if err := inst.tmuxSession.Start("bash " + script + " " + dir); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	keyLog := filepath.Join(dir, "keys")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(keyLog); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pane never started logging keys")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return inst, func() string {
		keys, err := os.ReadFile(keyLog)
		if err != nil {
			t.Fatal(err)
		}
		return string(keys)
	}
}

// assertRefusedAtTrustPrompt runs a send and requires the trust-prompt error
// with not one byte reaching the pane.
func assertRefusedAtTrustPrompt(t *testing.T, keys func() string, send func() error) {
	t.Helper()
	before := len(keys())
	err := send()
	time.Sleep(300 * time.Millisecond)
	if typed := keys()[before:]; typed != "" {
		t.Errorf("the pane was sent %q at the trust prompt", typed)
	}
	if err == nil || !strings.Contains(err.Error(), "folder-trust prompt") {
		t.Errorf("err = %v, want a refusal that names the folder-trust prompt", err)
	}
}

func assertKeysArrive(t *testing.T, keys func() string, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(keys(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the pane was sent %q, want it to contain %q", keys(), want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestClaudeTrustPrompt_NothingIsTypedOrPressed(t *testing.T) {
	for prompt, screen := range map[string]string{
		">":             trustPromptText(">"),
		"❯":             trustPromptText("❯"),
		"hint covered,": coveredTrustPromptText("wait a second, then press again"),
	} {
		inst, keys := startKeyLogPane(t, "claude", screen)
		pane := inst.tmuxSession
		sends := map[string]func() error{
			"text and Enter":            func() error { return pane.SendKeysAndEnter("run the tests") },
			"several lines and Enter":   func() error { return pane.SendKeysAndEnter("run the tests\nthen report") },
			"long text and Enter":       func() error { return pane.SendKeysAndEnter(strings.Repeat("run the tests ", 200)) },
			"a command and Enter":       func() error { return pane.SendCommand("continue") },
			"text only (draft, output)": func() error { return pane.SendKeysChunked("run the tests\n") },
			"checked text and Enter": func() error {
				return pane.SendKeysAndEnterChecked("run the tests", pane.CapturePaneFresh, func(string, error) (bool, error) { return true, nil })
			},
			"text and Enter in vim mode": func() error {
				pane.VimMode = true
				defer func() { pane.VimMode = false }()
				return pane.SendKeysAndEnter("run the tests")
			},
		}
		for name, send := range sends {
			t.Run(prompt+" "+name, func(t *testing.T) { assertRefusedAtTrustPrompt(t, keys, send) })
		}
	}
}

// The prompt can also come up while the text is being typed. Enter must still
// not answer it, and the error must not claim that nothing was sent.
func TestClaudeTrustPrompt_NoEnterIfItComesUpDuringTyping(t *testing.T) {
	assertNoEnterIfItComesUp(t, trustPromptText(">"), "Esc to cancel", "folder-trust prompt")
}

// Claude can ignore that text and cover the key hint with a message, so the
// send itself hides the hint just before its check for Enter.
func TestClaudeTrustPrompt_NoEnterIfTheTextCoversItsHint(t *testing.T) {
	for _, message := range []string{"wait a second, then press again", "↓ after a second"} {
		t.Run(message, func(t *testing.T) {
			assertNoEnterIfItComesUp(t, coveredTrustPromptText(message), "Not answered yet", "folder-trust prompt")
		})
	}
}

// assertNoEnterIfItComesUp sends text to a pane whose first byte brings up
// prompt. It waits until shows is on screen before the check for Enter, and
// requires an error that contains names.
func assertNoEnterIfItComesUp(t *testing.T, prompt, shows, names string) {
	t.Helper()
	inst, keys := startKeyLogPaneRunning(t, "claude", prompt, screenOnFirstByte)
	pane := inst.tmuxSession
	err := pane.SendKeysAndEnterChecked("run the tests", pane.CapturePaneFresh, untilShown(pane, shows))
	assertKeysArrive(t, keys, "run the tests")
	time.Sleep(300 * time.Millisecond)
	if sent := keys(); strings.Contains(sent, "\r") {
		t.Errorf("pressed Enter at the prompt: the pane was sent %q", sent)
	}
	if err == nil || !strings.Contains(err.Error(), names) || strings.Contains(err.Error(), "nothing was sent") {
		t.Errorf("err = %v, want the %s named without claiming nothing was sent", err, names)
	}
}

// untilShown holds a send between its text and Enter until the pane shows text.
func untilShown(pane *tmux.Session, text string) tmux.PostPasteCheck {
	return func(string, error) (bool, error) {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if screen, err := pane.CapturePaneFresh(); err == nil && strings.Contains(screen, text) {
				return true, nil
			}
		}
		return false, errors.New("the pane never showed " + text)
	}
}

// Quick approve targets one window, which need not be the active one.
func TestClaudeTrustPrompt_GuardReadsTheWindowItWouldTypeInto(t *testing.T) {
	inst, keys := startKeyLogPane(t, "claude", trustPromptText(">"))
	out, err := exec.Command("tmux", "display-message", "-p", "-t", inst.tmuxSession.Name, "#{window_index}").Output()
	if err != nil {
		t.Fatal(err)
	}
	promptWindow := int(out[0] - '0')
	if err := inst.tmuxSession.NewShellWindow(inst.ProjectPath); err != nil {
		t.Fatal(err)
	}
	assertRefusedAtTrustPrompt(t, keys, func() error {
		return inst.tmuxSession.SendKeysAndEnterToWindow(promptWindow, "1")
	})
	// The new window is the active one and shows no prompt, but a send to the
	// session goes to Claude's pane, where the prompt is.
	assertRefusedAtTrustPrompt(t, keys, func() error {
		return inst.tmuxSession.SendKeysAndEnter("true")
	})
}

func TestClaudeTrustPrompt_OtherScreensAndToolsStillGetKeys(t *testing.T) {
	cases := map[string]struct{ tool, screen string }{
		"claude, input box":                   {"claude", claudeInputBoxText()},
		"claude, prompt quoted above the box": {"claude", trustPromptText("❯") + claudeInputBoxText()},
		"shell, prompt on screen":             {"shell", trustPromptText(">")},
		"codex, prompt on screen":             {"codex", trustPromptText(">")},
		"gemini, prompt on screen":            {"gemini", trustPromptText("❯")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, tc.tool, tc.screen)
			if err := inst.tmuxSession.SendKeysAndEnter("run the tests"); err != nil {
				t.Fatalf("SendKeysAndEnter: %v", err)
			}
			assertKeysArrive(t, keys, "run the tests\r")
			if err := inst.tmuxSession.SendKeysChunked("draft"); err != nil {
				t.Fatalf("SendKeysChunked: %v", err)
			}
			assertKeysArrive(t, keys, "\rdraft")
		})
	}
}

// A custom tool the config marks as Claude-compatible runs Claude itself.
func TestClaudeTrustPrompt_GuardCoversClaudeCompatibleTools(t *testing.T) {
	_, xdgConfig, _, _ := isolateConfigRoots(t)
	writeConfigAt(t, xdgAgentDeckConfigDir(xdgConfig), "[tools.my-wrapper]\ncommand = \"my-wrapper\"\ncompatible_with = \"claude\"\n")
	ClearUserConfigCache()
	inst, keys := startKeyLogPane(t, "my-wrapper", trustPromptText(">"))
	assertRefusedAtTrustPrompt(t, keys, func() error { return inst.tmuxSession.SendKeysAndEnter("run the tests") })
}

// When the screen cannot be read there is nothing to refuse on.
func TestClaudeTrustPrompt_UnreadableScreenStillTypes(t *testing.T) {
	inst, keys := startKeyLogPane(t, "claude", trustPromptText(">"))
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	shim := t.TempDir()
	script := "#!/bin/sh\nfor arg in \"$@\"; do [ \"$arg\" = capture-pane ] && exit 1; done\nexec " + realTmux + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shim, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := inst.tmuxSession.CapturePaneFresh(); err == nil {
		t.Fatal("the capture failure was not simulated")
	}
	if err := inst.tmuxSession.SendKeysAndEnter("run the tests"); err != nil {
		t.Fatalf("SendKeysAndEnter: %v", err)
	}
	assertKeysArrive(t, keys, "run the tests\r")
}

// launch -m and session start -m must not sit out their ten-minute wait for an
// input box that only a person's answer can bring up.
func TestSendMessageWhenReady_RefusesAtClaudeTrustPrompt(t *testing.T) {
	for _, marker := range []string{">", "❯"} {
		t.Run(marker, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, "claude", trustPromptText(marker))
			assertRefusedAtTrustPrompt(t, keys, func() error {
				done := make(chan error, 1)
				go func() { done <- inst.sendMessageWhenReady("run the tests") }()
				select {
				case err := <-done:
					return err
				case <-time.After(10 * time.Second):
					return errors.New("still waiting for an input box after 10s")
				}
			})
		})
	}
}

// Most sends come from a process that loaded the session from storage.
func TestClaudeTrustPrompt_GuardCoversLoadedSessions(t *testing.T) {
	inst, keys := startKeyLogPane(t, "claude", trustPromptText(">"))
	storage := newTestStorage(t)
	if err := storage.Save([]*Instance{inst}); err != nil {
		t.Fatal(err)
	}
	loaded, err := storage.Load()
	if err != nil || len(loaded) != 1 {
		t.Fatalf("loaded %d sessions, err %v", len(loaded), err)
	}
	assertRefusedAtTrustPrompt(t, keys, func() error {
		return loaded[0].GetTmuxSession().SendKeysAndEnter("continue")
	})
}
