package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestParseElapsed(t *testing.T) {
	for etime, want := range map[string]time.Duration{
		"00:00":       0,
		"00:21":       21 * time.Second,
		"59:59":       59*time.Minute + 59*time.Second,
		"01:00:00":    time.Hour,
		"23:01:02":    23*time.Hour + time.Minute + 2*time.Second,
		"1-00:00:05":  24*time.Hour + 5*time.Second,
		"12-03:04:05": 12*24*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second,
	} {
		if got, err := parseElapsed(etime); err != nil || got != want {
			t.Errorf("parseElapsed(%q) = %v, %v, want %v", etime, got, err, want)
		}
	}
	for _, etime := range []string{"", "-", "21", "1-", "1-05", "-1:05", "00:0x", "1:2:3:4", "ELAPSED"} {
		if got, err := parseElapsed(etime); err == nil {
			t.Errorf("parseElapsed(%q) = %v, want an error", etime, got)
		}
	}
}

// The age is that of the process in the pane, and it goes on.
func TestPaneProcessAge(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	sess := &Session{Name: "agentdeck_pane_age_probe", SocketName: fmt.Sprintf("adeck-pane-age-%d", os.Getpid())}
	if _, err := sess.PaneProcessAge(); err == nil {
		t.Fatal("an age without a pane")
	}
	if out, err := exec.Command("tmux", "-L", sess.SocketName, "-f", "/dev/null", "new-session", "-d", "-s", sess.Name, "sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", sess.SocketName, "kill-session", "-t", sess.Name).Run() })
	first, err := sess.PaneProcessAge()
	if err != nil || first < 0 || first > 15*time.Second {
		t.Fatalf("age right after the start = %v, %v", first, err)
	}
	time.Sleep(2100 * time.Millisecond)
	if later, err := sess.PaneProcessAge(); err != nil || later < first+time.Second {
		t.Fatalf("age 2 s later = %v, %v, was %v", later, err, first)
	}
}
