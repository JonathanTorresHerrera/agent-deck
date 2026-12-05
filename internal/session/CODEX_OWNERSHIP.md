# Codex process ownership limits

The process probe must distinguish an interactive conversation owner from a
shared daemon before using its open files as identity evidence. A shared daemon's
files can only confirm an existing binding; they cannot create or move one.

## Unsupported PS fallback

Production ownership and notification fallbacks refuse PS-derived authority
before reading either column. Ownership remains uncertain rather than declaring
a cold pane. Notification routing uses its existing unconfirmed path: only an
exact stored owner may receive the event, without inherited-instance fallback.
Pure PS layout classifiers remain for synthetic parsing contracts; their positive
fixtures do not qualify a coherent process observation.

Platforms without a supported native observer retain their stored bindings, but
cannot infer a new binding from PS text. Linux uses the existing /proc observer.
Darwin uses bounded KERN_PROCARGS2 argument data corroborated by proc_pidpath
before and after the read. Its 64-bit layout parser validates the exact alignment
padding, rejects an empty first argument and excludes the environment tail.
Interior and final empty arguments remain intact. The native observer has a
separate macOS CI gate; synthetic parser tests alone do not qualify that platform.

Separate args and comm reads cannot distinguish an unchanged ordinary process
from an ordinary process that execs a daemon under the same PID between reads.
A combined PS invocation or finite repeat reads do not guarantee coherence.
Apple's two field readers can independently call getproclline/KERN_PROCARGS2.

Neither native observer provides an atomic exec-generation and descriptor
snapshot. Darwin rejects differing image paths, but equal paths cannot rule out
a same-image exec and Apple permits stale argument data during exec. The separate
/proc reads have a corresponding generation limitation. A stronger guarantee
would require tying argv, image and admitted descriptors to the same generation;
the present adapters do not claim that guarantee.

Implementation reference: [Apple ps process field readers](https://github.com/apple-oss-distributions/adv_cmds/blob/main/ps/print.c).
Native layout references: [XNU argument construction](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/kern/kern_exec.c)
and [KERN_PROCARGS2](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/kern/kern_sysctl.c).
