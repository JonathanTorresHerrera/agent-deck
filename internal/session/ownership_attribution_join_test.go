package session

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

// The ownership attribution pass a spawn starts goes on after Start returns,
// for up to the fast-death window, and on every tick it locks the session's
// receipt, which re-creates the receipt's directory under HOME. A test that
// starts a real session with HOME in a TempDir must wait for the pass before
// that TempDir is removed, so waitForFastDeathWatchers waits for it as it
// waits for the fast-death watcher.
//
// The prober holds the pass at its next tick until the test lets it go. The
// session is a plain shell, which starts no fast-death watcher, so the pass
// is all there is to wait for. The signaler delivers nothing.
func TestOwnershipAttribution_WaitForFastDeathWatchersJoinsThePass(t *testing.T) {
	skipIfNoTmuxBinary(t)
	isolateUserHomeForShellRestart(t)
	held := newHeldNameProber(ownershipProber)
	t.Cleanup(swapOwnershipProbe(t, held, &countingSignaler{}))

	title := uniqueShellTestTitle("AttributionJoin")
	inst := NewInstance(title, t.TempDir())
	inst.Command = ""
	if err := inst.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	// On every exit, a skip or a failure too: let a held tick go, stop the
	// session, then wait for the pass, so no tick re-creates the receipt's
	// directory after HOME is removed.
	t.Cleanup(func() {
		held.release()
		cleanupShellSessions(title)
		inst.waitForFastDeathWatchers()
	})

	held.armed.Store(true)
	select {
	case <-held.hit:
	case <-time.After(5 * time.Second):
		t.Skip("no attribution pass reached the prober: nothing was claimed on this platform")
	}

	done := make(chan struct{})
	go func() {
		inst.waitForFastDeathWatchers()
		close(done)
	}()
	select {
	case <-done:
		t.Error("waitForFastDeathWatchers returned while the session's ownership attribution pass was still running")
	case <-time.After(300 * time.Millisecond):
	}
	held.release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("waitForFastDeathWatchers did not return after the attribution pass ended")
	}
}

// heldNameProber is the prober it wraps until it is armed. From then on Name,
// the first call of each attribution tick, waits until release and then
// returns a provider no receipt names, which ends the pass.
type heldNameProber struct {
	procowner.Prober
	armed    atomic.Bool
	hit      chan struct{} // closed by the first armed call
	hitOnce  sync.Once
	released chan struct{}
	relOnce  sync.Once
}

func newHeldNameProber(p procowner.Prober) *heldNameProber {
	return &heldNameProber{Prober: p, hit: make(chan struct{}), released: make(chan struct{})}
}

func (h *heldNameProber) Name() string {
	if !h.armed.Load() {
		return h.Prober.Name()
	}
	h.hitOnce.Do(func() { close(h.hit) })
	<-h.released
	return "held-prober-released"
}

func (h *heldNameProber) release() { h.relOnce.Do(func() { close(h.released) }) }
