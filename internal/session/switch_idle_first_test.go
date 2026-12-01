package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Before a switch stops a running session, it copies the whole conversation,
// which can be gigabytes. It only waited for the session to go idle after that,
// so each try on a busy session made another copy. Now it waits first, before it
// reads, saves or copies anything.

// onSwitchWait makes that wait run fn, and counts how often it ran.
func onSwitchWait(t *testing.T, fn func() error) *int {
	t.Helper()
	wait, waits := nativeSwitchWaitIdle, 0
	nativeSwitchWaitIdle = func(*Instance) error { waits++; return fn() }
	t.Cleanup(func() { nativeSwitchWaitIdle = wait })
	return &waits
}

func requireNothingStaged(t *testing.T, id string) {
	t.Helper()
	root, err := switchStageRoot(id)
	require.NoError(t, err)
	require.NoDirExists(t, root)
}

func TestSwitchIdleFirst_ABusySourceIsNeverCopied(t *testing.T) {
	for tool, build := range stagingSwitches {
		t.Run(tool, func(t *testing.T) {
			s := build(t, "busy-"+tool)
			s.f.running = true
			account := s.inst.Account
			busy := errors.New("switch source did not become idle")
			waits := onSwitchWait(t, func() error { return busy })

			for try := 1; try <= 2; try++ {
				require.ErrorContains(t, s.run(), "did not become idle")
				require.Equal(t, try, *waits)
				requireNothingStaged(t, s.inst.ID)
				require.Empty(t, switchJournalsOf(t, s.inst.ID), "nothing was started, so there is nothing to record")
			}
			require.Zero(t, s.f.stops, "the source must keep running")
			require.Equal(t, account, s.inst.Account)

			busy = nil
			require.NoError(t, s.run())
			require.Equal(t, 1, s.f.stops)
			require.Equal(t, s.target, s.inst.Account)
		})
	}
}

// Reading a large conversation takes a while too, so a busy one isn't read. The
// source is gone here, so reading it would be another error.
func TestSwitchIdleFirst_ABusySourceIsNotRead(t *testing.T) {
	for tool, build := range stagingSwitches {
		t.Run(tool, func(t *testing.T) {
			s := build(t, "unread-"+tool)
			s.f.running = true
			require.NoError(t, os.Remove(s.source))
			onSwitchWait(t, func() error { return errors.New("switch source did not become idle") })
			require.ErrorContains(t, s.run(), "did not become idle")
		})
	}
}

// Until it is idle, a source can still write, so it is read after the wait. A
// copy is only made then, and is saved as "staged" before the source is stopped.
func TestSwitchIdleFirst_TheSourceIsReadAndCopiedAfterTheWait(t *testing.T) {
	for tool, build := range stagingSwitches {
		t.Run(tool, func(t *testing.T) {
			s := build(t, "finishing-"+tool)
			s.f.running = true
			waits := onSwitchWait(t, func() error {
				requireNothingStaged(t, s.inst.ID)
				require.Empty(t, switchJournalsOf(t, s.inst.ID))
				s.write(t, s.line("the end of the turn"))
				return nil
			})
			s.f.onStop = func() {
				require.Equal(t, 1, *waits)
				journal := loadedSwitchJournal(t, activeSwitchJournal(t, s.inst.ID))
				require.Equal(t, switchStaged, journal.State)
				staged, err := os.ReadFile(filepath.Join(journal.StageDir, filepath.Base(s.source)))
				require.NoError(t, err)
				require.Contains(t, string(staged), "the end of the turn")
			}

			require.NoError(t, s.run())
			require.Equal(t, 1, *waits)
			require.Equal(t, 1, s.f.stops)
			installed, err := os.ReadFile(loadedSwitchJournal(t, activeSwitchJournal(t, s.inst.ID)).Destination)
			require.NoError(t, err)
			source, err := os.ReadFile(s.source)
			require.NoError(t, err)
			require.Equal(t, string(source), string(installed))
		})
	}
}

func TestSwitchIdleFirst_AStoppedSourceIsNotWaitedFor(t *testing.T) {
	for tool, build := range stagingSwitches {
		t.Run(tool, func(t *testing.T) {
			s := build(t, "stopped-"+tool)
			waits := onSwitchWait(t, func() error { return errors.New("there is nothing to wait for") })
			require.NoError(t, s.run())
			require.Zero(t, *waits)
		})
	}
}

// A session can stop by itself during the wait. There is nothing left to wait
// for then, so the switch goes on, and still knows that it was running.
func TestSwitchIdleFirst_ASourceThatStopsDuringTheWaitIsStillSwitched(t *testing.T) {
	for tool, build := range stagingSwitches {
		t.Run(tool, func(t *testing.T) {
			s := build(t, "stops-"+tool)
			s.f.running = true
			waits := onSwitchWait(t, func() error {
				s.f.running = false
				return errors.New("cannot read switch source composer")
			})

			require.NoError(t, s.run())
			require.Equal(t, 1, *waits)
			require.Zero(t, s.f.stops, "it had already stopped")
			require.Equal(t, s.target, s.inst.Account)
			require.True(t, loadedSwitchJournal(t, activeSwitchJournal(t, s.inst.ID)).WasRunning)
		})
	}
}

// In the TUI, a session can change during the wait, for example its title. That
// makes it another request, whose journal belongs elsewhere. Claude's place is
// chosen before the wait. Saved there, an unfinished journal could block the
// session, so nothing is saved. Codex chooses its place after the wait.
func TestSwitchIdleFirst_ASessionThatChangesDuringTheWaitIsNeverSavedInTheWrongPlace(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		s := stagingSwitches["claude"](t, "renamed-claude")
		s.f.running = true
		waits := onSwitchWait(t, func() error { s.inst.Title = "renamed"; return nil })

		require.ErrorContains(t, s.run(), "the session changed")
		require.Equal(t, 1, *waits)
		require.Empty(t, switchJournalsOf(t, s.inst.ID))
		requireNothingStaged(t, s.inst.ID)
		require.Zero(t, s.f.stops, "the source must keep running")

		require.NoError(t, s.run(), "a retry is a new request, with the new title")
		require.Equal(t, s.target, s.inst.Account)
	})
	t.Run("claude, inert journal", func(t *testing.T) {
		s := stagingSwitches["claude"](t, "renamed-inert")
		s.f.running = true
		path := seedSwitchJournal(t, s.inst, s.target, nil)
		before, err := os.ReadFile(path)
		require.NoError(t, err)
		onSwitchWait(t, func() error { s.inst.Title = "renamed"; return nil })

		require.ErrorContains(t, s.run(), "refusing recovery")
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, string(before), string(after), "it is left alone")
		requireNothingStaged(t, s.inst.ID)
		require.Zero(t, s.f.stops, "the source must keep running")
	})
	t.Run("codex", func(t *testing.T) {
		s := stagingSwitches["codex"](t, "renamed-codex")
		s.f.running = true
		onSwitchWait(t, func() error { s.inst.Title = "renamed"; return nil })

		require.NoError(t, s.run())
		path := activeSwitchJournal(t, s.inst.ID)
		journal := loadedSwitchJournal(t, path)
		place, err := switchJournalPathForRequest(s.inst.ID, journal.RequestGeneration)
		require.NoError(t, err)
		require.Equal(t, place, path)
		require.Equal(t, "renamed", journal.Source.Title)
	})
}

// An earlier run may have stopped the source of a journal this switch resumes.
// Such a journal is handled as before, without the new wait.
func TestSwitchIdleFirst_AResumedJournalThatMayHaveStoppedIsNotWaitedFor(t *testing.T) {
	for tool, state := range map[string]string{"claude": switchStaged, "codex": switchPrepared} {
		t.Run(tool, func(t *testing.T) {
			s := stagingSwitches[tool](t, "resumed-"+tool)
			s.f.running = true
			seedSwitchJournal(t, s.inst, s.target, inState(state))
			waits := onSwitchWait(t, func() error { return errors.New("a resumed journal must not wait") })
			require.NoError(t, s.run())
			require.Zero(t, *waits)
			require.Equal(t, 1, s.f.stops)
		})
	}
}

// A leftover journal that proves nothing was stopped is closed by a failed
// wait, as it is by a failed preflight.
func TestSwitchIdleFirst_AFailedWaitClosesAnInertJournal(t *testing.T) {
	s := stagingSwitches["claude"](t, "inert")
	s.f.running = true
	path := seedSwitchJournal(t, s.inst, s.target, nil)
	waits := onSwitchWait(t, func() error { return errors.New("switch source did not become idle") })

	require.ErrorContains(t, s.run(), "did not become idle")
	require.Equal(t, 1, *waits)
	require.Equal(t, switchFailed, loadedSwitchJournal(t, path).State)
	requireNothingStaged(t, s.inst.ID)
	require.Zero(t, s.f.stops)
}

// The wait only looks at the screen. It accepts exactly what the stop can deal
// with later, once "staged" is saved: an empty input box, Claude's exit dialog,
// or its weekly-limit menu.
func TestSwitchIdleFirst_TheWaitPressesNothing(t *testing.T) {
	otherDialog := "Approve this operation?\n> 1. Yes\n  2. No\nEnter to confirm · Esc to cancel"
	for name, tc := range map[string]struct {
		tool   string
		frames []string
		busy   string // why it never counts as idle, or ""
	}{
		"empty input box":               {"claude", []string{claudeSwitchFrame("")}, ""},
		"input box that empties":        {"claude", []string{claudeSwitchFrame("draft"), claudeSwitchFrame("")}, ""},
		"exit dialog":                   {"claude", []string{claudeBackgroundExitFrame(1)}, ""},
		"weekly-limit menu":             {"claude", []string{menuFrame(nil)}, ""},
		"weekly-limit menu, then draft": {"claude", []string{menuFrame(nil), claudeSwitchFrame("draft")}, "composer_draft"},
		"draft":                         {"claude", []string{claudeSwitchFrame("draft")}, "composer_draft"},
		"session-limit menu":            {"claude", []string{menuFrame(replaceLine("weekly limit", "session limit"))}, "dialog_open"},
		"another dialog":                {"claude", []string{otherDialog}, "dialog_open"},
		"exit dialog quoted above it":   {"claude", []string{claudeBackgroundExitFrame(2) + "\n" + otherDialog}, "dialog_open"},
		"empty Codex input box":         {"codex", []string{"› Ask Codex to do anything\n  model footer\n"}, ""},
		"Codex draft":                   {"codex", []string{"› operator draft\n  model footer\n"}, "Codex composer holds a draft"},
		"Codex with Claude's menu":      {"codex", []string{menuFrame(nil)}, "did not become idle"},
	} {
		t.Run(name, func(t *testing.T) {
			pane := &scriptedSwitchPane{frames: tc.frames}
			err := realWait(t, pane, tc.tool)
			if tc.busy == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "did not become idle")
				require.ErrorContains(t, err, tc.busy)
				require.Equal(t, 121, pane.reads, "30 seconds, looking every 250 ms")
			}
			require.Empty(t, pane.keys)
			require.Empty(t, pane.typed)
			require.Zero(t, pane.exitKeys)
			require.Equal(t, tc.busy != "", pane.forgot, "only a failed wait asks again whether the source exists")
		})
	}

	t.Run("unreadable screen", func(t *testing.T) {
		pane := &scriptedSwitchPane{captureErr: errors.New("pane unavailable")}
		require.ErrorContains(t, realWait(t, pane, "claude"), "pane unavailable")
		require.True(t, pane.forgot)
	})
}

// realWait runs the wait a switch really uses on this pane.
func realWait(t *testing.T, pane *scriptedSwitchPane, tool string) error {
	t.Helper()
	fastSwitchClock(t)
	source := switchSource
	t.Cleanup(func() { switchSource = source })
	switchSource = func(*Instance) (switchExitPane, string, error) { return pane, tool, nil }
	return productionSwitchWaitIdle(nil)
}

// A session the stop would always refuse is refused before the copy too. This
// also checks that a switch uses the real wait, which tests replace.
func TestSwitchIdleFirst_TheWaitRefusesWhatTheStopRefuses(t *testing.T) {
	enabled, disabled := true, false
	for name, inst := range map[string]*Instance{
		"no session":    nil,
		"another tool":  {Tool: "shell"},
		"exit_to_shell": {Tool: "claude", ExitToShell: &enabled},
		"no pane":       {Tool: "claude", ExitToShell: &disabled},
	} {
		t.Run(name, func(t *testing.T) {
			stopErr := gracefulSwitchStop(inst)
			require.Error(t, stopErr)
			waitErr := productionSwitchWaitIdle(inst)
			require.EqualError(t, waitErr, stopErr.Error())
			require.False(t, strings.Contains(waitErr.Error(), "did not become idle"), "it is refused right away")
		})
	}
}
