//go:build eval_smoke

package feedback_test

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// Admit CI's externally prepared CLI before m.Run. Direct invocations may
// build a package-private fallback; cleanup releases only that owned directory.
func TestMain(m *testing.M) {
	os.Exit(harness.RunPreparedTests(m.Run))
}
