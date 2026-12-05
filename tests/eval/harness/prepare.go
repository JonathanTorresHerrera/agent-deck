package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"time"
)

const fixturePreparationTimeout = 3 * time.Minute

// RunPreparedTests admits CI's externally prepared CLI before m.Run. With no
// supplied fixture, the private build fallback still consumes cmd/go's outer
// watchdog; TestMain alone cannot give it an independent preparation budget.
func RunPreparedTests(run func() int) int {
	return runPreparedTests(buildAgentDeck, run, RemoveBuildArtifacts, os.Stderr)
}

type preparationReceipt struct {
	Event        string `json:"event"`
	Outcome      string `json:"outcome"`
	ElapsedMS    int64  `json:"elapsedMs"`
	LimitMS      int64  `json:"limitMs"`
	BinarySHA256 string `json:"binarySha256,omitempty"`
	GoVersion    string `json:"testGoVersion"`
}

func runPreparedTests(prepare func() (string, error), run func() int, cleanup func(), diagnostic io.Writer) int {
	defer cleanup()
	started := time.Now()
	binary, err := prepare()
	receipt := preparationReceipt{
		Event: "eval_fixture_preparation_v1", Outcome: "prepared",
		ElapsedMS: time.Since(started).Milliseconds(), LimitMS: fixturePreparationTimeout.Milliseconds(),
		GoVersion: runtime.Version(),
	}
	if err != nil {
		receipt.Outcome = "failed"
	} else {
		// Observation only: CI's existing exact checkout supplies source
		// provenance. Missing digest evidence must not change test acceptance.
		receipt.BinarySHA256 = fixtureBinaryDigest(binary)
	}
	// Emit before m.Run so a later package timeout cannot erase build timing.
	// This closed receipt contains no paths, argv, environment or error text.
	_ = json.NewEncoder(diagnostic).Encode(receipt)
	if err != nil {
		fmt.Fprintf(diagnostic, "eval fixture preparation failed: %v\n", err)
		return 1
	}
	testsStarted := time.Now()
	code := run()
	fmt.Fprintf(diagnostic, "eval_fixture_tests elapsed_ms=%d exit_code=%d\n", time.Since(testsStarted).Milliseconds(), code)
	return code
}

// Reuse the harness's existing process-group cancellation and reaping. A nil
// ProcessState (start failure), signal/timeout, or nonzero exit is still failure.
func runFixtureBuild(cmd *exec.Cmd, timeout time.Duration) error {
	output, timedOut := RunBounded(cmd, timeout)
	if timedOut {
		return fmt.Errorf("go build timed out: %s", output)
	}
	if cmd.ProcessState == nil {
		return fmt.Errorf("go build could not start: %s", output)
	}
	if !cmd.ProcessState.Success() {
		return fmt.Errorf("go build: %s\n%s", cmd.ProcessState, output)
	}
	return nil
}

func fixtureBinaryDigest(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() <= 0 || stat.Size() > 256*1024*1024 {
		return ""
	}
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(file, stat.Size()+1))
	if err != nil || n != stat.Size() {
		return ""
	}
	return hex.EncodeToString(digest.Sum(nil))
}
