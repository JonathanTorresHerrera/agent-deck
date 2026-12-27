package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// looks is a pane that shows frame for n looks in a row.
func looks(n int, frame string) []string { return slices.Repeat([]string{frame}, n) }

// What a switch makes of its target's screen, one look every 250 ms, and how
// long it takes. Only the dialog and a target that is gone fail the switch, and
// target_screen tells all of them apart.
func TestSwitchTargetScreen(t *testing.T) {
	const (
		blank    = "Resuming the conversation\n"
		inputBox = "input_box"
		nothing  = "nothing_in_time"
		gone     = "gone"
		dialog   = "account_dialog"
	)
	shown, box := accountDialogScreen(t), claudeSwitchFrame("")
	top := shown[strings.Index(shown, "Started as"):]
	flicker := slices.Repeat([]string{box, shown}, 50)
	second := copyQuestionScreen(t)
	copied := "  Copied to " + accountDialogAddress + ". The original stays with the account that started it.\n\n" + box
	for name, tc := range map[string]struct {
		pane    scriptedSwitchPane
		want    string
		seconds float64
		reason  string // the reason_code of a switch that failed
		kept    bool   // it failed, but its target was left alone
	}{
		"dialog":                      {pane: scriptedSwitchPane{frames: looks(1, shown)}, want: dialog, seconds: 1.25, reason: dialog},
		"dialog after a while":        {pane: scriptedSwitchPane{frames: append(looks(20, blank), shown)}, want: dialog, seconds: 6.25, reason: dialog},
		"dialog 3 s after the box":    {pane: scriptedSwitchPane{frames: append(looks(12, box), shown)}, want: dialog, seconds: 4.25, reason: dialog},
		"dialog, repainted, dialog":   {pane: scriptedSwitchPane{frames: []string{shown, blank, shown}}, want: dialog, seconds: 1.75, reason: dialog},
		"dialog on the last look":     {pane: scriptedSwitchPane{frames: append(looks(60, blank), shown)}, want: dialog, seconds: 16.25, reason: dialog},
		"late box, then the dialog":   {pane: scriptedSwitchPane{frames: slices.Concat(looks(60, blank), looks(19, box), looks(1, shown))}, want: dialog, seconds: 21, reason: dialog},
		"dialog quoted for two looks": {pane: scriptedSwitchPane{frames: []string{shown, shown, box}}, want: inputBox, seconds: 5.25},
		"dialog quoted above the box": {pane: scriptedSwitchPane{frames: looks(1, "● Claude shows this:\n"+shown+strings.Repeat("  more of the reply\n", 10)+box)}, want: inputBox, seconds: 4.75},

		"dialog without its title":        {pane: scriptedSwitchPane{frames: looks(1, top)}, want: dialog, seconds: 2.75, reason: dialog, kept: true},
		"dialog of an ever new process":   {pane: scriptedSwitchPane{frames: looks(1, shown), pid: countingPID()}, want: dialog, seconds: 2.75, reason: dialog, kept: true},
		"dialog of a process nobody sees": {pane: scriptedSwitchPane{frames: looks(1, shown), pid: func() (int, error) { return 0, errors.New("busy") }}, want: dialog, seconds: 2.75, reason: dialog, kept: true},

		// Claude asks the second question only after somebody chose to copy the
		// conversation. So its session is never stopped, also if the dialog is
		// back after "Go Back", however long that shows.
		"second question":                         {pane: scriptedSwitchPane{frames: looks(1, second)}, want: dialog, seconds: 21, reason: dialog, kept: true},
		"second question without its title":       {pane: scriptedSwitchPane{frames: looks(1, second[strings.Index(second, "    Continue\n"):])}, want: dialog, seconds: 21, reason: dialog, kept: true},
		"dialog, second question, dialog":         {pane: scriptedSwitchPane{frames: slices.Concat(looks(3, shown), looks(4, second), looks(1, shown))}, want: dialog, seconds: 21, reason: dialog, kept: true},
		"second question on the look at the stop": {pane: scriptedSwitchPane{frames: slices.Concat(looks(6, shown), looks(1, second), looks(1, shown))}, want: dialog, seconds: 21, reason: dialog, kept: true},
		"second question, repainted, dialog":      {pane: scriptedSwitchPane{frames: slices.Concat(looks(2, second), looks(3, blank), looks(1, shown))}, want: dialog, seconds: 21, reason: dialog, kept: true},
		"second question, unreadable, dialog":     {pane: scriptedSwitchPane{frames: slices.Concat(looks(2, second), looks(3, paneUnreadFrame), looks(1, shown))}, want: dialog, seconds: 21, reason: dialog, kept: true},
		"second question, late repaint, dialog":   {pane: scriptedSwitchPane{frames: slices.Concat(looks(62, second), looks(1, blank), looks(1, shown))}, want: dialog, seconds: 21, reason: dialog, kept: true},
		"second question, late unread, dialog":    {pane: scriptedSwitchPane{frames: slices.Concat(looks(62, second), looks(1, paneUnreadFrame), looks(1, shown))}, want: dialog, seconds: 21, reason: dialog, kept: true},
		"second question, then nothing":           {pane: scriptedSwitchPane{frames: append(looks(8, second), blank)}, want: nothing, seconds: 21},
		"second question, answered":               {pane: scriptedSwitchPane{frames: append(looks(8, second), copied)}, want: inputBox, seconds: 6.75},
		"both questions, answered":                {pane: scriptedSwitchPane{frames: slices.Concat(looks(3, shown), looks(4, second), looks(4, shown), looks(4, second), looks(1, copied))}, want: inputBox, seconds: 8.5},
		"second question, answered late":          {pane: scriptedSwitchPane{frames: append(looks(70, second), copied)}, want: nothing, seconds: 21},
		"second question, then gone":              {pane: scriptedSwitchPane{frames: append(looks(4, second), paneGoneFrame)}, want: gone, seconds: 1.25, reason: "target_gone"},
		"second question quoted above the box":    {pane: scriptedSwitchPane{frames: looks(1, "● Claude shows this:\n"+second+strings.Repeat("  more of the reply\n", 10)+box)}, want: inputBox, seconds: 4.75},

		"input box":                 {pane: scriptedSwitchPane{frames: looks(1, box)}, want: inputBox, seconds: 4.75},
		"input box that comes late": {pane: scriptedSwitchPane{frames: append(looks(58, blank), box)}, want: inputBox, seconds: 19.25},
		"input box that goes away":  {pane: scriptedSwitchPane{frames: append(looks(19, box), blank)}, want: nothing, seconds: 15},
		"neither":                   {pane: scriptedSwitchPane{frames: looks(1, blank)}, want: nothing, seconds: 15},
		"box and dialog in turns":   {pane: scriptedSwitchPane{frames: flicker}, want: nothing, seconds: 21},

		"gone":                           {pane: scriptedSwitchPane{frames: looks(1, paneGoneFrame)}, want: gone, seconds: 0.25, reason: "target_gone"},
		"gone after the box":             {pane: scriptedSwitchPane{frames: append(looks(3, box), paneGoneFrame)}, want: gone, seconds: 1, reason: "target_gone"},
		"its process has ended":          {pane: scriptedSwitchPane{frames: append(looks(3, blank), paneDeadFrame)}, want: gone, seconds: 1, reason: "target_gone"},
		"gone for one look only":         {pane: scriptedSwitchPane{frames: []string{paneGoneFrame, box}}, want: inputBox, seconds: 5},
		"unreadable, and there":          {pane: scriptedSwitchPane{captureErr: errors.New("busy")}, want: nothing, seconds: 15},
		"unreadable, and nobody can say": {pane: scriptedSwitchPane{captureErr: errors.New("busy"), gone: true, probeErr: errors.New("busy")}, want: nothing, seconds: 15},
	} {
		t.Run(name, func(t *testing.T) {
			s := newDialogSwitch(t, "target-screen")
			s.pane = &tc.pane
			started := switchExitNow()
			_, progress, err := s.run(t, HarnessSwitchOptions{})
			require.InDelta(t, tc.seconds, switchExitNow().Sub(started).Seconds(), 0.001)
			receipt := lastSwitchReceipt(t, s.home)
			for _, fields := range []map[string]any{progress, receipt} {
				require.Equal(t, tc.want, fields["target_screen"])
				if tc.reason == "" {
					require.NotContains(t, fields, "reason_code")
					require.NotContains(t, fields, "rollback")
				} else {
					require.Equal(t, tc.reason, fields["reason_code"])
				}
			}
			switch {
			case tc.reason == "":
				require.NoError(t, err)
				require.Zero(t, s.kills)
				require.Equal(t, "personal", s.storedAccount(t))
			case tc.kept:
				require.Error(t, err)
				require.Zero(t, s.kills)
				require.Equal(t, []string{"personal"}, *s.starts)
				require.Equal(t, SwitchRollbackTargetKept, progress["rollback"])
				require.Equal(t, "personal", s.storedAccount(t))
			default:
				require.Error(t, err)
				require.Equal(t, 1, s.kills)
				require.Equal(t, []string{"personal", "work"}, *s.starts)
				require.Equal(t, SwitchRollbackSourceStarted, progress["rollback"])
				require.Equal(t, "work", s.storedAccount(t))
			}
		})
	}
}

// countingPID names another process each time it is asked.
func countingPID() func() (int, error) {
	pid := 100
	return func() (int, error) { pid++; return pid, nil }
}

// dialogSwitch is a stored session on work whose switch to personal starts a
// Claude that shows frames. No tmux is used.
type dialogSwitch struct {
	*switchLeftoverFixture
	storage *Storage
	inst    *Instance
	pane    *scriptedSwitchPane
	starts  *[]string
	kills   int
	onKill  func() error
}

func newDialogSwitch(t *testing.T, id string, frames ...string) *dialogSwitch {
	t.Helper()
	fastSwitchClock(t)
	s := &dialogSwitch{switchLeftoverFixture: newSwitchLeftoverFixture(t), storage: newTestStorage(t), pane: &scriptedSwitchPane{frames: frames}}
	s.inst = storedRunningClaude(t, s.switchLeftoverFixture, s.storage, id)
	s.starts = recordSwitchStarts(t)
	oldPane, oldKill := nativeSwitchTargetPane, nativeSwitchKillTarget
	t.Cleanup(func() { nativeSwitchTargetPane, nativeSwitchKillTarget = oldPane, oldKill })
	nativeSwitchTargetPane = func(*Instance) switchTargetPane { return s.pane }
	nativeSwitchKillTarget = func(inst *Instance) error {
		s.kills++
		require.Equal(t, "personal", inst.Account, "only the target may be stopped here")
		if s.onKill != nil {
			return s.onKill()
		}
		return nil
	}
	return s
}

// run switches to personal and returns the progress as a --json caller sees it.
func (s *dialogSwitch) run(t *testing.T, opts HarnessSwitchOptions) (*HarnessSwitchResult, map[string]any, error) {
	t.Helper()
	opts.Target, opts.Storage = recordOnlyTarget("personal"), s.storage
	result, err := ExecuteHarnessSwitch(s.cfg, s.inst, opts)
	require.Empty(t, s.pane.keys)
	require.Empty(t, s.pane.typed)
	require.Zero(t, s.pane.exitKeys)
	return result, jsonFields(t, HarnessSwitchProgressFor(result, err)), err
}

func (s *dialogSwitch) storedAccount(t *testing.T) string {
	t.Helper()
	return recordOnlyStoredRow(t, s.storage, s.inst.ID).Account
}

// Only the dialog changes how a switch ends. Everything else is as before: the
// target was started, and its readiness is pending.
func TestSwitchAccountDialog_OtherScreensStayPending(t *testing.T) {
	dialog := accountDialogScreen(t)
	for name, tc := range map[string]struct {
		frame string
		opts  HarnessSwitchOptions
		reads bool
	}{
		"input box":                        {claudeSwitchFrame(""), HarnessSwitchOptions{}, true},
		"neither in time":                  {"Resuming the conversation\n", HarnessSwitchOptions{}, true},
		"gone, which the TUI shows":        {paneGoneFrame, HarnessSwitchOptions{Trigger: "tui", LeaveAccountDialog: true}, false},
		"dialog, which the TUI helps with": {dialog, HarnessSwitchOptions{Trigger: "tui", LeaveAccountDialog: true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newDialogSwitch(t, "stays-pending", tc.frame)
			result, progress, err := s.run(t, tc.opts)
			require.NoError(t, err)
			require.True(t, result.Restarted)
			require.False(t, result.DestinationReady)
			require.Equal(t, tc.reads, s.pane.reads > 0)
			require.Zero(t, s.kills)
			require.Equal(t, []string{"personal"}, *s.starts)
			require.Equal(t, "personal", s.storedAccount(t))
			require.Equal(t, "pending", progress["status"])
			require.Equal(t, true, progress["account_committed"])
			require.NotContains(t, progress, "reason_code")
			require.NotContains(t, progress, "rollback")
			require.Equal(t, tc.reads, progress["target_screen"] != nil, "a switch that didn't look must not say what it saw")
			require.Equal(t, "pending", lastSwitchReceipt(t, s.home)["outcome"])
		})
	}
}

// Every way back that can fail says where the session is now.
func TestSwitchAccountDialog_SaysWhatHappenedToTheSession(t *testing.T) {
	for name, tc := range map[string]struct {
		setUp            func(t *testing.T, s *dialogSwitch)
		gone             bool // the target is gone, not at the dialog
		rollback         string
		kills            int
		starts           []string
		stored, inMemory string
		committed        bool
	}{
		"back on the source": {
			setUp:    func(*testing.T, *dialogSwitch) {},
			rollback: SwitchRollbackSourceStarted, kills: 1, starts: []string{"personal", "work"}, stored: "work", inMemory: "work",
		},
		"the source doesn't start again": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				record := nativeSwitchStart // recordSwitchStarts restores it
				nativeSwitchStart = func(inst *Instance) error {
					_ = record(inst)
					if inst.Account == "work" {
						return errors.New("tmux refused")
					}
					return nil
				}
			},
			rollback: SwitchRollbackSourceStartFailed, kills: 1, starts: []string{"personal", "work"}, stored: "work", inMemory: "work",
		},
		"the target can't be stopped": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				s.onKill = func() error { return errors.New("tmux refused") }
			},
			rollback: SwitchRollbackTargetKept, kills: 1, starts: []string{"personal"}, stored: "personal", inMemory: "personal", committed: true,
		},
		// Its tmux session is gone, but a process may have survived. Two Claudes
		// must never write to one conversation, so the source isn't started.
		"the stop can't prove that the target has ended": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				s.onKill = func() error { s.pane.gone = true; return errors.New("death unverified") }
			},
			rollback: SwitchRollbackTargetStopped, kills: 1, starts: []string{"personal"}, stored: "personal", inMemory: "personal", committed: true,
		},
		"the target is gone": {
			setUp: func(*testing.T, *dialogSwitch) {}, gone: true,
			rollback: SwitchRollbackSourceStarted, kills: 1, starts: []string{"personal", "work"}, stored: "work", inMemory: "work",
		},
		"the target is gone, and its stop can't prove that": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				s.onKill = func() error { return errors.New("death unverified") }
			}, gone: true,
			rollback: SwitchRollbackTargetStopped, kills: 1, starts: []string{"personal"}, stored: "personal", inMemory: "personal", committed: true,
		},
		"the target is gone, and the record changed": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				nativeSwitchTargetPane = func(*Instance) switchTargetPane {
					moveStoredAccount(t, s.storage, s.inst.ID, "spare")
					return s.pane
				}
			}, gone: true,
			rollback: SwitchRollbackTargetStopped, starts: []string{"personal"}, stored: "spare", inMemory: "personal", committed: true,
		},
		"the journal can't say that the way back began": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				onJournalSave(t, switchFailed, func() error { return errors.New("disk full") })
			},
			rollback: SwitchRollbackTargetKept, starts: []string{"personal"}, stored: "personal", inMemory: "personal", committed: true,
		},
		"the target can't be stopped, and nobody can say if it is gone": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				s.onKill = func() error {
					s.pane.gone, s.pane.probeErr = true, errors.New("tmux is busy")
					return errors.New("tmux is busy")
				}
			},
			rollback: SwitchRollbackTargetKept, kills: 1, starts: []string{"personal"}, stored: "personal", inMemory: "personal", committed: true,
		},
		"the record changed before the stop": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				nativeSwitchTargetPane = func(*Instance) switchTargetPane {
					moveStoredAccount(t, s.storage, s.inst.ID, "spare")
					return s.pane
				}
			},
			rollback: SwitchRollbackTargetKept, starts: []string{"personal"}, stored: "spare", inMemory: "personal", committed: true,
		},
		"the record changed during the stop": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				s.onKill = func() error { moveStoredAccount(t, s.storage, s.inst.ID, "spare"); return nil }
			},
			rollback: SwitchRollbackTargetStopped, kills: 1, starts: []string{"personal"}, stored: "spare", inMemory: "personal", committed: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			frame, reason := accountDialogScreen(t), SwitchReasonAccountDialog
			if tc.gone {
				frame, reason = paneGoneFrame, "target_gone"
			}
			s := newDialogSwitch(t, "way-back", frame)
			tc.setUp(t, s)
			result, progress, err := s.run(t, HarnessSwitchOptions{})
			require.Error(t, err)
			require.Equal(t, !tc.gone, errors.Is(err, ErrSwitchAccountDialog))
			require.NotContains(t, err.Error(), accountDialogAddress)
			require.False(t, result.Committed)
			require.False(t, result.Restarted)
			require.Equal(t, tc.kills, s.kills)
			require.Equal(t, tc.starts, *s.starts)
			require.Equal(t, tc.stored, s.storedAccount(t))
			require.Equal(t, tc.inMemory, s.inst.Account)
			receipt := lastSwitchReceipt(t, s.home)
			require.Equal(t, "failed", progress["status"])
			require.Equal(t, "failed", receipt["outcome"])
			require.Equal(t, "verifying", progress["failed_step"])
			require.Equal(t, "verifying", receipt["step"])
			for _, fields := range []map[string]any{progress, receipt} {
				require.Equal(t, reason, fields["reason_code"])
				require.Equal(t, tc.rollback, fields["rollback"])
				require.Equal(t, tc.committed, fields["account_committed"])
			}
		})
	}
}

// A target that doesn't start at all goes the same way back. It has no
// reason_code: its error says why.
func TestSwitchTargetStartFailure_SaysWhatHappenedToTheSession(t *testing.T) {
	s := newDialogSwitch(t, "start-fails", accountDialogScreen(t))
	record := nativeSwitchStart
	nativeSwitchStart = func(inst *Instance) error {
		_ = record(inst)
		if inst.Account == "personal" {
			return errors.New("tmux refused")
		}
		return nil
	}
	_, progress, err := s.run(t, HarnessSwitchOptions{})
	require.ErrorContains(t, err, "target Claude session failed to start: tmux refused")
	require.Zero(t, s.pane.reads)
	require.Zero(t, s.kills)
	require.Equal(t, []string{"personal", "work"}, *s.starts)
	require.Equal(t, "work", s.storedAccount(t))
	require.Equal(t, "resuming", progress["failed_step"])
	require.Equal(t, SwitchRollbackSourceStarted, progress["rollback"])
	require.NotContains(t, progress, "reason_code")
}

// The failed switch left a copy of the conversation in the target account. The
// session went on in its source account, and a later switch carries that over.
func TestSwitchAccountDialog_ALaterSwitchWorks(t *testing.T) {
	s := newDialogSwitch(t, "later-switch", accountDialogScreen(t))
	_, _, err := s.run(t, HarnessSwitchOptions{})
	require.ErrorIs(t, err, ErrSwitchAccountDialog)

	s.inst = recordOnlyStoredRow(t, s.storage, s.inst.ID)
	source := s.transcript(t, "work", s.project)
	f, err := os.OpenFile(source, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(`{"sessionId":"` + leftoverSID + `","type":"user","timestamp":"2026-12-01T04:00:00.000Z","message":"more"}` + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	s.pane = &scriptedSwitchPane{frames: []string{claudeSwitchFrame("")}}

	result, progress, err := s.run(t, HarnessSwitchOptions{})
	require.NoError(t, err)
	require.True(t, result.Restarted)
	require.NotContains(t, progress, "reason_code")
	require.NotContains(t, progress, "rollback")
	require.Equal(t, []string{"personal", "work", "personal"}, *s.starts)
	require.Equal(t, "personal", s.storedAccount(t))
	want, err := os.ReadFile(source)
	require.NoError(t, err)
	got, err := os.ReadFile(personalCopy(s.switchLeftoverFixture))
	require.NoError(t, err)
	require.Equal(t, string(want), string(got))
}

// The switch looks once more right before it stops the target. If a person has
// answered the dialog by then, the session is theirs, and the switch goes on
// as if the dialog had never been there.
func TestSwitchAccountDialog_AnsweredBeforeTheStop(t *testing.T) {
	shown, box := accountDialogScreen(t), claudeSwitchFrame("")
	s := newDialogSwitch(t, "answered", append(looks(6, shown), box)...)
	started := switchExitNow()
	result, progress, err := s.run(t, HarnessSwitchOptions{})
	require.NoError(t, err)
	require.Zero(t, s.kills, "the session of whoever answered was stopped")
	require.True(t, result.Restarted)
	require.Equal(t, []string{"personal"}, *s.starts)
	require.Equal(t, "personal", s.storedAccount(t))
	require.Equal(t, "input_box", progress["target_screen"])
	require.NotContains(t, progress, "reason_code")
	require.InDelta(t, 6.25, switchExitNow().Sub(started).Seconds(), 0.001)
	for name, journal := range switchJournalsOf(t, s.inst.ID) {
		fields := jsonFields(t, journal)
		require.Equal(t, switchCompleted, fields["state"], name)
		require.NotContains(t, fields, "rollback", name)
		require.NotContains(t, fields, "failure", name)
	}

	// Or the person has gone on to the second question by then.
	s = newDialogSwitch(t, "going-on", slices.Concat(looks(6, shown), looks(3, copyQuestionScreen(t)), looks(1, box))...)
	_, progress, err = s.run(t, HarnessSwitchOptions{})
	require.NoError(t, err)
	require.Zero(t, s.kills, "the session of whoever is answering was stopped")
	require.Equal(t, "input_box", progress["target_screen"])
	require.Equal(t, "personal", s.storedAccount(t))

	// The same dialog, but of another process: it gets its own six looks.
	s = newDialogSwitch(t, "restarted", shown)
	pids := 0
	s.pane.pid = func() (int, error) {
		if pids++; pids <= 6 {
			return 42, nil
		}
		return 43, nil
	}
	started = switchExitNow()
	_, _, err = s.run(t, HarnessSwitchOptions{})
	require.ErrorIs(t, err, ErrSwitchAccountDialog)
	require.Equal(t, 1, s.kills)
	require.InDelta(t, 2.75, switchExitNow().Sub(started).Seconds(), 0.001)
}

// With real panes: a target at the second question gets no key and isn't
// stopped, because a person is answering. The switch still fails, and nothing it
// says or saves names the login.
func TestSwitchAccountDialog_LeavesTheSecondQuestionToThePerson(t *testing.T) {
	skipIfNoTmuxBinary(t)
	s := newDialogSwitch(t, "second-question")
	nativeSwitchTargetPane = productionSwitchTargetPane
	var target *Instance
	var keys func() string
	record := nativeSwitchStart
	nativeSwitchStart = func(inst *Instance) error {
		target, keys = startKeyLogPane(t, "claude", copyQuestionScreen(t))
		inst.tmuxSession = target.tmuxSession
		return record(inst)
	}
	result, progress, err := s.run(t, HarnessSwitchOptions{})
	require.NotNil(t, target, "the target was never started")
	require.ErrorIs(t, err, ErrSwitchAccountDialog)
	require.ErrorContains(t, err, "a person is answering")
	require.NotContains(t, err.Error(), accountDialogAddress)
	require.False(t, result.Committed)
	require.Zero(t, s.kills)
	require.Empty(t, keys())
	screen, captureErr := target.tmuxSession.CapturePaneFresh()
	require.NoError(t, captureErr)
	require.Contains(t, screen, "> Go Back")
	require.Equal(t, []string{"personal"}, *s.starts)
	require.Equal(t, "personal", s.storedAccount(t))
	for _, fields := range []map[string]any{progress, lastSwitchReceipt(t, s.home)} {
		require.Equal(t, "account_dialog", fields["reason_code"])
		require.Equal(t, "account_dialog", fields["target_screen"])
		require.Equal(t, "target_kept", fields["rollback"])
		require.Equal(t, true, fields["account_committed"])
	}
	journal, err := json.Marshal(s.journal(t))
	require.NoError(t, err)
	require.NotContains(t, string(journal), accountDialogAddress)
}

// The journal can't be put back after such an answer. The session is left
// alone all the same, and the switch says that it did not finish.
func TestSwitchAccountDialog_AnsweredButNotNoted(t *testing.T) {
	s := newDialogSwitch(t, "not-noted", append(looks(6, accountDialogScreen(t)), claudeSwitchFrame(""))...)
	wayBack := false
	onJournalSave(t, switchFailed, func() error { wayBack = true; return nil })
	onOtherSave := fsyncFile
	t.Cleanup(SetFsyncHookForTest(func(file *os.File) error {
		if data, err := os.ReadFile(file.Name()); wayBack && err == nil && !strings.Contains(string(data), `"state": "`+switchFailed+`"`) {
			return errors.New("disk full")
		}
		return onOtherSave(file)
	}))
	result, progress, err := s.run(t, HarnessSwitchOptions{})
	require.ErrorContains(t, err, "disk full")
	require.False(t, result.Committed)
	require.Zero(t, s.kills)
	require.Equal(t, []string{"personal"}, *s.starts)
	require.Equal(t, "personal", s.storedAccount(t))
	require.Equal(t, SwitchRollbackTargetKept, progress["rollback"])
}

// journal returns what the switch's one journal says, as saved.
func (s *dialogSwitch) journal(t *testing.T) map[string]any {
	t.Helper()
	journals := switchJournalsOf(t, s.inst.ID)
	require.Len(t, journals, 1)
	root, err := runtimeDataPath("harness-switch")
	require.NoError(t, err)
	fields := map[string]any{}
	for name := range journals {
		data, err := os.ReadFile(filepath.Join(root, name))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &fields))
	}
	return fields
}

// The journal says that the switch failed and is on its way back before the
// target is stopped, and that the record is back before the source starts. So
// a command killed in between leaves nothing a later switch could take for a
// completed one.
func TestSwitchRollback_IsInTheJournalBeforeEachStep(t *testing.T) {
	for name, frame := range map[string]string{"dialog": accountDialogScreen(t), "gone": paneGoneFrame} {
		t.Run(name, func(t *testing.T) {
			s := newDialogSwitch(t, "journal-steps", frame)
			var atStop, atSourceStart map[string]any
			s.onKill = func() error { atStop = s.journal(t); return nil }
			record := nativeSwitchStart
			nativeSwitchStart = func(inst *Instance) error {
				if inst.Account == "work" {
					atSourceStart = s.journal(t)
					require.Equal(t, "work", s.storedAccount(t))
				}
				return record(inst)
			}
			_, _, err := s.run(t, HarnessSwitchOptions{})
			require.Error(t, err)
			for step, tc := range map[string]struct {
				journal  map[string]any
				rollback string
			}{
				"at the stop":             {atStop, "started"},
				"at the source's start":   {atSourceStart, "record_restored"},
				"when the switch is done": {s.journal(t), "source_started"},
			} {
				require.Equal(t, switchFailed, tc.journal["state"], step)
				require.Equal(t, tc.rollback, tc.journal["rollback"], step)
				require.NotEmpty(t, tc.journal["failure"], step)
			}
		})
	}
}

// The command is killed while it watches, or on its way back. What it leaves
// never stands in for the session's next switch, and never blocks it. After the
// stop, it doesn't count as a switch that worked either.
func TestSwitchRollback_Interrupted(t *testing.T) {
	const killed = "the command was killed"
	interrupted := func(t *testing.T, id string, setUp func(s *dialogSwitch)) *dialogSwitch {
		t.Helper()
		s := newDialogSwitch(t, id, accountDialogScreen(t))
		setUp(s)
		require.PanicsWithValue(t, killed, func() { _, _, _ = s.run(t, HarnessSwitchOptions{}) })
		s.running = false
		*s.starts = nil
		s.onKill = nil
		nativeSwitchStart = func(inst *Instance) error { *s.starts = append(*s.starts, inst.Account); return nil }
		s.inst = recordOnlyStoredRow(t, s.storage, s.inst.ID)
		return s
	}
	switchTo := func(s *dialogSwitch, account string) (*HarnessSwitchResult, error) {
		return ExecuteHarnessSwitch(s.cfg, s.inst, HarnessSwitchOptions{Target: recordOnlyTarget(account), Storage: s.storage})
	}
	afterTheStop := func(s *dialogSwitch) { s.onKill = func() error { panic(killed) } }
	beforeTheSource := func(s *dialogSwitch) {
		record := nativeSwitchStart
		nativeSwitchStart = func(inst *Instance) error {
			if inst.Account == "work" {
				panic(killed)
			}
			return record(inst)
		}
	}

	for _, account := range []string{"work", "spare"} {
		t.Run("during the watch, switched to "+account, func(t *testing.T) {
			s := interrupted(t, "watch-"+account, func(s *dialogSwitch) {
				s.pane.pid = func() (int, error) { panic(killed) }
			})
			require.Equal(t, "personal", s.inst.Account)
			_, err := switchTo(s, account)
			require.NoError(t, err)
			require.Equal(t, account, s.storedAccount(t))
		})
	}
	t.Run("after the stop, asked again for the target", func(t *testing.T) {
		s := interrupted(t, "stopped-again", afterTheStop)
		require.Equal(t, "personal", s.inst.Account, "the record was not put back yet")
		result, err := switchTo(s, "personal")
		require.Error(t, err, "nothing runs on personal, so that switch did not work")
		require.ErrorContains(t, err, `"work"`, "the error names the way back")
		require.False(t, result != nil && result.Committed)
		require.Empty(t, *s.starts)

		// A person has started the session since, and it stopped later. Its
		// record is right, and the old journal says nothing about it anymore.
		s.inst.LastStartedAt = time.Now().Add(time.Minute)
		_, err = switchTo(s, "personal")
		require.NoError(t, err)
	})
	t.Run("after the stop, switched back", func(t *testing.T) {
		s := interrupted(t, "stopped-back", afterTheStop)
		_, err := switchTo(s, "work")
		require.NoError(t, err)
		require.Equal(t, "work", s.storedAccount(t))
	})
	t.Run("after the stop, switched elsewhere", func(t *testing.T) {
		s := interrupted(t, "stopped-spare", afterTheStop)
		_, err := switchTo(s, "spare")
		require.NoError(t, err)
		require.Equal(t, "spare", s.storedAccount(t))
	})
	t.Run("before the source's start", func(t *testing.T) {
		s := interrupted(t, "source-not-started", beforeTheSource)
		require.Equal(t, "work", s.inst.Account)
		_, err := switchTo(s, "personal")
		require.NoError(t, err)
		require.Equal(t, "personal", s.storedAccount(t))
	})
}
