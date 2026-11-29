//go:build eval_smoke

package feedback_test

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// Prepare the exact private CLI before m.Run starts the package test alarm;
// the shared owner still releases its build directory on every return path.
func TestMain(m *testing.M) {
	os.Exit(harness.RunPreparedTests(m.Run))
}
