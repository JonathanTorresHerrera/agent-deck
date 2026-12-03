// Package zzrun runs the deliberate breaks of another PR in CI. It's temporary
// and must never be merged. Each break is one changed line, put in with go
// test's overlay, so no file in the repo changes. The tests must fail.
//
// The breaks are in several packages. Each group names the package its tests
// are in; every CI shard runs a fixed list of chunks of groups.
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

type group struct {
	name    string
	pkg     string
	pattern string
	tags    string
	timeout string
	breaks  []deliberateBreak
}

var groups = map[string]group{
	"Tmux":    {"Tmux", "./internal/tmux/", patternTmux, "", "300s", breaksTmux},
	"Session": {"Session", "./internal/session/", patternSession, "", "300s", breaksSession},
	"Send":    {"Send", "./internal/send/", patternSend, "", "300s", breaksSend},
	"Core":    {"Core", "./internal/core/", patternCore, "", "300s", breaksCore},
	"Cmd":     {"Cmd", "./cmd/agent-deck/", patternCmd, "", "600s", breaksCmd},
	"UI":      {"UI", "./internal/ui/", patternUI, "", "600s", breaksUI},
	"Eval":    {"Eval", "./tests/eval/session/", patternEval, "eval_smoke", "600s", breaksEval},
	"Web":     {"Web", "./internal/web/", patternWeb, "", "300s", breaksWeb},
	"Remote":  {"Remote", "./cmd/agent-deck/", patternRemote, "", "600s", breaksRemote},
	"SSH":     {"SSH", "./cmd/agent-deck/", patternSSH, "", "600s", breaksSSH},
}

type chunk struct {
	group    string
	from, to int // a "to" of -1 means the end of the group
}

// One entry per runner test (and so per CI shard): 0 cmd-a, 1 cmd-b, 2 cmd-c,
// 3 session, 4 ui-web, 5 rest.
var shards = [][]chunk{
	{{"Cmd", 0, 8}},
	{{"Cmd", 8, 16}, {"Send", 0, -1}},
	{{"Cmd", 16, -1}, {"Eval", 0, -1}, {"Core", 0, -1}, {"Remote", 0, -1}, {"SSH", 0, -1}},
	{{"Session", 0, 8}},
	{{"Session", 8, 15}, {"UI", 0, -1}, {"Web", 0, -1}},
	{{"Session", 15, -1}, {"Tmux", 0, -1}},
}

func (c chunk) end() int {
	if c.to < 0 {
		return len(groups[c.group].breaks)
	}
	return c.to
}

// checkShards fails unless every break of every group is in exactly one chunk.
func checkShards(t *testing.T) {
	seen := map[string][]int{}
	for _, chunks := range shards {
		for _, c := range chunks {
			g, ok := groups[c.group]
			if !ok {
				t.Fatalf("shard layout: no group %q", c.group)
			}
			if seen[c.group] == nil {
				seen[c.group] = make([]int, len(g.breaks))
			}
			if c.from < 0 || c.from > c.end() || c.end() > len(g.breaks) {
				t.Fatalf("shard layout: chunk %s [%d, %d) is outside its %d breaks", c.group, c.from, c.to, len(g.breaks))
			}
			for i := c.from; i < c.end(); i++ {
				seen[c.group][i]++
			}
		}
	}
	for name, g := range groups {
		for i := range g.breaks {
			n := 0
			if seen[name] != nil {
				n = seen[name][i]
			}
			if n != 1 {
				t.Fatalf("shard layout: break %d of group %s is in %d chunks, not 1", i, name, n)
			}
		}
	}
}

var failed = regexp.MustCompile(`--- FAIL: (\S+)`)

// Run runs the chunks of one shard, each group after the unchanged code has
// passed its tests. CI only prints the output of failures. So if every break
// was caught, it fails once to print its report, and the rerun passes at once.
func Run(t *testing.T, shard int) {
	reported := filepath.Join(os.TempDir(), fmt.Sprintf("zzbreaks-reported-%d", shard))
	if _, err := os.Stat(reported); err == nil {
		t.Log("every break was caught, and the report is printed above")
		return
	}
	checkShards(t)
	var report []string
	mod, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(strings.TrimSpace(string(mod)))
	controlled := map[string]bool{}
	for _, c := range shards[shard] {
		g := groups[c.group]
		if !controlled[g.name] {
			controlled[g.name] = true
			if out, err := goTest(root, g, ""); err != nil || !strings.Contains(out, "ok  \t") {
				t.Errorf("CONTROL [%s]: the unchanged code fails: %v\n%s", g.name, err, tail(out))
				continue
			}
			t.Logf("CONTROL [%s]: the unchanged code passes", g.name)
		}
		for i := c.from; i < c.end(); i++ {
			b := g.breaks[i]
			t.Run(g.name+": "+b.name, func(t *testing.T) {
				start := time.Now()
				path := filepath.Join(root, filepath.FromSlash(b.file))
				code, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if n := strings.Count(string(code), b.old); n != 1 {
					t.Fatalf("NOT APPLIED: the line is there %d times", n)
				}
				changed := filepath.Join(t.TempDir(), filepath.Base(b.file))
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
				out, err := goTest(root, g, changed+".json")
				took := time.Since(start).Round(time.Second)
				names := failed.FindAllStringSubmatch(out, -1)
				switch {
				case strings.Contains(out, "[build failed]") || strings.Contains(out, "[setup failed]"):
					t.Errorf("DOESN'T BUILD (%s): [%s] %s\n%s", took, g.name, b.name, tail(out))
				case err == nil:
					t.Errorf("SURVIVED (%s): [%s] %s (%s)", took, g.name, b.name, b.file)
				case len(names) == 0:
					t.Errorf("FAILED WITHOUT A TEST (%s): [%s] %s\n%s", took, g.name, b.name, tail(out))
				default:
					line := fmt.Sprintf("CAUGHT (%s, %d failed lines): [%s] %s <- %s", took, len(names), g.name, b.name, names[len(names)-1][1])
					if strings.Contains(out, "panic: ") {
						line += " (with a panic)"
					}
					report = append(report, line)
					t.Log(line)
				}
			})
		}
	}
	if t.Failed() {
		return // the failures above are the report
	}
	if err := os.WriteFile(reported, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Errorf("REPORT, not a failure: the unchanged code passes, and all %d breaks of shard %d are caught\n%s",
		len(report), shard, strings.Join(report, "\n"))
}

// goTest runs a group's tests. The overlay goes in GOFLAGS, not a flag, so the
// eval's own `go build` of the binary sees it too.
func goTest(root string, g group, overlay string) (string, error) {
	args := []string{"test", "-count=1", "-vet=off", "-timeout=" + g.timeout, "-run", g.pattern}
	if g.tags != "" {
		args = append(args, "-tags", g.tags)
	}
	cmd := exec.Command("go", append(args, g.pkg)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "AGENTDECK_SKIP_UPDATE_CHECK=1")
	if overlay != "" {
		cmd.Env = append(cmd.Env, "GOFLAGS=-overlay="+overlay)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func tail(out string) string {
	if len(out) > 1500 {
		out = out[len(out)-1500:]
	}
	return out
}
