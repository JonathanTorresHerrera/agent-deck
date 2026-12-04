package session

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The probe looks for Claude on a goroutine of its own, one look per pane at a
// time, and gives a look up at the probe's wait, raised to a short floor, as
// unknown. These tests hold a look open through the environ seam, as a read of
// a process stuck in the kernel would; they start no process.

// stuckEnviron makes every read of a process's config variables wait until the
// test ends, and counts the reads that started. Its cleanup lets them all
// return, and waits for them, before the seams are restored.
func stuckEnviron(t *testing.T) *atomic.Int32 {
	t.Helper()
	var entered, left atomic.Int32
	release := make(chan struct{})
	read := processAccountEnviron
	processAccountEnviron = func(pid int) (processClaudeEnv, error) {
		entered.Add(1)
		defer left.Add(1)
		<-release
		return read(pid)
	}
	t.Cleanup(func() {
		close(release)
		for end := time.Now().Add(5 * time.Second); left.Load() != entered.Load(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Errorf("%d environ read(s) still out after they were let go", entered.Load()-left.Load())
				return
			}
		}
	})
	return &entered
}

// probeObserver runs probes on goroutines of their own, as the TUI does. Its
// cleanup waits for every probe to return, so none still reads the test's
// config or HOME once they are restored. Register it before stuckEnviron:
// cleanups run last first.
type probeObserver struct{ wg sync.WaitGroup }

func newProbeObserver(t *testing.T) *probeObserver {
	t.Helper()
	o := &probeObserver{}
	t.Cleanup(func() {
		returned := make(chan struct{})
		go func() { o.wg.Wait(); close(returned) }()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Error("a probe still runs after its reads were let go")
		}
	})
	return o
}

func (o *probeObserver) observe(p ProcessAccountProbe, wait time.Duration) <-chan ProcessAccountVerdict {
	out := make(chan ProcessAccountVerdict, 1)
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		out <- p.Observe(wait)
	}()
	return out
}

// stuckPaneFixture is a session whose pane runs Claude, and whose Claude's
// environment cannot be read until the test ends.
func stuckPaneFixture(t *testing.T) (ProcessAccountProbe, *probeObserver, *atomic.Int32) {
	t.Helper()
	home, work, _ := probeAccountsFixture(t, "")
	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
		101: {argv: []string{"claude"}, env: envWith(work)},
	}})
	o := newProbeObserver(t)
	entered := stuckEnviron(t)
	return PrepareProcessAccountProbe(probeInstance(home, "work")), o, entered
}

// A look that never returns is given up at the probe's wait, here none, raised
// to the 2s floor: the probe answers unknown instead of waiting with it.
func TestProbeProcessAccount_StuckLookGivesUpAtItsBound(t *testing.T) {
	p, o, _ := stuckPaneFixture(t)
	start := time.Now()
	select {
	case v := <-o.observe(p, 0):
		if el := time.Since(start); el > 3*time.Second {
			t.Fatalf("gave up after %s; want within the 2s look floor", el)
		}
		if v.Known || v.Reason != ProcessAccountNoPane {
			t.Fatalf("verdict = %+v; want unknown (%s)", v, ProcessAccountNoPane)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("the probe still waits on a look that never returns; it must give up at its bound")
	}
}

// One look per pane at a time: while a look at a pane is still out, a probe of
// that pane starts no other and answers at once. A pane that is stuck for good
// then holds one goroutine, however often it is probed.
func TestProbeProcessAccount_StuckLookIsNotRepeated(t *testing.T) {
	p, o, entered := stuckPaneFixture(t)
	first := o.observe(p, 0)
	for end := time.Now().Add(5 * time.Second); entered.Load() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the first probe never read the pane's Claude process")
		}
	}
	// The first probe gives its look up (StuckLookGivesUpAtItsBound); the look
	// itself is still out when the pane is probed again.
	select {
	case <-first:
	case <-time.After(4 * time.Second):
	}
	start := time.Now()
	var v ProcessAccountVerdict
	select {
	case v = <-o.observe(p, 0):
		if el := time.Since(start); el > time.Second {
			t.Errorf("the second probe took %s; with the pane's last look still out it answers at once", el)
		}
	case <-time.After(3 * time.Second):
		t.Error("the second probe still waits on the pane whose last look is still out")
	}
	if n := entered.Load(); n != 1 {
		t.Fatalf("%d looks read the pane's stuck process; want one look per pane at a time", n)
	}
	if v.Known || v.Reason != ProcessAccountNoPane {
		t.Fatalf("second verdict = %+v; want unknown (%s)", v, ProcessAccountNoPane)
	}
}
