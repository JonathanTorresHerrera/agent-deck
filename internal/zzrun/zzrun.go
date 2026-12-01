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

const pattern = "^(TestClaudeInWorktree|TestSwitchWorktree|TestSwitchIdleFirst|TestSwitchLeftover|TestSwitchAccountRefuses|TestSwitchAccountLeaves|TestGracefulSwitch|TestSwitchTrust|TestClaudeWindowsDir|TestReadFolderMount|TestTmuxSeesSameMounts|TestSameMountNamespace)"

var breaks = []deliberateBreak{
	{"once in a worktree, always in one", "claude_worktree.go", "in = record.WorktreeSession != nil", "in = in || record.WorktreeSession != nil"},
	{"every record means a worktree", "claude_worktree.go", "in = record.WorktreeSession != nil", "in = true"},
	{"no record means a worktree", "claude_worktree.go", "in = record.WorktreeSession != nil", "in = false"},
	{"any kind of record counts", "claude_worktree.go", " && record.Type == \"worktree-state\" {", " {"},
	{"a last line without a line break is skipped", "claude_worktree.go", "if bytes.Contains(line, []byte(`\"worktree-state\"`)) {", "if err == nil && bytes.Contains(line, []byte(`\"worktree-state\"`)) {"},
	{"long lines are cut off", "claude_worktree.go", "reader.ReadBytes('\\n')", "reader.ReadSlice('\\n')"},
	{"a missing transcript is fine", "claude_worktree.go", "file, err := os.Open(transcript)\n\tif err != nil {\n\t\treturn false, err", "file, err := os.Open(transcript)\n\tif err != nil {\n\t\treturn false, nil"},
	{"a failed read is fine", "claude_worktree.go", "\t\tif err != nil {\n\t\t\treturn false, err\n\t\t}\n\t}\n}", "\t\tif err != nil {\n\t\t\treturn in, nil\n\t\t}\n\t}\n}"},
	{"a session without a conversation is checked too", "claude_worktree.go", "if strings.TrimSpace(inst.ClaudeSessionID) == \"\" {", "if strings.TrimSpace(inst.ClaudeSessionID) == \"never\" {"},
	{"an unknown state can be stopped", "claude_worktree.go", "if err != nil {\n\t\treturn fmt.Errorf(\"cannot tell", "if err != nil && in {\n\t\treturn fmt.Errorf(\"cannot tell"},
	{"a session in a worktree can be stopped", "claude_worktree.go", "if in {", "if in && err != nil {"},
	{"a stopped session is refused too", "harness_switch.go", "if err == nil && nativeSwitchRunning(inst) {\n\t\terr = refuseInOwnWorktree(inst)", "if err == nil {\n\t\terr = refuseInOwnWorktree(inst)"},
	{"nothing is checked before the copy", "harness_switch.go", "err = refuseInOwnWorktree(inst)", "err = nil"},
	{"the worktree check hides an earlier error", "harness_switch.go", "if err == nil && nativeSwitchRunning(inst) {\n\t\terr = refuseInOwnWorktree(inst)", "if nativeSwitchRunning(inst) {\n\t\terr = refuseInOwnWorktree(inst)"},
	{"nothing is checked at the stop", "switch_graceful.go", "if err := refuseInOwnWorktree(inst); err != nil {", "if err := error(nil); err != nil {"},
	{"other tools are checked too", "switch_graceful.go", "if tool == \"claude\" {\n\t\t\tif err := refuseInOwnWorktree", "if tool != \"\" {\n\t\t\tif err := refuseInOwnWorktree"},
	{"the stop checks before its wait, not after it", "switch_graceful.go", "\tif err := gracefulSwitchExit(pane, tool, func() error {\n\t\t// A session can enter a worktree at any time, so this is checked last.\n\t\tif tool == \"claude\" {\n\t\t\tif err := refuseInOwnWorktree(inst); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t}\n", "\tif tool == \"claude\" {\n\t\tif err := refuseInOwnWorktree(inst); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\tif err := gracefulSwitchExit(pane, tool, func() error {\n"},
	{"a refusal still presses the exit keys", "switch_graceful.go", "if err := beforeExit(); err != nil {", "if err := beforeExit(); err != nil && tool == \"never\" {"},
	{"a refusal counts as an exit request", "switch_graceful.go", "return switchStopFailure(err, false, false)\n\t\t}\n\t}\n\tif tool == \"claude\" {", "return switchStopFailure(err, true, false)\n\t\t}\n\t}\n\tif tool == \"claude\" {"},
	{"a refusal counts as a finished exit", "switch_graceful.go", "return switchStopFailure(err, false, false)\n\t\t}\n\t}\n\tif tool == \"claude\" {", "return switchStopFailure(err, false, true)\n\t\t}\n\t}\n\tif tool == \"claude\" {"},
	{"a FUSE file system named drvfs counts", "claude_trust.go", "from[0] == \"drvfs\"", "strings.HasSuffix(from[0], \"drvfs\")"},
	{"the start of the folder's mount ID is enough", "claude_trust.go", "at[0] != on.id", "!strings.HasPrefix(on.id, at[0])"},
	{"another open file's mount counts as the folder's", "claude_trust.go", "os.ReadFile(\"/proc/self/fdinfo/\" + fd)", "os.ReadFile(\"/proc/self/fdinfo/0\")"},
	{"a pane's process counts as the server's", "claude_trust.go", "\"display-message\", \"-p\", \"#{pid}\")", "\"display-message\", \"-p\", \"#{pane_pid}\")"},
	{"the shown folder is trusted, not the one it runs in", "harness_switch.go", "trusted := []string{inst.EffectiveWorkingDir()}", "trusted := []string{inst.ProjectPath}"},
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
