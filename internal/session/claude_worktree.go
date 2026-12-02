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

// worktreeScan is what one read of a transcript found.
type worktreeScan struct {
	info     os.FileInfo // the file that was read, to tell it from another one
	offset   int64       // just after the last finished line
	atOffset bool        // whether Claude was in a worktree at the offset
	in       bool        // whether it is now, which an unfinished last line can change
	read     int64       // how many bytes this scan read
}

// worktreeScans holds the preflight scan of each instance's switch, by instance
// ID, for the stop to continue from. It is never saved. The preflight deletes an
// old entry before anything else, so an entry always belongs to the attempt that
// is running, and the stop takes it.
var worktreeScans sync.Map

// worktreeLineMax is the longest line that can be a record. Claude's records are
// short, and a transcript can have lines of many megabytes.
const worktreeLineMax = 1 << 20

// refuseInOwnWorktree refuses to stop a Claude session that is in a worktree it
// entered itself. When Claude exits, it moves the conversation back to the
// folder it started in. The switched session would look for it in the worktree,
// so the switch would have to leave it stopped.
//
// It is the stop's check. It reads only what Claude added since the preflight
// scan, if there is one, because a transcript can be hundreds of megabytes and
// the stop reads it between its last idle check and the exit keys.
func refuseInOwnWorktree(inst *Instance) error {
	var prior *worktreeScan
	if saved, ok := worktreeScans.LoadAndDelete(inst.ID); ok {
		scan := saved.(worktreeScan)
		prior = &scan
	}
	_, err := scanOwnWorktree(inst, prior)
	return err
}

// preflightOwnWorktree is the check before a switch copies anything. It reads the
// whole transcript, and remembers where it stopped for the stop.
func preflightOwnWorktree(inst *Instance) error {
	scan, err := scanOwnWorktree(inst, nil)
	if err == nil && scan.info != nil {
		worktreeScans.Store(inst.ID, scan)
	}
	return err
}

func scanOwnWorktree(inst *Instance, prior *worktreeScan) (worktreeScan, error) {
	if strings.TrimSpace(inst.ClaudeSessionID) == "" {
		return worktreeScan{}, nil // there is no conversation that could move
	}
	var scan worktreeScan
	transcript, err := locateExactClaudeSource(inst)
	if err == nil {
		scan, err = scanClaudeWorktree(transcript, prior)
	}
	if err != nil {
		return worktreeScan{}, fmt.Errorf("cannot tell whether Claude is in a worktree that it entered itself, so it was left running: %w", err)
	}
	if scan.in {
		return worktreeScan{}, errors.New("Claude is in a worktree that it entered itself, so it was left running: when it exits, it moves the conversation back to the folder it started in, and the switched session would not find it. Let the session leave the worktree (ExitWorktree), then retry")
	}
	return scan, nil
}

// claudeInWorktree reports whether a Claude session is in a worktree that it
// entered itself, with its EnterWorktree tool. Claude writes this into its
// transcript again and again, so the newest record counts. In it,
// worktreeSession is null once Claude has left the worktree.
func claudeInWorktree(transcript string) (bool, error) {
	scan, err := scanClaudeWorktree(transcript, nil)
	return scan.in, err
}

// scanClaudeWorktree reads a transcript, from the start or from where prior
// stopped. Claude only appends to a transcript, so the bytes before prior's
// offset are what prior already read, as long as it is the same file and has not
// become shorter. The path can differ: Claude moves a transcript to another
// project folder when it leaves a worktree, and it is still the same file then.
//
// A line that is longer than worktreeLineMax is skipped, and a line that is
// still being written is read again next time: the offset stays before it. If
// that line holds a worktree record that doesn't parse yet, it can't be told
// whether Claude just entered a worktree, so that is an error.
func scanClaudeWorktree(transcript string, prior *worktreeScan) (worktreeScan, error) {
	file, err := os.Open(transcript)
	if err != nil {
		return worktreeScan{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return worktreeScan{}, err
	}
	scan := worktreeScan{info: info}
	if prior != nil && prior.info != nil && os.SameFile(prior.info, info) && info.Size() >= prior.offset {
		if _, err := file.Seek(prior.offset, io.SeekStart); err != nil {
			return worktreeScan{}, err
		}
		scan.offset, scan.atOffset, scan.in = prior.offset, prior.atOffset, prior.atOffset
	}
	reader := bufio.NewReaderSize(file, worktreeLineMax)
	for {
		line, err := reader.ReadSlice('\n')
		size, long := int64(len(line)), false
		for errors.Is(err, bufio.ErrBufferFull) {
			long = true
			line, err = reader.ReadSlice('\n')
			size += int64(len(line))
		}
		scan.read += size
		finished := err == nil
		if !long && bytes.Contains(line, []byte(`"worktree-state"`)) {
			var record struct {
				Type            string `json:"type"`
				WorktreeSession any    `json:"worktreeSession"`
			}
			if parseErr := json.Unmarshal(line, &record); parseErr == nil {
				if record.Type == "worktree-state" {
					scan.in = record.WorktreeSession != nil
				}
			} else if !finished {
				// Claude is still writing it. It isn't valid JSON until it's done.
				return worktreeScan{}, errors.New("the last line of the transcript is a worktree record that is still being written")
			}
		}
		if finished {
			scan.offset += size
			scan.atOffset = scan.in
		}
		if errors.Is(err, io.EOF) {
			return scan, nil
		}
		if err != nil {
			return worktreeScan{}, err
		}
	}
}
