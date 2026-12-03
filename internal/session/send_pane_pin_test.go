package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The active window can change while a message is being sent, for example when
// a person opens another one. Every check and every key of one send to Claude
// must still use Claude's pane, the one the send was pinned to when it began.

// keyLogDir holds what a screenAtOnce pane needs: the screen it shows and the
// script it runs.
func keyLogDir(t *testing.T, screen string) (dir, command string) {
	t.Helper()
	dir = t.TempDir()
	script := filepath.Join(dir, "pane.sh")
	for path, content := range map[string]string{filepath.Join(dir, "screen"): screen, script: screenAtOnce + "\n"} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir, "bash " + script + " " + dir
}

// keyLog waits until the pane in dir logs keys, then reads them on each call.
func keyLog(t *testing.T, dir string) func() string {
	t.Helper()
	path := filepath.Join(dir, "keys")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pane never started logging keys")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return func() string {
		keys, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(keys)
	}
}

// openKeyLogWindow opens a window that shows screen and logs every byte it is
// sent, and makes it the active one.
func openKeyLogWindow(t *testing.T, sessionName, screen string) func() string {
	t.Helper()
	dir, command := keyLogDir(t, screen)
	if out, err := exec.Command("tmux", "new-window", "-t", sessionName+":", command).CombinedOutput(); err != nil {
		t.Fatalf("tmux new-window: %v\n%s", err, out)
	}
	return keyLog(t, dir)
}

// logTmuxCalls records the arguments of every tmux call from here on. If
// failing is set, calls with that argument fail.
func logTmuxCalls(t *testing.T, failing string) func() string {
	t.Helper()
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	if err := os.WriteFile(calls, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"$*\" >> " + calls + "\n"
	if failing != "" {
		script += "for arg in \"$@\"; do [ \"$arg\" = '" + failing + "' ] && exit 1; done\n"
	}
	script += "exec " + realTmux + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		out, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
}

func TestClaudeSend_EnterGoesWhereTheTextWent(t *testing.T) {
	inst, keys := startKeyLogPane(t, "claude", claudeInputBoxText())
	pane := inst.tmuxSession
	var other func() string
	openAnotherWindow := func(string, error) (bool, error) {
		other = openKeyLogWindow(t, pane.Name, claudeInputBoxText())
		return true, nil
	}
	if err := pane.SendKeysAndEnterChecked("run the tests", pane.CapturePaneFresh, openAnotherWindow); err != nil {
		t.Fatalf("SendKeysAndEnterChecked: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := other(); got != "" {
		t.Errorf("the other window was sent %q", got)
	}
	assertKeysArrive(t, keys, "run the tests\r")
}

// Keeping a send on its pane costs one tmux call, and only for Claude.
func TestClaudeSend_AsksForItsPaneOnce(t *testing.T) {
	for tool, want := range map[string]int{"claude": 1, "shell": 0} {
		t.Run(tool, func(t *testing.T) {
			inst, keys := startKeyLogPane(t, tool, claudeInputBoxText())
			calls := logTmuxCalls(t, "")
			for name, send := range map[string]func(string) error{
				"SendKeysAndEnter": inst.tmuxSession.SendKeysAndEnter,
				"SendKeysChunked":  inst.tmuxSession.SendKeysChunked,
			} {
				before := strings.Count(calls(), "#{pane_id}")
				if err := send(name); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				assertKeysArrive(t, keys, name)
				if got := strings.Count(calls(), "#{pane_id}") - before; got != want {
					t.Errorf("%s asked tmux for the pane %d time(s), want %d:\n%s", name, got, want, calls())
				}
			}
		})
	}
}

// promptAfterMessage shows the input box in "screen". Once it has been sent
// "run the tests" and Enter, it runs the command in "then", if there is one,
// and shows the trust prompt in "prompt".
const promptAfterMessage = `cd "$1" && clear && cat screen && stty raw -echo && : > keys &&
dd bs=1 count=14 >> keys 2>/dev/null && { [ ! -e then ] || sh then; } &&
clear && stty opost onlcr && cat prompt && exec cat >> keys`

// startPromptAfterMessagePane opens a promptAfterMessage pane. then is the
// command it runs in between.
func startPromptAfterMessagePane(t *testing.T, then string) *Instance {
	t.Helper()
	skipIfNoTmuxBinary(t)
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("pane.sh", promptAfterMessage+"\n")
	write("screen", claudeInputBoxText())
	write("prompt", trustPromptText(">"))
	if then != "" {
		write("then", then+"\n")
	}
	inst := NewInstanceWithTool("trust-send", dir, "claude")
	inst.Command = "claude"
	inst.loadCustomPatternsFromConfig()
	if err := inst.tmuxSession.Start("bash " + filepath.Join(dir, "pane.sh") + " " + dir); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	keyLog(t, dir)
	return inst
}

// sendWithin gives sendMessageWhenReady ten seconds, so that a send that waits
// for an answer nobody gives still ends.
func sendWithin(inst *Instance) error {
	done := make(chan error, 1)
	go func() { done <- inst.sendMessageWhenReady("run the tests") }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		return errors.New("no result after 10s")
	}
}

// launch -m and session start -m must not report a message as sent when the
// prompt came up after its text.
func TestSendMessageWhenReady_ReportsAPromptThatComesUpAfterTheMessage(t *testing.T) {
	err := sendWithin(startPromptAfterMessagePane(t, ""))
	if err == nil || !strings.Contains(err.Error(), "folder-trust prompt") {
		t.Fatalf("err = %v, want it to name the folder-trust prompt", err)
	}
	if strings.Contains(err.Error(), "nothing was sent") {
		t.Errorf("err = %v, but its text was typed", err)
	}
}

func TestSendMessageWhenReady_StaysOnItsPane(t *testing.T) {
	otherDir, otherCommand := keyLogDir(t, claudeInputBoxText())
	err := sendWithin(startPromptAfterMessagePane(t, "tmux new-window '"+otherCommand+"'"))
	time.Sleep(300 * time.Millisecond)
	if got := keyLog(t, otherDir)(); got != "" {
		t.Errorf("the window that was opened during the send was sent %q", got)
	}
	// The prompt is on the first pane, which is no longer the active one.
	if err == nil || !strings.Contains(err.Error(), "folder-trust prompt") {
		t.Errorf("err = %v, want it to name the prompt on the pane the message went to", err)
	}
}
