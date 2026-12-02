// Package zzrun runs the deliberate breaks of another PR in CI. It's temporary
// and must never be merged. Each break is one changed line, put in with go
// test's -overlay flag, so no file in the repo changes. The tests must fail.
package zzrun

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type deliberateBreak struct{ name, file, old, new string }

const pattern = "^(TestPreAcceptClaudeTrust|TestFolderTrustGrantLog|TestClaudeTrustConfigPaths|TestClaudeWindowsDir|TestReadFolderMount|TestSameMountNamespace|TestTmuxSeesSameMounts)"

var breaks = []deliberateBreak{
	{"the early return is removed", "claude_trust.go", "if len(granted) == 0 {", "if false {"},
	{"the early return is inverted", "claude_trust.go", "if len(granted) == 0 {", "if len(granted) != 0 {"},
	{"the early return skips every existing file", "claude_trust.go", "if len(granted) == 0 {", "if len(granted) == 0 || len(cfg) > 0 {"},
	{"an entry that exists counts as trusted", "claude_trust.go", "if accepted, _ := entry[\"hasTrustDialogAccepted\"].(bool); !accepted {", "if _, has := entry[\"hasTrustDialogAccepted\"]; !has {"},
	{"a flag that is not a bool counts as trusted", "claude_trust.go", "if accepted, _ := entry[\"hasTrustDialogAccepted\"].(bool); !accepted {", "if accepted, _ := entry[\"hasTrustDialogAccepted\"].(bool); !accepted && entry[\"hasTrustDialogAccepted\"] == nil {"},
	{"a missing file is not created", "claude_trust.go", "if len(granted) == 0 {", "if len(granted) == 0 || len(cfg) == 0 {"},
}

var failed = regexp.MustCompile(`--- FAIL: (\S+)`)

// Run runs every groups-th break, starting with group, after the unchanged code
// has passed. CI only prints the output of failures. So if every break was
// caught, it fails once to print its report, and the rerun passes at once.
func Run(t *testing.T, group, groups int) {
	reported := filepath.Join(os.TempDir(), fmt.Sprintf("zzbreaks-reported-%d", group))
	if _, err := os.Stat(reported); err == nil {
		t.Log("every break was caught, and the report is printed above")
		return
	}
	var report []string
	mod, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(strings.TrimSpace(string(mod)))
	if out, err := goTest(root); err != nil || !strings.Contains(out, "ok  \t") {
		t.Fatalf("CONTROL: the unchanged code fails: %v\n%s", err, tail(out))
	}
	t.Log("CONTROL: the unchanged code passes")
	for i, b := range breaks {
		if i%groups != group {
			continue
		}
		t.Run(b.name, func(t *testing.T) {
			start := time.Now()
			path := filepath.Join(root, "internal", "session", b.file)
			code, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(code), b.old); n != 1 {
				t.Fatalf("NOT APPLIED: the line is there %d times", n)
			}
			changed := filepath.Join(t.TempDir(), b.file)
			if err := os.WriteFile(changed, []byte(strings.Replace(string(code), b.old, b.new, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			overlay, err := json.Marshal(map[string]map[string]string{"Replace": {path: changed}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(changed+".json", overlay, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := goTest(root, "-overlay="+changed+".json")
			took := time.Since(start).Round(time.Second)
			names := failed.FindAllStringSubmatch(out, -1)
			switch {
			case strings.Contains(out, "[build failed]") || strings.Contains(out, "[setup failed]"):
				t.Errorf("DOESN'T BUILD (%s): %s\n%s", took, b.name, tail(out))
			case err == nil:
				t.Errorf("SURVIVED (%s): %s", took, b.name)
			case len(names) == 0:
				t.Errorf("FAILED WITHOUT A TEST (%s): %s\n%s", took, b.name, tail(out))
			default:
				line := fmt.Sprintf("CAUGHT (%s, %d failed lines): %s <- %s", took, len(names), b.name, names[len(names)-1][1])
				if strings.Contains(out, "panic: ") {
					line += " (with a panic)"
				}
				report = append(report, line)
				t.Log(line)
			}
		})
	}
	if t.Failed() {
		return // the failures above are the report
	}
	if err := os.WriteFile(reported, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Errorf("REPORT, not a failure: the unchanged code passes, and all %d breaks of group %d are caught\n%s",
		len(report), group, strings.Join(report, "\n"))
}

func goTest(root string, flags ...string) (string, error) {
	args := append([]string{"test", "-count=1", "-vet=off", "-timeout=300s", "-run", pattern}, flags...)
	cmd := exec.Command("go", append(args, "./internal/session/")...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func tail(out string) string {
	if len(out) > 1500 {
		out = out[len(out)-1500:]
	}
	return out
}
