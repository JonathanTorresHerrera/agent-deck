package update

import (
	"errors"
	"os"
)

// Patch 30b (fork update guard, installer level): this binary is a custom
// fork. Installing an upstream release in place silently drops every local
// patch, so the installer itself refuses. This covers every caller — the CLI
// `update` command, the startup promptForUpdate, the TUI key and the
// unattended auto-install — including any path added upstream later.
// New versions are merged by a merge session (ADK-FORK-BUILD).
//
// A var only so this package's own tests can exercise the stock installer.
var ForkInstallBlocked = true

// ErrForkBuild is returned by PerformUpdate / PerformVerifiedUpdate on a fork build.
var ErrForkBuild = errors.New("ADK-FORK-BUILD: custom fork build, in-place upstream install refused; new versions are merged by a merge session")

// ForkUpdateCheckEnv opts a fork build back into the passive upstream update
// check (Patch 30c). Set it to 1 to see the "Update available" banner, the
// `--version` annotation and the TUI nudge again.
const ForkUpdateCheckEnv = "AGENTDECK_FORK_UPDATE_CHECK"

// Patch 30c (fork update banner): the passive check compares this fork's
// base version against upstream's latest release and advertises
// "Update available … (run: agent-deck update)". On a fork that invites an
// install that would drop every local patch (Patch 30 refuses it, but the
// banner keeps asking). So on a fork build the passive paths (startup
// notice, `--version` annotation, TUI banner and nudge) report nothing
// unless ForkUpdateCheckEnv is set. An explicit `agent-deck update --check`
// forces the check and still shows what upstream has.
func forkPassiveCheckSuppressed() bool {
	return ForkInstallBlocked && !envTruthy(os.Getenv(ForkUpdateCheckEnv))
}
