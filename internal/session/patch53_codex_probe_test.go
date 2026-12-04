package session

import (
	"bytes"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

// Patch 53: the Codex process probe reads /proc/<pid>/cmdline instead of
// forking `ps -p` per process. Executable identity, not argument text,
// determines whether that process can contribute Codex ownership.
func TestPatch53_CodexPIDCheckFromProc(t *testing.T) {
	if !procFSAvailable() {
		t.Skip("no /proc")
	}
	cmd := exec.Command("sh", "-c", "sleep 30 # fake-CODEX-worker")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	time.Sleep(50 * time.Millisecond)

	// The original fixture only mentions Codex in a shell comment. It must
	// not authorize ownership for the shell or its sleep child.
	if ok, err := isLikelyCodexProcessPID(cmd.Process.Pid); err != nil || ok {
		t.Fatalf("Codex argument text must not qualify the shell: ok=%v err=%v", ok, err)
	}

	// Supply an actual executable-position argv identity without launching
	// Codex. Read the owned child's real /proc bytes before the real probe so
	// the positive cannot pass through a manufactured argv or mocked result.
	codex := exec.Command("sleep", "30")
	codex.Args[0] = "codex"
	if err := codex.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = codex.Process.Kill(); _, _ = codex.Process.Wait() }()
	// Start is not the exact procfs witness required below. Bound readiness
	// for an empty command record only; a read
	// error or any nonempty wrong argv is an immediate failure. The actual
	// classifier and its exact executable-identity assertion remain unchanged.
	cmdline := "/proc/" + strconv.Itoa(codex.Process.Pid) + "/cmdline"
	readyBy := time.Now().Add(time.Second)
	emptyReads := 0
	for {
		raw, err := os.ReadFile(cmdline)
		observedAt := time.Now() // The checked deadline does not interrupt a kernel read.
		if err == nil && bytes.Equal(raw, []byte("codex\x0030\x00")) && observedAt.Before(readyBy) {
			if emptyReads != 0 {
				t.Logf("controlled argv readiness: empty observations=%d", emptyReads)
			}
			break
		}
		if err != nil || len(raw) != 0 || !observedAt.Before(readyBy) {
			// Return finite diagnostic shape only, never arbitrary process argv.
			t.Fatalf("controlled executable argv missing from owned child /proc record: readError=%t bytes=%d emptyObservations=%d", err != nil, len(raw), emptyReads)
		}
		emptyReads++
		time.Sleep(10 * time.Millisecond)
	}
	if ok, err := isLikelyCodexProcessPID(codex.Process.Pid); err != nil || !ok {
		t.Fatalf("executable-position Codex child: ok=%v err=%v", ok, err)
	}
	plain := exec.Command("sleep", "30")
	if err := plain.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plain.Process.Kill(); _, _ = plain.Process.Wait() }()
	if ok, err := isLikelyCodexProcessPID(plain.Process.Pid); err != nil || ok {
		t.Fatalf("plain sleep must not look like codex: ok=%v err=%v", ok, err)
	}

	// A process that is gone is an error, as `ps -p` reported it.
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := isLikelyCodexProcessPID(gone.Process.Pid); err == nil {
		t.Fatal("exited pid must report an error")
	}
}
