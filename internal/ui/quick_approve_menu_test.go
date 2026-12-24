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

// Quick approve answers a menu on purpose, from the session's row and from a
// window's row. A guard that keeps messages out of menus must let it through.
func TestSendQuickApprove_AnswersTheMenu(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	for _, row := range []string{"session", "window"} {
		t.Run(row, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				"screen":  " Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend\n",
				"pane.sh": `cd "$1" && clear && cat screen && stty raw -echo && exec cat > keys` + "\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			inst := session.NewInstanceWithTool("quick-approve", dir, "claude")
			sess := inst.GetTmuxSession()
			sess.SetClaudeTrustGuard(true)
			if err := sess.Start("sh " + filepath.Join(dir, "pane.sh") + " " + dir); err != nil {
				t.Fatalf("tmux start: %v", err)
			}
			t.Cleanup(func() { _ = sess.Kill() })
			sent := func(want string) bool {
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
			if err := sess.SendKeysAndEnter("run the tests"); err == nil {
				t.Fatal("a message went into the menu, so this pane shows nothing about quick approve")
			}
			window := -1
			if row == "window" {
				out, err := exec.Command("tmux", "display-message", "-p", "-t", sess.Name, "#{window_index}").Output()
				if err != nil {
					t.Fatal(err)
				}
				if window, err = strconv.Atoi(strings.TrimSpace(string(out))); err != nil {
					t.Fatal(err)
				}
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
