package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Which session a Codex notify belongs to (WO-DECK-CODEX-DELIVERY-01, root
// cause C). Codex 0.161+ runs turns in an app-server daemon shared per
// CODEX_HOME. The first TUI in a home spawns it, so every notify the daemon
// fires carries that TUI's AGENTDECK_INSTANCE_ID and CODEX_SESSION_ID, for
// every TUI riding it. The parent process of the notify tells the two cases
// apart:
//
//   - pane: an interactive Codex process. Its environment is its own pane's,
//     so the env instance is the session running the thread, including after
//     /new or /resume in that pane.
//   - daemon: Codex's shared app-server. Its environment names whichever TUI
//     started it and says nothing about the thread. Only the session store
//     can: the event goes to the one session bound to the thread, or nowhere.
//   - unconfirmed: a Codex-like executable has an unsupported name, or PS
//     evidence is incomplete. It may be a daemon, so it requires a stored
//     binding, without env fallback.
//   - unknown: a non-PS parent observation failed or the parent is not Codex. The store
//     decides when it can; otherwise the event keeps its old destination
//     without evidence, so it can bootstrap an unbound session but never move
//     a bound one.
//
// The decision is written into the record (codex_thread_evidence) so that no
// reader has to probe processes on every status sweep; see
// internal/session/codex_thread_evidence.go for the reader side.
type codexNotifySource int

const (
	codexNotifyFromUnknown codexNotifySource = iota
	codexNotifyFromPane
	codexNotifyFromDaemon
	codexNotifyFromUnconfirmed
)

func (s codexNotifySource) String() string {
	switch s {
	case codexNotifyFromPane:
		return "pane"
	case codexNotifyFromDaemon:
		return "daemon"
	case codexNotifyFromUnconfirmed:
		return "unconfirmed"
	default:
		return "unknown"
	}
}

// codexNotifyProcs is the slice of the process table the classifier reads.
// Test seam.
var codexNotifyProcs = struct {
	parent func() int
	argv   func(pid int) ([]string, error)
	ppid   func(pid int) (int, error)
}{os.Getppid, processArgv, processParentPID}

// codexNotifySourceOf classifies the running notify by its parent. Test seam.
var codexNotifySourceOf = classifyCodexNotifySource

// classifyCodexNotifySource walks up from the notify's parent through
// wrappers such as env or sh to the first Codex process. Incomplete PS
// observations are unconfirmed; other read errors, a non-Codex parent or
// a chain longer than a few wrappers are unknown.
func classifyCodexNotifySource() codexNotifySource {
	pid := codexNotifyProcs.parent()
	for hop := 0; hop < 4 && pid > 1; hop++ {
		argv, err := codexNotifyProcs.argv(pid)
		if errors.Is(err, session.ErrCodexPSArgvUncertain) {
			return codexNotifyFromUnconfirmed
		}
		if err != nil || len(argv) == 0 {
			return codexNotifyFromUnknown
		}
		daemon, uncertain := session.CodexAppServerArgvKind(argv)
		switch {
		case uncertain:
			return codexNotifyFromUnconfirmed
		case daemon:
			return codexNotifyFromDaemon
		case isCodexArgv(argv):
			return codexNotifyFromPane
		case strings.Contains(strings.ToLower(filepath.Base(argv[0])), "codex"):
			// A renamed native executable may run the shared daemon. This
			// substring only withholds trust; it never proves pane ownership.
			return codexNotifyFromUnconfirmed
		case !isNotifyWrapperArgv(argv):
			return codexNotifyFromUnknown
		}
		next, err := codexNotifyProcs.ppid(pid)
		if err != nil {
			if errors.Is(err, session.ErrCodexPSArgvUncertain) {
				return codexNotifyFromUnconfirmed
			}
			return codexNotifyFromUnknown
		}
		pid = next
	}
	return codexNotifyFromUnknown
}

// isCodexArgv reports whether the process is the Codex executable itself.
// Only the supported native names at argv[0] count, matching the daemon
// classifier. An interpreter running a script whose name mentions codex
// (`python3 codex_bridge.py`) is a wrapper of unknown provenance, not a pane.
func isCodexArgv(argv []string) bool {
	return session.IsCodexNativeArgv(argv)
}

// isCodexAppServerArgv reports whether argv is Codex's app-server
// (session.IsCodexAppServerArgv). The pane probes use the same test, so the
// notify writer and the readers agree on which process is the daemon.
func isCodexAppServerArgv(argv []string) bool {
	return session.IsCodexAppServerArgv(argv)
}

// isNotifyWrapperArgv reports whether argv is a program that may sit between
// Codex and the notify command without being its source.
func isNotifyWrapperArgv(argv []string) bool {
	switch filepath.Base(argv[0]) {
	case "env", "sh", "bash", "dash", "zsh", "fish", "nice", "nohup", "timeout", "stdbuf", "setsid":
		return true
	}
	return false
}

// processArgv reads /proc argv when available; unsupported PS fallback is uncertain.
func processArgv(pid int) ([]string, error) {
	if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if len(args) == 1 && args[0] == "" {
			return nil, errors.New("empty cmdline")
		}
		return args, nil
	} else if _, statErr := os.Stat("/proc/self/cmdline"); statErr == nil {
		return nil, err
	}
	return codexNotifyPSFallback(func(field string) ([]byte, error) {
		// #nosec G204 -- fixed ps command, integer PID, and the two fields below.
		return exec.Command("ps", "-p", strconv.Itoa(pid), "-o", field).Output()
	})
}

// codexNotifyPSFallback is the production fallback admission boundary.
// The field reader is a synthetic seam, never an independent source of authority.
func codexNotifyPSFallback(_ func(string) ([]byte, error)) ([]string, error) {
	// Unsupported PS observations must reach binding-only routing, never the
	// pane or unknown paths that can trust an inherited environment.
	return nil, session.ErrCodexPSArgvUncertain
}

// codexNotifyReadPS is a synthetic layout reader, not production admission.
// A failed PS observation is not a complete unrelated-process observation.
// Keep that distinction through classification so inherited environment IDs
// cannot bypass the stored-owner requirement when either read fails.
func codexNotifyReadPS(read func(string) ([]byte, error)) ([]string, error) {
	comm, err := read("comm=")
	if err != nil {
		return nil, errors.Join(session.ErrCodexPSArgvUncertain, err)
	}
	args, err := read("args=")
	if err != nil {
		return nil, errors.Join(session.ErrCodexPSArgvUncertain, err)
	}
	return codexNotifyArgvFromPS(string(comm), string(args))
}

// Preserve ps provenance before the general parent classifier sees the argv.
func codexNotifyArgvFromPS(comm, args string) ([]string, error) {
	return session.CodexArgvFromPS(comm, args)
}

// argvFromPS rebuilds argv from ps output (session.ArgvFromPS).
func argvFromPS(comm, args string) []string {
	return session.ArgvFromPS(comm, args)
}

// processParentPID reads a process's parent pid: /proc/<pid>/stat on Linux
// (split after the last ')' since the command name may hold spaces or
// parens), ps elsewhere.
func processParentPID(pid int) (int, error) {
	if data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		idx := strings.LastIndexByte(string(data), ')')
		if idx < 0 {
			return 0, errors.New("malformed /proc stat")
		}
		fields := strings.Fields(string(data[idx+1:]))
		if len(fields) < 2 {
			return 0, errors.New("short /proc stat")
		}
		return strconv.Atoi(fields[1])
	}
	return codexNotifyParentFromPS(func() ([]byte, error) {
		// #nosec G204 -- "ps" is a fixed binary; the only argument is strconv.Itoa(int).
		return exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "ppid=").Output()
	})
}

// A failed parent observation must retain PS provenance just like argv reads.
func codexNotifyParentFromPS(read func() ([]byte, error)) (int, error) {
	out, err := read()
	if err != nil {
		return 0, errors.Join(session.ErrCodexPSArgvUncertain, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 0 {
		return 0, errors.Join(session.ErrCodexPSArgvUncertain, err)
	}
	return pid, nil
}

// codexThreadLookup reads which sessions the stores bind a thread to. Test
// seam.
var codexThreadLookup = session.LookupCodexThreadBindings

// codexNotifyRoute is where one notify event is filed (instanceID, with the
// evidence the writer had for the thread), or, with an empty instanceID, why
// it is dropped.
type codexNotifyRoute struct {
	instanceID string
	evidence   string
	reason     string
}

// routeCodexNotify picks the instance a turn event belongs to. envID is the
// notify's AGENTDECK_INSTANCE_ID; threadFromPayload says whether threadID
// came from the payload rather than the inherited CODEX_SESSION_ID; cwd is
// the payload's cwd ("" when absent); home is the notify's Codex home.
func routeCodexNotify(envID, threadID string, threadFromPayload bool, cwd string, source codexNotifySource, home string) codexNotifyRoute {
	switch source {
	case codexNotifyFromPane:
		if !threadFromPayload || threadID == "" {
			return codexNotifyRoute{instanceID: envID}
		}
		// A `codex exec` started inside the pane inherits its environment.
		// Its thread may still report status for an unbound session (a
		// task-worker pane runs exactly that), but never moves a binding. So
		// pane evidence needs the thread's rollout to show an interactive
		// conversation: an exec run, a subagent, a thread whose rollout is
		// not flushed yet or a notify without a Codex home gets none.
		if home == "" || !session.CodexInteractiveThread(threadID, home) {
			return codexNotifyRoute{instanceID: envID}
		}
		return codexNotifyRoute{instanceID: envID, evidence: session.CodexThreadEvidencePane}
	case codexNotifyFromDaemon:
		if !threadFromPayload || threadID == "" {
			// The inherited CODEX_SESSION_ID names the daemon's first TUI.
			return codexNotifyRoute{reason: "daemon_event_without_thread"}
		}
		return routeCodexNotifyByBinding(envID, threadID, cwd, false)
	case codexNotifyFromUnconfirmed:
		if !threadFromPayload || threadID == "" {
			return codexNotifyRoute{reason: "unconfirmed_event_without_thread"}
		}
		return routeCodexNotifyByBinding(envID, threadID, cwd, false)
	default:
		if !threadFromPayload || threadID == "" {
			return codexNotifyRoute{instanceID: envID}
		}
		return routeCodexNotifyByBinding(envID, threadID, cwd, true)
	}
}

// routeCodexNotifyByBinding files the event under the one live session the
// stores bind threadID to. envFallback keeps the old destination, without
// evidence, when the host has no session store at all (a sandbox or remote
// host), or when every store was read, none binds the thread, and the env
// session is not bound elsewhere. Stores that exist but cannot be read drop
// the event.
func routeCodexNotifyByBinding(envID, threadID, cwd string, envFallback bool) codexNotifyRoute {
	lookup, err := codexThreadLookup(threadID, envID)
	if err != nil {
		// Stores that exist but cannot be read may hold the owner; only a
		// host with no store at all keeps the old destination.
		if envFallback && errors.Is(err, session.ErrNoCodexThreadStore) {
			return codexNotifyRoute{instanceID: envID}
		}
		return codexNotifyRoute{reason: "session_store_unreadable"}
	}
	switch len(lookup.Owners) {
	case 1:
		// An unreadable profile may contain a second owner of this thread.
		if lookup.Incomplete {
			return codexNotifyRoute{reason: "session_store_incomplete"}
		}
		owner := lookup.Owners[0]
		// A thread's cwd is the directory its session started it in. One
		// outside every path the bound session owns means the binding itself
		// is wrong (a sibling's thread), so the event goes nowhere.
		if owner.CwdIsForeign(cwd) {
			return codexNotifyRoute{reason: "thread_cwd_outside_bound_session"}
		}
		return codexNotifyRoute{instanceID: owner.InstanceID, evidence: session.CodexThreadEvidenceBinding}
	case 0:
		// A store that could not be read may hold the owner; filing the
		// thread under the env session could then bind it to a sibling's,
		// and the drop must say why it happened.
		if lookup.Incomplete {
			return codexNotifyRoute{reason: "session_store_incomplete"}
		}
		if !envFallback {
			return codexNotifyRoute{reason: "thread_bound_to_no_session"}
		}
		if env := lookup.Env; env != nil {
			if env.CodexSessionID != "" && env.CodexSessionID != threadID {
				return codexNotifyRoute{reason: "thread_not_bound_to_env_session"}
			}
			if env.CwdIsForeign(cwd) {
				return codexNotifyRoute{reason: "thread_cwd_outside_env_session"}
			}
		}
		return codexNotifyRoute{instanceID: envID}
	default:
		return codexNotifyRoute{reason: "thread_bound_to_several_sessions"}
	}
}

// logCodexNotifyRoute records, in the session-id lifecycle log, a notify the
// writer dropped or filed under another instance than its environment named.
func logCodexNotifyRoute(envID, threadID, event string, source codexNotifySource, route codexNotifyRoute) {
	ev := session.SessionIDLifecycleEvent{
		Tool: "codex", Source: "codex_notify_" + source.String(),
		Candidate: threadID, HookEvent: event, Reason: route.reason,
	}
	switch {
	case route.instanceID == "":
		ev.InstanceID, ev.Action = envID, "drop"
	case route.instanceID != envID:
		ev.InstanceID, ev.Action, ev.RoutedFrom = route.instanceID, "route", envID
		if ev.Reason == "" {
			ev.Reason = "thread_bound_to_session"
		}
	default:
		return
	}
	_ = session.WriteSessionIDLifecycleEvent(ev)
}
