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
// open. A non-nil error means the list may be incomplete or the first own
// observation was refused; callers derive no identity from it. Test seam.
var codexPaneOpenPaths = (*Instance).openCodexProcessPaths

// codexPaneOwnPaths is identity evidence for a switch or native resume. Shared
// daemon files may confirm status, but never prove the pane's current thread.
// Keep this separate from codexPaneOpenPaths so that confirmation cannot lose
// its provenance when an identity-critical caller consumes a list of paths.
var codexPaneOwnPaths = (*Instance).openCodexOwnProcessPaths

// codexPaneProcessPIDs lists the pane's live Codex processes. A non-nil error
// means the list may be incomplete. Test seam.
var codexPaneProcessPIDs = (*Instance).collectCodexProcessCandidates

func (i *Instance) openCodexOwnProcessPaths() ([]string, error) {
	procs, probeErr := codexPaneProcesses(i)
	var own []string
	for _, p := range procs {
		if p.shared {
			continue
		}
		paths, err := codexProcessOpenFiles(p.pid)
		own = append(own, paths...)
		probeErr = errors.Join(probeErr, err)
	}
	return own, probeErr
}

// openCodexProcessPaths lists own paths plus shared files that may confirm
// this pane's stored status binding (codexSharedDaemonEvidence). The daemon
// holds every thread it serves, riders' included. Switch identity, home and
// resume verification use openCodexOwnProcessPaths instead. Production callers
// hold i.mu through liveCodexThreadIDLocked; this helper must not reacquire it.
func (i *Instance) openCodexProcessPaths() ([]string, error) {
	procs, probeErr := codexPaneProcesses(i)
	var own, shared []string
	var sharedErr error
	sawShared := false
	for _, p := range procs {
		open, err := codexProcessOpenFiles(p.pid)
		if p.shared {
			sawShared = true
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
	// A narrower second observation cannot erase an already observed own
	// conversation conflict or other-home writer lock. Preserve it even if
	// the daemon scan failed.
	home := i.getCodexHomeDir()
	if _, conflict := codexThreadIdentityFromPaths(own, home); conflict || !codexStatusPathsInHome(own, home) || codexOwnWriterLockHomeError(own, home) != nil {
		// Callers re-read headers by path. Carry the refusal so that a re-read
		// cannot turn this observation into one thread.
		return own, errCodexIdentityConflict
	}
	if sharedErr != nil {
		// A failed daemon scan can overlap an own writer-lock rotation too.
		// Discard its stale pre-scan snapshot and admit only refreshed own
		// descriptors; a failed refresh retains its error and cannot bootstrap.
		return i.openCodexOwnProcessPaths()
	}
	if sawShared {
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

// LiveCodexThreadID returns the single thread supported by the pane's status
// evidence under this instance's Codex home. A shared daemon can only confirm
// an existing binding here; that confirmation is not current identity for an
// account switch. Incomplete or ambiguous evidence returns "".
func (i *Instance) LiveCodexThreadID() string {
	if i == nil {
		return ""
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.liveCodexThreadIDLocked()
}

// The caller holds i.mu (read or write); status already holds the write lock.
func (i *Instance) liveCodexThreadIDLocked() string {
	if i == nil || !IsCodexCompatible(i.Tool) || !i.CodexRolloutIsResolvableLocally() {
		return ""
	}
	paths, err := codexPaneOpenPaths(i)
	if err != nil {
		return ""
	}
	home := i.getCodexHomeDir()
	if !codexStatusPathsInHome(paths, home) {
		return ""
	}
	// An own writer lock in another home can name the pane's thread before
	// that home has a rollout. A rollout in this home cannot outweigh it.
	if codexOwnWriterLockHomeError(paths, home) != nil {
		return ""
	}
	id, _ := codexThreadIdentityFromPaths(paths, home)
	return id
}

// Status cannot discard a foreign first observation just because its descriptor
// closes before the refresh. Positively identified child rollouts are excluded;
// unreadable or contradictory metadata never grants that exclusion.
func codexStatusPathsInHome(paths []string, home string) bool {
	for _, path := range paths {
		if codexKnownChildRollout(path) {
			continue
		}
		if codexRolloutFileID(path) != "" && !codexPathInSessions(strings.TrimSuffix(path, " (deleted)"), home) {
			return false
		}
	}
	return true
}

// codexThreadIdentityFromPaths preserves writer-lock evidence even before its
// rollout exists. The caller chooses the provenance of paths; this helper does
// not turn shared confirmation into own-process authority. The second result
// reports ambiguity between observed thread IDs.
func codexThreadIdentityFromPaths(paths []string, home string) (string, bool) {
	owned := ""
	for _, path := range paths {
		if codexKnownChildRollout(path) {
			continue
		}
		if fileID := codexRolloutFileID(path); fileID != "" {
			if codexRolloutThreadInHome(path, home) == "" {
				return "", true // A resolved rollout of unknown origin is not absence.
			}
			if head, ok := readCodexRolloutHead(path); ok && head.ID != "" && head.ID != fileID {
				return "", true // A readable conflicting identity is never filename authority.
			}
		}
		id := codexOpenFileThreadInHome(path, home)
		if id == "" || !codexConversationFile(path, id, home) {
			continue
		}
		if owned != "" && owned != id {
			return "", true
		}
		owned = id
	}
	return owned, false
}

// liveCodexBootstrapEvidence reports what the pane's live Codex process says
// about this instance's thread, for the bootstrap paths that would otherwise
// guess from a disk scan. live is true when a Codex process may run in the pane:
// then only the thread it holds open may bind ("" while it owns none yet, or
// when the probe is incomplete or ambiguous). A disk scan at that point can
// only find someone else's rollout, such as a sibling's in the same project,
// since this process has not written one (#2394).
func (i *Instance) liveCodexBootstrapEvidence() (threadID string, live bool) {
	if i == nil {
		return "", false
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.liveCodexBootstrapEvidenceLocked()
}

func (i *Instance) liveCodexBootstrapEvidenceLocked() (threadID string, live bool) {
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
	return i.filterCodexProcessProbeCandidate(i.liveCodexThreadIDLocked()), true
}
