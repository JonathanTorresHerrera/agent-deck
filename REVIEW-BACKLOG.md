# Review backlog (fork)

Each finding below records the reviewer leg and its disposition. Historical deferrals remain visible; later corrections identify the source repair and its verification limits.

## PR #26: the shared app-server daemon vs the pane probes (WO-DECK-CODEX-DELIVERY-01 follow-up, 2026-11-26)

| Severity | Where | Finding | Leg | Verdict / next step |
|---|---|---|---|---|
| Low | `internal/session/codex_switch_identity.go`, disk branch of `resolveCurrentCodexIdentityInHome` (called by `resolveCurrentCodexIdentity`) | The resolver first inspects owned open files. When the disk scan finds exactly one candidate, a matching `ownThread` returns immediately. On a nonmatch it calls `codexPaneProcessPIDs` directly; only empty own identity plus a completed no-process result permits the disk candidate. The earlier `liveCodexBootstrapEvidence` measurement target and probe-before-match order are historical. Platform and fallback costs have not been measured; no fixed extra-fork count is established. | DeepSeek (rated Medium); corrected by CodeRabbit PR #29 comments 4795419744 and 4806769432 | **Performance follow-up; the ownership guard remains necessary.** Measure the matching-own fast path and nonmatching PID-probe path separately before proposing reuse, preserving probe completeness, current ownership and refusal behavior. |
| — | `resolveCurrentCodexIdentity`, disk branch, unbound instances | Own writer-lock evidence is checked before disk fallback: a readable matching rollout can establish the own thread, and an unresolved or conflicting lock prevents adopting a different candidate. The remaining window is after launch but before the process probe sees the pane's Codex process: an unbound instance with no own thread and a complete no-process result can adopt the single newer user rollout in its cwd. Visible or incomplete process evidence refuses that unmatched candidate. | Codex (design pass), Grok (design pass); narrowed by CodeRabbit PR #29 comment 4808879541 | **Bootstrap design follow-up.** Evaluate whether an unbound pane must wait for positive own-process or writer-lock evidence instead of adopting a disk candidate during that launch window. Preserve current lock handling and matching-own recovery. Riders with no own evidence also need an explicit bootstrap design; #25 drops daemon notifications for unbound threads. |

### Re-review of `fc8ebeca..2c590363` (the classifier fix cd8c7a3f and this file, 2026-11-27)

Those two commits came after the PR review pass, so they got their own review: Codex only, one API pass (gpt-5.4-mini, escalated to gpt-5.5 on a HIGH, $0.24). Both were initially deferred as fail-closed. PR #29's later review corrected that assessment for the substring prefilter and disk branch.

| Severity | Where | Finding | Leg | Verdict / next step |
|---|---|---|---|---|
| Low | `internal/session/codex_shared_daemon.go`, `CodexAppServerArgvKind`, the package-path classification | Historical finding: a package path in a data argument could classify the process as a daemon. | Codex (HIGH in both passes); CodeRabbit PR #29 comment 4809956868 | **Interpreter restriction implemented.** Package paths qualify only in the executable position or a recognized Node script position. A non-Node data argument does not classify a daemon; the broader process probe retains uncertainty. Keep the supported native/Node/package and prompt-data regression cases. No further interpreter restriction is proposed by this historical entry. |
| Low | `codexProcessKind`, the `codex` substring prefilter | A daemon whose command line holds no `codex` at all is not a Codex process to the pane probes. That needs a custom CODEX_HOME without `codex` in its path and a binary not named `codex*`. | Codex (escalation, MEDIUM); corrected by CodeRabbit PR #29 comments 4730851780/4730851787 and 4806100195 | **Historical deferral corrected; source repaired.** Omitting daemon files fails closed only for process-file probes. If every process in the pane tree is unclassified and enumeration succeeds, `codexPaneMayRunCodex` returns false and the disk branch can move a bound pane onto a newer same-project sibling thread. `/proc` classification uses intact argv plus the kernel executable identity. The synthetic `ps` layout classifier can recognize a confirmed package executable, but Node launcher scripts and native daemon commands inferred from lossy argument text remain incomplete. A classified process blocks the disk move; an incomplete probe instead keeps the pane uncertain and also refuses the move. These are different outcomes, not proof that `ps` classified a Node launcher. |

Historical parser assessment: "the narrowed `ps` fallback can miss a daemon" was refuted in the Codex routine and escalation passes because the package marker reached the `comm` re-read. That assessment did not establish a coherent process observation.

The production ownership and notification fallbacks refuse PS-derived authority before reading either column. Notification delivery requires an exact stored owner; unsupported ownership observation cannot certify a cold pane. The pure layout classifiers retain their synthetic positive controls. Darwin ownership now uses a separate bounded native argv/image observer, with exact argument-padding checks and a dedicated native CI gate. Neither it nor the separate `/proc` reads establishes universal same-image-exec or descriptor coherence. See `internal/session/CODEX_OWNERSHIP.md`. Current-head native and persistence qualification remains pending.

## PR #29 historical review (2026-11-29)

CodeRabbit review 6102303545 covered base `a0f8013f` through `d7f4261c`, with all 23 changed paths explicitly selected. Its five findings are addressed in the source follow-up: applied Answer recovery is required before the qualification fixture reports success (4730851772); classifier test shells use a held-stdin builtin without child processes (4730851778); package daemons are recognized before substring filtering (4730851780); an unattributable newer live-pane rollout returns uncertainty instead of certifying a cached ID for account export/resume (4730851783); and the historical disk-branch claim above is corrected (4730851787). The existing binding remains intact when identity is uncertain. Focused regressions cover refused/indeterminate Answer recovery, unchanged count requirements, process classification and switch refusal before start/stop, target installation or registry identity changes.

This records source repairs, not new CI or operational acceptance. TruffleHog 3.99.8 did not complete: the review reports exit 1 on `tests/eval/README.md`, `internal/nativeprovider/testdata/native-chain-proxy/main.go`, `cmd/agent-deck/testdata/goldens/help_session.golden`, and one unnamed file. This is an incomplete scanner result, not a clean scan or a reported secret. Existing configuration warnings also remain. Historical native latency, Eval timeout, apt setup and built-in rest-shard retry observations are retained separately; this follow-up does not establish their causes or activate a provider.

## PR #29 follow-up qualification (2026-12-05)

Review 6198684899 covered all 68 changed paths at `9a88d4a8`. The next source
revision addresses unresolved Node launcher evidence in notifications, verified
unrelated Docker scripts, and the pairing of process-owned threads with their
runtime home. Switch regressions retain storage-reload and transcript-preservation
checks. Fixture repairs wait for both process witnesses and stub both process
discovery paths, without changing their deadlines or ownership assertions.

The inactive Answer qualifier must retain a clock bound sampled before its
successful nonblocking accept. Waiting for a connection is outside that bound;
descriptor conversion, decoding and forwarding consume it. New regression cases
must retain the existing cases and cover delayed forwarding and owned-descriptor
cleanup. Source review and current CI are separate requirements; the prior
revision's results do not qualify these changes.

The response-encoder reuse suggestion is deferred: `nativeprovider` exposes no
response encoder, and its canonical encoder is private. Adding a public API only
for this inactive qualifier would widen this change. The qualifier keeps its
status-specific wire fields, bounded Unicode/HTML encoding regressions, and
`native.DecodeResponse` validation before framing. This decision does not waive
actual App/native Answer, Windows, installation or recovery qualification.

### Review 6199301459 at `1af5b037`

The review covered all 69 changed paths. Its seven Major and eight Minor
findings are addressed in the next source revision, subject to that revision's
own CI:

- Own writer locks are checked across runtime homes before switch or resume
  filters can discard conflicting evidence. Missing or invalid evidence keeps
  identity uncertain; exact same-home ownership remains eligible.
- A host process with empty argv is excluded only on bounded, explicit kernel
  zombie evidence. Known Docker Node eval modes require the existing executable
  check before exclusion. Unknown launch layouts still refuse identity.
- Claude recovery compares each eligible peer's actual file even when the
  transcript IDs differ, preventing an alias from exposing a peer's reply.
- The chain qualifier closes its listener before publishing success. A timed
  out Eval fixture build fails even if its parent exited zero while a child
  retained the output pipe.
- Visual capture accepts changed hint wording for golden comparison while
  retaining the owner and cleared-body checks. It rejects transient status and
  duplicate group/fork rows, including unselected copies. Synthetic shell tests
  use a deterministic hostname rule without removing the owner scrub.
- Answer fault tests freeze their clocks and assert actual descriptor and
  converted-connection ownership. Added retry controls retain different local
  and shared caps and refuse the expired local cap without another Answer.

All previous regression names remain. These are source repairs, not proof of
current CI, full native/App Answer, Windows or live installation acceptance.
The encoder suggestion retains the reasoned public-API deferral above.
The direct Eval fallback still shares the outer Go watchdog, and actual private
App/end-to-end evidence remains open. The review's TruffleHog exit 1 on three
named and five unspecified files is an incomplete scan, not a clean result or
a reported secret; five configuration warnings also remain separate.

### Component publication ordering (review 6200277962, comment 4808879510)

The Answer component file can become readable before its publication descriptor,
store and namespace descriptors finish closing. Both listener handles close first.
The component's `status: passed` covers its exchange checks only: its existing
`unclaimed.childProcessSettled` and `unclaimed.parentCleanupVerified` fields stay
false. Terminal acceptance additionally requires the parent's successful-exit and
owned-process settlement checks. A late close error makes the child exit nonzero;
pending-marker retention after a publication-descriptor close error is best effort.
Storage failure can prevent that retention, and later store or namespace close
errors do not create the marker. The fault test covers successful marker retention,
not every late close failure. Successful child exit and parent settlement remain
the acceptance boundary. Already readable bytes alone cannot establish acceptance.

The review correctly identified the early readability. Successful child exit and
owned-process settlement are requirements for the parent consumer; this checkout
does not establish that consumer's qualification. The child result remains
provisional until those checks pass in the actual Native/App chain. Reading this
file alone never establishes native/App or cleanup acceptance.
