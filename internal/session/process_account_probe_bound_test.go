package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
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
// to the 2s floor: the probe answers unknown instead of waiting with it, and
// flags that the look timed out. The pane exists, so it is not a pane whose
// process tree could not be read.
func TestProbeProcessAccount_StuckLookGivesUpAtItsBound(t *testing.T) {
	p, o, _ := stuckPaneFixture(t)
	start := time.Now()
	select {
	case v := <-o.observe(p, 0):
		if el := time.Since(start); el > 3*time.Second {
			t.Fatalf("gave up after %s; want within the 2s look floor", el)
		}
		if v.Known || v.Reason != ProcessAccountLookTimedOut || !ProcessAccountUnverified(v) {
			t.Fatalf("verdict = %+v; want unknown (%s) and flagged: the look timed out, the pane's tree was not unreadable", v, ProcessAccountLookTimedOut)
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
	if v.Known || v.Reason != ProcessAccountLookTimedOut || !ProcessAccountUnverified(v) {
		t.Fatalf("second verdict = %+v; want unknown (%s) and flagged: the pane's last look is still out", v, ProcessAccountLookTimedOut)
	}
}

// A look given up after an earlier look of the same probe returned answers with
// what that look found: here no Claude in the pane at first, then a Claude
// whose environment is not read in time.
func TestProbeProcessAccount_StuckLookKeepsWhatAnEarlierLookFound(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	installFakeProcessTable(t, &fakeProcessTable{alive: true,
		tree: func(call int) ([]int, error) {
			if call == 1 {
				return []int{100}, nil
			}
			return []int{101}, nil
		},
		procs: map[int]fakeProcess{
			100: {argv: []string{"bash"}},
			101: {argv: []string{"claude"}, env: envWith(work)},
		}})
	o := newProbeObserver(t)
	entered := stuckEnviron(t)
	p := PrepareProcessAccountProbe(probeInstance(home, "work"))
	select {
	case v := <-o.observe(p, time.Second):
		if n := entered.Load(); n != 1 {
			t.Fatalf("%d looks read the pane's Claude process; want the second look, stuck on it", n)
		}
		if v.Known || v.Reason != ProcessAccountNoClaudeProcess {
			t.Fatalf("verdict = %+v; want unknown (%s), what the look that returned found", v, ProcessAccountNoClaudeProcess)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("the probe still waits on a look that never returns; it must give up at its bound")
	}
}

// When the bound kills a look's ps or pgrep, the walk returns what it found by
// then, and that can reach the probe before the look is given up. These tests
// end a look's context before its walk runs (processAccountLookContext), so the
// walk the bound cut short always returns first.

// endLooksFrom ends the context of every look from the n-th (1-based) on before
// its walk runs, as if the look's bound had passed and killed its ps or pgrep,
// while the look itself is not given up yet.
func endLooksFrom(t *testing.T, n int) {
	t.Helper()
	prev := processAccountLookContext
	t.Cleanup(func() { processAccountLookContext = prev })
	looks := 0
	processAccountLookContext = func(by time.Time) (context.Context, context.CancelFunc) {
		if looks++; looks < n {
			return prev(by)
		}
		return context.WithDeadline(context.Background(), time.Now())
	}
}

// A walk the bound cut short, which found nothing or only the shell, is not the
// pane's process tree: the pane may hold a Claude the walk never reached. The
// look counts as given up, so the probe answers with what an earlier look found,
// else that the look timed out. A walk that finds nothing, or only the shell,
// before the bound still says so.
func TestProbeProcessAccount_AWalkCutShortAtTheBoundTimedOut(t *testing.T) {
	home, _, _ := probeAccountsFixture(t, "")
	shellThenNothing := func(call int) ([]int, error) {
		if call == 1 {
			return []int{100}, nil
		}
		return nil, nil
	}
	for _, tc := range []struct {
		name    string
		tree    func(call int) ([]int, error)
		endFrom int // the first look whose context has ended when its walk returns; 0, none
		wait    time.Duration
		want    string
	}{
		{"nothing, cut short", staticTree(), 1, 0, ProcessAccountLookTimedOut},
		{"only the shell, cut short", staticTree(100), 1, 0, ProcessAccountLookTimedOut},
		{"nothing, cut short after a look found only the shell", shellThenNothing, 2, time.Second, ProcessAccountNoClaudeProcess},
		{"nothing, before the bound", staticTree(), 0, 0, ProcessAccountNoPane},
		{"only the shell, before the bound", staticTree(100), 0, 0, ProcessAccountNoClaudeProcess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: tc.tree, procs: map[int]fakeProcess{
				100: {argv: []string{"bash"}},
			}})
			if tc.endFrom > 0 {
				endLooksFrom(t, tc.endFrom)
			}
			if v := ProbeProcessAccount(probeInstance(home, "work"), tc.wait); v.Known || v.Reason != tc.want || !ProcessAccountUnverified(v) {
				t.Fatalf("verdict = %+v; want unknown (%s) and flagged", v, tc.want)
			}
		})
	}
}

// The probe's ps and pgrep run under the look's context. These tests put
// stand-ins for them first on PATH: shell scripts that record their pid and
// hang. When the context ends, os/exec kills the stand-in that runs, and that
// process alone; the tests themselves signal nothing, and every other process
// a stand-in starts ends by itself.

// standInCommands puts shell scripts, by command name, first on PATH.
func standInCommands(t *testing.T, scripts map[string]string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("runs shell stand-ins and reads /proc")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skipf("no /bin/sh: %v", err)
	}
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// recordedRuns reads the lines stand-ins appended to file, one per run: the
// stand-in's pid, then any number it was asked about.
func recordedRuns(t *testing.T, file string) [][]int {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var runs [][]int
	for _, line := range strings.Split(string(data), "\n") {
		var run []int
		for _, field := range strings.Fields(line) {
			n, err := strconv.Atoi(field)
			if err != nil {
				t.Fatalf("%s: %q is not a number", file, field)
			}
			run = append(run, n)
		}
		if len(run) > 0 {
			runs = append(runs, run)
		}
	}
	return runs
}

// liveProcess reads /proc/<pid>/stat, sending no signal: the process's name,
// its parent's pid, and whether it still runs (it exists and is no zombie).
func liveProcess(pid int) (comm string, ppid int, running bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, false
	}
	s := string(data)
	lp, rp := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if lp < 0 || rp < lp {
		return "", 0, false
	}
	fields := strings.Fields(s[rp+1:]) // the state, then the parent's pid
	if len(fields) < 2 {
		return "", 0, false
	}
	ppid, _ = strconv.Atoi(fields[1])
	return s[lp+1 : rp], ppid, fields[0] != "Z"
}

// A ps that hangs is killed when the look's context ends, and no pgrep starts
// after it. The kill reaches the stand-in alone: the process the stand-in
// started, which holds its output open for 4s, runs on and ends by itself, and
// WaitDelay gives the output up 100ms after the kill instead of waiting for it.
func TestProbeProcessTree_KillsAHungPsAtTheDeadline(t *testing.T) {
	logs := t.TempDir()
	psRuns, holderRuns, pgrepRuns := filepath.Join(logs, "ps"), filepath.Join(logs, "holder"), filepath.Join(logs, "pgrep")
	ps := "echo $$ >>" + shellQuoteForTest(psRuns) + "\n" +
		"sleep 4 &\n" +
		"echo $! >>" + shellQuoteForTest(holderRuns) + "\n" +
		"exec sleep 30\n"
	pgrep := "echo $$ \"$2\" >>" + shellQuoteForTest(pgrepRuns) + "\nexit 1\n"
	standInCommands(t, map[string]string{"ps": ps, "pgrep": pgrep})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	_, err := processTreeWithin(ctx, []int{os.Getpid()}, nil)
	if el := time.Since(start); el > 2500*time.Millisecond {
		t.Fatalf("returned after %s; want the hung ps killed at the 1s deadline and its output given up soon after, not when the process holding it ends", el)
	}
	if err == nil {
		t.Fatal("no error, but ps was killed: the walk must say the tree is incomplete")
	}
	runs := recordedRuns(t, psRuns)
	if len(runs) != 1 {
		t.Fatalf("ps runs = %v; want one", runs)
	}
	if comm, ppid, running := liveProcess(runs[0][0]); running && ppid == os.Getpid() {
		t.Fatalf("the stand-in ps (pid %d, %s) still runs after the walk returned", runs[0][0], comm)
	}
	holders := recordedRuns(t, holderRuns)
	if len(holders) != 1 {
		t.Fatalf("the stand-in started %v holding its output; want one process", holders)
	}
	if comm, _, running := liveProcess(holders[0][0]); !running || comm != "sleep" {
		t.Fatalf("the stand-in's own child (pid %d) is gone; the kill must reach the stand-in alone", holders[0][0])
	}
	if runs := recordedRuns(t, pgrepRuns); len(runs) != 0 {
		t.Fatalf("pgrep runs = %v after the deadline; want none", runs)
	}
}

// A pgrep that hangs, after ps failed, is killed when the look's context ends,
// and no other pgrep starts: the walk returns the pids it found, those whose
// children it never asked for too, with an error.
func TestProbeProcessTree_StopsThePgrepWalkAtTheDeadline(t *testing.T) {
	pgrepRuns := filepath.Join(t.TempDir(), "pgrep")
	pane := os.Getpid()
	// Asked about the pane, the stand-in names two children, pids above the
	// highest Linux allows, so no process has them; asked about any other, it
	// hangs.
	pgrep := "echo $$ \"$2\" >>" + shellQuoteForTest(pgrepRuns) + "\n" +
		"if [ \"$2\" = " + strconv.Itoa(pane) + " ]; then echo 5000001; echo 5000002; exit 0; fi\n" +
		"exec sleep 30\n"
	standInCommands(t, map[string]string{"ps": "exit 1\n", "pgrep": pgrep})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	got, err := processTreeWithin(ctx, []int{pane}, nil)
	if el := time.Since(start); el > 2500*time.Millisecond {
		t.Fatalf("returned after %s; want the hung pgrep killed at the 1s deadline", el)
	}
	if want := []int{pane, 5000001, 5000002}; err == nil || !slices.Equal(got, want) {
		t.Fatalf("walk = %v, %v; want %v with an error", got, err, want)
	}
	runs := recordedRuns(t, pgrepRuns)
	if len(runs) != 2 || len(runs[0]) != 2 || runs[0][1] != pane || len(runs[1]) != 2 || runs[1][1] != 5000001 {
		t.Fatalf("pgrep runs (pid, parent asked about) = %v; want the pane's, then the first child's, and none after the deadline", runs)
	}
	if comm, ppid, running := liveProcess(runs[1][0]); running && ppid == pane {
		t.Fatalf("the stand-in pgrep (pid %d, %s) still runs after the walk returned", runs[1][0], comm)
	}
}
