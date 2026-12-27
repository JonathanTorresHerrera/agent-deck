package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// quickApprovePane opens a real pane that shows screen and logs every byte it
// is sent. sent waits until the pane was sent exactly want. window is what
// quick approve is given for its row: -1 for the session, or its window.
func quickApprovePane(t *testing.T, row, screen string) (inst *session.Instance, window int, sent func(want string) bool) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"screen":  screen,
		"pane.sh": `cd "$1" && clear && cat screen && stty raw -echo && exec cat > keys` + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inst = session.NewInstanceWithTool("quick-approve", dir, "claude")
	sess := inst.GetTmuxSession()
	sess.SetClaudeTrustGuard(true)
	if err := sess.Start("sh " + filepath.Join(dir, "pane.sh") + " " + dir); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = sess.Kill() })
	sent = func(want string) bool {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if keys, err := os.ReadFile(filepath.Join(dir, "keys")); err == nil && string(keys) == want {
				return true
			}
		}
		return false
	}
	if !sent("") {
		t.Fatal("the pane never started logging keys")
	}
	window = -1
	if row == "window" {
		out, err := exec.Command("tmux", "display-message", "-p", "-t", sess.Name, "#{window_index}").Output()
		if err != nil {
			t.Fatal(err)
		}
		if window, err = strconv.Atoi(strings.TrimSpace(string(out))); err != nil {
			t.Fatal(err)
		}
	}
	return inst, window, sent
}

// Quick approve answers a menu on purpose, from the session's row and from a
// window's row. A guard that keeps messages out of menus must let it through.
func TestSendQuickApprove_AnswersTheMenu(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	for _, row := range []string{"session", "window"} {
		t.Run(row, func(t *testing.T) {
			inst, window, sent := quickApprovePane(t, row, " Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend\n")
			if err := inst.GetTmuxSession().SendKeysAndEnter("run the tests"); err == nil {
				t.Fatal("a message went into the menu, so this pane shows nothing about quick approve")
			}
			if err := sendQuickApprove(inst, window); err != nil {
				t.Errorf("err = %v", err)
			}
			if !sent("1\r") {
				t.Error("the menu didn't get \"1\" and Enter")
			}
		})
	}
}

// Claude's account dialog has nothing to approve. Its options have no numbers,
// and Enter chooses "Exit Claude Code", so quick approve would end the session.
// At its second question, Enter goes back to that.
func TestSendQuickApprove_NeverAnswersTheAccountDialog(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	read := func(file string) string {
		screen, err := os.ReadFile("../tmux/testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		return string(screen)
	}
	shown, second := read("claude_account_dialog.txt"), read("claude_account_copy_question.txt")
	for name, screen := range map[string]string{
		"real screen":      shown,
		"title off screen": shown[strings.Index(shown, "Started as"):],
		"covered key hint": strings.Replace(shown, "enter to confirm · esc to exit", "Not answered yet · ↓ after a second", 1),

		"second question":                    second,
		"second question, Continue selected": strings.NewReplacer("  > Go", "    Go", "    Continue\n", "  > Continue\n").Replace(second),
		"second question, title off screen":  second[strings.Index(second, "    Continue\n"):],
		"second question, covered key hint":  strings.Replace(second, "enter to confirm · esc to cancel", "Not answered yet · ↓ after a second", 1),
	} {
		for _, row := range []string{"session", "window"} {
			t.Run(name+", "+row, func(t *testing.T) {
				inst, window, sent := quickApprovePane(t, row, screen)
				if err := sendQuickApprove(inst, window); err == nil {
					t.Error("quick approve was not refused at the account dialog")
				}
				time.Sleep(300 * time.Millisecond)
				if !sent("") {
					t.Error("the account dialog was sent a key")
				}
			})
		}
	}
}
