package session

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Codex (0.155+) creates a thread when the composer first appears, but writes
// its rollout only when the first turn starts. Until then the thread's only
// durable trace is the writer lock the live process holds open:
//
//	$CODEX_HOME/thread-writer-locks/<thread-id>.lock
//
// Ephemeral helper threads (thread-title generation) never write a rollout and
// never take a writer lock, so a held lock names a thread that will own the
// rollout.
var codexThreadWriterLockPathRE = regexp.MustCompile(`/thread-writer-locks/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.lock`)

// codexPaneOpenPaths lists the paths the pane's live Codex processes hold
// open. A non-nil error means the list may be incomplete. Test seam.
var codexPaneOpenPaths = (*Instance).openCodexProcessPaths

// codexPaneProcessPIDs lists the pane's live Codex processes. A non-nil error
// means the list may be incomplete. Test seam.
var codexPaneProcessPIDs = (*Instance).collectCodexProcessCandidates

// openCodexProcessPaths lists what the pane's own Codex processes hold open,
// plus the files of Codex's shared app-server daemon that may count as this
// pane's (codexSharedDaemonEvidence). The daemon runs in the pane of the
// session that started it and holds every thread it serves, riders' included.
func (i *Instance) openCodexProcessPaths() ([]string, error) {
	procs, probeErr := codexPaneProcesses(i)
	var own, shared []string
	var sharedErr error
	for _, p := range procs {
		open, err := codexProcessOpenFiles(p.pid)
		if p.shared {
			shared = append(shared, open...)
			sharedErr = errors.Join(sharedErr, err)
		} else {
			own = append(own, open...)
			probeErr = errors.Join(probeErr, err)
		}
	}
	if probeErr != nil {
		// Incomplete own evidence cannot establish that the daemon's sole
		// conversation belongs to this pane. Retain the error for all callers.
		return own, probeErr
	}
	if sharedErr != nil {
		// A partial daemon scan cannot authorize shared fallback, but it does
		// not invalidate the pane's independently complete own evidence.
		return own, nil
	}
	if len(shared) > 0 {
		// The daemon scan can overlap a /new or the first composer opening
		// its writer lock. Refresh both the process list and own descriptors
		// after that scan to prefer newer own evidence, including new processes.
		// This is not an atomic snapshot: a lock can open after the refresh.
		// Shared evidence therefore only confirms an existing identical binding;
		// it never bootstraps an unbound pane from an observed absence.
		current, err := codexPaneProcesses(i)
		var refreshed []string
		for _, p := range current {
			if p.shared {
				continue
			}
			paths, readErr := codexProcessOpenFiles(p.pid)
			refreshed = append(refreshed, paths...)
			err = errors.Join(err, readErr)
		}
		if err != nil {
			return refreshed, err
		}
		own = refreshed
	}
	return append(own, i.codexSharedDaemonEvidence(own, shared)...), nil
}

// procFDLinkTargets lists the targets of /proc/<pid>/fd. A descriptor that
// closes mid-scan leaves the result incomplete, not proof of absent ownership.
func procFDLinkTargets(pid int) ([]string, error) {
	return procFDLinkTargetsIn(filepath.Join("/proc", strconv.Itoa(pid), "fd"), os.Readlink)
}

func procFDLinkTargetsIn(fdDir string, readlink func(string) (string, error)) ([]string, error) {
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, err
	}
	var targets []string
	var probeErr error
	for _, entry := range entries {
		target, err := readlink(filepath.Join(fdDir, entry.Name()))
		if err != nil {
			probeErr = errors.Join(probeErr, err)
			continue
		}
		targets = append(targets, target)
	}
	return targets, probeErr
}

// LiveCodexThreadID returns the single Codex thread the pane's live Codex
// process owns, from the rollout and writer lock it holds open under this
// instance's Codex home. It returns "" when the evidence is incomplete or
// names more than one thread (for example after /new, while the old rollout is
// still open), so callers fail closed rather than guess.
func (i *Instance) LiveCodexThreadID() string {
	if i == nil || !IsCodexCompatible(i.Tool) || !i.CodexRolloutIsResolvableLocally() {
		return ""
	}
	paths, err := codexPaneOpenPaths(i)
	if err != nil {
		return ""
	}
	lockDir := filepath.Join(ExpandPath(i.getCodexHomeDir()), "thread-writer-locks")
	if resolved, err := filepath.EvalSymlinks(lockDir); err == nil {
		lockDir = resolved
	}
	lockDir += string(filepath.Separator)
	owned := ""
	for _, path := range paths {
		id := extractCodexSessionIDFromPath(path)
		if id != "" {
			if head, ok := readCodexRolloutHead(path); ok && head.Subagent {
				continue
			}
		}
		if id == "" && strings.HasPrefix(path, lockDir) {
			if m := codexThreadWriterLockPathRE.FindStringSubmatch(path); m != nil {
				id = m[1]
			}
		}
		if id == "" || CodexSubagentThread(id, i.getCodexHomeDir()) {
			continue
		}
		if owned != "" && owned != id {
			return ""
		}
		owned = id
	}
	return owned
}

// liveCodexBootstrapEvidence reports what the pane's live Codex process says
// about this instance's thread, for the bootstrap paths that would otherwise
// guess from a disk scan. live is true when a Codex process may run in the pane:
// then only the thread it holds open may bind ("" while it owns none yet, or
// when the probe is incomplete or ambiguous). A disk scan at that point can
// only find someone else's rollout, such as a sibling's in the same project,
// since this process has not written one (#2394).
func (i *Instance) liveCodexBootstrapEvidence() (threadID string, live bool) {
	if i == nil || !IsCodexCompatible(i.Tool) || !i.CodexRolloutIsResolvableLocally() {
		return "", false
	}
	pids, err := codexPaneProcessPIDs(i)
	if err != nil {
		return "", true // An incomplete probe cannot establish absence: bind nothing.
	}
	if len(pids) == 0 {
		return "", false
	}
	return i.filterCodexProcessProbeCandidate(i.LiveCodexThreadID()), true
}
