package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// refuseInOwnWorktree refuses to stop a Claude session that is in a worktree it
// entered itself. When Claude exits, it moves the conversation back to the
// folder it started in. The switched session would look for it in the worktree,
// so the switch would have to leave it stopped.
func refuseInOwnWorktree(inst *Instance) error {
	if strings.TrimSpace(inst.ClaudeSessionID) == "" {
		return nil // there is no conversation that could move
	}
	in := false
	transcript, err := locateExactClaudeSource(inst)
	if err == nil {
		in, err = claudeInWorktree(transcript)
	}
	if err != nil {
		return fmt.Errorf("cannot tell whether Claude is in a worktree that it entered itself, so it was left running: %w", err)
	}
	if in {
		return errors.New("Claude is in a worktree that it entered itself, so it was left running: when it exits, it moves the conversation back to the folder it started in, and the switched session would not find it. Let the session leave the worktree (ExitWorktree), then retry")
	}
	return nil
}

// worktreeScan is what one read of a transcript found.
type worktreeScan struct {
	info     os.FileInfo
	offset   int64
	atOffset bool
	in       bool
	read     int64
}

// worktreeScans holds the preflight scan of each instance, by instance ID.
var worktreeScans sync.Map

func scanClaudeWorktree(transcript string, prior *worktreeScan) (worktreeScan, error) {
	in, err := claudeInWorktree(transcript)
	scan := worktreeScan{in: in}
	if info, statErr := os.Stat(transcript); statErr == nil {
		scan.read = info.Size()
	}
	return scan, err
}

// claudeInWorktree reports whether a Claude session is in a worktree that it
// entered itself, with its EnterWorktree tool. Claude writes this into its
// transcript again and again, so the newest record counts. In it,
// worktreeSession is null once Claude has left the worktree.
func claudeInWorktree(transcript string) (bool, error) {
	file, err := os.Open(transcript)
	if err != nil {
		return false, err
	}
	defer file.Close()
	in, reader := false, bufio.NewReaderSize(file, 1<<20)
	for {
		line, err := reader.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"worktree-state"`)) {
			var record struct {
				Type            string `json:"type"`
				WorktreeSession any    `json:"worktreeSession"`
			}
			// Claude may still be writing the last line. It isn't valid JSON until it's done.
			if json.Unmarshal(line, &record) == nil && record.Type == "worktree-state" {
				in = record.WorktreeSession != nil
			}
		}
		if errors.Is(err, io.EOF) {
			return in, nil
		}
		if err != nil {
			return false, err
		}
	}
}
