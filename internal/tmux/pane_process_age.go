package tmux

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PaneProcessAge is how long the process in the session's pane has been
// running, to the second. A respawned pane has a new process.
func (s *Session) PaneProcessAge() (time.Duration, error) {
	pid, err := s.PanePID()
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), processProbeTimeout)
	defer cancel()
	// #nosec G204 -- "ps" is a fixed binary; only arg is strconv.Itoa(int).
	out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "etime=").Output()
	if err != nil {
		return 0, err
	}
	return parseElapsed(strings.TrimSpace(string(out)))
}

// parseElapsed reads the etime column of ps: [[days-]hours:]minutes:seconds.
func parseElapsed(etime string) (time.Duration, error) {
	days, clock, found := strings.Cut(etime, "-")
	if !found {
		days, clock = "0", etime
	}
	fields := append([]string{days}, strings.Split(clock, ":")...)
	if len(fields) == 3 {
		fields = slices.Insert(fields, 1, "0") // no hours
	}
	if len(fields) != 4 {
		return 0, fmt.Errorf("ps: unexpected etime %q", etime)
	}
	seconds := 0
	for i, unit := range []int{1, 24, 60, 60} {
		n, err := strconv.Atoi(fields[i])
		if err != nil || n < 0 {
			return 0, fmt.Errorf("ps: unexpected etime %q", etime)
		}
		seconds = seconds*unit + n
	}
	return time.Duration(seconds) * time.Second, nil
}
