package tmux

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parseFirstPaneDead reads the exit flag of the first pane listed and refuses
// any output without one, so a garbled answer is never read as "exited".
func TestParseFirstPaneDead(t *testing.T) {
	line := func(paneID, flag string) string { return paneID + tmuxFieldSep + flag + "\n" }
	tests := []struct {
		name    string
		out     string
		want    bool
		wantErr bool
	}{
		{name: "running", out: line("%1", "0")},
		{name: "exited", out: line("%1", "1"), want: true},
		{name: "the first pane decides: running", out: line("%1", "0") + line("%2", "1")},
		{name: "the first pane decides: exited", out: line("%3", "1") + line("%4", "0"), want: true},
		{name: "carriage return", out: "%1" + tmuxFieldSep + "1\r\n", want: true},
		{name: "no output", out: "", wantErr: true},
		{name: "no pane id", out: line("", "1"), wantErr: true},
		{name: "no separator", out: "%1\n", wantErr: true},
		{name: "empty flag", out: line("%1", ""), wantErr: true},
		{name: "unknown flag", out: line("%1", "yes"), wantErr: true},
		{name: "tmux error text", out: "can't find session: x\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseFirstPaneDead(tt.out)
			if tt.wantErr {
				require.Error(t, err)
				assert.False(t, got, "an error never comes with \"exited\"")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// ProbePaneDead names the session exactly, as ProbeExists does. A session
// whose name is only a prefix of a live session's name gets an error, not the
// live session's pane: without the exact match tmux would pick the other
// session by prefix.
func TestProbePaneDead_ExactSessionName(t *testing.T) {
	skipIfNoTmuxBinary(t)

	live := NewSession("probe-exact", "/tmp")
	live.RunCommandAsInitialProcess = true
	t.Cleanup(func() { _ = live.Kill() })
	require.NoError(t, live.Start("sleep 60"))

	dead, err := live.ProbePaneDead()
	require.NoError(t, err, "tmux must accept the exact target and answer for the first pane")
	assert.False(t, dead, "the pane runs sleep")

	prefix := NewSession("probe-exact", "/tmp")
	prefix.Name = live.Name[:len(live.Name)-1]
	prefix.SocketName = live.SocketName
	_, err = prefix.ProbePaneDead()
	assert.Error(t, err, "a name that is only a prefix of a live session's name must not answer for it")
}
