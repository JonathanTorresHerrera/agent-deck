package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestPrebuiltFixtureAdmission(t *testing.T) {
	for _, name := range []string{"valid", "wrong digest", "non-executable", "writable binary", "public directory", "symlink binary", "symlink directory", "fifo", "empty", "oversized", "wrong job", "relative path", "missing"} {
		t.Run(name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, "agent-deck-eval-123-1-smoke.ABC123")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "agent-deck")
			content := []byte("synthetic executable; never run")
			digest := sha256.Sum256(content)
			want := hex.EncodeToString(digest[:])
			write := func(path string, content []byte, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, content, mode); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "symlink binary":
				target := filepath.Join(root, "outside")
				write(target, content, 0o500)
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := syscall.Mkfifo(path, 0o500); err != nil {
					t.Fatal(err)
				}
			case "missing":
			default:
				write(path, content, 0o500)
			}
			job := "smoke"
			switch name {
			case "wrong digest":
				want = strings.Repeat("0", 64)
			case "non-executable", "writable binary":
				mode := os.FileMode(0o400)
				if name == "writable binary" {
					mode = 0o522
				}
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
			case "public directory":
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			case "symlink directory":
				alias := filepath.Join(root, "agent-deck-eval-123-1-smoke.DEF456")
				if err := os.Symlink(dir, alias); err != nil {
					t.Fatal(err)
				}
				dir = alias
			case "empty", "oversized":
				size := int64(0)
				if name == "oversized" {
					size = 256*1024*1024 + 1
				}
				if err := os.Chmod(path, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(path, size); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0o500); err != nil {
					t.Fatal(err)
				}
			case "wrong job":
				job = "another-job"
			case "relative path":
				dir = filepath.Base(dir)
			}
			got, err := admitPrebuiltFixture(dir, want, root, "123", "1", job)
			if name == "valid" {
				if err != nil || got != path {
					t.Fatalf("valid fixture refused: %q %v", got, err)
				}
			} else if err == nil || got != "" {
				t.Fatalf("invalid supplied fixture admitted: %q %v", got, err)
			}
		})
	}
}

func TestInvalidPrebuiltStaysConfiguredWithoutFallback(t *testing.T) {
	t.Setenv("AGENTDECK_EVAL_FIXTURE_DIR", "")
	t.Setenv("AGENTDECK_EVAL_FIXTURE_SHA256", "")
	path, configured, err := prebuiltAgentDeck()
	if path != "" || !configured || err == nil {
		t.Fatalf("invalid supplied fixture must fail, not select a private rebuild: %q %v %v", path, configured, err)
	}
}

func TestEvalWorkflowPreparesOutsideTestsAndOwnsCleanup(t *testing.T) {
	workflow, err := os.ReadFile("../../../.github/workflows/eval-smoke.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, suite, ok := strings.Cut(string(workflow), "      - name: Run eval_smoke suite\n")
	if !ok {
		t.Fatal("missing existing Eval step")
	}
	_, body, ok := strings.Cut(suite, "        run: |\n")
	if !ok {
		t.Fatal("missing Eval step script")
	}
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "          ") {
			break
		}
		lines = append(lines, strings.TrimPrefix(line, "          "))
	}
	for _, tc := range []struct {
		name, buildExit, testExit string
	}{
		{"success", "0", "0"},
		{"test failure", "0", "7"},
		{"preparation failure", "9", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fakeGo := filepath.Join(root, "go")
			// The stub never builds or executes a CLI. It observes the actual
			// workflow order and the fixture passed to both timed commands.
			stub := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_CALLS"
case "$1" in
build) printf 'synthetic fixture\n' > "$3"; exit "$FIXTURE_BUILD_EXIT" ;;
test)
  test -x "$AGENTDECK_EVAL_FIXTURE_DIR/agent-deck"
  actual=$(sha256sum "$AGENTDECK_EVAL_FIXTURE_DIR/agent-deck")
  test "${actual%% *}" = "$AGENTDECK_EVAL_FIXTURE_SHA256"
  exit "$FIXTURE_TEST_EXIT" ;;
*) exit 99 ;;
esac
`
			if err := os.WriteFile(fakeGo, []byte(stub), 0o700); err != nil {
				t.Fatal(err)
			}
			// Ordinary harness tests also run on macOS. These transports
			// verify the Ubuntu argv without requiring GNU timeout/sha256sum.
			// Real digest validation is covered by TestPrebuiltFixtureAdmission.
			digest := sha256.Sum256([]byte("synthetic fixture\n"))
			shims := map[string]string{
				"timeout": `#!/bin/sh
set -eu
test "$#" -eq 8
test "$1" = --signal=KILL
test "$2" = 180s
test "$3" = bash
test "$4" = -e
test "$5" = -o
test "$6" = pipefail
test "$7" = -c
printf 'timeout --signal=KILL 180s\n' >> "$FIXTURE_UTIL_CALLS"
shift 2
exec "$@"
`,
				"sha256sum": `#!/bin/sh
set -eu
test "$#" -eq 1
test "$1" = "$AGENTDECK_EVAL_FIXTURE_DIR/agent-deck"
test "$(cat "$1")" = 'synthetic fixture'
printf 'sha256sum\n' >> "$FIXTURE_UTIL_CALLS"
printf '%s  %s\n' '` + hex.EncodeToString(digest[:]) + `' "$1"
`,
			}
			for name, script := range shims {
				if err := os.WriteFile(filepath.Join(root, name), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			calls := filepath.Join(root, "calls")
			utilCalls := filepath.Join(root, "utility-calls")
			cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", strings.Join(lines, "\n"))
			cmd.Env = append(os.Environ(), "PATH="+root+":"+os.Getenv("PATH"), "RUNNER_TEMP="+root,
				"GITHUB_RUN_ID=123", "GITHUB_RUN_ATTEMPT=1", "GITHUB_JOB=smoke", "GITHUB_SHA="+strings.Repeat("a", 40),
				"FIXTURE_CALLS="+calls, "FIXTURE_UTIL_CALLS="+utilCalls,
				"FIXTURE_BUILD_EXIT="+tc.buildExit, "FIXTURE_TEST_EXIT="+tc.testExit)
			output, err := cmd.CombinedOutput()
			wantExit := tc.testExit
			if tc.buildExit != "0" {
				wantExit = tc.buildExit
			}
			if (err == nil) != (wantExit == "0") || cmd.ProcessState == nil ||
				strconv.Itoa(cmd.ProcessState.ExitCode()) != wantExit {
				t.Fatalf("workflow failure was lost: %v", err)
			}
			recorded, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			commands := strings.Split(strings.TrimSpace(string(recorded)), "\n")
			if !strings.HasPrefix(commands[0], "build -o ") {
				t.Fatalf("preparation/test boundary changed: %q", commands)
			}
			if tc.buildExit != "0" {
				if len(commands) != 1 || !strings.Contains(string(output), `"outcome":"failed"`) {
					t.Fatalf("continued after preparation failure or lost failure receipt: %q", commands)
				}
			} else if len(commands) < 2 || commands[1] != "test -v -tags eval_smoke -race -count=1 -timeout 3m ./tests/eval/..." {
				t.Fatalf("first timed selection changed: %q", commands)
			}
			if wantExit == "0" && (len(commands) != 3 || commands[2] != "test -v -tags eval_smoke -race -count=1 -timeout 3m -run ^TestEval_ ./internal/ui/...") {
				t.Fatalf("second timed selection changed: %q", commands)
			}
			if tc.buildExit == "0" && tc.testExit != "0" && len(commands) != 2 {
				t.Fatalf("continued after test failure: %q", commands)
			}
			utilities, err := os.ReadFile(utilCalls)
			wantUtilities := "timeout --signal=KILL 180s\n"
			if tc.buildExit == "0" {
				wantUtilities += strings.Repeat("sha256sum\n", len(commands))
			}
			if err != nil || string(utilities) != wantUtilities {
				t.Fatalf("preparation utility contract changed: %q, %v", utilities, err)
			}
			left, err := filepath.Glob(filepath.Join(root, "agent-deck-eval-*"))
			if err != nil || len(left) != 0 || !strings.Contains(string(output), "eval_shared_fixture_preparation_v1") {
				t.Fatalf("shared cleanup or receipt missing: leftovers=%v err=%v", left, err)
			}
		})
	}
}
