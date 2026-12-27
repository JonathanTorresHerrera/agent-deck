package session

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTargetStoppedAtAccountDialog(t *testing.T) {
	dialog, box, blank := accountDialogScreen(t), claudeSwitchFrame(""), "Resuming the conversation\n"
	repeat := func(frame string, n int) []string {
		return strings.Split(strings.Repeat(frame+"\x00", n-1)+frame, "\x00")
	}
	for name, tc := range map[string]struct {
		pane    scriptedSwitchPane
		want    bool
		seconds float64 // how long it looked
	}{
		"dialog":                         {scriptedSwitchPane{frames: []string{dialog}}, true, 0.25},
		"dialog after a while":           {scriptedSwitchPane{frames: append(repeat(blank, 20), dialog)}, true, 5.25},
		"input box, then the dialog":     {scriptedSwitchPane{frames: []string{box, box, dialog}}, true, 0.75},
		"dialog for one look only":       {scriptedSwitchPane{frames: []string{dialog, box}}, false, 1.5},
		"dialog, repainted, dialog":      {scriptedSwitchPane{frames: []string{dialog, blank, dialog}}, true, 0.75},
		"input box":                      {scriptedSwitchPane{frames: []string{box}}, false, 1.25},
		"input box that goes away":       {scriptedSwitchPane{frames: append(repeat(box, 5), blank)}, false, 15},
		"neither":                        {scriptedSwitchPane{frames: []string{blank}}, false, 15},
		"dialog on the last look":        {scriptedSwitchPane{frames: append(repeat(blank, 60), dialog)}, true, 15.25},
		"dialog quoted above the box":    {scriptedSwitchPane{frames: []string{"● Claude shows this:\n" + dialog + strings.Repeat("  more of the reply\n", 10) + box}}, false, 1.25},
		"pane is gone":                   {scriptedSwitchPane{captureErr: errors.New("no pane"), gone: true}, false, 0},
		"unreadable, and there":          {scriptedSwitchPane{captureErr: errors.New("busy")}, false, 15},
		"unreadable, and nobody can say": {scriptedSwitchPane{captureErr: errors.New("busy"), gone: true, probeErr: errors.New("busy")}, false, 15},
	} {
		t.Run(name, func(t *testing.T) {
			fastSwitchClock(t)
			started, pane := switchExitNow(), tc.pane
			require.Equal(t, tc.want, targetStoppedAtAccountDialog(&pane))
			require.InDelta(t, tc.seconds, switchExitNow().Sub(started).Seconds(), 0.001)
			require.Empty(t, pane.keys)
			require.Empty(t, pane.typed)
			require.Zero(t, pane.exitKeys)
		})
	}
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
			require.Equal(t, "pending", lastSwitchReceipt(t, s.home)["outcome"])
		})
	}
}

// Every way back that can fail says where the session is now.
func TestSwitchAccountDialog_SaysWhatHappenedToTheSession(t *testing.T) {
	for name, tc := range map[string]struct {
		setUp            func(t *testing.T, s *dialogSwitch)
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
		"the stop reports an error, but the target is gone": {
			setUp: func(t *testing.T, s *dialogSwitch) {
				s.onKill = func() error { s.pane.gone = true; return errors.New("death unverified") }
			},
			rollback: SwitchRollbackSourceStarted, kills: 1, starts: []string{"personal", "work"}, stored: "work", inMemory: "work",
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
			s := newDialogSwitch(t, "way-back", accountDialogScreen(t))
			tc.setUp(t, s)
			result, progress, err := s.run(t, HarnessSwitchOptions{})
			require.ErrorIs(t, err, ErrSwitchAccountDialog)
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
				require.Equal(t, SwitchReasonAccountDialog, fields["reason_code"])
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
