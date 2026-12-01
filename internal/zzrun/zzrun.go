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

const pattern = "^(TestClaudeWindowsDir|TestReadFolderMount|TestTmuxSeesSameMounts|TestSameMountNamespace|TestPreAcceptClaudeTrust|TestFolderTrustGrantLog|TestClaudeTrust|TestSwitchTrust)"

var breaks = []deliberateBreak{
	{"a no-break space can hide part of a root", "claude_trust.go", "strings.Split(left, \" \")", "strings.Fields(left)"},
	{"a wide space can hide part of a source", "claude_trust.go", "strings.Split(right, \" \")", "strings.Fields(right)"},
	{"WSL's text counts inside another option", "claude_trust.go", "\",\"+from[2], \",aname=drvfs", "\",\"+from[2], \"aname=drvfs"},
	{"invalid UTF-8 is allowed", "claude_trust.go", "|\\x{FFFD}]", "]"},
	{"more after the drive letter is allowed", "claude_trust.go", "`^[A-Za-z]:\\\\?$`", "`^[A-Za-z]:\\\\?`"},
	{"more before the drive letter is allowed", "claude_trust.go", "`^[A-Za-z]:\\\\?$`", "`[A-Za-z]:\\\\?$`"},
	{"\\011 is not decoded", "claude_trust.go", "`\\011`, \"\\t\", ", ""},
	{"\\012 is not decoded", "claude_trust.go", "`\\012`, \"\\n\", ", ""},
	{"a cut-off line before the dash is used", "claude_trust.go", "len(at) < 5", "len(at) < 1"},
	{"a cut-off line after the dash is used", "claude_trust.go", "len(from) < 3", "len(from) < 2"},
	{"it asks outside WSL too", "claude_trust.go", "if !hostSpellingsEnabled() { // only WSL", "if false { // only WSL"},
	{"there is no time limit", "claude_trust.go", "time.After(folderMountLimit)", "time.After(time.Hour)"},
	{"tmux's mounts are not checked", "claude_trust.go", " || !tmuxSeesSameMounts(socketName)", ""},
	{"another namespace counts as the same", "claude_trust.go", "if err != nil || ours != theirs {", "if err != nil || ours != theirs && ours == \"\" {"},
	{"a missing link of tmux's counts as the same", "claude_trust.go", "filepath.Join(other, \"ns\", \"mnt\"))\n\tif err != nil {\n\t\treturn false", "filepath.Join(other, \"ns\", \"mnt\"))\n\tif err != nil {\n\t\treturn true"},
	{"a missing own link counts as the same", "claude_trust.go", "if err != nil || ours != theirs {", "if err == nil && ours != theirs {"},
	{"another root counts as the same", "claude_trust.go", "return err == nil && os.SameFile(ourRoot, theirRoot)", "return err == nil && (ourRoot != nil || os.SameFile(ourRoot, theirRoot))"},
	{"a missing root of tmux's counts as the same", "claude_trust.go", "filepath.Join(other, \"root\"))\n\tif err != nil {\n\t\treturn false", "filepath.Join(other, \"root\"))\n\tif err != nil {\n\t\treturn true"},
	{"a missing own root counts as the same", "claude_trust.go", "return err == nil && os.SameFile(ourRoot, theirRoot)", "return err != nil || os.SameFile(ourRoot, theirRoot)"},
	{"the namespaces and roots are never compared", "claude_trust.go", "return err == nil && sameMountNamespace(\"/proc\", pid)", "return err == nil && pid > 0"},
	{"no answer from tmux counts as the same", "claude_trust.go", "return err == nil && sameMountNamespace(\"/proc\", pid)", "return err != nil || sameMountNamespace(\"/proc\", pid)"},
	{"the default server is not asked", "claude_trust.go", "if socketName == \"\" && tmuxServerPID(\"default\") != server {", "if socketName == \"never\" && tmuxServerPID(\"default\") != server {"},
	{"a named socket also needs the default server", "claude_trust.go", "if socketName == \"\" && tmuxServerPID(\"default\") != server {", "if tmuxServerPID(\"default\") != server {"},
	{"links are not noticed", "claude_trust.go", "if on.path != filepath.Clean(dir) {", "if on.path == \"never\" {"},
	{"any mount counts", "claude_trust.go", "|| at[0] != on.id {", "|| at[0] == \"never\" {"},
	{"part of the mount ID is enough", "claude_trust.go", "|| at[0] != on.id {", "|| !strings.HasPrefix(at[0], on.id) {"},
	{"a whole drive gets a path", "claude_trust.go", "if !below ||", "if !below && on.path != unescape.Replace(at[4]) ||"},
	{"a part of a drive counts as the whole", "claude_trust.go", "at[3] != \"/\" || ", ""},
	{"any file system counts", "claude_trust.go", "wsl := from[0] == \"drvfs\" ||", "wsl := from[1] != \"\" || from[0] == \"drvfs\" ||"},
	{"any 9p mount counts", "claude_trust.go", "from[0] == \"9p\" && strings.Contains(\",\"+from[2], \",aname=drvfs;path=\"+source+\";\")", "from[0] == \"9p\""},
	{"a 9p mount of another drive counts", "claude_trust.go", "\",aname=drvfs;path=\"+source+\";\"", "\",aname=drvfs;path=\""},
	{"a 9p mount of a folder counts", "claude_trust.go", "\",aname=drvfs;path=\"+source+\";\"", "\",aname=drvfs;path=\"+source"},
	{"drvfs does not count", "claude_trust.go", "from[0] == \"drvfs\" || ", ""},
	{"a network share counts", "claude_trust.go", "!windowsDriveRE.MatchString(source)", "len(source) < 2"},
	{"names are not checked", "claude_trust.go", " || otherNameRE.MatchString(rest)", ""},
	{"a backslash in a name is allowed", "claude_trust.go", "<>?\\\\|\\x{FFFD}]", "<>?|\\x{FFFD}]"},
	{"control characters are allowed", "claude_trust.go", "[\\x00-\\x1f\"", "[\""},
	{"only the last name is checked for a dot or space", "claude_trust.go", "[. ](/|$)", "[. ]$"},
	{"a dot at the end of a name is allowed", "claude_trust.go", "[. ](/|$)", "[ ](/|$)"},
	{"a lower-case drive stays lower-case", "claude_trust.go", "strings.ToUpper(source[:2])", "source[:2]"},
	{"spaces in mount names are not decoded", "claude_trust.go", "unescape.Replace(at[4])+\"/\"", "at[4]+\"/\""},
	{"the backslash in a source is not decoded", "claude_trust.go", "source := unescape.Replace(from[1])", "source := from[1]"},
	{"the folder's name is trusted, not the kernel", "claude_trust.go", "path, pathErr := os.Readlink(\"/proc/self/fd/\" + fd)", "path, pathErr := filepath.Clean(dir), error(nil)"},
	{"anything can be opened, not only folders", "claude_trust.go", "syscall.O_DIRECTORY", "syscall.O_NONBLOCK"},
	{"the wrong line gives the mount ID", "claude_trust.go", "(?m)^mnt_id:", "(?m)^pos:"},
	{"an empty folder is accepted", "claude_trust.go", "\t\tif dir == \"\" {\n\t\t\treturn fmt.Errorf(\"parentDir is empty\")", "\t\tif dir == \"never\" {\n\t\t\treturn fmt.Errorf(\"parentDir is empty\")"},
	{"a folder that is already trusted is logged again", "claude_trust.go", "if accepted, _ := entry[\"hasTrustDialogAccepted\"].(bool); !accepted {", "if accepted, _ := entry[\"hasTrustDialogAccepted\"].(bool); !accepted || dir != \"\" {"},
	{"only the first new grant is logged", "claude_trust.go", "\tfor _, dir := range granted {\n\t\tlogFolderTrustGranted", "\tfor _, dir := range granted[:min(1, len(granted))] {\n\t\tlogFolderTrustGranted"},
	{"the session's tmux socket is not used", "harness_switch.go", "trustedWindowsDir(trusted[0], inst.TmuxSocketName)", "trustedWindowsDir(trusted[0], \"\")"},
	{"the parent folder is looked up", "harness_switch.go", "trustedWindowsDir(trusted[0], inst.TmuxSocketName)", "trustedWindowsDir(filepath.Dir(trusted[0]), inst.TmuxSocketName)"},
	{"only the Windows path is saved", "harness_switch.go", "trusted = append(trusted, dir)", "trusted = []string{dir}"},
	{"the parent folder is saved too", "harness_switch.go", "trusted = append(trusted, dir)", "trusted = append(trusted, dir, filepath.Dir(dir))"},
	{"the Windows path is never saved", "harness_switch.go", "inst.TmuxSocketName); dir != \"\" {", "inst.TmuxSocketName); dir == \"never\" {"},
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
