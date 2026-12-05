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

This deliberately removes automatic ownership discovery on platforms without the
supported /proc observer, including macOS. Existing bindings remain stored, but a
new binding cannot be inferred from PS text. Supported native and intact Node
/proc paths are unchanged. No native-platform qualification is implied by the
synthetic fallback tests.

Separate args and comm reads cannot distinguish an unchanged ordinary process
from an ordinary process that execs a daemon under the same PID between reads.
A combined PS invocation or finite repeat reads do not guarantee coherence.
Apple's two field readers can independently call getproclline/KERN_PROCARGS2.

A future positive fallback needs a real contract tying argv, executable and
admitted descriptors to the same exec generation. This containment does not claim
that the separate /proc cmdline, image and descriptor reads establish a universal
same-image-exec guarantee. That broader coherence limitation remains explicit.

Implementation reference: [Apple ps process field readers](https://github.com/apple-oss-distributions/adv_cmds/blob/main/ps/print.c).
