# Codex process ownership limits

The process probe must distinguish an interactive conversation owner from a
shared daemon before using its open files as identity evidence. Empty or
unavailable command arguments are incomplete evidence, even when an executable
name is available. A shared daemon's files can only confirm an existing binding;
they cannot create or move one.

## Open: coherent fallback process observation

The fallback currently reads command arguments and executable name with separate
`ps` calls. A process can execute a different image between those observations
without changing PID. The resulting pair may describe neither process state and
can misclassify a daemon as an interactive owner. The blank-argument refusal does
not close this race, and synthetic Linux tests do not qualify this fallback on
macOS.

Putting both columns in one `ps` invocation is not an atomic snapshot guarantee.
In Apple's implementation, both fields can independently call
`getproclline`/`KERN_PROCARGS2`. Repeating a finite number of reads cannot establish
that no intervening executable change occurred.

This remains unresolved. A follow-up must either obtain coherent native process
evidence or explicitly refuse ownership based on the unsupported fallback. Its
qualification must cover an ordinary owner changing into a daemon under the same
PID, unchanged ordinary owners, daemon exclusion, blank and truncated evidence,
and preservation of cached identity, selected home, stored binding and transcript
bytes on refusal. No native-platform acceptance is claimed until that behavior is
qualified.

Implementation reference: [Apple ps process field readers](https://github.com/apple-oss-distributions/adv_cmds/blob/main/ps/print.c).
