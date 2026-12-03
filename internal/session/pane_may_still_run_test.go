package session

import (
	"errors"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// paneMayStillRunFrom decides from tmux's own answers, and any answer tmux
// can't give counts as running. While the session's existence is unknown the
// pane isn't asked at all: the first row is the case CodeRabbit raised, an
// inconclusive existence probe followed by a "dead" that the pane cache can
// keep about an earlier pane of the same name.
func TestPaneMayStillRunFrom_FailsClosed(t *testing.T) {
	errTmux := errors.New("tmux gave no answer")
	tests := []struct {
		name      string
		exists    bool
		existsErr error
		dead      bool
		deadErr   error
		wantAsked bool
		want      bool
	}{
		{name: "existence unknown, the pane would say exited", existsErr: errTmux, dead: true, want: true},
		{name: "existence unknown, the pane would say running", existsErr: errTmux, want: true},
		{name: "session gone", want: false},
		{name: "pane exited", exists: true, dead: true, wantAsked: true, want: false},
		{name: "pane running", exists: true, wantAsked: true, want: true},
		{name: "pane probe fails", exists: true, deadErr: errTmux, wantAsked: true, want: true},
		{name: "pane probe fails while saying exited", exists: true, dead: true, deadErr: errTmux, wantAsked: true, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			asked := false
			got := paneMayStillRunFrom(
				func() (bool, error) { return tc.exists, tc.existsErr },
				func() (bool, error) {
					asked = true
					return tc.dead, tc.deadErr
				},
			)
			assert.Equal(t, tc.want, got, "pane may still run")
			assert.Equal(t, tc.wantAsked, asked, "whether the pane was asked")
		})
	}
}

// A live pane counts as running even while the pane cache says it has exited.
// The cache is kept by session name for up to 4 s, so its "dead" can describe
// an earlier pane of a session that had the same name; restart must not take
// it as proof that nothing writes the conversation any more.
func TestPaneMayStillRunProbe_LivePaneUnderAStaleExitedCacheEntry(t *testing.T) {
	skipIfNoTmuxBinary(t)

	s := tmux.NewSession("test-pane-probe-live", "/tmp")
	s.RunCommandAsInitialProcess = true
	t.Cleanup(func() { _ = s.Kill() })
	require.NoError(t, s.Start("sleep 60"))

	dead, err := s.ProbePaneDead()
	require.NoError(t, err, "tmux must answer for the session's first pane")
	require.False(t, dead, "the pane runs sleep")

	tmux.SeedPaneInfoCacheForTest(t, map[string]tmux.PaneInfo{s.Name: {Dead: true}})
	require.True(t, s.IsPaneDead(), "precondition: the pane cache reports the live pane as exited")

	assert.True(t, paneMayStillRunProbe(s), "a live pane counts as running whatever the pane cache says")
}

// A pane that has exited counts as not running, read from tmux itself, even
// while the pane cache says it runs: the probe must still let a restart
// replace the conversation once the pane really is dead.
func TestPaneMayStillRunProbe_ExitedPaneUnderAStaleLiveCacheEntry(t *testing.T) {
	skipIfNoTmuxBinary(t)

	s := tmux.NewSession("test-pane-probe-exited", "/tmp")
	s.OptionOverrides = map[string]string{"remain-on-exit": "on"}
	s.RunCommandAsInitialProcess = true
	t.Cleanup(func() { _ = s.Kill() })
	require.NoError(t, s.Start("sleep 60"))
	require.NoError(t, s.SendCtrlC())

	require.Eventually(t, func() bool {
		dead, err := s.ProbePaneDead()
		return err == nil && dead
	}, 5*time.Second, 50*time.Millisecond, "tmux must report the interrupted pane as exited")
	exists, err := s.ProbeExists()
	require.NoError(t, err)
	require.True(t, exists, "remain-on-exit keeps the session with its exited pane")

	tmux.SeedPaneInfoCacheForTest(t, map[string]tmux.PaneInfo{s.Name: {Dead: false}})
	require.False(t, s.IsPaneDead(), "precondition: the pane cache reports the exited pane as running")

	assert.False(t, paneMayStillRunProbe(s), "an exited pane counts as not running whatever the pane cache says")
}

// A session tmux doesn't have counts as not running, and its pane isn't asked.
func TestPaneMayStillRunProbe_SessionTmuxDoesNotHave(t *testing.T) {
	skipIfNoTmuxBinary(t)

	s := tmux.NewSession("test-pane-probe-never-started", "/tmp")
	exists, err := s.ProbeExists()
	require.NoError(t, err)
	require.False(t, exists, "precondition: the session was never started")

	_, err = s.ProbePaneDead()
	require.Error(t, err, "tmux names no pane for a session it doesn't have")

	assert.False(t, paneMayStillRunProbe(s))
}
