package session

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/asheshgoplani/agent-deck/internal/procfd"
)

// Codex's shared app-server daemon (WO-DECK-CODEX-DELIVERY-01, root cause C,
// second path). Codex 0.161+ can serve every TUI of one CODEX_HOME from one
// app-server daemon. The first TUI starts it as its own child, so the daemon
// sits in that session's tmux pane tree, and it holds open the rollout and
// writer lock of every thread it serves: the host pane's own and each rider's.
// Rider panes hold none of their threads' files. The pane probes read open
// files to learn which thread a pane talks to, so the daemon's files must not
// read as the host pane's own.

// IsCodexAppServerArgv reports whether argv is Codex's app-server, the
// process that serves every TUI of one CODEX_HOME: any binary from the
// managed app-server-daemon package, whatever its name, or a Codex binary run
// as `codex app-server ...` or with --managed-daemon in command position.
// Prompt/data arguments never identify a daemon. Process ownership separately
// retains uncertainty when a package path appears outside a launcher position.
func IsCodexAppServerArgv(argv []string) bool {
	daemon, _ := CodexAppServerArgvKind(argv)
	return daemon
}

// CodexAppServerArgvKind also preserves uncertainty about an unsupported
// command prefix. Callers deciding whether to trust a pane's inherited
// environment must not turn that uncertainty into ordinary pane authority.
func CodexAppServerArgvKind(argv []string) (daemon, uncertain bool) {
	if len(argv) == 0 {
		return false, false
	}
	if codexDaemonPackagePath(argv[0]) {
		return true, false
	}
	if k := codexNodeScriptArgvIndex(argv); k >= 0 && codexDaemonPackagePath(argv[k]) {
		return true, false
	}
	k := codexPaneExecutableArgvIndex(argv)
	if k < 0 {
		// Notifications also support the Node codex launcher without a .js
		// suffix. This routing exclusion does not grant descriptor ownership.
		if script := codexNodeScriptArgvIndex(argv); script >= 0 {
			switch strings.ToLower(filepath.Base(argv[script])) {
			case "codex", "codex.exe":
				k = script
			}
		}
	}
	if k < 0 {
		// Unsupported Node options may hide the daemon's script position.
		// Withhold inherited environment authority without calling it an owner.
		return false, codexUnresolvedNodeLauncher(argv)
	}
	return codexDaemonCommandKind(argv[k+1:])
}

func codexDaemonPackagePath(arg string) bool {
	return strings.Contains(filepath.ToSlash(arg), "/app-server-daemon/")
}

func codexArgvHasPackageMarker(argv []string) bool {
	for _, arg := range argv {
		if codexDaemonPackagePath(arg) {
			return true
		}
	}
	return false
}

// IsCodexNativeArgv recognizes the supported native executable names. A name
// merely containing "codex" is not executable identity. Keep notification
// pane admission and daemon-command classification on this same boundary.
func IsCodexNativeArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch strings.ToLower(filepath.Base(argv[0])) {
	case "codex", "codex.exe":
		return true
	}
	return false
}

// Only command-position markers count. Once a positional command/prompt (such
// as resume's session ID and prompt) begins, its remaining text is data. Unknown
// leading options with daemon markers remain uncertain rather than pane-owned.
func codexDaemonCommandKind(args []string) (daemon, uncertain bool) {
	for k := 0; k < len(args); k++ {
		arg := args[k]
		switch arg {
		case "app-server", "--managed-daemon":
			return true, false
		case "--":
			return false, false
		case "serve":
			// Preserve the supported `codex serve --managed-daemon` form.
			continue
		case "-c", "--config", "-m", "--model", "-p", "--profile", "-s", "--sandbox",
			"-a", "--ask-for-approval", "-C", "--cd", "-i", "--image", "--enable", "--disable", "--listen":
			k++ // A value named app-server is still an option value.
			if k >= len(args) {
				return false, true
			}
			continue
		case "--yolo", "--dangerously-bypass-approvals-and-sandbox", "--full-auto", "--no-alt-screen", "--search", "--oss":
			continue
		}
		if strings.HasPrefix(arg, "--managed-daemon=") {
			return true, false
		}
		if option, _, ok := strings.Cut(arg, "="); ok {
			switch option {
			case "--config", "--model", "--profile", "--sandbox", "--ask-for-approval", "--cd", "--image", "--enable", "--disable", "--listen":
				continue
			}
		}
		if strings.HasPrefix(arg, "-") {
			for _, tail := range args[k+1:] {
				if tail == "app-server" || tail == "--managed-daemon" || strings.HasPrefix(tail, "--managed-daemon=") {
					return false, true
				}
			}
		}
		return false, false
	}
	return false, false
}

// Keep the existing executable-position rule for non-package processes:
// Codex itself, or its intact script immediately behind a launcher.
func codexExecutableArgvIndex(argv []string) int {
	for i := 0; i < len(argv) && i < 2; i++ {
		if strings.Contains(strings.ToLower(filepath.Base(argv[i])), "codex") {
			return i
		}
	}
	return -1
}

// ArgvFromPS rebuilds argv from ps output. ps joins arguments with spaces, so
// the executable is taken whole from comm (a full path on macOS, spaces
// included, as in "/Users/First Last/.codex/...") and only the remainder of
// args is split.
func ArgvFromPS(comm, args string) []string {
	comm, args = strings.TrimSpace(comm), strings.TrimSpace(args)
	if comm == "" {
		return strings.Fields(args)
	}
	rest := args
	if strings.HasPrefix(args, comm) {
		rest = args[len(comm):]
	} else if fields := strings.Fields(args); len(fields) > 0 {
		rest = strings.Join(fields[1:], " ")
	}
	return append([]string{comm}, strings.Fields(rest)...)
}

// ErrCodexPSArgvUncertain distinguishes lossy Codex command evidence from an
// unrelated unreadable process. Notification routing must retain this refusal.
var ErrCodexPSArgvUncertain = errors.New("codex process probe: uncertain ps argument boundaries")

// CodexArgvFromPS parses supplied columns; it cannot establish their coherence.
// It preserves the layout classifier's uncertainty when ps
// cannot reconstruct a Codex command. It does not claim intact argv: callers
// may only use its supported unambiguous layouts or retain this refusal.
func CodexArgvFromPS(comm, args string) ([]string, error) {
	if strings.TrimSpace(comm) == "" || strings.TrimSpace(args) == "" {
		return nil, ErrCodexPSArgvUncertain
	}
	if _, _, err := codexProcessPSKind(comm, args); err != nil {
		return nil, ErrCodexPSArgvUncertain
	}
	return ArgvFromPS(comm, args), nil
}

// codexPaneProcess is one live Codex process in a pane's tree. shared marks
// Codex's app-server daemon (IsCodexAppServerArgv).
type codexPaneProcess struct {
	pid    int
	shared bool
}

// codexPaneProcesses lists the pane's live Codex processes and marks the
// shared daemon among them. A non-nil error means the list may be
// incomplete. Test seam.
var codexPaneProcesses = (*Instance).collectCodexPaneProcesses

// codexProcessOpenFiles lists the paths one process holds open. Test seam.
var codexProcessOpenFiles = openFilesOfProcess

func openFilesOfProcess(pid int) ([]string, error) {
	if runtime.GOOS == "linux" {
		return procFDLinkTargets(pid)
	}
	return procfdOpenVnodePaths(pid)
}

// Pane ownership requires the executable itself, or a recognized Node launcher
// script. A tool reading a rollout under .codex must never acquire ownership
// from its arguments.
func codexPaneExecutableArgvIndex(argv []string) int {
	if len(argv) == 0 {
		return -1
	}
	if IsCodexNativeArgv(argv) {
		return 0
	}
	switch strings.ToLower(filepath.Base(argv[0])) {
	case "node", "nodejs":
		k := 1
		for k < len(argv) && argv[k] == "--enable-source-maps" {
			k++
		}
		if k < len(argv) && strings.EqualFold(filepath.Base(argv[k]), "codex.js") {
			return k
		}
	}
	return -1
}

// codexNodeScriptArgvIndex recognizes only the supported, intact Node layout.
// Once a script is identified, its data arguments cannot identify the launcher.
func codexNodeScriptArgvIndex(argv []string) int {
	if len(argv) == 0 {
		return -1
	}
	switch strings.ToLower(filepath.Base(argv[0])) {
	case "node", "nodejs":
		k := 1
		for k < len(argv) && argv[k] == "--enable-source-maps" {
			k++
		}
		if k < len(argv) && argv[k] != "" && !strings.HasPrefix(argv[k], "-") {
			return k
		}
	}
	return -1
}

// Unrecognized launcher layouts remain uncertain, not proof that Codex is absent.
func codexUnresolvedNodeLauncher(argv []string) bool {
	if len(argv) == 0 || codexNodeScriptArgvIndex(argv) >= 0 {
		return false
	}
	switch strings.ToLower(filepath.Base(argv[0])) {
	case "node", "nodejs":
		return codexArgvHasPackageMarker(argv) || strings.Contains(strings.ToLower(strings.Join(argv[1:], " ")), "codex")
	}
	return false
}

// Package daemons need not contain "codex" in either their home or binary name.
// Only executable/script positions identify a shared process. A broader
// package-marker match remains an exclusion, never shared evidence itself.
func codexProcessArgvKind(argv []string) (codex, shared bool) {
	if len(argv) == 0 {
		return false, false
	}
	if codexDaemonPackagePath(argv[0]) {
		return true, true
	}
	if script := codexNodeScriptArgvIndex(argv); script >= 0 && codexDaemonPackagePath(argv[script]) {
		return true, true
	}
	k := codexPaneExecutableArgvIndex(argv)
	// Retain the existing daemon-flag admission positions. A layout with
	// options before a non-package script remains unresolved for daemon use.
	if k >= 0 && k < 2 {
		if daemon, _ := codexDaemonCommandKind(argv[k+1:]); daemon {
			return true, true
		}
	}
	return k >= 0, false
}

// Intact argv can still name an unsupported launcher. A conservative daemon
// marker without confirmed identity excludes its files and makes the probe
// incomplete; it must never turn a reader into shared bootstrap authority.
func codexProcessIntactArgvKind(argv []string) (codex, shared bool, err error) {
	codex, shared = codexProcessArgvKind(argv)
	if shared {
		return codex, shared, nil
	}
	if IsCodexAppServerArgv(argv) || codexArgvHasPackageMarker(argv) || codexUnresolvedNodeLauncher(argv) {
		return false, false, errors.New("codex process probe: incomplete argv launcher identity")
	}
	if k := codexPaneExecutableArgvIndex(argv); k >= 0 {
		if daemon, uncertain := codexDaemonCommandKind(argv[k+1:]); daemon || uncertain {
			return false, false, errors.New("codex process probe: incomplete argv launcher identity")
		}
	}
	if script := codexNodeScriptArgvIndex(argv); script >= 0 && codexPaneExecutableArgvIndex(argv) < 0 {
		if IsCodexNativeArgv(argv[script : script+1]) {
			// The extensionless Node launcher is recognized for routing but
			// cannot establish descriptor ownership or a complete exclusion.
			return false, false, errors.New("codex process probe: incomplete argv launcher identity")
		}
		return false, false, nil // A known unrelated script's data is not executable identity.
	}
	if codexExecutableArgvIndex(argv) < 0 &&
		strings.Contains(strings.ToLower(strings.Join(argv, " ")), "codex") {
		for _, arg := range argv {
			if arg == "app-server" || arg == "--managed-daemon" || strings.HasPrefix(arg, "--managed-daemon=") {
				return false, false, errors.New("codex process probe: incomplete argv launcher identity")
			}
		}
	}
	return codex, false, nil
}

// codexPSExecutableBoundaryKnown checks only the displayed executable boundary,
// not whether separate process observations belong to the same exec generation.
// A full comm path can recover a spaced argv[0]. With only a basename or an
// argv alias, retain uncertainty if another path fragment can end that name.
func codexPSExecutableBoundaryKnown(comm, args string) bool {
	comm, args = strings.TrimSpace(comm), strings.TrimSpace(args)
	if rest, ok := strings.CutPrefix(args, comm); ok && strings.ContainsRune(comm, '/') {
		if rest == "" || strings.TrimLeftFunc(rest, unicode.IsSpace) != rest {
			return true
		}
	}
	fields := strings.Fields(args)
	name := filepath.Base(comm)
	if len(fields) == 0 || !strings.EqualFold(filepath.Base(fields[0]), name) {
		return false
	}
	for _, field := range fields[1:] {
		if strings.ContainsRune(field, '/') && strings.EqualFold(filepath.Base(field), name) {
			return false
		}
	}
	return true
}

// ps loses argument boundaries. comm can recover a spaced executable, but
// not a launcher's script or a native daemon command embedded in one prompt.
// Only a confirmed package executable independently identifies a shared daemon.
func codexProcessPSKind(comm, args string) (codex, shared bool, err error) {
	if strings.TrimSpace(args) == "" {
		// An executable name alone cannot distinguish an interactive owner from
		// a daemon whose command text was unavailable.
		return false, false, errors.New("codex process probe: incomplete ps launcher arguments")
	}
	if IsCodexNativeArgv([]string{strings.TrimSpace(comm)}) && !codexDaemonPackagePath(strings.TrimSpace(comm)) &&
		!codexPSExecutableBoundaryKnown(comm, args) {
		return false, false, errors.New("codex process probe: incomplete ps executable boundary")
	}
	argv := ArgvFromPS(comm, args)
	if len(argv) > 0 {
		switch strings.ToLower(filepath.Base(argv[0])) {
		case "node", "nodejs":
			// Even ordinary `node .../codex.js resume` is indistinguishable
			// from a single spaced script path in ps output. Only intact argv
			// can establish Node script ownership; comm proves the runtime only.
			if strings.Contains(strings.ToLower(args), "codex") || codexArgvHasPackageMarker(argv) {
				return false, false, errors.New("codex process probe: incomplete ps launcher arguments")
			}
		}
	}
	if IsCodexNativeArgv(argv) && !codexDaemonPackagePath(strings.TrimSpace(comm)) && codexPSValueMayHideDaemon(argv[1:]) {
		return false, false, errors.New("codex process probe: incomplete ps option boundaries")
	}
	codex, shared, err = codexProcessIntactArgvKind(argv)
	if err != nil {
		return false, false, errors.New("codex process probe: incomplete ps launcher arguments")
	}
	if !codex && strings.Contains(strings.ToLower(filepath.Base(strings.TrimSpace(comm))), "codex") {
		// An unsupported Codex-like kernel image is not proof of absence.
		// Exact native images and confirmed package executables were accepted
		// above; an unrelated process mentioning Codex only in its data is not
		// affected by this executable-only guard.
		return false, false, errors.New("codex process probe: incomplete ps executable identity")
	}
	if shared && !codexDaemonPackagePath(strings.TrimSpace(comm)) {
		// `codex "app-server --listen unix://"` and a real app-server
		// invocation have the same ps text. comm proves the native image,
		// not these argument boundaries; neither can grant shared authority.
		return false, false, errors.New("codex process probe: incomplete ps launcher arguments")
	}
	return codex, shared, nil
}

// A value-taking prefix option may contain spaces that ps cannot preserve.
// A later marker might be the real daemon command after that single value,
// even when the split value looks like a positional command. Stop at a known
// positional command only when no earlier value has made its boundary lossy.
func codexPSValueMayHideDaemon(args []string) bool {
	for k := 0; k < len(args); k++ {
		arg := args[k]
		value := false
		switch arg {
		case "-c", "--config", "-m", "--model", "-p", "--profile", "-s", "--sandbox",
			"-a", "--ask-for-approval", "-C", "--cd", "-i", "--image", "--enable", "--disable", "--listen":
			value = true
		case "serve", "--yolo", "--dangerously-bypass-approvals-and-sandbox", "--full-auto", "--no-alt-screen", "--search", "--oss":
			continue
		}
		if option, _, ok := strings.Cut(arg, "="); ok {
			switch option {
			case "--config", "--model", "--profile", "--sandbox", "--ask-for-approval", "--cd", "--image", "--enable", "--disable", "--listen":
				value = true
			}
		}
		if !value {
			return false
		}
		for _, tail := range args[k+1:] {
			if tail == "app-server" || tail == "--managed-daemon" || strings.HasPrefix(tail, "--managed-daemon=") {
				return true
			}
		}
		if !strings.Contains(arg, "=") {
			k++
		}
	}
	return false
}

// codexProcessPSProbe classifies supplied PS layout fixtures. It does not
// establish a coherent production observation. Both layout results need comm: args
// may contain only a basename, or an overwritten argv[0], hiding a package
// executable. Missing comm must not certify that the pane is cold.
func codexProcessPSProbe(args string, readComm func() ([]byte, error)) (codex, shared bool, err error) {
	comm, commErr := readComm()
	if commErr != nil || strings.TrimSpace(string(comm)) == "" {
		return false, false, errors.New("codex process probe: incomplete ps executable identity")
	}
	return codexProcessPSKind(string(comm), args)
}

// Intact argv identifies the supported launch layout, but argv[0] is writable.
// Confirm the kernel image before granting ownership. Node needs both a known
// runtime image and the intact script position; ps cannot supply that position.
// The injected read is a synthetic test seam, never an alternate authority.
func codexProcessProcKind(raw []byte, readExecutable func() (string, error)) (codex, shared bool, err error) {
	argv := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	return codexProcessNativeArgvKind(argv, readExecutable)
}

func codexProcessNativeArgvKind(argv []string, readExecutable func() (string, error)) (codex, shared bool, err error) {
	if len(argv) == 0 || argv[0] == "" {
		return false, false, errors.New("codex process probe: incomplete executable identity")
	}
	codex, shared, err = codexProcessIntactArgvKind(argv)
	if err != nil {
		return false, false, err
	}
	executable, readErr := readExecutable()
	if readErr != nil || !filepath.IsAbs(executable) || strings.HasSuffix(executable, " (deleted)") {
		return false, false, errors.New("codex process probe: incomplete executable identity")
	}
	image := strings.ToLower(filepath.Base(executable))
	launcher := strings.ToLower(filepath.Base(argv[0]))
	if launcher == "node" || launcher == "nodejs" {
		if codexDaemonPackagePath(executable) || (image != "node" && image != "nodejs") {
			return false, false, errors.New("codex process probe: incomplete executable identity")
		}
		return codex, shared, nil
	}
	if codex {
		if codexDaemonPackagePath(argv[0]) {
			if codexDaemonPackagePath(executable) {
				return true, true, nil
			}
		} else if image == "codex" || image == "codex.exe" {
			return true, shared || codexDaemonPackagePath(executable), nil
		}
		return false, false, errors.New("codex process probe: incomplete executable identity")
	}
	if codexDaemonPackagePath(executable) || strings.Contains(image, "codex") || image == "node" || image == "nodejs" {
		return false, false, errors.New("codex process probe: incomplete executable identity")
	}
	return false, false, nil
}

// An empty argv is incomplete unless the kernel confirms an exited zombie.
// This exclusion grants no ownership and reads neither its executable nor FDs.
func codexProcessProcProbe(raw []byte, readExecutable func() (string, error), readStatus func() ([]byte, error)) (codex, shared bool, err error) {
	if strings.Trim(string(raw), "\x00") != "" {
		return codexProcessProcKind(raw, readExecutable)
	}
	status, statusErr := readStatus()
	if statusErr == nil && codexProcStatusIsZombie(status) {
		return false, false, nil
	}
	return false, false, errors.New("codex process probe: incomplete executable identity")
}

func codexProcStatusIsZombie(status []byte) bool {
	if len(status) == 0 || len(status) > 16*1024 || status[len(status)-1] != '\n' {
		return false
	}
	lines := strings.Split(strings.TrimSuffix(string(status), "\n"), "\n")
	if len(lines) > 128 {
		return false
	}
	seen := false
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "State:" {
			continue
		}
		if seen || len(fields) != 3 || fields[1] != "Z" || fields[2] != "(zombie)" {
			return false
		}
		seen = true
	}
	return seen
}

// codexProcessKind reads a process's command line once and reports whether
// it is a Codex process and whether it is the shared app-server daemon.
//
// Patch 53: the command line comes from /proc instead of one `ps -p` fork per
// process. The probe runs with the instance lock held, and at ~20 ms a fork a
// 31-process pane tree cost ~650 ms of every status pass it landed in.
// /proc/<pid>/cmdline is NUL-separated argv, the same text `ps -o args=`
// prints. Darwin uses its bounded native argv/image adapter; other platforms
// retain unsupported-observer uncertainty.
func codexProcessKind(pid int) (codex, shared bool, err error) {
	if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		return codexProcessProcProbe(raw, func() (string, error) {
			return os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
		}, func() ([]byte, error) {
			file, err := os.Open("/proc/" + strconv.Itoa(pid) + "/status")
			if err != nil {
				return nil, err
			}
			defer file.Close()
			return io.ReadAll(io.LimitReader(file, 16*1024+1))
		})
	} else if errors.Is(err, os.ErrNotExist) && procFSAvailable() {
		return false, false, fmt.Errorf("codex process probe: inspect pid %d: %w", pid, err)
	}
	if runtime.GOOS == "darwin" {
		command, err := procfd.ProcessCommand(pid)
		if err != nil {
			return false, false, fmt.Errorf("codex process probe: native command uncertain: %w", err)
		}
		return codexProcessNativeArgvKind(command.Args, func() (string, error) { return command.Executable, nil })
	}
	return codexProcessPSFallback(func(field string) ([]byte, error) {
		// #nosec G204 -- fixed ps binary, integer PID and the fixed fields below.
		out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", field).Output()
		if field == "args=" && err != nil {
			return nil, fmt.Errorf("codex process probe: inspect pid %d: %w", pid, err)
		}
		return out, err
	})
}

// codexProcessPSFallback is the production fallback admission boundary.
// Its injected field reader permits synthetic controls without a process scan.
func codexProcessPSFallback(_ func(string) ([]byte, error)) (codex, shared bool, err error) {
	// Separate PS columns cannot bind argv and image to one exec generation.
	// Refuse before reading either column; an unsupported observer is neither
	// ownership evidence nor proof that a pane is cold.
	return false, false, ErrCodexPSArgvUncertain
}

// codexSharedDaemonEvidence picks, from the files a shared app-server daemon
// in the pane's tree holds open, the ones that may confirm this pane's stored
// status binding. They never supply current identity for a switch, runtime
// home selection or native-resume verification. The rules, in order:
//
//   - The pane's own Codex processes are the authority on its thread: when
//     they hold a conversation's rollout or writer lock, nothing the daemon
//     holds counts.
//   - A daemon serving several conversations says nothing about which one
//     this pane talks to, so none of them counts.
//   - The daemon's one conversation can only confirm this instance's existing
//     binding, and never a thread another live session claims. An empty own
//     snapshot is not proof of absence: a writer may open its lock immediately
//     afterward. Shared files therefore never create or move a binding.
//
// own is what the pane's other Codex processes hold open; shared is what the
// daemon holds open. The result is the subset of shared that counts.
// Production callers hold i.mu; do not acquire it again in the status path.
func (i *Instance) codexSharedDaemonEvidence(own, shared []string) []string {
	bound := strings.TrimSpace(i.CodexSessionID)
	if len(shared) == 0 || bound == "" {
		return nil
	}
	home := i.getCodexHomeDir()
	lockDir := codexWriterLockDir(home)
	for _, path := range own {
		// Config can change after the pane starts. An own writer lock outside
		// the current home still takes precedence over shared daemon files;
		// metadata in the recomputed home cannot establish that lock's origin.
		// Withhold shared evidence rather than infer a different process home.
		if codexThreadWriterLockPathRE.MatchString(path) && !strings.HasPrefix(path, lockDir) {
			return nil
		}
		if codexRolloutFileID(path) != "" && !codexPathInSessions(strings.TrimSuffix(path, " (deleted)"), home) {
			return nil
		}
		if id := codexOpenFileThreadInHome(path, home); id != "" && codexConversationFile(path, id, home) {
			return nil
		}
	}
	byThread := map[string][]string{}
	for _, path := range shared {
		if codexRolloutFileID(path) != "" && !codexPathInSessions(strings.TrimSuffix(path, " (deleted)"), home) {
			return nil
		}
		if id := codexOpenFileThreadInHome(path, home); id != "" && codexConversationFile(path, id, home) {
			byThread[id] = append(byThread[id], path)
		}
	}
	if len(byThread) != 1 {
		return nil
	}
	for id, files := range byThread {
		if id != bound {
			return nil
		}
		if cachedCodexPeerIDs(i)[id] {
			return nil
		}
		return files
	}
	return nil
}

// codexWriterLockDir is home's thread-writer-locks directory, symlinks
// resolved, with a trailing separator.
func codexWriterLockDir(home string) string {
	lockDir := filepath.Join(ExpandPath(home), "thread-writer-locks")
	if resolved, err := filepath.EvalSymlinks(lockDir); err == nil {
		lockDir = resolved
	}
	return lockDir + string(filepath.Separator)
}

// codexOpenFileThread names the thread an open file belongs to: a rollout's
// thread, or the thread of a writer lock under lockDir. Other files name none.
func codexOpenFileThread(path, lockDir string) string {
	if id := extractCodexSessionIDFromPath(path); id != "" {
		return id
	}
	// A resolved writer-lock directory need not retain its original name.
	// Require its exact identity before accepting a validated lock filename;
	// a prefix match must not admit nested or same-prefix foreign directories.
	if canonicalDir(filepath.Dir(path)) == canonicalDir(lockDir) {
		return codexWriterLockFileID(path)
	}
	return ""
}

// A descriptor resolves a symlinked sessions directory to its physical name.
// Filename-only identity is allowed only inside the resolved target directory;
// normal /sessions/ paths retain their identity for cross-home conflict checks.
func codexRolloutThreadInHome(path, home string) string {
	if id := extractCodexSessionIDFromPath(path); id != "" {
		return id
	}
	id := codexRolloutFileID(path)
	if id == "" || !codexPathInSessions(path, home) {
		return ""
	}
	return id
}

func codexRolloutFileID(path string) string {
	path = strings.TrimSuffix(path, " (deleted)")
	name := "/sessions/alias/" + filepath.Base(path)
	match := codexSessionIDPathPatternRE.FindStringSubmatch(name)
	if len(match) == 2 && match[0] == name {
		return match[1]
	}
	return ""
}

func codexPathInSessions(path, home string) bool {
	dir := canonicalDir(filepath.Join(ExpandPath(home), "sessions"))
	relative, err := filepath.Rel(dir, canonicalDir(path))
	return err == nil && !filepath.IsAbs(relative) && relative != "." && relative != ".." &&
		!strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func codexOpenFileThreadInHome(path, home string) string {
	if id := codexRolloutThreadInHome(path, home); id != "" {
		return id
	}
	return codexOpenFileThread(path, codexWriterLockDir(home))
}

// Keep the existing UUID grammar without requiring the resolved directory to
// retain its original name. Matching the whole filename rejects suffix data.
func codexWriterLockFileID(path string) string {
	name := "/thread-writer-locks/" + filepath.Base(path)
	if match := codexThreadWriterLockPathRE.FindStringSubmatch(name); len(match) == 2 && match[0] == name {
		return match[1]
	}
	return ""
}

// Only matching-ID metadata can positively exclude an observed child rollout.
// Its filename is used for exclusion, never as authority to admit a user thread
// outside the selected home's resolved sessions tree.
func codexKnownChildRollout(path string) bool {
	id := codexRolloutFileID(path)
	if id == "" {
		return false
	}
	head, ok := readCodexRolloutHead(path)
	return ok && head.ID == id && (head.Exec || head.Subagent)
}

// codexConversationFile reports whether an open rollout or writer lock of
// thread id belongs to a conversation: not a subagent thread and not a
// `codex exec` run. A rollout is judged by its own head, a lock by the
// thread's flushed rollout. A thread whose metadata cannot be read yet (a
// fresh composer holds only its lock; a rollout mid-write) counts, so it can
// never hide a second conversation.
func codexConversationFile(path, id, home string) bool {
	rollout := path
	if codexRolloutThreadInHome(path, home) == "" {
		lockHome := home
		dir := filepath.Dir(path)
		if canonicalDir(dir) != canonicalDir(codexWriterLockDir(home)) {
			if filepath.Base(dir) != "thread-writer-locks" {
				return true // A resolved lock of unknown origin cannot be excluded.
			}
			lockHome = filepath.Dir(dir)
		}
		rollout = codexRolloutPathInHome(id, lockHome)
		if rollout == "" || !codexPathInSessions(rollout, lockHome) {
			return true // An escaped metadata alias cannot exclude this lock.
		}
	}
	// Metadata can exclude evidence only when this actual file names the
	// observed ID. The ID-only cache cannot establish its home or provenance.
	head, ok := readCodexRolloutHead(rollout)
	if !ok || head.ID != id {
		return true
	}
	return !head.Exec && !head.Subagent
}

// codexPaneExists reports whether the instance's tmux pane exists. Test seam.
var codexPaneExists = func(i *Instance) bool { return i.tmuxSession != nil && i.tmuxSession.Exists() }

// codexPaneMayRunCodex reports whether Codex may be running in the
// instance's pane: a Codex process was found there, or the pane exists but
// its process tree could not be read in full.
func codexPaneMayRunCodex(inst *Instance) bool {
	pids, err := codexPaneProcessPIDs(inst)
	if len(pids) > 0 {
		return true
	}
	return err != nil && codexPaneExists(inst)
}

// codexDiskMovesRefused remembers, per instance, the last disk-scan
// candidate a live pane kept it from moving to, so the lifecycle log records
// each refusal once instead of on every status pass.
var codexDiskMovesRefused sync.Map // instance ID -> candidate thread

func noteCodexDiskMoveRefused(inst *Instance, candidate string) {
	noteCodexDiskMoveRefusedWith(inst, candidate, WriteSessionIDLifecycleEvent)
}

func noteCodexDiskMoveRefusedWith(inst *Instance, candidate string, write func(SessionIDLifecycleEvent) error) {
	if prev, ok := codexDiskMovesRefused.Load(inst.ID); ok && prev == candidate {
		return
	}
	if err := write(SessionIDLifecycleEvent{
		InstanceID: inst.ID, Tool: inst.Tool, Action: "reject", Source: "disk_scan",
		OldID: inst.CodexSessionID, Candidate: candidate, Reason: "live_pane_disk_move",
	}); err == nil {
		codexDiskMovesRefused.Store(inst.ID, candidate)
	}
}

// collectCodexPaneProcesses returns the pane tree's Codex processes, each
// classified from one read of its command line.
func (i *Instance) collectCodexPaneProcesses() ([]codexPaneProcess, error) {
	pids, probeErr := i.collectTmuxPaneProcessTreePIDs()
	procs := make([]codexPaneProcess, 0, len(pids))
	for _, pid := range pids {
		codex, shared, err := codexProcessKind(pid)
		if err != nil {
			probeErr = errors.Join(probeErr, err)
			continue
		}
		if codex {
			procs = append(procs, codexPaneProcess{pid: pid, shared: shared})
		}
	}
	return procs, probeErr
}
