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

// Deliberate breaks for the source-hash stand-in check, round 4, in the format
// of internal/zzrun/zzrun.go. Each file is relative to internal/session/, and
// each old string occurs exactly once in that file after the fix.
//
// Dropped in round 2: "a missing source path is hashed anyway". Hashing an
// empty path reads as a gone source that is found nowhere, so for every
// journal a build writes it stands in exactly as the early return does: an
// equivalent mutant.

const pattern = "^(TestSwitchStandInSourceHash|TestSwitchReplay|TestSwitchAccountCompletedJournal|TestSwitchAccountLegacyCompletedV2|TestCompletedNativeJournal|TestNativeHarnessSwitch|TestSwitchAccountNativeRoundTrip|TestNativeSwitchRoundTrip)"

var breaks = []deliberateBreak{
	{"no source check at all", "harness_switch.go", "changed := false\n\t\tif later == \"\" {", "changed := false\n\t\tif false {"},
	{"the source is checked only when a later switch exists", "harness_switch.go", "changed := false\n\t\tif later == \"\" {", "changed := false\n\t\tif later != \"\" {"},
	{"the source is read even when a later switch exists", "harness_switch.go", "changed := false\n\t\tif later == \"\" {", "changed := false\n\t\tif true {"},
	{"a source that can't be read is skipped, as an older build's journal is", "harness_switch.go", "\t\t\t\treturn nil, unreadableSwitchSource(journalPath, findErr)\n", "\t\t\t\tjournal = nil\n"},
	{"a read error archives the journal", "harness_switch.go", "\tif err != nil {\n\t\treturn false, err\n\t}\n\treturn got != j.SourceSHA256, nil", "\tif err != nil {\n\t\treturn true, nil\n\t}\n\treturn got != j.SourceSHA256, nil"},
	{"only a source that is gone counts, an unreadable one is unchanged", "harness_switch.go", "\tif err != nil {\n\t\treturn false, err\n\t}\n\treturn got != j.SourceSHA256, nil", "\tif err != nil {\n\t\treturn false, nil\n\t}\n\treturn got != j.SourceSHA256, nil"},
	{"a source that is gone refuses instead of being looked for", "harness_switch.go", "\tif absentPathErr(err) {\n\t\treturn switchSourceMoved(j, inst)\n\t}\n", ""},
	{"a source that is gone or unreadable counts as unchanged", "harness_switch.go", "\tif absentPathErr(err) {\n\t\treturn switchSourceMoved(j, inst)\n\t}\n\tif err != nil {\n\t\treturn false, err\n\t}\n", "\tif err != nil {\n\t\treturn false, nil\n\t}\n"},
	{"ENOTDIR is not taken as a gone source", "claude_exact_source.go", "return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)", "return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) && false"},
	{"a gone source counts as moved without a look, as before", "harness_switch.go", "\t\treturn switchSourceMoved(j, inst)\n", "\t\treturn true, nil\n"},
	{"a gone source counts as deleted without a look", "harness_switch.go", "\t\treturn switchSourceMoved(j, inst)\n", "\t\treturn false, nil\n"},
	{"found elsewhere and found nowhere are swapped", "harness_switch.go", "\t\tif !stale[filepath.Base(filepath.Dir(path))] {\n\t\t\treturn true, nil\n\t\t}\n\t}\n\treturn false, nil", "\t\tif !stale[filepath.Base(filepath.Dir(path))] {\n\t\t\treturn false, nil\n\t\t}\n\t}\n\treturn true, nil"},
	{"a copy under a multi-repo session's display path counts as a move", "harness_switch.go", "if !stale[filepath.Base(filepath.Dir(path))] {", "if !stale[filepath.Base(path)] {"},
	{"an account that can't be searched counts as the source deleted", "harness_switch.go", "name)\n\tif err != nil {\n\t\treturn false, err\n\t}\n\tstale :=", "name)\n\tif err != nil {\n\t\treturn false, nil\n\t}\n\tstale :="},
	{"an account that can't be searched counts as the source moved", "harness_switch.go", "name)\n\tif err != nil {\n\t\treturn false, err\n\t}\n\tstale :=", "name)\n\tif err != nil {\n\t\treturn true, nil\n\t}\n\tstale :="},
	{"a gone transcript is looked for in its own folder only", "harness_switch.go", "scanProjectsForExactTranscript(filepath.Dir(filepath.Dir(j.SourcePath)), name)", "scanProjectsForExactTranscript(filepath.Dir(j.SourcePath), name)"},
	{"a gone Codex rollout is looked for as a Claude transcript is", "harness_switch.go", "if IsCodexCompatible(j.Source.Tool) {\n\t\t// A rollout is", "if false {\n\t\t// A rollout is"},
	{"a gone Codex rollout is looked for at the wrong depth", "harness_switch.go", "fileInDayFolders(sessions, 3, rollout)", "fileInDayFolders(sessions, 2, rollout)"},
	{"a gone Codex rollout is looked for by its recorded name only", "harness_switch.go", "return filepath.Match(\"rollout-*-\"+j.Source.CodexID+\".jsonl\", file)", "return file == name, nil"},
	{"a Codex journal without an ID is looked for by an empty one", "harness_switch.go", "\t\t\tif j.Source.CodexID == \"\" {\n\t\t\t\treturn file == name, nil\n\t\t\t}\n", ""},
	{"the Codex home's path is read as a pattern again", "harness_switch.go", "found, err := fileInDayFolders(sessions, 3, rollout)", "matches, err := filepath.Glob(filepath.Join(sessions, \"*\", \"*\", \"*\", \"rollout-*-\"+j.Source.CodexID+\".jsonl\"))\n\t\tfound, _ := len(matches) > 0, rollout"},
	{"a Codex home without a sessions folder refuses the switch", "harness_switch.go", "\t\tif os.IsNotExist(err) {\n\t\t\treturn false, nil // no sessions folder at all\n\t\t}\n", ""},
	{"no folder listing reports its error", "harness_switch.go", "\tentries, err := os.ReadDir(dir)\n\tif err != nil {\n\t\treturn false, err\n\t}\n\tfor _, entry := range entries {\n\t\tif depth == 0 {", "\tentries, _ := os.ReadDir(dir)\n\tfor _, entry := range entries {\n\t\tif depth == 0 {"},
	{"a day folder that can't be read counts as not there", "harness_switch.go", "found, err := fileInDayFolders(filepath.Join(dir, entry.Name()), depth-1, match)\n\t\tif absentPathErr(err) {", "found, err := fileInDayFolders(filepath.Join(dir, entry.Name()), depth-1, match)\n\t\tif err != nil {"},
	{"a file among the Codex folders refuses the switch", "harness_switch.go", "found, err := fileInDayFolders(filepath.Join(dir, entry.Name()), depth-1, match)\n\t\tif absentPathErr(err) {", "found, err := fileInDayFolders(filepath.Join(dir, entry.Name()), depth-1, match)\n\t\tif os.IsNotExist(err) {"},
	{"an error further down the Codex folders is dropped", "harness_switch.go", "\t\tif absentPathErr(err) {\n\t\t\tcontinue\n\t\t}\n\t\tif err != nil || found {", "\t\tif absentPathErr(err) {\n\t\t\tcontinue\n\t\t}\n\t\tif found {"},
	{"an archived journal counts as a later switch", "harness_switch.go", "\t\tif strings.Contains(entry.Name(), \".superseded-\") {\n\t\t\tcontinue // <request>.superseded-<time>.json: history, see above\n\t\t}\n", ""},
	{"every journal is skipped as if archived", "harness_switch.go", "strings.Contains(entry.Name(), \".superseded-\")", "strings.Contains(entry.Name(), \".\")"},
	{"the source hash ignores an open error", "harness_switch.go", "\tfile, err := os.Open(path)\n\tif err != nil {\n\t\treturn \"\", err\n\t}\n\tdefer file.Close()\n\tsum := sha256.New()", "\tfile, _ := os.Open(path)\n\tdefer file.Close()\n\tsum := sha256.New()"},
	{"the source hash ignores a read error", "harness_switch.go", "\tif _, err := io.Copy(sum, file); err != nil {\n\t\treturn \"\", err\n\t}\n", "\t_, _ = io.Copy(sum, file)\n"},
	{"a completed Claude journal keeps the hash from before the stop", "harness_switch.go", "\t\tj.SourcePath, j.SourceSHA256 = sourcePath, sourceHash\n\t\tstagePath := filepath.Join(j.StageDir, filepath.Base(sourcePath))", "\t\tstagePath := filepath.Join(j.StageDir, filepath.Base(sourcePath))"},
	{"a completed Codex journal keeps the hash from before the stop", "harness_switch.go", "\t\tj.SourcePath, j.SourceSHA256 = sourcePath, sourceHash\n\t\tif err := os.Remove(stagePath); err != nil && !os.IsNotExist(err) {", "\t\tif err := os.Remove(stagePath); err != nil && !os.IsNotExist(err) {"},
	{"the destination is hashed instead of the source", "harness_switch.go", "got, err := sha256File(j.SourcePath)", "got, err := sha256File(j.Destination)"},
	{"an unchanged source counts as changed", "harness_switch.go", "return got != j.SourceSHA256, nil", "return got == j.SourceSHA256, nil"},
	{"a missing source hash counts as a change", "harness_switch.go", "if j.SourcePath == \"\" || j.SourceSHA256 == \"\" {", "if j.SourcePath == \"\" {"},
	{"a journal missing one source field is checked anyway", "harness_switch.go", "if j.SourcePath == \"\" || j.SourceSHA256 == \"\" {", "if j.SourcePath == \"\" && j.SourceSHA256 == \"\" {"},
	{"a journal without a source counts as changed", "harness_switch.go", "if j.SourcePath == \"\" || j.SourceSHA256 == \"\" {", "if false {"},
	{"the source check replaces the time check", "harness_switch.go", "if later != \"\" || changed {", "if changed {"},
	{"a later switch counts only with a changed source", "harness_switch.go", "if later != \"\" || changed {", "if later != \"\" && changed {"},
	{"a changed source skips the refusal for an unfinished switch", "harness_switch.go", "blockErr != nil {\n\t\t\t\treturn nil, blockErr\n\t\t\t} else if incompletePath != \"\" {", "blockErr != nil {\n\t\t\t\treturn nil, blockErr\n\t\t\t} else if incompletePath != \"\" && !changed {"},
	{"no refusal for an unfinished switch before the journal is retired", "harness_switch.go", "if incompletePath, blockErr := blockingSwitchJournalPath(inst.ID, journalPath); blockErr != nil {", "if incompletePath, blockErr := \"\", error(nil); blockErr != nil {"},
	{"the superseded journal is deleted", "harness_switch.go", "if _, archiveErr := archiveSwitchJournal(journalPath, journal, \"superseded\"); archiveErr != nil {", "if archiveErr := os.Remove(journalPath); archiveErr != nil {"},
	{"the superseded journal is left for the new switch to overwrite", "harness_switch.go", "if _, archiveErr := archiveSwitchJournal(journalPath, journal, \"superseded\"); archiveErr != nil {", "if archiveErr := error(nil); archiveErr != nil {"},
	{"the superseded journal is kept as a failed one", "harness_switch.go", "archiveSwitchJournal(journalPath, journal, \"superseded\")", "archiveSwitchJournal(journalPath, journal, \"failed\")"},
	{"a retired journal still stands in", "harness_switch.go", "\t\t\tjournal = nil\n", ""},
	{"an archive failure after a source change is reported as a later switch", "harness_switch.go", "\t\t\t\tif changed {\n\t\t\t\t\treturn nil, fmt.Errorf(\"refusing switch: the source %s changed or is gone", "\t\t\t\tif false {\n\t\t\t\t\treturn nil, fmt.Errorf(\"refusing switch: the source %s changed or is gone"},
	{"a one-per-session journal ignores its source", "harness_switch.go", "\t\t\tcase moved:\n", "\t\t\tcase moved && false:\n"},
	{"a one-per-session journal with a source is never used", "harness_switch.go", "\t\t\tcase moved:\n", "\t\t\tcase moved || legacy.SourcePath != \"\":\n"},
	{"a one-per-session journal whose source can't be read is used", "harness_switch.go", "\t\t\tcase unreadable:\n", "\t\t\tcase unreadable && false:\n"},
	{"a one-per-session journal is taken before its source is checked", "harness_switch.go", "\t\t\tcase moved:\n\t\t\t\t// The session went back to its source since: history as well.\n\t\t\tcase unreadable:\n\t\t\t\t// It can't show that the session didn't, so it isn't used, as in\n\t\t\t\t// the version-2 scan. The new switch reads its source first.\n\t\t\tcase journalMatchesRequest(legacy, inst, preview, opts):\n\t\t\t\tjournal, journalPath = legacy, legacyPath\n", "\t\t\tcase journalMatchesRequest(legacy, inst, preview, opts):\n\t\t\t\tjournal, journalPath = legacy, legacyPath\n\t\t\tcase moved:\n\t\t\t\t// The session went back to its source since: history as well.\n\t\t\tcase unreadable:\n\t\t\t\t// It can't show that the session didn't, so it isn't used, as in\n\t\t\t\t// the version-2 scan. The new switch reads its source first.\n"},
	{"a version-2 journal ignores its source", "harness_switch.go", "\t\tif moved, readErr := switchSourceChangedSince(journal, inst); moved || readErr != nil {\n\t\t\tcontinue\n\t\t}\n", ""},
	{"a version-2 journal whose source can't be read is used", "harness_switch.go", "if moved, readErr := switchSourceChangedSince(journal, inst); moved || readErr != nil {", "if moved, _ := switchSourceChangedSince(journal, inst); moved {"},
	{"a version-2 journal with a source is never used", "harness_switch.go", "if moved, readErr := switchSourceChangedSince(journal, inst); moved || readErr != nil {", "if moved, readErr := switchSourceChangedSince(journal, inst); moved || readErr != nil || journal.SourcePath != \"\" {"},
	{"a version-2 journal needs both a later switch and a changed source", "harness_switch.go", "\t\t} else if later != \"\" {\n\t\t\tcontinue\n\t\t}\n\t\tif moved, readErr := switchSourceChangedSince(journal, inst); moved || readErr != nil {\n\t\t\tcontinue\n\t\t}\n", "\t\t} else if later != \"\" {\n\t\t\tif moved, readErr := switchSourceChangedSince(journal, inst); moved || readErr != nil {\n\t\t\t\tcontinue\n\t\t\t}\n\t\t}\n"},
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
