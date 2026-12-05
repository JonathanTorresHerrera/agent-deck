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
	testEvalWorkflowFixture(t, "eval-smoke.yml", "Run eval_smoke suite", "smoke",
		"test -v -tags eval_smoke -race -count=1 -timeout 3m ./tests/eval/...",
		"test -v -tags eval_smoke -race -count=1 -timeout 3m -run ^TestEval_ ./internal/ui/...")
}

func TestReleaseEvalWorkflowPreparesOutsideTestsAndOwnsCleanup(t *testing.T) {
	testEvalWorkflowFixture(t, "release.yml", "Run eval harness (full tier)", "release",
		"test -v -tags eval_smoke eval_full -race -count=1 -timeout 6m ./tests/eval/...",
		"test -v -tags eval_smoke eval_full -race -count=1 -timeout 6m -run ^TestEval_ ./internal/ui/...")
}

// Exercise only the extracted preparation/test script with synthetic transports,
// never the privileged release workflow. This process fixture runs in CI/containers.
func testEvalWorkflowFixture(t *testing.T, workflowName, stepName, job, firstTest, secondTest string) {
	t.Helper()
	workflow, err := os.ReadFile("../../../.github/workflows/" + workflowName)
	if err != nil {
		t.Fatal(err)
	}
	_, suite, ok := strings.Cut(string(workflow), "      - name: "+stepName+"\n")
	if !ok {
		t.Fatal("missing existing Eval step")
	}
	stepHeader, body, ok := strings.Cut(suite, "        run: |\n")
	if !ok {
		t.Fatal("missing Eval step script")
	}
	if !strings.Contains(stepHeader, "          GOTOOLCHAIN: go1.26.10\n") {
		t.Fatal("Eval toolchain changed")
	}
	if job == "release" {
		jobHeader, _, found := strings.Cut(string(workflow), "    steps:\n")
		if !found || !strings.Contains(jobHeader, "  release:\n    runs-on: ubuntu-latest\n    timeout-minutes: 90\n") ||
			!strings.Contains(stepHeader, "        timeout-minutes: 10\n") {
			t.Fatal("release job or Eval step budget changed")
		}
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
	type outcome struct {
		name, buildExit, testExit, sourceExit, sourceCommit, preparationExit string
	}
	checkout := strings.Repeat("b", 40)
	cases := []outcome{
		{"success", "0", "0", "0", checkout, "0"},
		{"test failure", "0", "7", "0", checkout, "0"},
		{"preparation failure", "9", "0", "0", checkout, "9"},
	}
	if job == "release" {
		cases = append(cases,
			outcome{"checkout read failure", "0", "0", "9", checkout, "9"},
			outcome{"short checkout SHA", "0", "0", "0", strings.Repeat("b", 39), "1"},
			outcome{"nonhex checkout SHA", "0", "0", "0", strings.Repeat("g", 40), "1"})
	}
	for _, tc := range cases {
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
				"git": `#!/bin/sh
set -eu
test "$#" -eq 2
test "$1" = rev-parse
test "$2" = HEAD
printf 'git rev-parse HEAD\n' >> "$FIXTURE_UTIL_CALLS"
printf '%s\n' "$FIXTURE_SOURCE_COMMIT"
exit "$FIXTURE_SOURCE_EXIT"
`,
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
			if err := os.WriteFile(calls, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			utilCalls := filepath.Join(root, "utility-calls")
			cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", strings.Join(lines, "\n"))
			cmd.Env = append(os.Environ(), "PATH="+root+":"+os.Getenv("PATH"), "RUNNER_TEMP="+root,
				"GITHUB_RUN_ID=123", "GITHUB_RUN_ATTEMPT=1", "GITHUB_JOB="+job, "GITHUB_SHA="+strings.Repeat("a", 40),
				"AGENTDECK_EVAL_FIXTURE_DIR="+filepath.Join(root, "unprepared"), "AGENTDECK_EVAL_FIXTURE_SHA256=",
				"FIXTURE_CALLS="+calls, "FIXTURE_UTIL_CALLS="+utilCalls,
				"FIXTURE_BUILD_EXIT="+tc.buildExit, "FIXTURE_TEST_EXIT="+tc.testExit,
				"FIXTURE_SOURCE_EXIT="+tc.sourceExit, "FIXTURE_SOURCE_COMMIT="+tc.sourceCommit)
			output, err := cmd.CombinedOutput()
			wantExit := tc.testExit
			if tc.preparationExit != "0" {
				wantExit = tc.preparationExit
			}
			if (err == nil) != (wantExit == "0") || cmd.ProcessState == nil ||
				strconv.Itoa(cmd.ProcessState.ExitCode()) != wantExit {
				t.Fatalf("workflow failure was lost: %v", err)
			}
			recorded, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			var commands []string
			if text := strings.TrimSpace(string(recorded)); text != "" {
				commands = strings.Split(text, "\n")
			}
			checkoutFailed := job == "release" && (tc.sourceExit != "0" || tc.sourceCommit != checkout)
			if checkoutFailed {
				if len(commands) != 0 {
					t.Fatalf("continued after checkout provenance refusal: %q", commands)
				}
			} else if len(commands) == 0 || !strings.HasPrefix(commands[0], "build -o ") {
				t.Fatalf("preparation/test boundary changed: %q", commands)
			}
			if tc.preparationExit != "0" {
				wantCommands := 1
				if checkoutFailed {
					wantCommands = 0
				}
				if len(commands) != wantCommands || !strings.Contains(string(output), `"outcome":"failed"`) ||
					strings.Contains(string(output), `"outcome":"prepared"`) {
					t.Fatalf("continued after preparation failure or lost failure receipt: %q", commands)
				}
			} else if len(commands) < 2 || commands[1] != firstTest {
				t.Fatalf("first timed selection changed: %q", commands)
			}
			if wantExit == "0" && (len(commands) != 3 || commands[2] != secondTest) {
				t.Fatalf("second timed selection changed: %q", commands)
			}
			if tc.preparationExit == "0" && tc.testExit != "0" && len(commands) != 2 {
				t.Fatalf("continued after test failure: %q", commands)
			}
			utilities, err := os.ReadFile(utilCalls)
			wantUtilities := "timeout --signal=KILL 180s\n"
			if job == "release" {
				wantUtilities += "git rev-parse HEAD\n"
			}
			if tc.preparationExit == "0" {
				wantUtilities += strings.Repeat("sha256sum\n", len(commands))
				wantSource := strings.Repeat("a", 40)
				if job == "release" {
					wantSource = checkout
				}
				if !strings.Contains(string(output), `"sourceCommit":"`+wantSource+`"`) {
					t.Fatal("preparation receipt lost the exact source checkout")
				}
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
