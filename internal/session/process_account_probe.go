package session

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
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
	// ProcessAccountLookTimedOut: no look at the pane returned within the
	// probe's bound, and no earlier look of this probe had: its look was given
	// up (a ps, pgrep, read of /proc or passwd lookup that hangs, or a walk the
	// bound cut short), or the pane's last look was still out. The pane may well
	// exist; what runs in it is not known.
	ProcessAccountLookTimedOut = "look_timed_out"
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
	// ProcessAccountNoHome: Claude runs on its default dir with no HOME in its
	// environment, and the passwd database has no home for the user it runs as
	// (no entry, or the lookup failed), so there is no home to put ~/.claude
	// under.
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
	// CLAUDE_CONFIG_DIR other than the dir it was launched with, it runs on its
	// default dir under an empty or relative home, or the dir it is held to is
	// relative. Claude reads a relative dir from its own working directory,
	// which the probe does not read, so the two cannot be compared.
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
	// ProcessAccountEffectiveDefault: unset, so Claude's default ~/.claude,
	// under the home node gives it: the HOME in its own environment, or with
	// none there, the home of the user it runs as in the passwd database.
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
// the Claude process or that process's environment, no look at the pane
// returned in time, or the process got a dir the probe cannot hold it to from
// here: a worker scratch whose account cannot be told, a dir handed to a
// Windows Claude untranslated, one written the Windows way, or a relative one.
// Every other unknown is by design (nothing to compare, or no way to compare
// from here), and a compared verdict is never unverified. Observers pass the
// verdict they may state (ObservedProcessAccount), so the account audit and
// the TUI flag the same sessions.
func ProcessAccountUnverified(v ProcessAccountVerdict) bool {
	if v.Known {
		return false
	}
	switch v.Reason {
	case ProcessAccountNoPane, ProcessAccountLookTimedOut, ProcessAccountNoClaudeProcess, ProcessAccountEnvironUnreadable,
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

// processClaudeEnv is all the probe keeps of a process's environment. For a
// Claude that got neither CLAUDE_CONFIG_DIR nor HOME, UserHome is the home of
// the user it runs as in the passwd database, the home node gives it then
// (processAccountUserHome, read in findClaudeProcess).
type processClaudeEnv struct {
	ConfigDir     string
	ConfigDirSet  bool
	WSLENV        string
	Home          string
	HomeSet       bool
	UserHome      string
	UserHomeFound bool
}

// processAccountPollInterval is how often the probe looks for Claude while it
// waits.
const processAccountPollInterval = 100 * time.Millisecond

// processAccountLookFloor is the least time a look at the pane gets before the
// probe gives it up (lookForClaude), also when the wait is shorter or has run
// out: reading the process tree and Claude's environment takes a moment even
// when nothing is wrong.
const processAccountLookFloor = 2 * time.Second

// processAccountCommandWaitDelay is the WaitDelay of the probe's ps and pgrep:
// once the look's context has ended and the command is killed, how long Wait
// waits on its pipes before it closes them.
const processAccountCommandWaitDelay = 100 * time.Millisecond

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
// on the server at a socket, shallowest first, within the context's deadline
// (claudePaneProcessTreePIDs).
var processAccountPaneTree = claudePaneProcessTreePIDs

// processAccountArgv, processAccountExe and processAccountEnviron read one
// process's argv, executable and config variables.
var processAccountArgv = readProcArgv

var processAccountExe = readProcExe

var processAccountEnviron = readProcClaudeEnviron

// processAccountUserHome reads the home of the user a process runs as from the
// passwd database (readProcUserHome).
var processAccountUserHome = readProcUserHome

// processAccountSys is the probe's view of the system for one look, taken from
// the vars above on the goroutine that starts the look. A look that is given up
// runs on with the functions it started with.
type processAccountSys struct {
	paneTree func(context.Context, *tmux.Session, string) ([]int, error)
	argv     func(int) ([]string, error)
	exe      func(int) (string, error)
	environ  func(int) (processClaudeEnv, error)
	userHome func(int) (string, error)
}

// claudeLook is what one look at a pane found (findClaudeProcess). cutShort
// says the look's context had ended when it returned with no Claude found:
// the bound may have killed its ps or pgrep, so what the walk found is not the
// pane's process tree.
type claudeLook struct {
	pid      int
	windows  bool
	env      processClaudeEnv
	reason   string
	final    bool
	cutShort bool
}

// lookResult says how a look ended (lookForClaude).
type lookResult int

const (
	// lookDone: the look returned by its bound.
	lookDone lookResult = iota
	// lookAbandoned: it did not, or its walk was cut short, and it was given
	// up.
	lookAbandoned
	// lookBusy: the pane's last look was still out, so none started.
	lookBusy
)

// processAccountLooks holds the panes that have a look out, by tmux socket and
// session name. A look that was given up stays out until it returns, and no
// other look at that pane starts meanwhile, so a pane that never answers holds
// one goroutine however often it is probed.
var processAccountLooks sync.Map

// processAccountLookContext gives a look the context its ps and pgrep run
// under, which ends at by (lookForClaude). A var so tests can end it before the
// look is given up.
var processAccountLookContext = func(by time.Time) (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.Background(), by)
}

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
// a wrapper's later changes are not in its own. Only CLAUDE_CONFIG_DIR,
// WSLENV and HOME are read, and, for a Claude with neither CLAUDE_CONFIG_DIR
// nor HOME, the home of the user it runs as in the passwd database, which node
// gives it as its home then.
//
// The verdict is unknown, never a failure, when there is nothing to compare or
// no way to look (see the ProcessAccount* reasons). wait bounds the time spent
// polling for the Claude process, every processAccountPollInterval; 0 looks
// once. Each look runs on a goroutine of its own and is given up as unknown at
// the end of the wait, or processAccountLookFloor after it started if that is
// later (lookForClaude), so the probe returns within about wait plus that
// floor even when ps, pgrep, a read of /proc or a passwd lookup hangs: for
// what an earlier look of the probe found, or ProcessAccountLookTimedOut. It
// reads tmux, /proc and the passwd database and changes nothing. The only
// processes it may stop are its own children that outlive their bound: a ps
// or pgrep at the end of its look, and a tmux client at the end of tmux's own
// timeout.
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

	sys := processAccountSys{
		paneTree: processAccountPaneTree,
		argv:     processAccountArgv,
		exe:      processAccountExe,
		environ:  processAccountEnviron,
		userHome: processAccountUserHome,
	}
	deadline := time.Now().Add(wait)
	lastReason := ""
	for {
		by := deadline
		if floor := time.Now().Add(processAccountLookFloor); floor.After(by) {
			by = floor
		}
		look, result := lookForClaude(sys, p.tmuxSession, p.tmuxSocket, by)
		switch result {
		case lookAbandoned:
			// Unknown, for what the last look that returned found, or, with
			// none returned yet, for the look that timed out: the pane may
			// exist, so it is not reported as one that could not be read.
			v.Reason = cmp.Or(lastReason, ProcessAccountLookTimedOut)
			return v
		case lookBusy:
			// As if this look had found what the last one did, or had timed
			// out.
			look = claudeLook{pid: v.PID, reason: cmp.Or(lastReason, ProcessAccountLookTimedOut)}
		}
		v.PID = look.pid
		if look.reason == "" {
			v.judge(p.id, cfg, expectedAccountDir, look.windows, look.env)
			return v
		}
		if look.final || !time.Now().Before(deadline) {
			v.Reason = look.reason
			return v
		}
		lastReason = look.reason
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
// very dir the process was launched with, as it got it in CLAUDE_CONFIG_DIR,
// matches it (sameDirAsWritten).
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
		// Claude's own default: ~/.claude under the home node's os.homedir()
		// gives it. That is the HOME in its own environment, which a wrapper or
		// another user can set to another dir than the deck's, taken as it is,
		// empty or relative too. With no HOME there, it is the home of the user
		// Claude runs as in the passwd database, as libuv looks it up. A home
		// that is empty or relative makes the dir relative, judged as such below.
		home, found := env.Home, env.HomeSet
		if !found {
			home, found = env.UserHome, env.UserHomeFound
		}
		if !found {
			v.Reason = ProcessAccountNoHome
			return
		}
		v.EffectiveConfigDir, v.EffectiveSource = filepath.Join(home, ".claude"), ProcessAccountEffectiveDefault
	}

	effectiveAccountDir, sourceKnown, inScratch := scratchAccountDir(id, v.EffectiveConfigDir)
	v.EffectiveAccounts = claudeAccountsWithConfigDir(cfg, effectiveAccountDir)
	switch {
	// A relative dir is the launch dir only as the very value the process got
	// in CLAUDE_CONFIG_DIR. Claude's default dir under an empty or relative
	// HOME is not that dir, even when it reads the same.
	case !inScratch && v.ExpectedConfigDir != "" && sameDirAsWritten(v.EffectiveConfigDir, v.ExpectedConfigDir) &&
		(filepath.IsAbs(v.EffectiveConfigDir) || v.EffectiveSource == ProcessAccountEffectiveFromEnv):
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

// lookForClaude looks at the Claude pane of the tmux session ts on the server at
// socket once (findClaudeProcess), on a goroutine of its own, and gives the
// look up at by. ps and pgrep run under a context that ends at by as well, so
// one that hangs is killed then. A look that returns once that context has
// ended, with no Claude found, is given up too: its walk may have stopped at the
// kill, so what it found is not the pane's process tree. A read of /proc cannot
// be cancelled: a look stuck in one is left to return when it can, and until it
// does the pane gets no other look (processAccountLooks).
func lookForClaude(sys processAccountSys, ts *tmux.Session, socket string, by time.Time) (claudeLook, lookResult) {
	key := socket + "\x00"
	if ts != nil {
		key += ts.Name
	}
	if _, busy := processAccountLooks.LoadOrStore(key, struct{}{}); busy {
		return claudeLook{}, lookBusy
	}
	ctx, cancel := processAccountLookContext(by)
	defer cancel()
	done := make(chan claudeLook, 1)
	go func() {
		var l claudeLook
		l.pid, l.windows, l.env, l.reason, l.final = findClaudeProcess(ctx, sys, ts, socket)
		l.cutShort = ctx.Err() != nil && (l.reason == ProcessAccountNoPane || l.reason == ProcessAccountNoClaudeProcess)
		processAccountLooks.Delete(key) // before the send: the next look finds the pane free
		done <- l
	}()
	timer := time.NewTimer(time.Until(by))
	defer timer.Stop()
	var got claudeLook
	select {
	case got = <-done:
	case <-timer.C:
		select {
		case got = <-done:
		default:
			return claudeLook{}, lookAbandoned
		}
	}
	if got.cutShort {
		return claudeLook{}, lookAbandoned
	}
	return got, lookDone
}

// findClaudeProcess reads the process tree of the Claude pane of the tmux
// session ts on the server at socket once, and returns the outermost Claude
// process with the config variables of its environment. A non-empty reason says
// what is missing; final says waiting cannot help.
func findClaudeProcess(ctx context.Context, sys processAccountSys, ts *tmux.Session, socket string) (pid int, windows bool, env processClaudeEnv, reason string, final bool) {
	pids, _ := sys.paneTree(ctx, ts, socket)
	if len(pids) == 0 {
		return 0, false, env, ProcessAccountNoPane, true
	}
	for _, p := range pids {
		argv, err := sys.argv(p)
		if err != nil {
			continue // gone since the tree was read
		}
		exe, _ := sys.exe(p)
		claude, win := classifyClaudeProcess(argv, exe)
		if !claude {
			continue
		}
		procEnv, err := sys.environ(p)
		if err != nil {
			return p, win, processClaudeEnv{}, ProcessAccountEnvironUnreadable, false
		}
		if !win && procEnv.ConfigDir == "" && !procEnv.HomeSet {
			// Claude runs on its default dir, and node gives it no HOME but
			// the home of its user in the passwd database (judge). Looked up
			// here, within the look's bound.
			if home, err := sys.userHome(p); err == nil {
				procEnv.UserHome, procEnv.UserHomeFound = home, true
			}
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

// parseClaudeEnviron keeps CLAUDE_CONFIG_DIR, WSLENV and HOME from a
// NUL-separated environment and drops everything else. The first of a
// repeated variable wins, as for getenv.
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
		case "HOME":
			if !env.HomeSet {
				env.Home, env.HomeSet = string(value), true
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
// is not the session's process. The tree is read within ctx
// (processTreeWithin).
func claudePaneProcessTreePIDs(ctx context.Context, ts *tmux.Session, socket string) ([]int, error) {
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
	return processTreeWithin(ctx, panePIDs, paneErr)
}

// processTreeWithin is paneProcessTreePIDs with ps and pgrep under ctx: the
// pane PIDs and every descendant, parents before their children, from one ps
// snapshot, or else from pgrep asked for each process's children. When ctx
// ends, the ps or pgrep running is killed (exec.CommandContext kills that one
// process, never a group), its pipes are closed at most
// processAccountCommandWaitDelay later, and no other is started: the PIDs found
// so far are returned with the error.
func processTreeWithin(ctx context.Context, panePIDs []int, paneErr error) ([]int, error) {
	procTable, psErr := commandWithin(ctx, "ps", "-eo", "pid=,ppid=").Output()
	if psErr == nil {
		pids, treeErr := collectProcessTreePIDsFromTable(panePIDs, procTable)
		if treeErr == nil {
			return pids, paneErr
		}
		psErr = treeErr
	}

	// Fallback for where ps output is unavailable or unexpected, as in
	// paneProcessTreePIDs: breadth first, so the PIDs found are the shallowest.
	var (
		pids     []int
		pgrepErr error
	)
	seen := make(map[int]bool)
	var queue []int
	for _, pid := range panePIDs {
		if !seen[pid] {
			seen[pid] = true
			queue = append(queue, pid)
		}
	}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			pids = append(pids, queue...) // found, their children not asked for
			pgrepErr = errors.Join(pgrepErr, err)
			break
		}
		parent := queue[0]
		queue = queue[1:]
		pids = append(pids, parent)
		childrenRaw, err := commandWithin(ctx, "pgrep", "-P", strconv.Itoa(parent)).Output()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
				continue // pgrep uses exit 1 when the process has no children.
			}
			pgrepErr = errors.Join(pgrepErr, fmt.Errorf("process account probe: pgrep children of %d: %w", parent, err))
			continue
		}
		children, parseErr := parsePositivePIDs(childrenRaw, "pgrep")
		pgrepErr = errors.Join(pgrepErr, parseErr)
		for _, child := range children {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	if pgrepErr != nil {
		pgrepErr = errors.Join(fmt.Errorf("process account probe: ps: %w", psErr), pgrepErr)
	}
	return pids, errors.Join(paneErr, pgrepErr)
}

// commandWithin is the probe's ps or pgrep: killed when ctx ends (only that
// process: os/exec's default Cancel), with processAccountCommandWaitDelay as
// its WaitDelay, so Wait never waits on its pipes past that.
func commandWithin(ctx context.Context, name string, args ...string) *exec.Cmd {
	// #nosec G204 -- name is "ps" or "pgrep", fixed by the callers, and the
	// arguments are fixed flags and strconv.Itoa(int), never external input.
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = processAccountCommandWaitDelay
	return cmd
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

// readProcUserHome returns the home of the user a process runs as, from the
// passwd database: the home node's os.homedir() falls back to when HOME is
// unset, which libuv looks up for the effective uid. A build without cgo reads
// /etc/passwd only.
func readProcUserHome(pid int) (string, error) {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return "", err
	}
	uid, err := procStatusEffectiveUID(status)
	if err != nil {
		return "", err
	}
	u, err := user.LookupId(uid)
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// procStatusEffectiveUID returns the effective uid from the Uid line of a
// /proc/<pid>/status, which lists the real, effective, saved and filesystem
// uids in that order.
func procStatusEffectiveUID(status []byte) (string, error) {
	for _, line := range strings.Split(string(status), "\n") {
		ids, ok := strings.CutPrefix(line, "Uid:")
		if !ok {
			continue
		}
		if fields := strings.Fields(ids); len(fields) >= 2 {
			if _, err := strconv.ParseUint(fields[1], 10, 32); err == nil {
				return fields[1], nil
			}
		}
		break
	}
	return "", errors.New("process account probe: no effective uid in the process status")
}
