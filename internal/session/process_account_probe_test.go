package session

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ProbeProcessAccount answers one question: which Claude config dir did the
// running process really get, and is it the one agent-deck launched it with?
// These tests describe processes through the probe's seams, so none of them
// starts a process or a tmux server.

// fakeProcess is one row of the fake process table. A nil env means the
// process's environment cannot be read. userHome is the home of the user it
// runs as in the passwd database; empty, that user has no entry.
type fakeProcess struct {
	argv     []string
	exe      string
	env      *processClaudeEnv
	userHome string
}

// fakeProcessTable is what the probe sees through its seams. tree answers the
// n-th (1-based) read of the pane's process tree.
type fakeProcessTable struct {
	alive     bool
	tree      func(call int) ([]int, error)
	procs     map[int]fakeProcess
	treeCalls int
}

func staticTree(pids ...int) func(int) ([]int, error) {
	return func(int) ([]int, error) { return pids, nil }
}

func installFakeProcessTable(t *testing.T, ft *fakeProcessTable) {
	t.Helper()
	prevProcFS, prevAlive, prevTree := processAccountProcFS, processAccountSessionAlive, processAccountPaneTree
	prevArgv, prevExe, prevEnv, prevUserHome := processAccountArgv, processAccountExe, processAccountEnviron, processAccountUserHome
	t.Cleanup(func() {
		processAccountProcFS, processAccountSessionAlive, processAccountPaneTree = prevProcFS, prevAlive, prevTree
		processAccountArgv, processAccountExe, processAccountEnviron, processAccountUserHome = prevArgv, prevExe, prevEnv, prevUserHome
	})
	processAccountProcFS = func() bool { return true }
	processAccountSessionAlive = func(*tmux.Session) bool { return ft.alive }
	processAccountPaneTree = func(context.Context, *tmux.Session, string) ([]int, error) {
		ft.treeCalls++
		if ft.tree == nil {
			return nil, fmt.Errorf("no pane")
		}
		return ft.tree(ft.treeCalls)
	}
	processAccountArgv = func(pid int) ([]string, error) {
		p, ok := ft.procs[pid]
		if !ok {
			return nil, os.ErrNotExist
		}
		return p.argv, nil
	}
	processAccountExe = func(pid int) (string, error) {
		p, ok := ft.procs[pid]
		if !ok || p.exe == "" {
			return "", os.ErrNotExist
		}
		return p.exe, nil
	}
	processAccountEnviron = func(pid int) (processClaudeEnv, error) {
		p, ok := ft.procs[pid]
		if !ok || p.env == nil {
			return processClaudeEnv{}, os.ErrPermission
		}
		return *p.env, nil
	}
	processAccountUserHome = func(pid int) (string, error) {
		p, ok := ft.procs[pid]
		if !ok || p.userHome == "" {
			return "", os.ErrNotExist
		}
		return p.userHome, nil
	}
}

func envWith(configDir string) *processClaudeEnv {
	return &processClaudeEnv{ConfigDir: configDir, ConfigDirSet: true}
}

// environOf is what the probe keeps of an environment of these KEY=value
// entries, read as parseClaudeEnviron reads /proc/<pid>/environ.
func environOf(entries ...string) *processClaudeEnv {
	env := parseClaudeEnviron([]byte(strings.Join(entries, "\x00") + "\x00"))
	return &env
}

// probeAccountsFixture configures two accounts with their own Claude config
// dirs, "work" and "personal", followed by any extra config.toml text.
func probeAccountsFixture(t *testing.T, extra string) (home, work, personal string) {
	t.Helper()
	home = setupConductorTest(t)
	work = filepath.Join(home, "accounts", "work")
	personal = filepath.Join(home, "accounts", "personal")
	for _, dir := range []string{work, personal} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeConductorConfig(t, home, fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n\n[profiles.personal.claude]\nconfig_dir = %q\n%s", work, personal, extra))
	return home, work, personal
}

func probeInstance(home, account string) *Instance {
	inst := NewInstanceWithTool("probe", home, "claude")
	inst.Account = account
	return inst
}

// The pane runs a shell whose child is Claude: the verdict names Claude's pid
// and the dir it really got.
func TestProbeProcessAccount_NativeLinuxMatch(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(100, 101), procs: map[int]fakeProcess{
		100: {argv: []string{"bash", "-c", "exec claude --session-id x"}, exe: "/usr/bin/bash", env: envWith(work)},
		101: {argv: []string{"claude", "--session-id", "x"}, exe: "/usr/local/bin/claude", env: envWith(work)},
	}})

	v := ProbeProcessAccount(probeInstance(home, "work"), 0)
	if !v.Known || !v.Match || v.PID != 101 || v.EffectiveConfigDir != work || v.ExpectedConfigDir != work {
		t.Fatalf("verdict = %+v; want a known match on pid 101 under %s", v, work)
	}
	if v.ExpectedSource != "account" || v.ExpectedAccountSource != "" || v.EffectiveSource != ProcessAccountEffectiveFromEnv {
		t.Fatalf("sources = expected %q (account dir %q) effective %q; the account-dir source is for a scratch only",
			v.ExpectedSource, v.ExpectedAccountSource, v.EffectiveSource)
	}
}

func TestProbeProcessAccount_NativeLinuxMismatch(t *testing.T) {
	home, work, personal := probeAccountsFixture(t, "")
	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
		101: {argv: []string{"claude"}, env: envWith(personal)},
	}})

	v := ProbeProcessAccount(probeInstance(home, "work"), 0)
	if !v.Known || v.Match || v.PID != 101 || v.EffectiveConfigDir != personal || v.ExpectedConfigDir != work {
		t.Fatalf("verdict = %+v; want a known mismatch: %s expected, %s effective", v, work, personal)
	}
	if strings.Join(v.ExpectedAccounts, ",") != "work" || strings.Join(v.EffectiveAccounts, ",") != "personal" {
		t.Fatalf("accounts = expected %q effective %q; want work and personal", v.ExpectedAccounts, v.EffectiveAccounts)
	}
}

// With CLAUDE_CONFIG_DIR unset, Claude falls back to ~/.claude.
func TestProbeProcessAccount_UnsetConfigDirIsTheDefaultHome(t *testing.T) {
	t.Run("an explicit account elsewhere is a mismatch", func(t *testing.T) {
		home, _, _ := probeAccountsFixture(t, "")
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
			101: {argv: []string{"claude"}, env: environOf("HOME=" + home)},
		}})
		v := ProbeProcessAccount(probeInstance(home, "work"), 0)
		if !v.Known || v.Match || v.EffectiveSource != ProcessAccountEffectiveDefault || v.EffectiveConfigDir != filepath.Join(home, ".claude") {
			t.Fatalf("verdict = %+v; want a known mismatch against Claude's default dir", v)
		}
	})
	t.Run("an account whose dir is ~/.claude matches", func(t *testing.T) {
		home := setupConductorTest(t)
		dflt := filepath.Join(home, ".claude")
		if err := os.MkdirAll(dflt, 0o700); err != nil {
			t.Fatal(err)
		}
		writeConductorConfig(t, home, fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n", dflt))
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
			101: {argv: []string{"claude"}, env: environOf("HOME=" + home)},
		}})
		if v := ProbeProcessAccount(probeInstance(home, "work"), 0); !v.Known || !v.Match {
			t.Fatalf("verdict = %+v; want a known match", v)
		}
	})
}

// Claude's default dir is ~/.claude under the home node's os.homedir() gives
// it. That is the HOME in Claude's own environment, which need not be the
// deck's: a wrapper or another user can start Claude with another one. With no
// HOME there, as after a wrapper that strips the environment, it is the home
// of the user Claude runs as in the passwd database. An empty or relative HOME
// is taken as it is, so the dir is relative to Claude's working directory:
// unknown and flagged, as a relative CLAUDE_CONFIG_DIR is. Only a user with no
// passwd entry leaves Claude without a home: unknown, not flagged.
func TestProbeProcessAccount_DefaultDirIsUnderClaudesOwnHome(t *testing.T) {
	home := setupConductorTest(t) // the deck's HOME
	other := t.TempDir()          // the home Claude gets
	elsewhere := t.TempDir()      // a passwd home that is not Claude's
	deckDefault, otherDefault := filepath.Join(home, ".claude"), filepath.Join(other, ".claude")
	for _, dir := range []string{deckDefault, otherDefault} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeConductorConfig(t, home, fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n\n[profiles.alt.claude]\nconfig_dir = %q\n", deckDefault, otherDefault))
	probe := func(t *testing.T, account string, env *processClaudeEnv, userHome string) ProcessAccountVerdict {
		t.Helper()
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
			101: {argv: []string{"claude"}, env: env, userHome: userHome},
		}})
		return ProbeProcessAccount(probeInstance(home, account), 0)
	}
	noHome := environOf("PATH=/usr/bin")

	for _, tc := range []struct {
		name     string
		account  string
		env      *processClaudeEnv
		userHome string
		match    bool
	}{
		{"another HOME: the default dir under it matches", "alt", environOf("HOME=" + other), elsewhere, true},
		{"another HOME: the deck's own default dir is a mismatch", "work", environOf("HOME=" + other), elsewhere, false},
		{"the first of a repeated HOME", "alt", environOf("HOME="+other, "HOME="+home), elsewhere, true},
		{"no HOME: the default dir under its user's home matches", "alt", noHome, other, true},
		{"no HOME: the deck's own default dir is a mismatch", "work", noHome, other, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := probe(t, tc.account, tc.env, tc.userHome)
			if !v.Known || v.Match != tc.match || v.EffectiveSource != ProcessAccountEffectiveDefault || v.EffectiveConfigDir != otherDefault {
				t.Fatalf("verdict = %+v; want known, match %v, on %s: the default dir under the home node gives Claude, not the deck's", v, tc.match, otherDefault)
			}
		})
	}

	for _, tc := range []struct {
		name string
		env  *processClaudeEnv
	}{
		{"an empty HOME", environOf("HOME=")},
		{"a relative HOME", environOf("HOME=u")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Its user's passwd home is the deck's, the expected dir's: falling back
			// to it, as node does only with HOME unset, would make this a match.
			if v := probe(t, "work", tc.env, home); v.Known || v.Reason != ProcessAccountRelativeConfigDir || !ProcessAccountUnverified(v) {
				t.Fatalf("verdict = %+v; want unknown (%s) and flagged: under a relative home, Claude's default dir is relative to its working directory", v, ProcessAccountRelativeConfigDir)
			}
		})
	}

	t.Run("no HOME, and no passwd entry for its user", func(t *testing.T) {
		if v := probe(t, "work", noHome, ""); v.Known || v.Reason != ProcessAccountNoHome || ProcessAccountUnverified(v) {
			t.Fatalf("verdict = %+v; want unknown (%s), not flagged: Claude has no home to put its default dir under", v, ProcessAccountNoHome)
		}
	})
}

// A Windows claude.exe started from WSL sees CLAUDE_CONFIG_DIR only when
// WSLENV passes it across.
func TestProbeProcessAccount_WSLExeWithWSLENVPassingMatches(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	for _, tc := range []struct {
		name string
		p    fakeProcess
	}{
		{"interop argv", fakeProcess{
			argv: []string{"/init", "/mnt/c/Users/u/.local/bin/claude.exe", "--session-id", "x"},
			exe:  "/init",
			env:  &processClaudeEnv{ConfigDir: work, ConfigDirSet: true, WSLENV: "CLAUDE_CONFIG_DIR/p:AGENTDECK_INSTANCE_ID"},
		}},
		{"exe argv0, any case", fakeProcess{
			argv: []string{"/mnt/c/Users/u/.local/bin/Claude.EXE"},
			env:  &processClaudeEnv{ConfigDir: work, ConfigDirSet: true, WSLENV: "AGENTDECK_INSTANCE_ID:CLAUDE_CONFIG_DIR/p"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{101: tc.p}})
			v := ProbeProcessAccount(probeInstance(home, "work"), 0)
			if !v.Known || !v.Match || v.PID != 101 || v.EffectiveConfigDir != work {
				t.Fatalf("verdict = %+v; want a known match under %s", v, work)
			}
		})
	}
}

func TestProbeProcessAccount_WSLExeWithoutWSLENVIsAMismatch(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	for _, tc := range []struct{ name, wslenv string }{
		{"not listed", "AGENTDECK_INSTANCE_ID"},
		// /u passes a variable only when WSL is started from Windows, never
		// into a Windows process started from WSL.
		{"listed with /u only", "CLAUDE_CONFIG_DIR/up:AGENTDECK_INSTANCE_ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
				101: {argv: []string{"/init", "/mnt/c/Users/u/.local/bin/claude.exe"}, exe: "/init",
					env: &processClaudeEnv{ConfigDir: work, ConfigDirSet: true, WSLENV: tc.wslenv}},
			}})
			v := ProbeProcessAccount(probeInstance(home, "work"), 0)
			if !v.Known || v.Match || v.EffectiveConfigDir != "" || v.EffectiveSource != ProcessAccountEffectiveWindowsDefault {
				t.Fatalf("verdict = %+v; want a known mismatch: the Windows process runs on its own default dir", v)
			}
		})
	}
}

// The Windows default dir seen from WSL is /mnt/<drive>/Users/<name>/.claude,
// and which Windows user the process runs as cannot be read from here.
func TestProbeProcessAccount_WSLExeOnAWindowsHomeExpectationIsUnknown(t *testing.T) {
	home, _, _ := probeAccountsFixture(t, "\n[profiles.windows.claude]\nconfig_dir = \"/mnt/c/Users/u/.claude\"\n")
	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
		101: {argv: []string{"/init", "/mnt/c/Users/u/.local/bin/claude.exe"}, exe: "/init", env: &processClaudeEnv{WSLENV: "AGENTDECK_INSTANCE_ID"}},
	}})
	v := ProbeProcessAccount(probeInstance(home, "windows"), 0)
	if v.Known || v.Reason != ProcessAccountWindowsDefault {
		t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountWindowsDefault)
	}
}

// Drives need not be mounted under /mnt: a Windows user's default dir under
// any automount root is just as unreadable from here.
func TestProbeProcessAccount_WSLExeOnAWindowsHomeUnderAnyMountRootIsUnknown(t *testing.T) {
	for _, dir := range []string{"/windir/c/Users/u/.claude", "/c/Users/u/.claude", "/mnt/win/d/Users/u/.claude"} {
		t.Run(dir, func(t *testing.T) {
			home, _, _ := probeAccountsFixture(t, fmt.Sprintf("\n[profiles.windows.claude]\nconfig_dir = %q\n", dir))
			installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
				101: {argv: []string{"/init", "/windir/c/Users/u/.local/bin/claude.exe"}, exe: "/init", env: &processClaudeEnv{WSLENV: "AGENTDECK_INSTANCE_ID"}},
			}})
			v := ProbeProcessAccount(probeInstance(home, "windows"), 0)
			if v.Known || v.Reason != ProcessAccountWindowsDefault {
				t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountWindowsDefault)
			}
		})
	}
}

// Two values the probe cannot read as a dir are unknown, each with its own
// reason, and never a match or a mismatch:
//   - WSLENV hands a Windows claude.exe CLAUDE_CONFIG_DIR without /p or /l,
//     so the process gets the Linux path itself, which Windows does not read
//     as that dir;
//   - the value in the WSL-side environment is written the Windows way (a
//     drive letter, or backslashes): Claude on Linux reads it as a relative
//     path, and which dir a Windows process makes of it cannot be told here.
//
// The reasons are written out, not named, because JSON readers see them.
func TestProbeProcessAccount_ValuesItCannotReadAsADirAreUnknown(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	windowsExe := func(value, wslenv string) fakeProcess {
		return fakeProcess{argv: []string{"/init", "/mnt/c/Users/u/.local/bin/claude.exe"}, exe: "/init",
			env: &processClaudeEnv{ConfigDir: value, ConfigDirSet: true, WSLENV: wslenv}}
	}
	native := func(value string) fakeProcess {
		return fakeProcess{argv: []string{"claude"}, exe: "/usr/local/bin/claude", env: envWith(value)}
	}
	for _, tc := range []struct {
		name   string
		p      fakeProcess
		reason string
	}{
		{"a Windows process handed the Linux path untranslated", windowsExe(work, "CLAUDE_CONFIG_DIR"), "wslenv_untranslated"},
		{"a Windows process handed it with the direction flag only", windowsExe(work, "AGENTDECK_INSTANCE_ID:CLAUDE_CONFIG_DIR/w"), "wslenv_untranslated"},
		{"a drive letter in a Linux process", native(`C:\Users\u\.claude-work`), "windows_form_config_dir"},
		{"a drive letter with forward slashes", native("C:/Users/u/.claude-work"), "windows_form_config_dir"},
		{"backslashes in a Linux process", native(`accounts\work`), "windows_form_config_dir"},
		{"a Windows-form value handed to a Windows process", windowsExe(`C:\Users\u\.claude-work`, "CLAUDE_CONFIG_DIR/p"), "windows_form_config_dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{101: tc.p}})
			v := ProbeProcessAccount(probeInstance(home, "work"), 0)
			if v.Known || v.Match || v.Reason != tc.reason || v.PID != 101 {
				t.Fatalf("verdict = %+v; want unknown %q for pid 101, neither a match nor a mismatch", v, tc.reason)
			}
		})
	}
}

// Claude takes CLAUDE_CONFIG_DIR as it got it: it expands no ~ and no $VAR,
// and trims nothing. The probe takes that value, only cleaned, so a value
// that names the expected dir only once expanded or trimmed is not that dir.
// An absolute one names another dir. A relative one (a leading ~, $VAR or
// blank) names a dir under Claude's working directory, which the probe does
// not read: unknown, and flagged. probeAccountsFixture puts the work
// account's dir at ~/accounts/work.
func TestProbeProcessAccount_ComparesTheValueAsClaudeGotIt(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	t.Setenv("PROBE_EMPTY", "")
	probe := func(t *testing.T, value string) ProcessAccountVerdict {
		t.Helper()
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
			101: {argv: []string{"claude"}, exe: "/usr/local/bin/claude", env: envWith(value)},
		}})
		return ProbeProcessAccount(probeInstance(home, "work"), 0)
	}
	t.Run("a variable set to nothing", func(t *testing.T) {
		value := work + "${PROBE_EMPTY}"
		v := probe(t, value)
		if !v.Known || v.Match || v.EffectiveConfigDir != filepath.Clean(value) {
			t.Fatalf("verdict = %+v; want a known mismatch on %q as Claude got it, not on %s", v, filepath.Clean(value), work)
		}
	})
	for _, tc := range []struct{ name, value string }{
		{"a tilde", "~/accounts/work"},
		{"a variable", "$HOME/accounts/work"},
		{"surrounding spaces", " " + work + " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := probe(t, tc.value)
			if v.Known || v.Reason != "relative_config_dir" || !ProcessAccountUnverified(v) || v.EffectiveConfigDir != filepath.Clean(tc.value) {
				t.Fatalf("verdict = %+v; want unknown (relative_config_dir) and flagged, on %q as Claude got it: a relative dir, not %s", v, filepath.Clean(tc.value), work)
			}
		})
	}
	t.Run("doubled and trailing slashes name the same dir", func(t *testing.T) {
		v := probe(t, strings.Replace(work, "/accounts/", "//accounts/", 1)+"/")
		if !v.Known || !v.Match || v.EffectiveConfigDir != work {
			t.Fatalf("verdict = %+v; want a known match on %s", v, work)
		}
	})
}

// A relative dir names a dir under the working directory of the process that
// reads it. The probe does not read Claude's, and resolving the dir from its
// own could land on the expected dir or miss it. So a relative value is the
// expected dir only when it is the very dir the session was launched with;
// any other relative value, or a relative launch dir that the process did not
// get as it is, is unknown (relative_config_dir) and flagged.
func TestProbeProcessAccount_ARelativeValueIsUnknown(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "\n[profiles.rel.claude]\nconfig_dir = \"accounts/work\"\n"+
		"\n[profiles.dotclaude.claude]\nconfig_dir = \".claude\"\n\n[profiles.homeclaude.claude]\nconfig_dir = \"u/.claude\"\n")
	probe := func(t *testing.T, account, value string) ProcessAccountVerdict {
		t.Helper()
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
			101: {argv: []string{"claude"}, exe: "/usr/local/bin/claude", env: envWith(value)},
		}})
		return ProbeProcessAccount(probeInstance(home, account), 0)
	}
	requireUnknown := func(t *testing.T, v ProcessAccountVerdict) {
		t.Helper()
		if v.Known || v.Match || v.Reason != "relative_config_dir" || !ProcessAccountUnverified(v) {
			t.Fatalf("verdict = %+v; want unknown (relative_config_dir) and flagged: a relative dir is not resolved from the probe's working directory", v)
		}
	}

	t.Run("a link from the probe's working directory to the expected dir", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(work, filepath.Join(dir, "acct")); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		requireUnknown(t, probe(t, "work", "acct"))
	})
	t.Run("the expected dir's path from the probe's working directory", func(t *testing.T) {
		t.Chdir(home)
		requireUnknown(t, probe(t, "work", "accounts/work"))
	})
	t.Run("a path that names nothing from the probe's working directory", func(t *testing.T) {
		t.Chdir(t.TempDir())
		requireUnknown(t, probe(t, "work", "accounts/work"))
	})
	t.Run("a relative launch dir and an absolute value", func(t *testing.T) {
		t.Chdir(home)
		requireUnknown(t, probe(t, "rel", work))
	})
	t.Run("the relative dir the session was launched with matches", func(t *testing.T) {
		t.Chdir(t.TempDir())
		for _, value := range []string{"accounts/work", "./accounts//work/"} {
			if v := probe(t, "rel", value); !v.Known || !v.Match || v.ExpectedConfigDir != "accounts/work" {
				t.Fatalf("got %q: verdict = %+v; want a known match on the very dir it was launched with", value, v)
			}
		}
	})
	t.Run("the default dir under an empty or relative HOME that reads like the launch dir", func(t *testing.T) {
		// The process got no CLAUDE_CONFIG_DIR, so it did not get the dir it
		// was launched with: its default dir only reads the same.
		for _, tc := range []struct{ account, home string }{{"dotclaude", ""}, {"homeclaude", "u"}} {
			installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
				101: {argv: []string{"claude"}, exe: "/usr/local/bin/claude", env: environOf("HOME=" + tc.home)},
			}})
			v := ProbeProcessAccount(probeInstance(home, tc.account), 0)
			want := filepath.Join(tc.home, ".claude")
			if v.ExpectedConfigDir != want || v.EffectiveConfigDir != want || v.EffectiveSource != ProcessAccountEffectiveDefault {
				t.Fatalf("HOME=%q: verdict = %+v; want the default dir %s, the same string as the launch dir", tc.home, v, want)
			}
			requireUnknown(t, v)
		}
	})
}

// A shell wrapper named claude is not Claude: its environment is the one it
// was started with, before it changed anything. Neither is an unrelated
// Windows program.
func TestProbeProcessAccount_OnlyClaudeItselfIsEvidence(t *testing.T) {
	home, work, personal := probeAccountsFixture(t, "")
	wrapper := fakeProcess{argv: []string{"/bin/bash", "/home/u/.local/bin/claude", "--session-id", "x"}, exe: "/usr/bin/bash", env: envWith(work)}
	cmdExe := fakeProcess{argv: []string{"/init", "/mnt/c/Windows/System32/cmd.exe"}, exe: "/init", env: envWith(work)}

	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(100, 101), procs: map[int]fakeProcess{100: wrapper, 101: cmdExe}})
	if v := ProbeProcessAccount(probeInstance(home, "work"), 0); v.Known || v.Reason != ProcessAccountNoClaudeProcess {
		t.Fatalf("verdict = %+v; want unknown %q: neither a wrapper nor cmd.exe is Claude", v, ProcessAccountNoClaudeProcess)
	}

	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(100, 102), procs: map[int]fakeProcess{
		100: wrapper,
		102: {argv: []string{"/init", "/mnt/c/Users/u/.local/bin/claude.exe"}, exe: "/init", env: &processClaudeEnv{ConfigDir: personal, ConfigDirSet: true}},
	}})
	if v := ProbeProcessAccount(probeInstance(home, "work"), 0); !v.Known || v.Match || v.PID != 102 {
		t.Fatalf("verdict = %+v; want the verdict of claude.exe (pid 102), not of its wrapper", v)
	}
}

// Claude Code run by node or bun, or a node process that renamed itself.
func TestProbeProcessAccount_ClaudeUnderARuntime(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	for _, argv := range [][]string{
		{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js", "--session-id", "x"},
		{"/usr/bin/node", "--no-warnings", "/home/u/.local/bin/claude"},
		{"bun", "/home/u/.bun/bin/claude"},
		{"claude", "", ""},
	} {
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{101: {argv: argv, env: envWith(work)}}})
		if v := ProbeProcessAccount(probeInstance(home, "work"), 0); !v.Known || !v.Match || v.PID != 101 {
			t.Fatalf("argv %q: verdict = %+v; want a known match on pid 101", argv, v)
		}
	}
	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{101: {argv: []string{"node", "/srv/app/server.js"}, env: envWith(work)}}})
	if v := ProbeProcessAccount(probeInstance(home, "work"), 0); v.Known {
		t.Fatalf("verdict = %+v; node running something else is not Claude", v)
	}
}

// Claude's own children (a subagent, a tool) can be named claude too. The
// session's Claude is the outermost one.
func TestProbeProcessAccount_OutermostClaudeWins(t *testing.T) {
	home, work, personal := probeAccountsFixture(t, "")
	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(100, 200), procs: map[int]fakeProcess{
		100: {argv: []string{"claude"}, env: envWith(work)},
		200: {argv: []string{"claude", "-p", "sub"}, env: envWith(personal)},
	}})
	if v := ProbeProcessAccount(probeInstance(home, "work"), 0); !v.Known || !v.Match || v.PID != 100 {
		t.Fatalf("verdict = %+v; want the outermost Claude (pid 100)", v)
	}
}

// Nothing explicit resolves: agent-deck exported no config dir, so there is
// nothing to hold the process to.
func TestProbeProcessAccount_AmbientGateIsUnknown(t *testing.T) {
	home := setupConductorTest(t)
	ft := &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{101: {argv: []string{"claude"}, env: &processClaudeEnv{}}}}
	installFakeProcessTable(t, ft)
	v := ProbeProcessAccount(probeInstance(home, ""), 0)
	if v.Known || v.Reason != ProcessAccountAmbient || v.ExpectedSource != ClaudeConfigSourceAmbient {
		t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountAmbient)
	}
	if ft.treeCalls != 0 {
		t.Fatalf("the pane tree was read %d time(s); an ambient session has nothing to compare", ft.treeCalls)
	}
}

// [claude].command is an alias that sets its own config dir, so agent-deck
// exports none (the #1822 F3 gate) and expects nothing. A per-session custom
// command is not that alias: agent-deck exports the dir in front of it.
func TestProbeProcessAccount_AliasCommandIsUnknown(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "\n[claude]\ncommand = \"cdw\"\n")
	installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{101: {argv: []string{"claude"}, env: envWith(work)}}})

	inst := probeInstance(home, "work")
	if v := ProbeProcessAccount(inst, 0); v.Known || v.Reason != ProcessAccountAliasCommand {
		t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountAliasCommand)
	}
	inst.Command = "my-claude-wrapper"
	if v := ProbeProcessAccount(inst, 0); !v.Known || !v.Match {
		t.Fatalf("verdict = %+v; a per-session custom command gets the export and is checked", v)
	}
}

func TestProbeProcessAccount_SessionsItCannotSeeAreUnknown(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	procs := map[int]fakeProcess{101: {argv: []string{"claude"}, env: envWith(work)}}
	cases := []struct {
		name   string
		alive  bool
		tree   func(int) ([]int, error)
		procs  map[int]fakeProcess
		adjust func(*Instance)
		reason string
	}{
		{"not a Claude tool", true, staticTree(101), procs, func(i *Instance) { i.Tool = "codex" }, ProcessAccountNotClaude},
		{"not running", false, staticTree(101), procs, nil, ProcessAccountNotRunning},
		{"remote", true, staticTree(101), procs, func(i *Instance) { i.SSHHost = "build-box" }, ProcessAccountRemote},
		{"sandboxed", true, staticTree(101), procs, func(i *Instance) { i.Sandbox = &SandboxConfig{Enabled: true} }, ProcessAccountSandboxed},
		{"no pane", true, func(int) ([]int, error) { return nil, fmt.Errorf("list-panes failed") }, procs, nil, ProcessAccountNoPane},
		{"environ unreadable", true, staticTree(101), map[int]fakeProcess{101: {argv: []string{"claude"}}}, nil, ProcessAccountEnvironUnreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installFakeProcessTable(t, &fakeProcessTable{alive: tc.alive, tree: tc.tree, procs: tc.procs})
			inst := probeInstance(home, "work")
			if tc.adjust != nil {
				tc.adjust(inst)
			}
			if v := ProbeProcessAccount(inst, 0); v.Known || v.Reason != tc.reason {
				t.Fatalf("verdict = %+v; want unknown %q", v, tc.reason)
			}
		})
	}

	t.Run("no procfs", func(t *testing.T) {
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: procs})
		processAccountProcFS = func() bool { return false }
		if v := ProbeProcessAccount(probeInstance(home, "work"), 0); v.Known || v.Reason != ProcessAccountNoProcFS {
			t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountNoProcFS)
		}
	})
}

// Right after a spawn the pane may still run a shell or a wrapper. The probe
// polls for at most wait and then answers unknown.
func TestProbeProcessAccount_NoClaudeWithinTheWaitIsUnknown(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	ft := &fakeProcessTable{alive: true, tree: staticTree(100), procs: map[int]fakeProcess{100: {argv: []string{"bash", "-c", "sleep 1"}, env: envWith(work)}}}
	installFakeProcessTable(t, ft)

	const wait = 300 * time.Millisecond
	start := time.Now()
	v := ProbeProcessAccount(probeInstance(home, "work"), wait)
	elapsed := time.Since(start)
	if v.Known || v.Reason != ProcessAccountNoClaudeProcess {
		t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountNoClaudeProcess)
	}
	if elapsed < wait || elapsed > 2*time.Second {
		t.Fatalf("returned after %v; want about %v", elapsed, wait)
	}
	if ft.treeCalls < 2 {
		t.Fatalf("pane tree read %d time(s); want it polled during the wait", ft.treeCalls)
	}
}

func TestProbeProcessAccount_FindsClaudeThatAppearsDuringTheWait(t *testing.T) {
	home, work, _ := probeAccountsFixture(t, "")
	ft := &fakeProcessTable{alive: true, procs: map[int]fakeProcess{
		100: {argv: []string{"bash", "-c", "exec claude"}, env: envWith(work)},
		101: {argv: []string{"claude"}, env: envWith(work)},
	}}
	ft.tree = func(call int) ([]int, error) {
		if call < 3 {
			return []int{100}, nil
		}
		return []int{100, 101}, nil
	}
	installFakeProcessTable(t, ft)

	start := time.Now()
	v := ProbeProcessAccount(probeInstance(home, "work"), 3*time.Second)
	if !v.Known || !v.Match || v.PID != 101 {
		t.Fatalf("verdict = %+v; want a known match on pid 101", v)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the probe kept waiting after the poll that found Claude")
	}
}

// A worker-scratch home mirrors the account's profile: the process runs under
// a generation dir, and its marker names the profile it mirrors.
func TestProbeProcessAccount_ScratchHomes(t *testing.T) {
	home, work, personal := probeAccountsFixture(t, "")
	mkGeneration := func(t *testing.T, root, name, source string) string {
		t.Helper()
		gen := filepath.Join(root, name)
		if err := os.MkdirAll(gen, 0o700); err != nil {
			t.Fatal(err)
		}
		if source != "" {
			if err := os.WriteFile(filepath.Join(gen, scratchSourceMarker), []byte(source+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return gen
	}
	probeWith := func(t *testing.T, inst *Instance, configDir string) ProcessAccountVerdict {
		t.Helper()
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{101: {argv: []string{"claude"}, env: envWith(configDir)}}})
		return ProbeProcessAccount(inst, 0)
	}

	t.Run("the prepared generation matches", func(t *testing.T) {
		inst := probeInstance(home, "work")
		gen := mkGeneration(t, WorkerScratchConfigDirFor(inst.ID), "generation-a1", work)
		inst.WorkerScratchConfigDir = gen
		if v := probeWith(t, inst, gen); !v.Known || !v.Match || v.ExpectedSource != ClaudeConfigSourceWorkerScratch ||
			v.ExpectedAccountSource != "account" {
			t.Fatalf("verdict = %+v; want a known match on the prepared scratch, which mirrors the record's account", v)
		}
	})
	t.Run("a reader that only knows the id matches through the marker", func(t *testing.T) {
		inst := probeInstance(home, "work")
		gen := mkGeneration(t, WorkerScratchConfigDirFor(inst.ID), "generation-b2", work)
		inst.WorkerScratchConfigDir = ""
		if v := probeWith(t, inst, gen); !v.Known || !v.Match {
			t.Fatalf("verdict = %+v; want a known match: the generation mirrors the work account", v)
		}
	})
	t.Run("a generation mirroring another account is a mismatch", func(t *testing.T) {
		inst := probeInstance(home, "work")
		gen := mkGeneration(t, WorkerScratchConfigDirFor(inst.ID), "generation-c3", personal)
		v := probeWith(t, inst, gen)
		if !v.Known || v.Match {
			t.Fatalf("verdict = %+v; want a known mismatch: the generation mirrors the personal account", v)
		}
		if strings.Join(v.EffectiveAccounts, ",") != "personal" {
			t.Fatalf("effective accounts = %q; want the account the scratch mirrors", v.EffectiveAccounts)
		}
	})
	t.Run("another session's scratch is a mismatch even when it mirrors the same account", func(t *testing.T) {
		inst := probeInstance(home, "work")
		if err := os.MkdirAll(WorkerScratchConfigDirFor(inst.ID), 0o700); err != nil {
			t.Fatal(err)
		}
		leaked := mkGeneration(t, WorkerScratchConfigDirFor("some-other-session"), "generation-d4", work)
		if v := probeWith(t, inst, leaked); !v.Known || v.Match {
			t.Fatalf("verdict = %+v; want a known mismatch: the process runs under another session's scratch", v)
		}
	})
	t.Run("a generation whose source cannot be told is unknown", func(t *testing.T) {
		inst := probeInstance(home, "work")
		gen := mkGeneration(t, WorkerScratchConfigDirFor(inst.ID), "generation-e5", "")
		if v := probeWith(t, inst, gen); v.Known || v.Reason != ProcessAccountScratchSourceUnknown {
			t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountScratchSourceUnknown)
		}
	})
	// A cross-harness target is launched with its account's own dir, the
	// plan's home, even when a scratch exists for its id: it still runs on the
	// account it was launched for.
	t.Run("the account's own dir matches while a scratch exists", func(t *testing.T) {
		inst := probeInstance(home, "work")
		mkGeneration(t, WorkerScratchConfigDirFor(inst.ID), "generation-f6", work)
		if v := probeWith(t, inst, work); !v.Known || !v.Match || v.ExpectedSource != ClaudeConfigSourceWorkerScratch {
			t.Fatalf("verdict = %+v; want a known match: the process runs on the work account's own dir", v)
		}
	})
}

// An expected dir that is empty names no dir, so it cannot prove a mismatch:
// whatever the process got, the verdict is unknown. A config_dir of blanks
// resolves, but cleans to nothing (the spawn exports the blanks as they are).
// Behind a worker scratch, the account dir the scratch mirrors cleans to
// nothing the same way.
func TestProbeProcessAccount_AnEmptyExpectationIsUnknown(t *testing.T) {
	home, _, personal := probeAccountsFixture(t, "\n[profiles.blank.claude]\nconfig_dir = \"   \"\n")
	probe := func(t *testing.T, inst *Instance) ProcessAccountVerdict {
		t.Helper()
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
			101: {argv: []string{"claude"}, exe: "/usr/local/bin/claude", env: envWith(personal)},
		}})
		return ProbeProcessAccount(inst, 0)
	}
	t.Run("a config_dir of blanks", func(t *testing.T) {
		v := probe(t, probeInstance(home, "blank"))
		if v.ExpectedSource != "account" || v.ExpectedConfigDir != "" {
			t.Fatalf("verdict = %+v; the case needs an account expectation that cleans to nothing", v)
		}
		if v.Known || v.Match || v.Reason == "" {
			t.Fatalf("verdict = %+v; want unknown with a reason, never a mismatch against no dir", v)
		}
	})
	t.Run("a scratch whose account dir is blanks", func(t *testing.T) {
		inst := probeInstance(home, "blank")
		if err := os.MkdirAll(WorkerScratchConfigDirFor(inst.ID), 0o700); err != nil {
			t.Fatal(err)
		}
		v := probe(t, inst)
		if v.ExpectedSource != ClaudeConfigSourceWorkerScratch || v.ExpectedConfigDir == "" {
			t.Fatalf("verdict = %+v; the case needs a worker-scratch expectation", v)
		}
		if v.Known || v.Match || v.Reason == "" {
			t.Fatalf("verdict = %+v; want unknown with a reason, never a mismatch against no account dir", v)
		}
	})
	// A Windows Claude that WSLENV gave no config dir runs on its Windows
	// default, which is a mismatch against a real dir but not against none.
	t.Run("a Windows Claude that got no config dir", func(t *testing.T) {
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
			101: {argv: []string{"/init", "/mnt/c/Users/u/.local/bin/claude.exe"}, exe: "/init", env: &processClaudeEnv{WSLENV: "AGENTDECK_INSTANCE_ID"}},
		}})
		v := ProbeProcessAccount(probeInstance(home, "blank"), 0)
		if v.ExpectedConfigDir != "" || v.EffectiveSource != ProcessAccountEffectiveWindowsDefault {
			t.Fatalf("verdict = %+v; the case needs a Windows process on its own default and an expectation that cleans to nothing", v)
		}
		if v.Known || v.Match || v.Reason == "" {
			t.Fatalf("verdict = %+v; want unknown with a reason, never a mismatch against no dir", v)
		}
	})
	// The case a blank config_dir really produces: the spawn exports the blanks
	// and Claude got exactly them. They name no dir, so they match nothing,
	// not even the expectation they came from.
	t.Run("a Claude that got the blanks", func(t *testing.T) {
		installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
			101: {argv: []string{"claude"}, exe: "/usr/local/bin/claude", env: envWith("   ")},
		}})
		v := ProbeProcessAccount(probeInstance(home, "blank"), 0)
		if v.ExpectedConfigDir != "" || v.EffectiveSource != ProcessAccountEffectiveFromEnv {
			t.Fatalf("verdict = %+v; the case needs a process that got CLAUDE_CONFIG_DIR and an expectation that cleans to nothing", v)
		}
		if v.Known || v.Match || v.Reason == "" {
			t.Fatalf("verdict = %+v; want unknown with a reason, neither a match nor a mismatch against no dir", v)
		}
	})
	// "." and "./" clean to ".", the dir Claude was started in. A blank launch
	// dir names no dir, so they are no match for it, although "" and "."
	// resolve to the same "." through symlinks.
	for _, c := range []struct{ name, got string }{
		{"a Claude that got a dot", "."},
		{"a Claude that got a dot and a slash", "./"},
	} {
		t.Run(c.name, func(t *testing.T) {
			installFakeProcessTable(t, &fakeProcessTable{alive: true, tree: staticTree(101), procs: map[int]fakeProcess{
				101: {argv: []string{"claude"}, exe: "/usr/local/bin/claude", env: envWith(c.got)},
			}})
			v := ProbeProcessAccount(probeInstance(home, "blank"), 0)
			if v.ExpectedSource != "account" || v.ExpectedConfigDir != "" || v.EffectiveSource != ProcessAccountEffectiveFromEnv || v.EffectiveConfigDir != "." {
				t.Fatalf("verdict = %+v; the case needs a process outside any scratch that got %q, and an expectation that cleans to nothing", v, c.got)
			}
			if v.Known || v.Match || v.Reason != ProcessAccountNoExpectedDir {
				t.Fatalf("verdict = %+v; want unknown with reason %q, never a match against no dir", v, ProcessAccountNoExpectedDir)
			}
		})
	}
}

func TestClassifyClaudeProcess(t *testing.T) {
	cases := []struct {
		argv    []string
		exe     string
		claude  bool
		windows bool
	}{
		{[]string{"claude", "--session-id", "x"}, "", true, false},
		{[]string{"/home/u/.local/bin/claude"}, "/home/u/.local/share/claude/versions/2.1.0", true, false},
		{[]string{"/init", "/mnt/c/Users/u/.local/bin/claude.exe", "--resume", "x"}, "/init", true, true},
		{[]string{"/init", `C:\Users\u\.local\bin\CLAUDE.exe`}, "", true, true},
		{[]string{"/mnt/c/Users/u/.local/bin/claude.exe"}, "", true, true},
		{[]string{"/init", "/mnt/c/Windows/System32/cmd.exe"}, "/init", false, true},
		{[]string{"/mnt/c/Program Files/Git/bin/git.exe", "status"}, "", false, true},
		{[]string{"/bin/bash", "/home/u/.local/bin/claude", "--session-id", "x"}, "/usr/bin/bash", false, false},
		{[]string{"bash", "-c", "exec claude"}, "/usr/bin/bash", false, false},
		{[]string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "/usr/bin/node", true, false},
		{[]string{"node", "--max-old-space-size=8192", "/home/u/.local/bin/claude"}, "", true, false},
		{[]string{"node", "/srv/app/server.js"}, "", false, false},
		// The value of a node or bun option that takes one is never the
		// script, however it is named.
		{[]string{"node", "--require", "/opt/bin/claude", "/opt/wrapper.js"}, "", false, false},
		{[]string{"node", "-r", "/home/u/.local/bin/claude", "/srv/app/server.js"}, "", false, false},
		{[]string{"node", "--import", "/home/u/.local/bin/claude", "/srv/app/server.mjs"}, "", false, false},
		{[]string{"node", "--loader", "/home/u/.local/bin/claude", "/srv/app/server.mjs"}, "", false, false},
		{[]string{"node", "--experimental-loader", "/home/u/.local/bin/claude", "/srv/app/server.mjs"}, "", false, false},
		{[]string{"bun", "--preload", "/home/u/.bun/bin/claude", "/srv/app/main.ts"}, "", false, false},
		{[]string{"bun", "--cwd", "/home/u/src/claude", "run", "x.ts"}, "", false, false},
		// So the script after such an option is the one that counts.
		{[]string{"node", "-r", "/opt/hook.js", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "", true, false},
		{[]string{"node", "--require", "/opt/hook.js", "/home/u/.local/bin/claude"}, "", true, false},
		{[]string{"bun", "--cwd", "/home/u/src", "/home/u/.bun/bin/claude"}, "", true, false},
		// An option written with = carries its own value.
		{[]string{"node", "--require=/opt/hook.js", "/home/u/.local/bin/claude"}, "", true, false},
		{[]string{"node", "--require=/opt/bin/claude", "/opt/wrapper.js"}, "", false, false},
		{[]string{"claude-dbx"}, "", false, false},
		{nil, "", false, false},
	}
	for _, tc := range cases {
		claude, windows := classifyClaudeProcess(tc.argv, tc.exe)
		if claude != tc.claude || (claude && windows != tc.windows) {
			t.Errorf("classifyClaudeProcess(%q, %q) = (claude %v, windows %v); want (%v, %v)", tc.argv, tc.exe, claude, windows, tc.claude, tc.windows)
		}
	}
}

func TestWSLENVPasses(t *testing.T) {
	for _, tc := range []struct {
		wslenv     string
		want       bool
		translated bool // as a path (/p) or a list of paths (/l)
	}{
		{"", false, false},
		{"AGENTDECK_INSTANCE_ID", false, false},
		{"CLAUDE_CONFIG_DIR", true, false},
		{"CLAUDE_CONFIG_DIR/p", true, true},
		{"CLAUDE_CONFIG_DIR/l", true, true},
		{"AGENTDECK_INSTANCE_ID:CLAUDE_CONFIG_DIR/p", true, true},
		{"CLAUDE_CONFIG_DIR/up", false, false},
		{"CLAUDE_CONFIG_DIR/u", false, false},
		{"CLAUDE_CONFIG_DIR/w", true, false},
		{"CLAUDE_CONFIG_DIR/wp", true, true},
		{"CLAUDE_CONFIG_DIRX/p", false, false},
	} {
		if got := wslenvPasses(tc.wslenv, "CLAUDE_CONFIG_DIR"); got != tc.want {
			t.Errorf("wslenvPasses(%q) = %v; want %v", tc.wslenv, got, tc.want)
		}
		if got := wslenvTranslatesPath(tc.wslenv, "CLAUDE_CONFIG_DIR"); got != tc.translated {
			t.Errorf("wslenvTranslatesPath(%q) = %v; want %v", tc.wslenv, got, tc.translated)
		}
	}
}

// The environ reader keeps the variables the probe needs, CLAUDE_CONFIG_DIR,
// WSLENV and HOME (Claude's default dir is under it), and nothing else.
func TestParseClaudeEnvironKeepsOnlyTheConfigVariables(t *testing.T) {
	env := parseClaudeEnviron([]byte("HOME=/home/u\x00API_TOKEN=s3cr3t-value\x00CLAUDE_CONFIG_DIR=/cfg/work\x00WSLENV=CLAUDE_CONFIG_DIR/p\x00"))
	if env.ConfigDir != "/cfg/work" || !env.ConfigDirSet || env.WSLENV != "CLAUDE_CONFIG_DIR/p" {
		t.Fatalf("parsed = %+v", env)
	}
	s := fmt.Sprintf("%+v", env)
	if strings.Contains(s, "s3cr3t") {
		t.Fatalf("parsed = %s; it kept a variable the probe does not need", s)
	}
	if !strings.Contains(s, "/home/u") {
		t.Fatalf("parsed = %s; it dropped HOME, which Claude's default dir is under", s)
	}
	if unset := parseClaudeEnviron([]byte("HOME=/home/u\x00")); unset.ConfigDirSet {
		t.Fatalf("parsed = %+v; CLAUDE_CONFIG_DIR was not set", unset)
	}
}

// The real /proc readers, against a child of this test. Closing its stdin
// ends it: nothing is signalled.
func TestProcReadersOnARealProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	cmd := exec.Command("cat", "-")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "CLAUDE_CONFIG_DIR=/cfg/work", "WSLENV=X:CLAUDE_CONFIG_DIR/p", "API_TOKEN=s3cr3t-value"}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	pid := cmd.Process.Pid

	// Start returns once the exec is under way, a moment before the kernel
	// fills in the new argv and environment: until then /proc shows an empty
	// command line. The probe polls through that window; so does this test.
	var argv []string
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		argv, err = readProcArgv(pid)
		if err != nil || len(argv) > 0 || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || len(argv) != 2 || filepath.Base(argv[0]) != "cat" || argv[1] != "-" {
		t.Fatalf("readProcArgv = %q, %v", argv, err)
	}
	if exe, err := readProcExe(pid); err != nil || exe == "" {
		t.Fatalf("readProcExe = %q, %v", exe, err)
	}
	env, err := readProcClaudeEnviron(pid)
	if err != nil || env.ConfigDir != "/cfg/work" || !env.ConfigDirSet || env.WSLENV != "X:CLAUDE_CONFIG_DIR/p" {
		t.Fatalf("readProcClaudeEnviron = %+v, %v", env, err)
	}
	if strings.Contains(fmt.Sprintf("%+v", env), "s3cr3t") {
		t.Fatalf("readProcClaudeEnviron = %+v; it kept a variable the probe does not need", env)
	}
	// The child runs as this test's effective user, so its home is that user's
	// in the passwd database, or none where that user has no entry.
	want, wantErr := "", error(nil)
	if u, err := user.LookupId(strconv.Itoa(os.Geteuid())); err == nil {
		want = u.HomeDir
	} else {
		wantErr = err
	}
	if home, err := readProcUserHome(pid); home != want || (err == nil) != (wantErr == nil) {
		t.Fatalf("readProcUserHome = %q, %v; want %q (lookup error %v)", home, err, want, wantErr)
	}
}

// The home node falls back to with no HOME is the effective user's (libuv
// looks up geteuid()): the second id on the Uid line of /proc/<pid>/status.
func TestProcessAccountUserHome_ReadsTheEffectiveUID(t *testing.T) {
	for _, tc := range []struct{ name, status, uid string }{
		{"the effective one of the four", "Name:\tclaude\nUid:\t1000\t1001\t1002\t1003\nGid:\t100\t100\t100\t100\n", "1001"},
		{"no Uid line", "Name:\tclaude\nGid:\t100\t100\t100\t100\n", ""},
		{"a Uid line with one id", "Uid:\t1000\n", ""},
		{"an id that is no uid", "Uid:\t1000\t-1\t1000\t1000\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid, err := procStatusEffectiveUID([]byte(tc.status))
			if uid != tc.uid || (err == nil) != (tc.uid != "") {
				t.Fatalf("procStatusEffectiveUID = %q, %v; want %q", uid, err, tc.uid)
			}
		})
	}
}

// judge holds a process in this session's worker scratch to the account dir
// the scratch mirrors, also when it runs in exactly the scratch the verdict
// expects: a scratch path names no account. A direct account dir is its own.
func TestProcessAccountJudge_ExactScratchMatchIsHeldToItsSource(t *testing.T) {
	home, work, personal := probeAccountsFixture(t, "")
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	const id = "judge-exact-scratch"
	root := WorkerScratchConfigDirFor(id)
	if !strings.HasPrefix(root, home+string(os.PathSeparator)) {
		t.Fatalf("scratch root %s is outside the test's temp dir %s", root, home)
	}
	layout := func(t *testing.T, dir, source string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if source != "" {
			if err := os.WriteFile(filepath.Join(dir, scratchSourceMarker), []byte(source+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	// The expected dir is the dir the process got: the spawner's case.
	judgeOn := func(expectedSource, expectedAccountDir, dir string) ProcessAccountVerdict {
		v := ProcessAccountVerdict{ExpectedConfigDir: dir, ExpectedSource: expectedSource}
		v.judge(id, cfg, expectedAccountDir, false, processClaudeEnv{ConfigDir: dir, ConfigDirSet: true})
		return v
	}

	t.Run("a generation that mirrors another account is a mismatch", func(t *testing.T) {
		gen := layout(t, filepath.Join(root, "generation-m1"), personal)
		v := judgeOn(ClaudeConfigSourceWorkerScratch, work, gen)
		if !v.Known || v.Match {
			t.Fatalf("verdict = %+v; want a known mismatch: the scratch mirrors personal, the record resolves to work", v)
		}
		if strings.Join(v.EffectiveAccounts, ",") != "personal" {
			t.Fatalf("effective accounts = %q; want personal", v.EffectiveAccounts)
		}
	})
	t.Run("a generation whose source cannot be told is unknown", func(t *testing.T) {
		gen := layout(t, filepath.Join(root, "generation-m2"), "")
		if v := judgeOn(ClaudeConfigSourceWorkerScratch, work, gen); v.Known || v.Reason != ProcessAccountScratchSourceUnknown {
			t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountScratchSourceUnknown)
		}
	})
	t.Run("a generation behind an account dir that names no dir is unknown", func(t *testing.T) {
		gen := layout(t, filepath.Join(root, "generation-m3"), work)
		if v := judgeOn(ClaudeConfigSourceWorkerScratch, "", gen); v.Known || v.Reason != ProcessAccountNoExpectedDir {
			t.Fatalf("verdict = %+v; want unknown %q", v, ProcessAccountNoExpectedDir)
		}
	})
	// A reader that loaded the session from storage expects the session root.
	t.Run("a scratch at the session root is held to its source", func(t *testing.T) {
		layout(t, root, personal)
		if v := judgeOn(ClaudeConfigSourceWorkerScratch, work, root); !v.Known || v.Match {
			t.Fatalf("verdict = %+v; want a known mismatch", v)
		}
	})
	t.Run("a generation that mirrors the record's account matches", func(t *testing.T) {
		gen := layout(t, filepath.Join(root, "generation-m4"), work)
		if v := judgeOn(ClaudeConfigSourceWorkerScratch, work, gen); !v.Known || !v.Match {
			t.Fatalf("verdict = %+v; want a known match", v)
		}
	})
	t.Run("a direct account dir is its own account", func(t *testing.T) {
		if v := judgeOn("account", work, work); !v.Known || !v.Match {
			t.Fatalf("verdict = %+v; want a known match", v)
		}
	})
}
