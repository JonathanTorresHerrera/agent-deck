# Review backlog (fork)

Each finding below records the reviewer leg and its disposition. Historical deferrals remain visible; later corrections identify the source repair and its verification limits.

## PR #26: the shared app-server daemon vs the pane probes (WO-DECK-CODEX-DELIVERY-01 follow-up, 2026-11-26)

| Severity | Where | Finding | Leg | Verdict / next step |
|---|---|---|---|---|
| Low | `internal/session/codex_switch_identity.go`, disk branch of `resolveCurrentCodexIdentityInHome` (called by `resolveCurrentCodexIdentity`) | The resolver first inspects owned open files. When the disk scan finds exactly one candidate, a matching `ownThread` returns immediately. On a nonmatch it calls `codexPaneProcessPIDs` directly; only empty own identity plus a completed no-process result permits the disk candidate. The earlier `liveCodexBootstrapEvidence` measurement target and probe-before-match order are historical. Platform and fallback costs have not been measured; no fixed extra-fork count is established. | DeepSeek (rated Medium); corrected by CodeRabbit PR #29 comments 4795419744 and 4806769432 | **Performance follow-up; the ownership guard remains necessary.** Measure the matching-own fast path and nonmatching PID-probe path separately before proposing reuse, preserving probe completeness, current ownership and refusal behavior. |
| — | `resolveCurrentCodexIdentity`, disk branch, bound and unbound instances | When the own-path probe completes, own writer-lock evidence is checked before disk fallback: a readable matching rollout can establish the own thread, and an unresolved or conflicting lock prevents adopting a different candidate. An own-path probe that fails after returning paths refuses. One that fails with no paths supplies no own thread and no lock check, and the separate PID probe decides. The remaining window is any observation in which the PID probe completes and finds no Codex process in the pane, for example after launch but before the probe sees the pane's Codex process. A tmux session confirmed gone also counts. In that window an instance with no own thread can adopt the single newer user rollout in its cwd, including after an own-path failure with no paths. The instance does not have to be unbound: the scan skips only the bound ID itself. A pane bound to A can therefore resolve to a sole newer rollout B, and B replaces the binding. The status pass (`updateCodexSessionForPass`), the identity refresh in `updateStatus` and switch reconciliation all publish B. Reconciliation also persists B, and the switch then exports B's rollout. Found by reading and not tested: the status pass gives the resolver no peer exclusions and the refresh only cached ones (none without a socket snapshot), so B can be a thread a peer session owns; only switch reconciliation loads peer claims from storage, and the base behaved the same. Visible processes or an incomplete PID probe refuse that unmatched candidate. | Codex (design pass), Grok (design pass); narrowed by CodeRabbit PR #29 comment 4808879541; corrected by comment 4811617185; widened to bound panes by the CodeRabbit run at `dd91798a` (summary comment 7214427900) | **Bootstrap and rebinding design follow-up.** Evaluate whether a pane, bound or unbound, must wait for positive own-process or writer-lock evidence instead of adopting a disk candidate while no Codex process is visible, including after an own-path failure with no paths. For a bound pane, also decide whether it should keep its binding instead. `TestCodexDiskScan_StillFollowsRotationWithoutCodexInThePane` currently requires the move, so a change must update that test on purpose. Decide whether the status pass and the refresh should exclude peer-owned threads, as reconciliation does. Preserve current lock handling and matching-own recovery. Riders with no own evidence also need an explicit bootstrap design; #25 drops daemon notifications for unbound threads. |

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

### CodeRabbit review 6203111422 (batch 1 at `e42f71eb`, 2026-12-05)

Every finding was checked against the code before any change. Fixed in this round:
- #03 with #14, in `965c3759`
- #10, in `7dd8193c`
- #11 with #19, #20 and #02, in `af3dc1f0`
- #16 with #07 and #08, in `d736edfa`
- the test gaps #18, #21 and #26, in `1ecf7e28`

The rest are recorded below. Of the findings rated Major, only #03 and #10 hold as Major. #02, #07 and #11 are Minor, and #08 is Trivial. #11 would be Major if upstream Codex can write a same-ID exec or subagent rollout, which was not verified.

| Severity | Where | Finding | Leg | Verdict / next step |
|---|---|---|---|---|
| Minor | `internal/session/instance.go`: the cold-pane `CODEX_SESSION_ID` hint in the status pass, `SyncSessionIDsFromTmux` and `restart()` | A cold pane binds the environment hint without checking whether a peer already owns that ID. This predates the PR: the base bound the value unconditionally, and this PR narrowed it to cold panes. The status resolver, `SyncSessionIDsFromTmux` and `restart()` share the gap. | CodeRabbit 6203111422 #04 (rated Major) | **Follow-up.** Pass the cached peer IDs to the status resolver and veto them in all three places. Add a test with a peer-owned hint. |
| Low | `internal/session/codex_subagent_gate.go`: `filterCodexProcessProbeCandidate` for host and container candidates | Both probes already classify the file they observe, and this filter then looks the candidate up again by ID in the controller's Codex home. Its exec half takes the first match in lexical order and drops the candidate if that file is an exec rollout. Its subagent half drops it if a same-ID host rollout is a subagent thread, a result cached by ID for the life of the process. For a host candidate, a same-ID exec file that sorts first drops the held user rollout in `acceptedCodexHostRollout` and at the startup and bootstrap callers. For a container candidate, the controller home is a separate directory that never holds the container's rollouts, so any such same-ID host file drops it. The exec half (`6c4fb754`) and the host call (`980ff640`) came in this PR; the subagent half was in the base. All of it needs a same-ID exec or subagent file in the controller home's sessions tree, which current upstream Codex does not write: thread IDs are UUIDv7, resume appends without a new header or file, and revert copies source and thread source into a differently named file. So this needs an ID collision or a hand-made or restored copy. | CodeRabbit 6203111422 #05 (rated Major); repeated outside the diff by review 6203842225 and in follow-up 4811912273 on comment 4811617179; widened to host candidates by the CodeRabbit run at `dd91798a` (summary comment 7214427900, findings at `instance.go:4086` and `REVIEW-BACKLOG.md:121`) | **Follow-up.** It fails closed, but recovery differs. A host pane misses its ID only at startup detection and in bootstrap evidence; the next status pass binds it through the identity resolver, which judges the held path by its own header. A sandboxed pane never recovers. Since `c081b355` a dropped container candidate no longer falls through to the controller-home disk scan, which never held its rollouts anyway; each later probe returns the same ID and the filter drops it again, a cached subagent result outlasting the host file until agent-deck restarts. An earlier binding stays in place and can be stale, because the status pass returns once a binding exists. Recovery needs changed evidence, such as the host file going away or the container moving to another thread. The notify hook is the one other binding path: it refuses subagent threads but has no exec check (whether the sandbox image runs the notify writer was not checked). Fix: delete the exec half, since both probes exclude exec by the header they observe, and skip the controller-home lookup for container candidates altogether, which also drops the base's subagent check for them; it could never see a container rollout. Add regressions for the host probe, sandboxed startup and the sandboxed status pass. Accept two consequences on purpose: the #11 limit above (a lone deleted rollout replaced by a same-ID exec file yields no binding) becomes a binding of the held descriptor's ID, and `observeNativeCodexResume`, which uses a first-match lookup (`TestCodexResumeExecCandidate`, `exec_first`), would disagree with the probes unless it is aligned. |
| Minor | `internal/session/codex_switch_home_alias_test.go`, `internal/session/codex_switch_own_home_test.go` | The tests pass the raw temp home. On a symlinked temp root (macOS `/var`) the pinned-home comparison refuses. CI runs the session shard on Linux only. | CodeRabbit 6203111422 #06 (rated Major) | **Test portability follow-up.** Pass `canonicalDir(f.home)` and add a test with a symlinked `TMPDIR`. Since `d736edfa`, tests that compare the runtime home with the raw temp home after a successful reconcile have the same macOS limit. |
| Minor | `internal/session/instance.go`: async detection and status probes | `i.mu` is held across `docker exec`, `ps` and `pgrep` calls that have no deadline. The status pass did this before the PR; the PR's async path also holds it across the tmux ownership refresh. | CodeRabbit 6203111422 #09 (rated Major) | **Follow-up.** Bound those commands (`CommandContext` with `WaitDelay`), probe outside the lock, revalidate, then publish under `i.mu`. |
| Minor | `tools/visualcheck/steps.go:602` | The attached shell must show exactly `$`, which depends on the host's login profile. The base already reported a golden DIFF for any other prompt; the PR makes it fail fast. CI hosts render `$`. | CodeRabbit 6203111422 #12 (rated Major) | **Follow-up.** Set `PS1` in `stepAttachShell` and add a test with a hostile login profile. |
| Trivial | `internal/procfd/command_test.go` | The Darwin fixtures fail on a Windows host, where `filepath.IsAbs` rejects `/opt/...`. No CI job runs Windows, and production never reaches the parser there. | CodeRabbit 6203111422 #13 (rated Minor) | **Optional.** Use `path.IsAbs` in `validProcessImage`. |
| Trivial | `cmd/agent-deck/issue2396_2400_codex_launch_identity_test.go:83-89` | The diagnostics share the fixture deadline, and FD 8 isn't asserted on success. Either can only cause a false failure or weaker fixture fidelity. | CodeRabbit 6203111422 #17, #23 | **No change.** |
| Trivial | `internal/session/codex_switch_observation_consistency_test.go:268` | Local-time date directories can collide on a DST fall-back day. This can only cause a false failure. | CodeRabbit 6203111422 #22 (rated Minor) | **Optional.** Use fixed UTC dates. |
| Trivial | `internal/session/codex_docker_daemon_probe_test.go:26` | Three tests copy the process writer, readlink spy and probe runner; the copies lack the shared fixture's deadline. | CodeRabbit 6203111422 #24 | **Follow-up.** Move them onto `newContainerOwnerProbeFixture`. |
| Trivial | `internal/session/codex_probe_completeness_test.go:48` | The test name overstates its scope. | CodeRabbit 6203111422 #25 | **No change.** |
| Trivial | `internal/nativeprovider/testdata/native-app-answer-proxy/main_test.go:621-627` | The authority-expiry clip isn't exercised, because the test peer closes after reading. | CodeRabbit 6203111422 #27 | **Deferred.** `internal/nativeprovider` is unchanged in this round. Add a held-answer subtest to `internal/nativeprovider/proxy_linux_test.go` later. |
| — | `internal/session/codex_docker_rollout.go:29` | A failed bounded read could publish metadata. | CodeRabbit 6203111422 #01 (rated Major); corrected by CodeRabbit PR #29 comment 4811617193 | **Won't fix.** A first line cut inside its JSON object can't unmarshal, so it produces no exclusion. A cut exactly at the object's closing brace does unmarshal: if only whitespace followed it, the result equals the full line's; if other bytes followed, the full line fails to unmarshal but the prefix can still exclude a matching exec or subagent ID. That needs a malformed first line and a read error at that exact byte. Counting `head -c`'s status would turn the normal SIGPIPE from `head -n 1` into a failure for any rollout larger than the pipe buffer. Follow-up: a framing test with a cut-short exec header and the malformed-line case. The code close below avoids the SIGPIPE objection. |
| — | `internal/session/codex_live_thread.go:80` | A re-read could lose the first observed conflict. | CodeRabbit 6203111422 #15 (rated Minor); CodeRabbit PR #29 comment 4811617147 | **Fixed in `ec590a8d`.** When the first own observation conflicts, names a rollout outside the selected home, or holds another home's writer lock, the status adapter returns `errCodexIdentityConflict` with its paths. Status and bootstrap then return no identity instead of re-reading headers. The switch path already refuses a re-read that disagrees with its first evidence (`d736edfa`). If a child's header was unreadable on the first read, the pane binds its own thread on a later pass, once that header reads. A same-ID child written over a held rollout before the first header read is still classified by its new header; reading headers through the held descriptor would close that. |

The code close for the `codex_docker_rollout.go:29` follow-up is described under review 6203842225 below.

Limits of this round's fixes:
- **#02.** Status and bootstrap reuse the switch path's writer-lock check. They now also return no identity for an invalid or deleted lock name in the pane's own lock directory. For example, status is blank while Codex holds a lock file it has already unlinked.
- **#07.** A successful reconcile now pins the physical Codex home, so a rolled-back source restarts with that path rather than the alias string.
- **#08.** No test: nothing can be stubbed between the two header reads.
- **#10.**
  - Pane presence is read before and after the disk scan (`a291fec2`). Codex can still exit between the second read and publication. A stop cannot, because it waits for the same instance lock.
  - The retry when presence can't be determined has no test.
  - If an instance is stopped and immediately started again, the first launch's detector serves the new pane, as before.
- **#11.**
  - The macOS probes don't mark deleted files, so the fix takes effect on Linux.
  - A lone deleted rollout replaced by a same-ID exec file still yields no binding and no error, as before.

### Second-opinion review of the batch 1 fixes (`e42f71eb..611068b6`, 2026-12-05)

Four reviewer legs read the fix range before it was pushed: Codex (gpt-5.5), Gemini 3.1 Pro, DeepSeek V4 Pro and Cursor Composer 2.5. DeepSeek reported no findings. Every other finding was checked against the code.

Fixed or added:
- **Fixed in `a291fec2` (Codex, Medium).** The launch could end during the startup disk scan, and the rollout the scan selected was still claimed.
- **Added in `6af2358f` (Codex, Low).** `TestCodexFreshSwitchPreservesHomeConflict` has a new lock-only case. The report said the existing case was masked by its foreign rollout. That does not hold: with the writer-lock check disabled, both cases fail.

Deferred:

| Severity | Where | Finding | Leg | Verdict / next step |
|---|---|---|---|---|
| Low | `internal/session/instance.go`: `acceptedCodexHostRollout`, deleted paths | A deleted exec or subagent rollout that the pane still holds open is admitted by its filename ID. If it is the only rollout, it can bind the pane to that child. This predates `af3dc1f0`. For a deleted file, the old code read a header at a name that no longer exists, so it never classified a deleted child either. The caller still applies the same ID-keyed filter to the final candidate. One case changed: a deleted, known subagent child beside the user's rollout used to be filtered out. It now makes the probe ambiguous, so nothing binds. | Codex (rated High), Gemini (rated High), Cursor (rated Medium) | **Follow-up.** On Linux, read the header through the open descriptor (`/proc/<pid>/fd/<n>`), so a deleted child is classified by its own metadata. Add a test with a lone deleted exec child. |
| Low | `internal/session/instance.go`: startup detection after a failed stop | `killInternal` publishes `StatusStopped` even when the tmux kill fails, so the pane can still be present, and detection keeps scanning. Detection can't use `Status` or the spawn generation, because `restart()` starts the detector before it publishes either. | Cursor (rated Medium) | **Follow-up.** Have a failed kill end the launch's detection explicitly, for example through a per-launch token. |

Cursor's other findings do not hold:
- Bootstrap evidence needs the pane's live process tree, so it cannot bind once the pane is gone. A live result with no thread means the process tree could not be read, and detection retries by design.
- An empty own thread beside one user rollout requires that rollout to change between two reads, which is exactly what the `d736edfa` guard refuses.

### CodeRabbit review 6203842225 (the fold at `d81d2fb5`, 2026-12-05)

Every finding was checked against the code before any change: eleven inline findings, one comment outside the diff and one nitpick. None of the three findings rated Major holds as Major. 4811617179 and 4811617170 are Minor, and 4811617159 is Trivial.

Fixed in this round. Each code fix has a new test that failed before the fix:
- 4811617179, in `c081b355`. A sandboxed Codex no longer reaches the controller-home disk fallback, at startup or in the status pass. Its rollouts live in the container's own home, so an empty container scan is not absence. Only the container probe binds a sandboxed instance.
- 4811617156, in `05c5e1c2`. Switch reconciliation scans the physical home it compared, not the alias string, so a retarget between the comparison and the scan cannot redirect it. The nitpick on `codex_switch_identity_review_test.go` is in the same commit: the stop now flushes a line into the source rollout, so the test tells the post-stop export from the copy staged before the stop.
- 4811617147, in `ec590a8d`. See the `codex_live_thread.go:80` row above.
- 4811617155 and 4811617172, in `9cb41932`. The rotation test requires that exactly the new ID reaches tmux. The Docker probe fixture keeps the rollout and the sentinel on separate lines, as the real script prints them.
- 4811617185 and 4811617193 corrected the `resolveCurrentCodexIdentity` and `codex_docker_rollout.go:29` rows above.

The post-stop export and the published rotation ID were also checked by mutation: skipping the export, or publishing another value, fails the tightened test.

Does not hold:
- 4811617183. An empty, error-free startup probe first enumerates the pane's Codex processes again. A process that is still running can bind only the thread it holds open, read through `procFDLinkTargets`, which treats every readlink error, ENOENT included, as incomplete. The disk scan runs only when that complete enumeration finds no Codex process in a present pane: the same cold state the next attempt and the status pass already act on.

Already recorded: the comment outside the diff, on `internal/session/instance.go:3294`, repeats 6203111422 #05, the `filterCodexProcessProbeCandidate` row above.

Deferred:

| Severity | Where | Finding | Leg | Verdict / next step |
|---|---|---|---|---|
| Minor | `internal/session/codex_switch_identity.go`: `codexProcessHomeFromPaths`, `codexSwitchThreadFromPaths` and `codexSwitchRolloutMatches` | An own rollout whose `session_meta` omits `id`, `cwd` or `thread_source` is refused while the pane runs. The home check (`codexProcessHomeFromPaths`) reads an omitted ID as contradicting the filename, and the own-rollout match (`codexSwitchThreadFromPaths`) requires a user thread (`thread_source` "user") in the instance's cwd. A switch is therefore refused before any stop. The status pass meets the same conflict: `updateCodexSessionForPass` returns before the tmux env hint and the process probe, so a pane that resumes such a thread keeps its previous binding, stale until the pane leaves that thread. Startup detection still binds such a rollout, and the cached branch and the resume observer accept all three omissions, so a stopped instance can switch. This PR added the checks (`fb2547f9`, `bf0e5184`). At the base, the home check skipped such a file, and the status pass fell through to the probe on any resolver error. Current upstream Codex always writes `id`, and resume never rewrites the header, so only a thread created by an older release that omitted it would carry one; older releases were not audited, and no release is known to write a user thread without `cwd`. In this repo, only synthetic fixtures omit these fields. | CodeRabbit 6203842225, comment 4811617170 (rated Major); widened to `cwd`, `thread_source` and the status pass by the CodeRabbit run at `dd91798a` (summary comment 7214427900, findings at `codex_switch_identity.go:194` and `instance.go:4710`) | **Follow-up.** Decide one legacy policy for the three omissions: accept them for an exact own rollout, or stop accepting them in the cached branch and the resume observer. The second breaks the `omitted_id` and `legacy_empty_payload` cases of `TestCodexNativeResumeLegacyOmittedID`. Accepting them means relaxing three refusals, and relaxing one alone changes nothing: the home check (refuse only an explicit ID that contradicts the filename), the own-rollout match (through a separate matcher), and the own-thread loop in `resolveCurrentCodexIdentityInHome`. The earlier reason to keep `codexSwitchRolloutMatches` strict, an omitted-ID disk candidate becoming an empty candidate that unbinds a bound pane, no longer applies: since `dd27c60a`, the cold scan binds only a listed ID equal to its filename's. Either option removes the split between a stopped and a running instance. |
| Trivial | `internal/session/codex_switch_identity.go`: `resolveCurrentCodexIdentityInHome` for unbound panes; `internal/session/instance.go`: the status pass's tmux hint | An unbound pane whose Codex holds only writer lock A gets a plain no-ID error, not a conflict. If Codex exits before the hint's PID read, the same pass binds the tmux hint B. The effect lasts one pass: if A never wrote a rollout, the next pass binds B anyway, and if it did, the resolver's disk branch rebinds A. A peer-owned B is the cold-pane hint row above. Returning `errCodexIdentityConflict`, as suggested, ends the pass before the live bootstrap and breaks `TestIssue2394_BootstrapBindsTheThreadTheLiveProcessOwns`. | CodeRabbit 6203842225, comment 4811617159 (rated Major) | **Follow-up.** Return a distinct "own thread unresolved" error, and on it skip only the hint and the disk fallback, so the live bootstrap still runs. Test: an unbound pane that holds only its lock, with an empty PID probe, stays unbound for that pass, and the bootstrap test stays green. |
| Trivial | `internal/session/codex_switch_identity.go`: `reconcileCodexSwitchBinding` | The switch keeps only the error from its first observation. If that observation saw own thread X and Codex exits before the second, a complete empty PID probe lets the cached ID bind and persist. That is wrong only when X is an older thread resumed inside the TUI, no status pass has rebound it yet, and Codex exits between the two reads. The source rollouts stay in the old home, so it can be recovered. Same root cause as 4811617159: an earlier own observation is dropped, and a later complete absence wins. | CodeRabbit 6203842225, comment 4811617165 (rated Minor) | **Follow-up.** Pass the first observation's own thread to the resolver, and refuse only the exits that rely on absence, the disk candidate and the cached ID, when it differs. Positive evidence in the second read may still override the first, as `TestCodexSwitchReconcileRequiresPairedRuntimeHome` requires. |
| Low | `internal/session/instance.go`: startup detection and the status disk fallback, SSH instances | SSH instances still reach the controller-home disk fallback. A remote Codex writes its rollouts in the remote home, which `ResolvedCodexHome` and `CodexRolloutIsResolvableLocally` already treat as unreadable here, so the scan can only find a local conversation whose cwd matches the remote project path. This predates the PR, which leaves the SSH path unchanged. Whether any setup relies on it, for example an SSH target that is this host, is not established. | Review of comment 4811617179 | **Follow-up.** Decide whether SSH instances skip the disk fallback, as `c081b355` does for sandboxed instances. |

Code close for the `codex_docker_rollout.go:29` follow-up, not adopted in this round: append a marker byte only when `head -c` fails while the first line is still being read. After a SIGPIPE the reader has already exited, so the marker never reaches it. `json.Unmarshal` then rejects a header that carries the trailing byte. Test it with a parser case, an exec header followed by `\x01`, that yields no head. Any script-level run belongs in CI. The change touches only `internal/session/codex_docker_rollout.go`.

```sh
{ head -c 4194304 "$rollout" || printf '\001'; } 2>/dev/null | head -n 1
```

Limits of this round's fixes:
- A sandboxed instance stays unbound until the container probe sees its first rollout, which Codex writes at the first turn. Before that turn there is no conversation to resume.
- `ec590a8d` still classifies a same-ID child written over a held rollout before the first header read by its new header, as the `codex_live_thread.go:80` row says.

#### CI observation: a test-isolation leak (2026-12-05)

| Severity | Where | Finding | Source | Verdict / next step |
|---|---|---|---|---|
| Minor | `internal/ui/issue391_tui_test.go:40`, `internal/ui/viewers_device_test.go`: `TestFitViewersBadge_DevicesThenCountThenEye` | `forceTrueColorProfile` sets the global lipgloss profile to TrueColor once per test process and never restores it. A later test that renders styled text gets 24-bit escapes such as `38;2;125;207;255`, and the badge test's `assert.NotContains(t, got, "2")` matches the escape's digits. On `e42f71eb` and `d81d2fb5` the test passed only on the workflow's automatic retry, which reruns it in a fresh process. It is outside this PR's changed files. | Go tests on `e42f71eb` and `d81d2fb5`, ui-web shard | **Follow-up.** Restore the previous profile with `t.Cleanup`, as `internal/ui/newdialog_test.go:688-690` does, or pin `termenv.Ascii` in the badge test. |

### CodeRabbit run at `dd91798a` (the fix run, 2026-12-05): reviewed, publication partial

The check reads "Review failed": GitHub timed out while CodeRabbit posted its 9 inline comments, so none of them reached a thread. The findings and the coverage, exactly the 12 requested paths, are in the bot's summary comment 7214427900. TruffleHog exited 1 on this file; that is a tool error, not a scan result. One PR comment answers all 9.

Fixed in `dd27c60a`:
- `internal/session/codex_switch_identity.go:116`, the cold-scan candidate ID. The listing and the validity check read the header separately, and the loop appended the listed ID. A header rewritten between the two reads could bind an ID that was never validated, or an empty one that unbinds a bound pane. The loop now binds only a listed ID equal to its filename's, the one the validity check confirmed; `TestCodexColdScanBindsOnlyTheValidatedID` covers both cases. Codex writes `session_meta` once, so this needs the file replaced between two reads. At the PR's base, `a0f8013f`, the validity check compared no IDs, so a stable header that contradicted its filename was bound with no race at all; `bf0e5184` (this PR) added that comparison and left only the two-read race this fix closes.
- `internal/session/issue2394_codex_foreign_rollout_test.go:95`, the complete-empty case on a host without tmux. Only the startup caller failed: it reads the tmux peer inventory before its disk scan, while the status caller passes an explicit empty exclusion set. The case now seeds a complete, empty inventory. Checked with a failing `tmux` first on `PATH` and with real tmux.

Does not hold:
- `internal/session/instance.go:4695`, restart recovery of a stopped, unbound instance. At the base, `a0f8013f`, this path never reached the disk fallback for a stopped session either: an absent tmux session made the forced probe fail (base `instance.go:3650` and `:4225`), and the pass returned. Restart also runs `guardCodexRecovery(true)` first (`codex_recovery.go:59-93`). It resumes the hook anchor's thread, refuses when main history exists without an exact ID, and allows a fresh launch only when there is no main conversation to resume. Exempting restart from the status recheck would add an adoption by cwd and time on stopped sessions, which the guard's contract forbids, and would bind a local rollout to a remote SSH session.

Corrected above:
- The `resolveCurrentCodexIdentity` disk-branch row (finding at `REVIEW-BACKLOG.md:10`): bound panes can move too, and every caller publishes the move.
- The `filterCodexProcessProbeCandidate` row (findings at `REVIEW-BACKLOG.md:121` and `instance.go:4086`, follow-up 4811912273): host candidates are affected too, a sandboxed pane never recovers, and an earlier binding can stay stale.
- The 4811617170 row (findings at `codex_switch_identity.go:194` and `instance.go:4710`): an omitted `cwd` or `thread_source`, and the same refusal in the status pass.

Upstream check for #11 (openai/codex main only; older releases were not audited): new thread IDs are UUIDv7, resume appends to the existing file without a new header, and revert copies `source` and `thread_source` into a differently named file. So current Codex writes no same-ID exec and user pair, which answers #11's open question for exec threads. Subagent IDs were not checked.

Noted while verifying, not assessed:
- Upstream revert names its file `rollout-<ts>-<thread>_<rollout>.jsonl`. Neither `codexSessionIDPathPatternRE` nor the rollout lookup glob matches that name, so agent-deck does not see a reverted thread's file.
- Resume writes no new header, so an interactive resume of a thread that `codex exec` created keeps the exec header, and every check that reads the observed header excludes the pane's own thread. Whether Codex's resume picker offers exec threads was not checked.

Deferred:

| Severity | Where | Finding | Leg | Verdict / next step |
|---|---|---|---|---|
| Low | Codex-home globs: `internal/session/codex_subagent_gate.go` (`codexRolloutPathInHome`), `internal/session/codex_live_rollout.go` (`codexUserRolloutsForCwd`), `internal/session/context_export.go` (`exactCodexRolloutMatches`), `cmd/agent-deck/harness_cmd.go`, `cmd/agent-deck/recall_rows_cmd.go` | These pass the Codex home to `filepath.Glob` as pattern text. A home whose path holds glob syntax breaks them: an unclosed `[` makes the pattern invalid, and a closed class such as `seat[1]` matches a sibling `seat1`, never the home itself. The own and cached lookups then miss, and the switch refuses. The cold disk scan has no inside-home check, though. With a sibling the class matches, holding a newer user rollout in the same cwd, and a verified cold pane, reconciliation binds the sibling's thread, and the export, which globs the same pattern, migrates the sibling's conversation; the export check does not catch it. A home configured with glob syntax was affected at the base. `05c5e1c2` (this PR) moved the resolver's lookups to the pinned physical home, so a clean alias pointing at such a home, which worked at the base, now refuses, or with that sibling binds the wrong thread. | CodeRabbit run at `dd91798a` (summary comment 7214427900, finding at `codex_switch_identity.go:59`; rated Minor) | **Follow-up.** Glob below a literal root at all five sites: `fs.Glob(os.DirFS(home), pattern)` with slash patterns, joined back onto the home, which needs no escaping on any OS. Test a `seat[1]` home with a matching `seat1` sibling that holds a newer same-cwd rollout, and a cold pane, both directly and through an alias: the binding stays, and the export finds the home's own file. |
| Trivial | `internal/session/instance.go`: the `statusLocked` comment on `updateCodexSessionForPass`; `internal/session/instance_test.go`: `TestUpdateCodexSessionUndeterminedProbeSkipsDiskFallback` | The comment says the parameter is true only when the pass is called from `updateStatus`. Since `6c4fb754f` the pass takes `i.mu` itself for any other caller and runs as a locked pass, so restart's call meets the status recheck too. Since the same commit a tmux session that is set but absent is a completed absence, and that recheck is what keeps restart from adopting a rollout by cwd and time. The test uses a nil tmux session, which still errors, so nothing pins the recheck. | Verification of the run's `instance.go:4695` finding | **Follow-up, with the test.** Correct the comment, and add a case with a set session whose presence reads false, a stopped status, an empty binding, a seeded empty peer inventory and a rollout the identity resolver cannot bind, so that only the recheck stands before the bootstrap scan. |
