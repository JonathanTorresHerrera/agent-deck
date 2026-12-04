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

	// A real process may supply a Codex argv[0] without executing Codex. Read
	// this owned child's actual /proc bytes, then require the kernel-image
	// check to reject the misleading argv. No Codex runtime is launched here.
	codex := exec.Command("sleep", "30")
	codex.Args[0] = "codex"
	if err := codex.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = codex.Process.Kill(); _, _ = codex.Process.Wait() }()
	// Start is not the exact procfs witness required below. Wait only for an
	// empty command record; a read error or nonempty wrong argv fails at once.
	// No classifier call is retried, and no assertion is relaxed.
	waitForOwnedArgv := func(pid int, expected []byte) {
		t.Helper()
		cmdline := "/proc/" + strconv.Itoa(pid) + "/cmdline"
		readyBy := time.Now().Add(time.Second)
		emptyReads := 0
		for {
			raw, err := os.ReadFile(cmdline)
			observedAt := time.Now() // The deadline does not interrupt a kernel read.
			if err == nil && bytes.Equal(raw, expected) && observedAt.Before(readyBy) {
				if emptyReads != 0 {
					t.Logf("controlled argv readiness: empty observations=%d", emptyReads)
				}
				return
			}
			if err != nil || len(raw) != 0 || !observedAt.Before(readyBy) {
				// Return finite diagnostic shape only, never arbitrary process argv.
				t.Fatalf("controlled executable argv missing from owned child /proc record: readError=%t bytes=%d emptyObservations=%d", err != nil, len(raw), emptyReads)
			}
			emptyReads++
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitForOwnedArgv(codex.Process.Pid, []byte("codex\x0030\x00"))
	if ok, err := isLikelyCodexProcessPID(codex.Process.Pid); err == nil || ok {
		t.Fatalf("spoofed Codex argv must not establish executable identity: ok=%v err=%v", ok, err)
	}
	// Positive classifier control uses explicit, matching kernel-image evidence.
	// CLI acceptance separately starts the compiled native Codex fixture.
	if ok, shared, err := codexProcessProcKind([]byte("codex\x00resume\x00"), func() (string, error) {
		return "/synthetic/bin/codex", nil
	}); err != nil || !ok || shared {
		t.Fatalf("confirmed native image: ok=%v shared=%v err=%v", ok, shared, err)
	}
	plain := exec.Command("sleep", "30")
	if err := plain.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plain.Process.Kill(); _, _ = plain.Process.Wait() }()
	waitForOwnedArgv(plain.Process.Pid, []byte("sleep\x0030\x00"))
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
