package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPreparedTestsOrdersPreparationAndPreservesFailureCleanup(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prepareErr error
		testExit   int
		wantExit   int
		wantCalls  []string
	}{
		{"success", nil, 0, 0, []string{"prepare", "run", "cleanup"}},
		{"test failure", nil, 7, 7, []string{"prepare", "run", "cleanup"}},
		{"preparation failure", errors.New("synthetic build error"), 0, 1, []string{"prepare", "cleanup"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var diagnostic bytes.Buffer
			exit := runPreparedTests(func() (string, error) {
				calls = append(calls, "prepare")
				return "", tc.prepareErr
			}, func() int {
				// The build receipt must exist before the timed cases start.
				if !strings.Contains(diagnostic.String(), "eval_fixture_preparation_v1") {
					t.Error("missing preparation receipt before tests")
				}
				calls = append(calls, "run")
				return tc.testExit
			}, func() { calls = append(calls, "cleanup") }, &diagnostic)
			if exit != tc.wantExit || !reflect.DeepEqual(calls, tc.wantCalls) {
				t.Fatalf("exit=%d calls=%v; want exit=%d calls=%v", exit, calls, tc.wantExit, tc.wantCalls)
			}
			if tc.prepareErr != nil && !strings.Contains(diagnostic.String(), tc.prepareErr.Error()) {
				t.Error("preparation failure lost its existing error diagnostic")
			}
			if (tc.prepareErr == nil) != strings.Contains(diagnostic.String(), "eval_fixture_tests") {
				t.Error("test timing must describe only a test phase that ran")
			}
		})
	}
}

func TestPreparationDigestIsBoundedObservationWithoutPathDisclosure(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "synthetic-private-fixture")
	content := []byte("synthetic fixture bytes")
	if err := os.WriteFile(binary, content, 0600); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(content)
	var diagnostic bytes.Buffer
	exit := runPreparedTests(func() (string, error) { return binary, nil }, func() int { return 0 }, func() {}, &diagnostic)
	raw := diagnostic.String()
	var receipt preparationReceipt
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&receipt); err != nil {
		t.Fatal(err)
	}
	if exit != 0 || receipt.Outcome != "prepared" || receipt.BinarySHA256 != hex.EncodeToString(want[:]) {
		t.Fatalf("bad observation: exit=%d receipt=%+v", exit, receipt)
	}
	if strings.Contains(raw, binary) {
		t.Error("diagnostic leaked fixture path")
	}
	// An unavailable digest is explicitly not a new executable acceptance gate.
	if got := fixtureBinaryDigest(filepath.Join(t.TempDir(), "absent")); got != "" {
		t.Fatalf("missing binary digest=%q", got)
	}
}

func TestFixtureBuildRequiresSuccessfulProcessExit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command *exec.Cmd
		timeout time.Duration
		wantErr bool
	}{
		{"success", exec.Command("sh", "-c", "exit 0"), time.Second, false},
		{"nonzero", exec.Command("sh", "-c", "exit 9"), time.Second, true},
		{"start failure", exec.Command(filepath.Join(t.TempDir(), "absent")), time.Second, true},
		{"deadline", exec.Command("sh", "-c", "exec sleep 30"), 100 * time.Millisecond, true},
		{"exited parent with inherited pipe", exec.Command("sh", "-c", "sleep 30 & exit 0"), time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := time.Now()
			err := runFixtureBuild(tc.command, tc.timeout)
			if (err != nil) != tc.wantErr {
				t.Fatalf("want error=%v, got %v", tc.wantErr, err)
			}
			if tc.name == "nonzero" && !strings.Contains(err.Error(), "exit status 9") {
				t.Fatalf("nonzero exit lost its diagnostic: %v", err)
			}
			if tc.name == "exited parent with inherited pipe" && (tc.command.ProcessState == nil || !tc.command.ProcessState.Success() || !strings.Contains(err.Error(), "timed out")) {
				t.Fatalf("successful parent must not hide an inherited-pipe timeout: %v", err)
			}
			if elapsed := time.Since(started); elapsed > 3*time.Second {
				t.Fatalf("bounded command took %v", elapsed)
			}
		})
	}
}
