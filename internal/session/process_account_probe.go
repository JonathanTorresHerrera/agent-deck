package session

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Reasons a process-account verdict is unknown. An unknown verdict is never a
// failure: it says the probe could not compare, and why.
const (
	// ProcessAccountNotClaude: the session's tool is not Claude-compatible.
	ProcessAccountNotClaude = "not_claude"
	// ProcessAccountAmbient: nothing explicit resolves, so agent-deck exports
	// no config dir and there is nothing to hold the process to.
	ProcessAccountAmbient = "ambient"
	// ProcessAccountAliasCommand: a [claude].command alias picks its own config
	// dir, so agent-deck exports none in front of it (the #1822 F3 gate).
	ProcessAccountAliasCommand = "alias_command"
	// ProcessAccountRemote: the process runs on another host (SSH).
	ProcessAccountRemote = "remote"
	// ProcessAccountSandboxed: the process runs inside a container.
	ProcessAccountSandboxed = "sandboxed"
	// ProcessAccountNoProcFS: process environments cannot be read here.
	ProcessAccountNoProcFS = "no_procfs"
	// ProcessAccountNotRunning: the session has no live tmux session.
	ProcessAccountNotRunning = "not_running"
	// ProcessAccountNoPane: the pane's process tree could not be read.
	ProcessAccountNoPane = "no_pane"
	// ProcessAccountNoClaudeProcess: no process in the pane was Claude itself
	// within the wait (a shell or a wrapper may still be starting it).
	ProcessAccountNoClaudeProcess = "no_claude_process"
	// ProcessAccountEnvironUnreadable: Claude's environment could not be read.
	ProcessAccountEnvironUnreadable = "environ_unreadable"
	// ProcessAccountWindowsDefault: a Windows Claude started from WSL got no
	// config dir and runs on its Windows default, and the expected dir is a
	// Windows default too; which Windows user's it is cannot be told from here.
	ProcessAccountWindowsDefault = "windows_default"
	// ProcessAccountScratchSourceUnknown: the process runs in this session's
	// worker scratch, but the profile the scratch mirrors cannot be told.
	ProcessAccountScratchSourceUnknown = "scratch_source_unknown"
	// ProcessAccountNoHome: Claude runs on its default dir and the home that
	// default is under cannot be resolved.
	ProcessAccountNoHome = "no_home"
	// ProcessAccountWSLENVUntranslated: WSLENV hands a Windows Claude started
	// from WSL CLAUDE_CONFIG_DIR without /p or /l, so it gets the Linux path
	// itself, which Windows does not read as that dir.
	ProcessAccountWSLENVUntranslated = "wslenv_untranslated"
	// ProcessAccountWindowsFormConfigDir: CLAUDE_CONFIG_DIR in the process's
	// WSL-side environment is written the Windows way (a drive letter or
	// backslashes). Claude on Linux reads it as a relative path, and which dir
	// a Windows process makes of it cannot be told from here.
	ProcessAccountWindowsFormConfigDir = "windows_form_config_dir"
	// ProcessAccountRelativeConfigDir: the process got a relative
	// CLAUDE_CONFIG_DIR other than the dir it was launched with, or the dir it
	// is held to is relative. Claude reads a relative dir from its own working
	// directory, which the probe does not read, so the two cannot be compared.
	ProcessAccountRelativeConfigDir = "relative_config_dir"
	// ProcessAccountNoExpectedDir: the dir agent-deck launches the session
	// with, or the account dir behind its worker scratch, cleans to nothing
	// (a config dir of only blanks), so there is no dir to hold the process
	// to.
	ProcessAccountNoExpectedDir = "no_expected_dir"
	// ProcessAccountExpectedFromEnv (observers only, ObservedProcessAccount):
	// the expected dir came from the observing process's own CLAUDE_CONFIG_DIR,
	// directly or as the account dir behind a worker scratch, which says
	// nothing about what the process that started the session exported.
	ProcessAccountExpectedFromEnv = "expected_from_env"
)

// Where the effective config dir of a Claude process comes from.
const (
	// ProcessAccountEffectiveFromEnv: CLAUDE_CONFIG_DIR in its environment.
	ProcessAccountEffectiveFromEnv = "env"
	// ProcessAccountEffectiveDefault: unset, so Claude's default ~/.claude.
	ProcessAccountEffectiveDefault = "default"
	// ProcessAccountEffectiveWindowsDefault: a Windows Claude started from WSL
	// that WSLENV gave no CLAUDE_CONFIG_DIR, so the Windows side's own default.
	ProcessAccountEffectiveWindowsDefault = "windows-default"
)

// ProcessAccountVerdict is the answer of ProbeProcessAccount. Known says the
// two dirs were compared; Match is meaningful only then, and Reason says why
// not otherwise. ExpectedConfigDir and ExpectedSource are what agent-deck
// launches the session with (SpawnClaudeConfigDirForInstance), and the
// accounts are the configured accounts whose config dir each one is (for a
// worker scratch, the account the scratch mirrors). EffectiveConfigDir is ""
// when the process runs on its Windows default. No other environment value is
// ever carried. ExpectedAccountSource is set for a worker-scratch expectation
// only: where the resolver found the account dir the scratch mirrors (a
// resolveClaudeConfigDir source, such as "account" or "env").
type ProcessAccountVerdict struct {
	Known                 bool     `json:"known"`
	Match                 bool     `json:"match"`
	Reason                string   `json:"reason,omitempty"`
	PID                   int      `json:"pid,omitempty"`
	ExpectedConfigDir     string   `json:"expected_config_dir"`
	ExpectedSource        string   `json:"expected_source"`
	ExpectedAccounts      []string `json:"expected_accounts,omitempty"`
	EffectiveConfigDir    string   `json:"effective_config_dir"`
	EffectiveSource       string   `json:"effective_source,omitempty"`
	EffectiveAccounts     []string `json:"effective_accounts,omitempty"`
	ExpectedAccountSource string   `json:"expected_account_source,omitempty"`
}

// Mismatch reports a definite mismatch: compared, and not the same dir.
func (v ProcessAccountVerdict) Mismatch() bool {
	return v.Known && !v.Match
}

// ObservedProcessAccount is v as an observer may state it. An observer is a
// process other than the one that started the session, such as the account
// audit or the TUI, and it formed v from its own environment. Where the
// expected dir came from the observer's own CLAUDE_CONFIG_DIR, directly
// (ExpectedSource "env") or as the account dir behind a worker scratch
// (ExpectedAccountSource "env"), it says nothing about what the process that
// started the session exported: a compared verdict becomes unknown, with
// ProcessAccountExpectedFromEnv. Any other verdict is returned as it is. The
// rule reads v alone, so every observer applies the same one.
func ObservedProcessAccount(v ProcessAccountVerdict) ProcessAccountVerdict {
	fromEnv := v.ExpectedSource == "env" ||
		(v.ExpectedSource == ClaudeConfigSourceWorkerScratch && v.ExpectedAccountSource == "env")
	if v.Known && fromEnv {
		v.Known, v.Match, v.Reason = false, false, ProcessAccountExpectedFromEnv
	}
	return v
}

// ProcessAccountUnverified reports a running session whose Claude process's
// config dir could not be verified. Either the probe could not read the pane,
// the Claude process or that process's environment, or the process got a dir
// the probe cannot hold it to from here: a worker scratch whose account cannot
// be told, a dir handed to a Windows Claude untranslated, one written the
// Windows way, or a relative one. Every other unknown is by design (nothing to
// compare, or no way to compare from here), and a compared verdict is never
// unverified. Observers pass the verdict they may state
// (ObservedProcessAccount), so the account audit and the TUI flag the same
// sessions.
func ProcessAccountUnverified(v ProcessAccountVerdict) bool {
	if v.Known {
		return false
	}
	switch v.Reason {
	case ProcessAccountNoPane, ProcessAccountNoClaudeProcess, ProcessAccountEnvironUnreadable,
		ProcessAccountScratchSourceUnknown, ProcessAccountWSLENVUntranslated, ProcessAccountWindowsFormConfigDir,
		ProcessAccountRelativeConfigDir:
		return true
	}
	return false
}

// Summary says in one line what the probe found.
func (v ProcessAccountVerdict) Summary() string {
	if !v.Known {
		return "not compared: " + v.Reason
	}
	if v.Match {
		return fmt.Sprintf("Claude (pid %d) runs %s, as launched", v.PID, v.runsOn())
	}
	return fmt.Sprintf("Claude (pid %d) runs %s, but agent-deck launched it with %s%s",
		v.PID, v.runsOn(), v.ExpectedConfigDir, accountsNote(v.ExpectedAccounts))
}

// runsOn says where a compared process runs, for Summary and the mismatch
// error: "on <dir> (<accounts>)". A process with no CLAUDE_CONFIG_DIR runs on
// Claude's default for its home, which is named with why. A Windows process
// that got none is named no dir: it may use a Windows-side setting that cannot
// be seen from here.
func (v ProcessAccountVerdict) runsOn() string {
	switch {
	case v.EffectiveSource == ProcessAccountEffectiveWindowsDefault || v.EffectiveConfigDir == "":
		return "with no config dir passed (no CLAUDE_CONFIG_DIR reached its Windows process, so it uses Claude's Windows default or a Windows-side setting)"
	case v.EffectiveSource == ProcessAccountEffectiveDefault:
		return fmt.Sprintf("on %s, Claude's default for its home (no CLAUDE_CONFIG_DIR, and %s)", v.EffectiveConfigDir, dirUsers(v.EffectiveAccounts))
	}
	return fmt.Sprintf("on %s%s", v.EffectiveConfigDir, accountsNote(v.EffectiveAccounts))
}

// dirUsers says which configured accounts use a dir, for runsOn.
func dirUsers(accounts []string) string {
	switch len(accounts) {
	case 0:
		return "no configured account uses that dir"
	case 1:
		return "account " + accounts[0] + " uses that dir"
	}
	return "accounts " + strings.Join(accounts, ", ") + " use that dir"
}

func accountsNote(accounts []string) string {
	return " (" + accountsLabel(accounts) + ")"
}

// accountsLabel names the configured accounts whose config dir a dir is.
func accountsLabel(accounts []string) string {
	switch len(accounts) {
	case 0:
		return "no configured account"
	case 1:
		return "account " + accounts[0]
	}
	return "accounts " + strings.Join(accounts, ", ")
}

// processClaudeEnv is all the probe keeps of a process's environment.
type processClaudeEnv struct {
	ConfigDir    string
	ConfigDirSet bool
	WSLENV       string
}

// processAccountPollInterval is how often the probe looks for Claude while it
// waits.
const processAccountPollInterval = 100 * time.Millisecond

// processAccountProbe is the probe the spawn paths and the audit call. A var so
// tests can supply verdicts without processes.
var processAccountProbe = ProbeProcessAccount

// SetProcessAccountProbeForTest replaces the probe for a test in another
// package and returns the function that restores it.
func SetProcessAccountProbeForTest(fn func(*Instance, time.Duration) ProcessAccountVerdict) func() {
	prev := processAccountProbe
	processAccountProbe = fn
	return func() { processAccountProbe = prev }
}

// The probe's view of the system. Vars so tests can describe processes
// without starting any.

// processAccountProcFS reports whether process environments can be read.
var processAccountProcFS = procFSReadable

// processAccountSessionAlive reports whether the session's tmux session exists.
var processAccountSessionAlive = tmuxSessionExists

// processAccountPaneTree lists the processes of a tmux session's Claude pane
// on the server at a socket, shallowest first (claudePaneProcessTreePIDs).
var processAccountPaneTree = claudePaneProcessTreePIDs

// processAccountArgv, processAccountExe and processAccountEnviron read one
// process's argv, executable and config variables.
var processAccountArgv = readProcArgv

var processAccountExe = readProcExe

var processAccountEnviron = readProcClaudeEnviron

// windowsDefaultClaudeDir matches a Windows user's default Claude dir as seen
// from WSL, under any automount root (/mnt/ by default, or a configured one).
// A wider match can only turn a verdict into unknown.
var windowsDefaultClaudeDir = regexp.MustCompile(`(?i)^(?:/[^/]+)*/[a-z]/users/[^/]+/\.claude$`)

// ProbeProcessAccount reports which Claude config dir the session's running
// Claude process really got, and whether it is the dir agent-deck launches the
// session with (SpawnClaudeConfigDirForInstance). Claude reads
// CLAUDE_CONFIG_DIR and falls back to ~/.claude; a wrapper between agent-deck
// and Claude can change or drop the variable, and nothing else notices.
//
// The process is found in the process tree of the session's Claude pane, the
// first pane of its first window (claudePaneProcessTreePIDs): the outermost
// process that is Claude itself (classifyClaudeProcess), never a wrapper,
// because /proc/<pid>/environ is the environment a process was exec'd with and
// a wrapper's later changes are not in its own. Only CLAUDE_CONFIG_DIR and
// WSLENV are read.
//
// The verdict is unknown, never a failure, when there is nothing to compare or
// no way to look (see the ProcessAccount* reasons). wait bounds the time spent
// polling for the Claude process, every processAccountPollInterval; 0 looks
// once. It reads tmux and /proc and changes nothing.
//
// It is PrepareProcessAccountProbe and then Observe, both on the calling
// goroutine, so it may be called only where Prepare may: on the goroutine that
// owns the session, since the tool and the command have writers that take no
// lock. To look at a session from another goroutine, prepare the probe on the
// session's own goroutine and observe on the other.
func ProbeProcessAccount(inst *Instance, wait time.Duration) ProcessAccountVerdict {
	return PrepareProcessAccountProbe(inst).Observe(wait)
}

// ProcessAccountProbe is a copy of what a probe of one session reads of the
// session, made by PrepareProcessAccountProbe. Observe probes from it alone.
// The zero value probes no session.
type ProcessAccountProbe struct {
	prepared    bool
	tool        string
	remote      bool
	sandboxed   bool
	id          string
	command     string
	scratch     string // the worker scratch this process prepared, if any
	fields      resolveFields
	tmuxSession *tmux.Session
	tmuxSocket  string
}

// PrepareProcessAccountProbe copies what ProbeProcessAccount reads of inst, so
// that Observe can probe on any goroutine. It does no I/O.
//
// Call it only on the goroutine that owns inst: the goroutine that spawned the
// session, the account audit's goroutine, or the TUI's UI goroutine. That is
// by design. The tool and the command have writers that take no lock
// (SetField and the harness switch), so the session's lock orders nothing
// against them. It still reads the tool, the command, the account and the
// title through their locked getters, for the writers that do take the lock,
// so it must not be called with that lock (mu) held. The id, the group path,
// the SSH host, the sandbox, the prepared scratch, and the tmux session and
// its socket are read as they are.
func PrepareProcessAccountProbe(inst *Instance) ProcessAccountProbe {
	if inst == nil {
		return ProcessAccountProbe{}
	}
	return ProcessAccountProbe{
		prepared:  true,
		tool:      inst.GetToolThreadSafe(),
		remote:    inst.IsSSH(),
		sandboxed: inst.IsSandboxed(),
		id:        inst.ID,
		command:   inst.GetCommandThreadSafe(),
		scratch:   inst.WorkerScratchConfigDir,
		fields: resolveFields{
			account:   inst.GetAccountThreadSafe(),
			title:     inst.GetTitleThreadSafe(),
			groupPath: inst.GroupPath,
		},
		tmuxSession: inst.GetTmuxSession(),
		tmuxSocket:  inst.TmuxSocketName,
	}
}

// Observe is ProbeProcessAccount for the session p was prepared from. It reads
// tmux, /proc and the config, and no field of the session, so it may run on any
// goroutine.
func (p ProcessAccountProbe) Observe(wait time.Duration) ProcessAccountVerdict {
	switch {
	case !p.prepared:
		return ProcessAccountVerdict{Reason: ProcessAccountNotRunning}
	case !IsClaudeCompatible(p.tool):
		return ProcessAccountVerdict{Reason: ProcessAccountNotClaude}
	case p.remote:
		return ProcessAccountVerdict{Reason: ProcessAccountRemote}
	case p.sandboxed:
		return ProcessAccountVerdict{Reason: ProcessAccountSandboxed}
	}
	opts := resolveOpts{fields: &p.fields}
	expected, source := spawnClaudeConfigDir(opts, p.id, p.scratch)
	v := ProcessAccountVerdict{ExpectedConfigDir: cleanConfigDir(expected), ExpectedSource: source}
	switch {
	case !processAccountSessionAlive(p.tmuxSession):
		v.Reason = ProcessAccountNotRunning
		return v
	case source == ClaudeConfigSourceAmbient:
		v.Reason = ProcessAccountAmbient
		return v
	case claudeConfigDirExportSkipped(p.command, p.fields.title, p.fields.groupPath):
		v.Reason = ProcessAccountAliasCommand
		return v
	case !processAccountProcFS():
		v.Reason = ProcessAccountNoProcFS
		return v
	}

	// A worker scratch is a mirror of an account's profile: what matters is
	// the account it mirrors, which is the dir the resolver lands on.
	expectedAccountDir := v.ExpectedConfigDir
	if source == ClaudeConfigSourceWorkerScratch {
		resolved, resolvedSource := resolveClaudeConfigDir(opts)
		expectedAccountDir = cleanConfigDir(resolved)
		v.ExpectedAccountSource = resolvedSource
	}
	cfg, _ := LoadUserConfig()
	v.ExpectedAccounts = claudeAccountsWithConfigDir(cfg, expectedAccountDir)

	deadline := time.Now().Add(wait)
	for {
		pid, windows, env, reason, final := findClaudeProcess(p.tmuxSession, p.tmuxSocket)
		v.PID = pid
		if reason == "" {
			v.judge(p.id, cfg, expectedAccountDir, windows, env)
			return v
		}
		if final || !time.Now().Before(deadline) {
			v.Reason = reason
			return v
		}
		pause := processAccountPollInterval
		if left := time.Until(deadline); left < pause {
			pause = left
		}
		time.Sleep(pause)
	}
}

// judge compares the config dir Claude really got with the expected one, for
// the session with this id. A process in this session's worker scratch is held
// to the account dir that scratch mirrors, also when it runs in exactly the
// scratch it was launched with: a scratch path names no account, and the
// record can resolve elsewhere after the scratch was built. Any other dir is
// its own account dir. An empty expected account dir names no dir, so it never
// proves a match or a mismatch: the verdict is then unknown. Neither does a
// relative dir, which Claude reads from its own working directory: only the
// very dir the process was launched with matches it (sameDirAsWritten).
func (v *ProcessAccountVerdict) judge(id string, cfg *UserConfig, expectedAccountDir string, windows bool, env processClaudeEnv) {
	// The value as Claude got it: Claude expands no ~ and no $VAR in it and
	// trims nothing, so neither does this. It is only cleaned below.
	value := ""
	if env.ConfigDirSet {
		value = env.ConfigDir
	}
	if windows && !wslenvPasses(env.WSLENV, "CLAUDE_CONFIG_DIR") {
		// WSL hands a Windows process only the variables WSLENV lists.
		value = ""
	}
	switch {
	case value != "" && windowsFormPath(value):
		// Neither a Linux dir nor one WSL translates: not compared.
		v.Reason = ProcessAccountWindowsFormConfigDir
		return
	case value != "" && windows && !wslenvTranslatesPath(env.WSLENV, "CLAUDE_CONFIG_DIR"):
		// The same string as the expected dir would name another dir on
		// Windows: not compared.
		v.Reason = ProcessAccountWSLENVUntranslated
		return
	case value != "":
		v.EffectiveConfigDir, v.EffectiveSource = filepath.Clean(value), ProcessAccountEffectiveFromEnv
	case windows:
		v.EffectiveConfigDir, v.EffectiveSource = "", ProcessAccountEffectiveWindowsDefault
		switch {
		case expectedAccountDir == "":
			v.Reason = ProcessAccountNoExpectedDir
		case windowsDefaultClaudeDir.MatchString(filepath.ToSlash(expectedAccountDir)):
			v.Reason = ProcessAccountWindowsDefault
		default:
			v.Known = true
		}
		return
	default:
		// Claude's own default. The home is this process's: the deck and the
		// panes it starts run as the same user.
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			v.Reason = ProcessAccountNoHome
			return
		}
		v.EffectiveConfigDir, v.EffectiveSource = filepath.Join(home, ".claude"), ProcessAccountEffectiveDefault
	}

	effectiveAccountDir, sourceKnown, inScratch := scratchAccountDir(id, v.EffectiveConfigDir)
	v.EffectiveAccounts = claudeAccountsWithConfigDir(cfg, effectiveAccountDir)
	switch {
	case !inScratch && v.ExpectedConfigDir != "" && sameDirAsWritten(v.EffectiveConfigDir, v.ExpectedConfigDir):
		v.Known, v.Match = true, true
	case !sourceKnown:
		v.Reason = ProcessAccountScratchSourceUnknown
	case expectedAccountDir == "":
		v.Reason = ProcessAccountNoExpectedDir
	case !filepath.IsAbs(effectiveAccountDir) || !filepath.IsAbs(expectedAccountDir):
		v.Reason = ProcessAccountRelativeConfigDir
	default:
		v.Known = true
		v.Match = sameConfigDir(effectiveAccountDir, expectedAccountDir)
	}
}

// sameDirAsWritten is sameConfigDir for dirs that may be relative. A relative
// dir names a dir under the working directory of the process that reads it,
// not the probe's, so it is the same dir only as the same cleaned string.
func sameDirAsWritten(a, b string) bool {
	if a == b {
		return true
	}
	return filepath.IsAbs(a) && filepath.IsAbs(b) && sameConfigDir(a, b)
}

// scratchAccountDir maps a config dir inside the worker scratch of the session
// with this id to the profile that scratch generation mirrors (its source
// marker, else the target of a mirror link). Any other dir is its own account
// dir. A scratch of another session is not mapped: a process running there
// runs in the wrong place whatever it mirrors. sourceKnown is false for a
// scratch whose source cannot be told. inScratch reports that dir is in this
// session's scratch, where only the source can prove an account. A relative
// dir is never taken for the scratch: it is not read from the probe's working
// directory.
func scratchAccountDir(id, dir string) (accountDir string, sourceKnown, inScratch bool) {
	if !filepath.IsAbs(dir) || !dirWithin(dir, WorkerScratchConfigDirFor(id)) {
		return dir, true, false
	}
	if data, err := os.ReadFile(filepath.Join(dir, scratchSourceMarker)); err == nil {
		if source := strings.TrimSpace(string(data)); source != "" {
			return cleanConfigDir(source), true, true
		}
	}
	if source := inferScratchSource(dir); source != "" {
		return cleanConfigDir(source), true, true
	}
	return dir, false, true
}

// dirWithin reports whether p is root or inside it, through symlinks.
func dirWithin(p, root string) bool {
	if p == "" || root == "" {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	root, p = filepath.Clean(root), filepath.Clean(p)
	return p == root || strings.HasPrefix(p, root+string(os.PathSeparator))
}

// claudeConfigDirExportSkipped mirrors the #1822 F3 gate of the spawn
// builders, for a session with this stored command, title and group path:
// agent-deck exports no CLAUDE_CONFIG_DIR in front of a [claude].command
// alias, which picks its own dir. The resume builder's predicate is used: it
// skips the export in every case the fresh builder does, and also for a stored
// fork command, so a skipped export is never compared.
func claudeConfigDirExportSkipped(command, title, groupPath string) bool {
	customCommand := command != "" && command != "claude" &&
		!commandHasToken(command, "--fork-session") &&
		!commandHasToken(command, "--session-id")
	return !customCommand && claudeCommandForSession(title, groupPath) != "claude"
}

// findClaudeProcess reads the process tree of the Claude pane of the tmux
// session ts on the server at socket once, and returns the outermost Claude
// process with the config variables of its environment. A non-empty reason says
// what is missing; final says waiting cannot help.
func findClaudeProcess(ts *tmux.Session, socket string) (pid int, windows bool, env processClaudeEnv, reason string, final bool) {
	pids, _ := processAccountPaneTree(ts, socket)
	if len(pids) == 0 {
		return 0, false, env, ProcessAccountNoPane, true
	}
	for _, p := range pids {
		argv, err := processAccountArgv(p)
		if err != nil {
			continue // gone since the tree was read
		}
		exe, _ := processAccountExe(p)
		claude, win := classifyClaudeProcess(argv, exe)
		if !claude {
			continue
		}
		procEnv, err := processAccountEnviron(p)
		if err != nil {
			return p, win, processClaudeEnv{}, ProcessAccountEnvironUnreadable, false
		}
		return p, win, procEnv, "", false
	}
	return 0, false, env, ProcessAccountNoClaudeProcess, false
}

// classifyClaudeProcess tells from a process's argv and executable whether it
// is Claude itself, and whether it is a Windows program started from WSL.
//
//   - WSL runs a Windows program through the interop proxy: the executable is
//     /init and argv is /init, the program's path, then its own argv.
//   - A Windows program is Claude only as claude.exe, any case.
//   - Otherwise argv[0] is claude (the native binary, or Node's process
//     title), or node or bun runs a claude script or the claude-code package.
//     The script is the first argument that is neither an option nor the
//     value of one (runtimeValueOptions).
//
// A shell script named claude is not Claude: its argv[0] is the shell.
func classifyClaudeProcess(argv []string, exe string) (claude, windows bool) {
	if len(argv) == 0 {
		return false, false
	}
	name, windows := argv[0], exe == "/init"
	if name == "/init" {
		if len(argv) < 2 {
			return false, true
		}
		name, windows = argv[1], true
	}
	base := pathBase(name)
	if strings.HasSuffix(strings.ToLower(base), ".exe") {
		return strings.EqualFold(base, "claude.exe"), true
	}
	if base == "claude" {
		return true, windows
	}
	if windows {
		return false, true
	}
	switch base {
	case "node", "nodejs", "bun":
		for i := 1; i < len(argv); i++ {
			arg := argv[i]
			if strings.HasPrefix(arg, "-") {
				if runtimeValueOptions[arg] {
					i++ // its value, never the script
				}
				continue
			}
			return pathBase(arg) == "claude" || strings.Contains(arg, "/@anthropic-ai/claude-code/"), false
		}
	}
	return false, false
}

// runtimeValueOptions are the node and bun options, before the script, whose
// value is the next argument: a module to preload or a loader, or bun's working
// directory. Written --opt=value, an option carries its own value.
var runtimeValueOptions = map[string]bool{
	"-r": true, "--require": true, "--import": true, "--loader": true, "--experimental-loader": true,
	"--preload": true, "--cwd": true,
}

// pathBase is the last element of a path written with / or \.
func pathBase(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// wslenvPasses reports whether WSLENV hands variable name to a Windows process
// started from WSL.
func wslenvPasses(wslenv, name string) bool {
	_, ok := wslenvEntry(wslenv, name)
	return ok
}

// wslenvTranslatesPath reports whether WSLENV hands variable name to a Windows
// process started from WSL as a path (/p) or a list of paths (/l), translated
// to a Windows path. Without either, the process gets the Linux value itself.
func wslenvTranslatesPath(wslenv, name string) bool {
	flags, ok := wslenvEntry(wslenv, name)
	return ok && strings.ContainsAny(flags, "pl")
}

// wslenvEntry returns the flags of the first WSLENV entry that hands variable
// name to a Windows process started from WSL. Entries are NAME/flags; /u alone
// means the other way only (Windows into WSL), /w restores this direction.
func wslenvEntry(wslenv, name string) (flags string, ok bool) {
	for _, entry := range strings.Split(wslenv, ":") {
		key, flags, _ := strings.Cut(entry, "/")
		if key == name && (!strings.Contains(flags, "u") || strings.Contains(flags, "w")) {
			return flags, true
		}
	}
	return "", false
}

// windowsFormPath reports whether a config dir value is written the Windows
// way: a drive letter and a colon, or any backslash.
func windowsFormPath(value string) bool {
	if strings.Contains(value, `\`) {
		return true
	}
	if len(value) < 2 || value[1] != ':' {
		return false
	}
	c := value[0] | 0x20 // lower case, for a letter
	return c >= 'a' && c <= 'z'
}

// parseClaudeEnviron keeps CLAUDE_CONFIG_DIR and WSLENV from a NUL-separated
// environment and drops everything else. The first of a repeated variable
// wins, as for getenv.
func parseClaudeEnviron(data []byte) processClaudeEnv {
	var env processClaudeEnv
	seenWSLENV := false
	for _, kv := range bytes.Split(data, []byte{0}) {
		key, value, ok := bytes.Cut(kv, []byte("="))
		if !ok {
			continue
		}
		switch string(key) {
		case "CLAUDE_CONFIG_DIR":
			if !env.ConfigDirSet {
				env.ConfigDir, env.ConfigDirSet = string(value), true
			}
		case "WSLENV":
			if !seenWSLENV {
				env.WSLENV, seenWSLENV = string(value), true
			}
		}
	}
	return env
}

func procFSReadable() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat("/proc/self/environ")
	return err == nil
}

func tmuxSessionExists(ts *tmux.Session) bool {
	return ts != nil && ts.Exists()
}

// claudePaneProcessTreePIDs lists the process tree of the Claude pane of the
// tmux session ts on the server at socket: the first pane of its first window,
// the pane a send to Claude types into (tmux.Session.PinForSend). A shell or
// another Claude that a person runs in another window or pane of the session
// is not the session's process.
func claudePaneProcessTreePIDs(ts *tmux.Session, socket string) ([]int, error) {
	if !tmuxSessionExists(ts) {
		return nil, errors.New("process account probe: tmux session is unavailable")
	}
	// Bounded: see tmux.OutputBounded. The = matches the session name exactly,
	// as tmux.Session.ProbePaneDead does, so a session that has just ended is
	// never read as another one whose name starts with it.
	out, err := tmux.OutputBounded(socket, "list-panes", "-t", "="+ts.Name+":^", "-F", "#{pane_pid}")
	if err != nil {
		return nil, fmt.Errorf("process account probe: list the Claude pane: %w", err)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	panePIDs, paneErr := parsePositivePIDs([]byte(first), "tmux pane")
	if len(panePIDs) == 0 {
		return nil, paneErr
	}
	return paneProcessTreePIDs(panePIDs, paneErr)
}

// readProcArgv reads /proc/<pid>/cmdline. A process that rewrote its title
// pads the rest with NULs, so trailing empty arguments are dropped.
func readProcArgv(pid int) ([]string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil, err
	}
	data = bytes.TrimRight(data, "\x00")
	if len(data) == 0 {
		return nil, nil
	}
	return strings.Split(string(data), "\x00"), nil
}

func readProcExe(pid int) (string, error) {
	return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
}

// readProcClaudeEnviron reads the environment a process was exec'd with and
// keeps only the config variables (parseClaudeEnviron).
func readProcClaudeEnviron(pid int) (processClaudeEnv, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return processClaudeEnv{}, err
	}
	return parseClaudeEnviron(data), nil
}
