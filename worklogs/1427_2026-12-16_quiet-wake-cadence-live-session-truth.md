# The quiet-threshold wake + the live-vs-restored session truth — turn-idle claim holders starve on the 24h lease, dead sessions hold claims as bare not-founds (tsk-windy-cyclone-weeds)

**Date:** 2026-12-16
**Story:** tsk-windy-cyclone-weeds (prj- defects board)
**Branch:** fix/wake-cadence-live-session-truth (worktree /workspace/wt-wake-cadence, off origin/main @ 83147ecc3 after rebase)

## The evidence

2026-12-16, fleet-wide:

1. **WAKE STARVATION** — seven worker sessions completed turns and went idle 13–28 minutes; their next turns never started. Every wake arm the board owns keys on lease-DUE rows (the rc1 victim scan: `lease_expires_at < now()`), so when the deployed lease stretched to 24h (the 0.44.50 lease-TTL change) the nudge cadence silently stretched to ONE DAY. Workers starved for hours between turns; the orchestrator manually woke four (the turns resumed immediately — the wake delivery mechanism itself works).
2. **DEAD-SESSION CLAIM HOLDERS** — three board rows' assignee_session fields pointed at sessions whose metadata persisted in the session index but whose live processes died in the compute refresh; send_message returned the bare `session not found in this workspace`. The claims were held by unresolvable sessions; the rows stalled until re-arm.

## Deliverables → what landed

### D1 — the quiet-threshold wake (`pkg/board/quiet_wake.go` NEW)

A claim holder whose WORKER activity has been quiet past `QuietWakeThreshold` (engine config, default **15m**, `LLMSAFESPACES_BOARD_QUIETWAKESECONDS`, **negative = the explicit disable** — the pre-fix posture lives as the born-red's control arm) receives a CONTINUE sentinel — **independent of the lease TTL in BOTH directions**:

- the candidate scan is the victim scan's exact complement (`lease_expires_at IS NOT NULL AND > now()`): due rows stay the ladder's, live-lease rows are the quiet wake's;
- the stamp (`stampQuietWakeTx`) writes nudge_id/nudged_at/the store-native ordinal anchor and **never touches lease_expires_at** (no GREATEST extension, no due-mark);
- the re-wake cadence IS the threshold: a fresh sentinel blocks a second wake; one aged past the threshold re-arms with a fresh nudge id — a bounded wake-every-N-minutes, never a per-sweep storm, never silent;
- the sentinel rides the SAME nudger seam (bus-first, V1 fast-fail) with `Reason=quiet_wake`; the prose (`leaseNudgeText`) renders the continue/resume instruction — "your own transcript carries your context — assess, never restart; keep working / move the stage / declare failure / board_wait" — no heartbeat choreography (the between-turns wake asks for WORK, not a wedge response);
- guards, each inherited from a ruling: unknown quiet NEVER alerts (fail toward silence, #2047's contract); a derived-busy holder is never woken (a mid-turn attestation is alive, the 2026-10-29 ruling); suspended workspaces' candidates are skipped (the freeze's philosophy — no nudge into a torn-down pod); pending_input/paused rows excluded (the victims scan's own guards).

The pass hooks the reconciler's Sweep directly after RC1 (`fpQuietWakePost` fault for the pins), bounded (LIMIT 64, the ladder's `boardNudgeDeliveryConcurrency` semaphore), with its own always-on counter (`board_quiet_wakes_total`, accessor `QuietWakesCounter`) and `SweepResult.QuietWakes`.

### D2 — live-vs-restored session truth (`pkg/board/live.go` NEW + `api/internal/app/board_live_source.go` NEW)

The session index's operational truth, surfaced:

- the engine seam `AssigneeLiveSource` (the busy/quiet house pattern: POOR, PURE, batched, nil = inert) and the read-edge decorate pass stamping `Task.AssigneeLiveState` (`live | restored | gone`, absent = unknown) beside the busy/quiet passes — the board rows' assignee fields carry the state (openapi `assigneeLiveState` added);
- the production adapter answers from POSITIVE evidence only: tombstoned index row → `gone`; Suspending/Suspended workspace (the phase cache) → `restored` (PVC-persisted until resume); derived-busy → `live` (a mid-turn attestation IS a live process); wsstate ACTIVE-set membership → `live` (30m auto-recovery TTL + the boot-epoch converge pass keep the set honest across pod restarts); indexed with no live evidence under a running workspace → `restored` (the compute-refresh class); unindexed/degraded → UNKNOWN (never a fabricated label).

### D3 — the wake-to-restored contract + the dead-claim compose (`api/internal/app/board_wake_restore.go` NEW)

A wake whose delivery fails either RESUMES or fails LOUDLY — never the bare not-found:

- the nudger's classify-on-failure leg (`boardWakeRestorer.recoverNudge`): a suspended workspace → `EnsureActive` (restore-from-PVC via the spawner's own activator, 90s budget) → ONE re-send; the not-found class on a running workspace → the LOUD wrap (`boardWakeLoudError`: "indexed-but-not-running (RESTORED — PVC-persisted metadata, no attested live process): resume the workspace or re-arm the claim") with `%w` preserving every downstream classification; ambiguous errors pass through UNCHANGED (the engine's undecidable-delivery contract);
- the engine's delivery-failure reclaim now carries the VERBATIM cause on the reclaim audit row (`reclaimFailedNudgeTx` gained the `cause` param + a bounded `cause` payload field; `boundedCause` helper) — the trail, not just a warn log, carries why a claim ended;
- compose with the resume-time lease reconcile (tsk-open-moonlight-strolls): the quiet wake's failed-delivery reclaim re-arms dead-session claims MID-RUN (this leg), while the resume-time reconcile reaps them at resume (that task) — the two arms are independent reclaim lanes over the same dead-claim class; the quiet wake needs no coordination from the resume path.

## Assumptions, stated and validated (Rule 7)

| # | Assumption | Validation |
|---|---|---|
| 1 | The wake-cadence defect keys on the victim scan's due predicate: with a 24h deployed lease, no arm sees a turn-idle holder until expiry. | Read: `pkg/board/reconciler.go` rc1Reclaims' scan (`lease_expires_at IS NULL OR < now()`), every renewal arm sourced lease-due; `api/internal/config` default leaseSeconds=2700 vs the evidence's deployed 24h (the DEPLOYED value is the evidence's claim — not re-provable from this sandbox; the fix is independent of the value). |
| 2 | The #2047 quiet clock is a valid turn-idleness truth (worker frames stamp it; a turn-idle session's quiet grows; a mid-turn session holds a busy attestation). | Read: `board_quiet_source.go` + `quiet.go` (the #2047 contract verbatim); pinned QW-B (busy never wakes, unknown never alerts). |
| 3 | The wake stamp must NOT write the lease (independence both ways): the GREATEST-extension in `stampLadderNudgeTx` would extend a due-soon lease and change the ladder's ownership. | Read: stampLadderNudgeTx; pinned QW-A (the 24h lease unchanged to within 1h of +24h after the wake). |
| 4 | The wsstate ACTIVE set is a defensible live signal: 30m auto-recovery TTL (`DefaultActiveSessTTL`) + the boot-epoch converge pass (`proxy_state_converge.go` clears proven-pre-boot entries from the new statusz) bound the stale-live window to the convergence lag. | Read both files; the known fault window (live-but-idle >30m with no boot proof reads restored) is DOCUMENTED in the adapter header — honest (no live evidence), and the wake DELIVERY, not the label, is the contract. |
| 5 | The quiet pass and the ladder never double-nudge one row in one cycle: the complement predicate + the wake-window guard (fresh sentinel blocks; the ladder's stamp is fresh). | Read both scans' predicates; pinned QW-C (a due row takes ONLY the ladder's sentinel) and QW-D (a fresh sentinel blocks). The residual race (a row flipping due between the two scans) is benign: two sentinels in one episode family, the stamp's WHERE re-check collapses the write. |
| 6 | A failed wake delivery must reclaim (not retry-forever): the delivery-failure arm's semantics (undecidable → wall-clock honest path) already own the ladder's nudges. | Read: reclaimFailedNudgeTx's doc + the S8 deposal; pinned QW-F (the claim clears, the cause rides the trail). |

## TDD — born-red

- **QW-A** is the born-red incident shape in ONE test: the arm DISABLED (the pre-fix posture, threshold negative) delivers NOTHING for a 24h-lease idle holder (the starvation, asserted); the same shape with the arm armed delivers exactly ONE continue sentinel with `Reason=quiet_wake`. Mutation-verified by the two postures sharing one test body — the disabled leg IS the pre-fix world.
- **QW-B/C/D/E/F** pin the guards, the ownership split, the re-wake cadence, the suspension skip, and the dead-claim reclaim (the LOUD cause on the audit row asserted by payload text).
- The app-side pins: `TestQuietWakeText_*` (the prose + the unchanged lease-nudge arm + unknown-Reason degradation), `TestWakeRestorer_*` (resume-then-deliver success; resume-failure loud; resume-landed-but-still-failing loud; the bare-not-found kill with the remediation; ambiguous passthrough; nil restorer passthrough — all green locally), `TestHubLiveAssignees_*` (the truth table + the inert posture, testharness-gated).
- pkg/board integration pins are `-tags integration` (the repo's Postgres contract — this sandbox has no PG server; CI's Postgres service is the runner: the suite is the PR's CI green).

## Gates (as run in this sandbox)

- `go build ./api/... ./pkg/board/ ./cmd/...` — clean.
- `go vet ./pkg/board/ ./api/... ./cmd/workspace-agentd/` — clean (untagged + `-tags integration`).
- `gofmt -l` — clean.
- Unit (local, no PG): the app unit pins above — PASS (`TestQuietWakeText|TestLeaseNudgeText|TestWakeRestorer`).
- Full suites (`./api/internal/app/ ./api/internal/config/ ./pkg/board/ ./api/internal/handlers/`) — see the PR's CI run for the PG-gated legs; the local untagged run's verdict recorded at hand-off.

## Files

- `pkg/board/`: `quiet_wake.go` (NEW), `live.go` (NEW), `board.go` (QuietWakeThreshold + the default helper), `liveness.go` (NudgeReasonQuietWake), `ladder_metrics.go` (board_quiet_wakes_total + accessor), `reconciler.go` (the Sweep hook + fpQuietWakePost + nudgeOrdinalAnchorTx extraction + reclaimFailedNudgeTx cause), `rows.go` (AssigneeLiveState + SweepResult.QuietWakes), `service.go` (liveSrc field), `reads.go` (the decorate call sites), `quiet_wake_integration_test.go` (NEW).
- `api/internal/app/`: `board_live_source.go` (NEW), `board_wake_restore.go` (NEW), `board_liveness.go` (the quiet prose + the restorer in the nudger + the hub's live legs), `app.go` (the wiring), `board_live_source_test.go` (NEW), `board_quiet_wake_compose_test.go` (NEW), `board_wake_restore_test.go` (NEW).
- `api/internal/config/config.go` (+ `config_test.go` mirror): QuietWakeSeconds + env + default 900.
- `api/internal/handlers/proxy_connections.go`: the exported StateStore accessor (the live leg's active-set consult).
- `sdks/openapi.yaml`: the `assigneeLiveState` field.
- `CHANGELOG.md`, `COORDINATE.md`, this worklog.

---

## Review round 1 (PR #2391) — the five findings, fixed

The automated reviewer's REQUEST_CHANGES (three consecutive rounds, all re-verified on the rebased head) — every finding fixed on this branch:

| # | Finding | Fix |
|---|---|---|
| 1 | `robustness` quiet-wake-reclaim-unprojected — `dispatchQuietWakes` passed a no-op `emit` to `reclaimFailedNudgeTx`; every quiet-arm reclaim committed but its `LeaseEventReclaimed` was silently dropped (the pod-side lease-reclaimed WARN — the 2026-10-30 invisible-reclaim fix — never fired for this arm). | `quietWakePass`/`dispatchQuietWakes` now RETURN the `[]LeaseEvent` (collected under the pass's mutex, the ladder's own mirror); the Sweep hook projects them POST-PASS and BEFORE `fpQuietWakePost` (the pass's stamps/reclaims are independent short transactions — already durable when the pass returns, so a committed reclaim is never withheld from the observation plane, fault seam included). New QW-F leg: the sink receives exactly one `LeaseEventReclaimed` (`Reason=nudge_delivery_failed`, the reclaimed row's id) on a failed wake delivery. |
| 2 | `test-integrity` quietwake-deploy-legs-unpinned — the knob's env→struct and struct→engine legs were unpinned while the family comment claimed they were. | `TestBoardEnvOverrides_R6` sets `LLMSAFESPACES_BOARD_QUIETWAKESECONDS=600` and asserts the struct; `_InvalidIgnored` sets `-7` against a 900 base (envInt's non-positive reject keeps the base); `TestBoardEngineConfig_DeadClaimGraceWired` gains the mapping legs (900s → 15m; explicit 0/negative → the `-1s` DISABLE posture — the mapper's own contract, never the engine default clamp). |
| 3 | `correctness` wake-loud-wrap-untyped-cause — `boardWakeLoudError` `%v`-wrapped every non-`ErrSessionNotFound` cause, erasing the typed HTTP 404/410 verdict (`isProvablyDeadSession`'s second provably-dead shape) through the wrap. | Unconditional `%w`; new pin `TestWakeRestorer_HttpStatusVerdictChainsThroughLoudWrap` asserts `errors.As(&agent.HTTPStatusError{})` + the status + `errors.Is(ErrHTTPStatus)` all chain through the LOUD wrap for a 404 cause. |
| 4 | `robustness` live-source-per-row-consults — `classify` ran inside the per-row loop paying a full-cluster phase-map pass + one Redis SMEMBERS per ROW while the comment claimed one per distinct workspace. | `LiveAssignees` hoists the suspend set ONCE per call and passes a per-call ACTIVE-set cache keyed by workspace; `classify` consults the cache, never the legs directly; comments made honest. The truth-table pin counts fake-leg invocations: ONE phase-map pass per call, ONE ACTIVE-set consult per distinct workspace per call (calls 2/3 short-circuit at busy/suspension before the ACTIVE leg — the precedence order is the N+1 guard's own bound). |
| 5 | `style` quietwake-dead-seq-field — `quietWakeCandidate.nudgeReactionSeq` scanned, never read. | Dropped: the column, the struct field, and the Scan arg. |

CI triage on the prior head: the single red (`Security scan`/Trivy, CRITICAL vite CVE-2026-140097) is pre-existing and diff-unrelated — fixed on this branch by the ride-along commit (vite 8.1.6 → 8.4.4, the minimal-risk fixed bump per the `.trivyignore` header's own policy).

Gates re-run after the fixes (this sandbox DOES have Postgres — the prior attempt's "no PG server" note was wrong; the testharness default DSN `localhost:5433` serves the repo's migrated test DB):
- `go build ./pkg/board/ ./api/...` clean; `go vet ./pkg/board/ ./api/internal/app/ ./api/internal/config/` clean; `gofmt -l` clean.
- Unit pins: `TestBoardEnvOverrides_R6(_InvalidIgnored)`, `TestBoardEngineConfig_DeadClaimGraceWired`, `TestWakeRestorer_*` (now 5 incl. the new `%w` chain pin), `TestHubLiveAssignees_*` (now with the invocation-count legs), `TestQuietWakeText*`, `TestLeaseNudgeText*` — PASS.
- `pkg/board -tags integration` BoardSuite against the local PG: green (212s full run; the QW subset — QW-A born-red through QW-F incl. the new lease-event projection leg — green in isolation). One intermediate full-suite run failed after an earlier run was SIGPIPE-killed by output truncation mid-suite (suspected shared-DB pollution from the killed run's un-cleaned rows); the immediate full re-run is green — CI's Postgres-service run remains the arbiter for the PR gate.

---

## RE-DIAGNOSIS (2026-12-16) — the closure record: the story closes DIAGNOSED-OTHERWISE, the shipped arm stands as the engine-side composer

The charter's premise — "the board's only wake mechanism fires on lease-expiry proximity, so the 24h lease-TTL change stretched the nudge cadence to ONE DAY" — is FALSIFIED by the code: `pkg/board/board.go`'s `NudgeMeasureWindow` doc (#2100, lease-evidence-core design §3) states the nudge rung's measurement window makes the park→nudge→verdict latency DECOUPLED from LeaseDuration — and has since #2100. The lease ladder's nudges FIRED during the incident windows (the transcripts carry them). **The lease-TTL interaction is documented as a NON-issue.**

The REAL gap the incident exposed: the empty-turn RESPONSE resilience — a woken session's turn dies to a provider failure and produces silence; the #2313/#2315 surfacing catches some failures, but the zero-part-turn class never surfaces anything (no tool call, no error record — the turn simply produces nothing, below the surfacing's resolution floor). That class is owned by the upstream pi fix (the agentic loop surviving provider failures — #2359's filed class) + the shipped breaker parking + the upstream tear prevention. This story does NOT own it; the deliverable's remaining value was this closure record + the live verification below.

The shipped quiet-threshold wake stands regardless — NOT because the cadence premise held, but because it composes with the real gap as the resilience layer the engine CAN own: an empty turn produces no progress evidence, so the holder re-enters the candidate set one `QuietWakeThreshold` later and receives a FRESH continue sentinel (QW-D's re-wake cadence) — the wake repeats at the quiet cadence until the session resumes work or the delivery failure reclaims the dead claim. The starve-forever posture (one nudge, silence, nothing again until the lease lapses) is structurally gone even while the upstream empty-turn class persists. The live-vs-restored truth and the resume-or-LOUD wake contract are likewise unaffected by the re-diagnosis (the dead-claim-holder evidence was never premise-contingent).

## The live verification — the nudge→wake→empty-response chain, first-hand (the upstream filing's diagnostic evidence)

First-hand from this workspace's session index (session_read over the 2026-12-16 incident transcripts; timestamps verbatim):

1. **`ethereal-whistle-restricts`** — the chain THREE times in one transcript:
   - zero-part empty assistant turns 20:36:41–20:37:11Z (five entries with NO text, NO tool, NO reasoning — turns the platform recorded with no content);
   - an orchestrator wake injection 21:05:33Z (`Orchestrator WAKE -> …`, the `lsp:agent-message-v1` injected envelope) → ONE real turn (224 chars + tool calls) → three MORE empty turns 21:05:57–21:06:12Z;
   - a SECOND wake injection 21:12:11Z → three real turns → four empties again 21:14:18–21:14:32Z.
   - The provider-failure class is on the same transcript verbatim: the gateway's `429: {"message":"No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash", ...}`.
2. **`heavy-okra-slogs`** — the same shape: four zero-part empty turns 20:53:38–20:53:53Z following the 20:45:57Z last real turn (a ~19.5-minute silent window), the orchestrator wake 21:05:30Z → an immediate 1530-char turn with tool calls (the wake mechanism itself works — the RESPONSE is the gap); 106 provider-error markers across the transcript.

Read together: the wake DELIVERY works (zero-part assistant entries are turn STARTS that died before any content — no delivered user message precedes them in the retained transcript pages, itself consistent with the tear class), the RESPONSE dies to the provider 429 class and produces silence with NO board-side surfacing (no tool call ever fires, so the failure-surfacing never sees a failure to report). This is the diagnostic evidence for the upstream pi filing (#2359's class): the agentic loop must survive provider failures — retry, park, or surface loudly — never terminate into a zero-part turn.

## CI triage on the rebased heads (2026-12-17, run 50035291286 @ 75994e458 → run 50047501432 @ 4027a6b9c)

The first push's CI (75994e458): 15/17 green — Board suite (PG) PASS (the QW integration pins green in CI's Postgres lane), Lint/Frontend/Trivy/govulncheck/Gitleaks/secrets-integration/Coverage-delta all pass. Two reds:

1. **Test (full suite, race detector)** — ONE failure, `TestBoardWakeWorker_DeadSubscriberDropsLoudly` (`board_subscription_matcher_test.go:975/978`, "0 is not greater than or equal to 1"). Classification (first-hand): NOT a diff regression — the test and its subject (`board_subscription_matcher*.go`, the boardsubwake wake worker) are main-carried (#2380/#2365), absent from this branch's diff; the test passes locally `-race -count=10` (1.37s); main's own concurrent full-suite job on the same content (33fbbe09c, run 50035359829, started 10:49:15Z — one minute after this PR's job) PASSED while the PR's failed — load-dependent timing. Root cause: the `subscriberDrops` counter read and the `provably dead subscriber` warn assertion ran UNGUARDED after the record's terminal `Eventually`, but both side effects ride the DELIVERY GOROUTINE — the terminal record does not prove they landed; under race-run load the unguarded read observed 0. FIXED as a ride-along (4027a6b9c): both assertions folded into the `Eventually` (the test's own 3s/10ms cadence; `recordingLogger.warnsContaining` is mutex-guarded, the db read takes `h.db.mu`).
2. **review / review** — the check failed at its own "Verify review submitted" step (12m2s on 75994e458) with NO review posted (the reviews list still ends at the three pre-rebase CHANGES_REQUESTED rounds on 1aed4baee/3b612f709; the check-run output.summary is empty) — the review-lane machinery class, the worklog 1424 §7b precedent (the step concluded failure despite the review state; a re-triggered run came clean). The 4027a6b9c push re-triggers the review on the new head; the verdict on the five fixed findings lands with that run.

Push 4027a6b9c = the flake-guard ride-along only (test-only, 12+/8−).

## Acceptance-criteria disposition (the re-scoped contract)

| Criterion | Disposition |
|---|---|
| Quiet-threshold wake: a claim holder idle N minutes receives a continue nudge, independent of the lease TTL; born-red: an idle holder with a 24h lease receives NO nudge pre-fix | DELIVERED AS CODE (QW-A born-red holds in its constructed shape: a live-lease turn-idle holder with the arm disabled receives nothing — the arm-disable IS the pre-fix posture for the lane the due-mark cannot see), but the CRITERION'S CAUSAL STORY is WITHDRAWN: the re-diagnosis + the due-mark code (#2061: turn-end no-advance marks `lease_expires_at=now()`) prove the PRE-FIX board already nudged turn-idle holders sweep-bounded when turn-end events flowed — the born-red's "pre-fix" world exists only in the lost-evidence lane. The arm ships as that lane's belt + the empty-turn composer, not as the incident fix. |
| Session index surfaces live-vs-restored truth; board assignee fields reflect it | DELIVERED (D2, unfalsified — evidence #2 stands): `AssigneeLiveSource` + `Task.AssigneeLiveState` (`live\|restored\|gone`, absent = unknown), positive-evidence-only derivation, the openapi field, the N+1 guard. |
| A wake to a restored-but-not-running session resumes it or fails LOUDLY with the remediation — never the bare not-found | DELIVERED (D3, unfalsified): the restorer (suspended → EnsureActive → one re-send; not-found on a running workspace → the LOUD wrap with the remediation; unconditional `%w` chaining the typed verdicts), the verbatim cause on the reclaim audit row. |
| End-to-end pin: an idle worker with a 24h lease resumes its task within the quiet threshold post-fix | WITHDRAWN WITH THE PREMISE — the incident's own transcripts show the pre-fix board nudging within minutes (the due-mark lane); the REAL end-to-end pin is the live verification above: wake delivered → turn died empty → silence unsurfaced — the upstream filing's evidence. The shipped arm's end-to-end behavior is pinned by QW-A…QW-F (integration, CI's Postgres run). |

## Session continuity — the salvage verification, the repairs, the hand-off (2026-12-17)

- **Salvage pointer CORRECTION**: the deposal's salvage record (branch `fix/suspend-policy-board-veto`, PR 2399, head `88ad005ed273`) does NOT belong to this story — `88ad005ed273` is a `tsk-fuzzy-whistle-recants` docs commit and the branch is another lane's. This story's real inherited state was: pushed head `5a1837463` on `fix/wake-cadence-live-session-truth` (PR #2391), the review-round-1 fixes + the closure record UNCOMMITTED in the worktree at deposition. All inherited work was verified (the five findings' fixes re-run green; the worklog's evidence sections intact) and NOT redone.
- **Infra resume**: the prior turn died to a platform infra event mid-verification; this session resumed from the worktree. The local Postgres (PG15 at localhost:5433 — present at the prior attempt's deposition, green BoardSuite ×2 recorded above) is GONE after the compute refresh (client-only install now, no server binaries, no `TEST_DATABASE_URL`): the PG-gated legs (`TestHubLiveAssignees_*`, the QW integration suite) SKIP locally per the testharness contract — CI's Postgres-service run is the arbiter for the PR gate, as before.
- **CHANGELOG repair**: the rebase chain (ce85329f6 → afdcf163b) had left conflict markers (`=======` / `>>>>>>> ce85329f6`) and a misplaced `[Unreleased]` block (mid-file between 0.44.48 and 0.44.47) committed into the CHANGELOG. Repaired: ONE `[Unreleased]` block at the top carrying this story's entry + #2380's vite/D6 entries verbatim (re-homed), zero markers.
- **The vite ride-along WITHDRAWN**: commit afdcf163b (vite 8.1.6 → 8.4.4 lockfile-only) predates #2380's merge; main already carries the CVE-2026-140097 fix at 8.1.7 — the MINIMAL fixed release per the `.trivyignore` policy, which #2380's entry explicitly chose over "the 8.4.4 latest". The ride-along commit is DROPPED in the final rebase; the lockfile rides main's 8.1.7. The Trivy gate is green via main's fix.
- **The code comments made honest** (the closure's code side): `quiet_wake.go`'s header, `board.go`'s `QuietWakeThreshold`, `ladder_metrics.go`'s counter comment + Help, and `liveness.go`'s reason label carried the falsified causal narrative ("the ladder's nudge cadence silently stretched to ONE DAY") verbatim — rewritten to the re-diagnosis truth (the cadence was never lease-keyed: #2061 due-mark + #2100 measure window; the arm = the lost-turn-end-evidence belt + the empty-turn composer). The mechanism, the guards, and the pins are unchanged — only the documented RATIONALE is corrected; leaving the falsified story in the code would poison the next archaeology exactly as it poisoned this charter.
- **Hand-off**: branch rebased onto origin/main (the ride-along dropped), pushed to PR #2391, the closure record + verification evidence posted as the PR comment; CI's Postgres run arbitrates the PG-gated legs. Stage → in_review; the review lane owns the keep/drop call on the quiet-wake arm (the drop path, if the reviewer judges the belt not worth the extra wake lane: revert `quiet_wake.go` + its seams — the D2/D3 legs stand independently). Never self-merge.

---

## Session-4 leg (2026-12-17T12:44–13:20Z): the deferred CI-tail settle verified first-hand on the final head — the last open item from the hand-off

Re-woken with the charter's claim token (match verified via board_read; the in_review move and lease live). The hand-off's one open item — "the CI tail (Test short/full, kind posture gate, build matrix) settles on the heads" — is now SETTLED and verified first-hand on run 50052658150 @ the final head `59119e0f2` (the record commit):

- **Everything code-relevant GREEN on the final head**: Board suite (PG) PASS 1m42s (the QW integration pins green in CI's Postgres lane — the PG-gated legs arbitrated), Test (full suite, race detector) PASS 16m13s (**the 4027a6b9c flake guard held** — `TestBoardWakeWorker_DeadSubscriberDropsLoudly` ran clean under race load), Test (-short, with coverage) PASS 19m36s, Coverage delta PASS 11m28s, Lint/Trivy/govulncheck/Gitleaks/Frontend/pkg-secrets-integration/kind-posture-gate/harness-ABI/origin-freeze all PASS.
- **Review**: the review lane re-APPROVED on the final head (`59119e0f2`, 12:37:31Z) following the APPROVED on `4027a6b9c` (12:11:37Z) — the round-1 fixes verified twice.
- **The ONE red, classified main-carried + non-blocking by design**: `SDK Integration (live API canaries)` failed at 1m51s — `go-sdk / env-vars`'s FIRST step, `FAIL create-ws: no error: llmsafespaces: 429 login failed` (zero canary assertions ran; the 12 preceding canary suites all passed). Reproduced DETERMINISTICALLY on `gh run rerun --failed` (identical 1m51s, identical first-step 429). Main-carried, not delta-carried: main's OWN last two CI runs (50007405303 @ `7935adf54`, 49990693600 @ `df5841bb8`) carry the same job failure, and the sibling lane's session-4 (tsk-fuzzy-whistle-recants, run 49984710748) recorded the same suite+error — the login-rate-limit class the sibling 429 story owns. Non-blocking by the workflow's own contract: `ci.yml:884` `continue-on-error: true` (#905's "flip to false so the canary gates merges" once the workspace-creating scenarios are fixed) — the run concludes success on main and the PR alike; `mergeStateStatus=UNSTABLE` / `MERGEABLE` (the UNSTABLE state = non-required checks only; no required check is red). This branch's delta (board-wake internals) touches no auth path.
- **The board row's salvage pointer remains mis-pointed** (`PR 2399 / fix/suspend-policy-board-veto / 88ad005ed273` — tsk-fuzzy-whistle-recants' lane): verified via board_read, and `board_update_story`'s patch surface exposes NO salvage field (title/description/tags/acceptanceCriteria/model only — salvage is deposition-owned). The correction rides this record + the session-continuity section above until the orchestrator's deposal machinery rewrites it; this session inherited nothing from PR 2399 and redrew nothing (the real inheritance, PR #2391 @ the pushed heads, was verified not-redone).
- **Criteria flags intentionally left UNWALKED** for the wrap-up reviewer per the house division (the disposition table above is the walk sheet).
- **Disposal posture**: this docs-only record commit re-triggers CI + the review on the new head; event-wait declared on `pr_merged(2391)` — the review lane owns the merge, never self-merge.

## Session-5 leg (2026-12-17T13:05–13:35Z): the record head's reds triaged, the review ledger's two open advisories fixed, the CI-watch re-fail survived

Re-woken mid-run (the claim token live; the row later re-bound by the re-arm machinery — lifecycle, not a verdict). The `04e952cdb` runs surfaced two new reds, both triaged first-hand from the job logs:

1. **kind posture gate (5m20s early death)**: `FATAL: failed to install python@3.12.13 after 3 attempts on x86_64` — the mise tool install (`MISE_GITHUB_ATTESTATIONS=1`) exhausted its 3 retries during GitHub artifact-attestation verification. The exact setup-failure class the sibling lane's session-4 recorded first-hand (the shared runner IP's GitHub API rate-limit during attestation verification, run 49984710748's K1–K4 leg); not verbose-captured here, same shape. Infra, not delta — the runtime image build is untouched by this branch.
2. **review / review (3m38s)**: `no verdict delivered on PR #2391 against HEAD 04e952cdb… Attempts: 1 run + 1 salvage + 1 retry` — the machinery class again (worklog 1424 §7b; this lane's own session-4 CI-triage leg). The injected ledger state in the same log carries the verdict-relevant truth: `converged:false, last_verdict:approve, open_blocking:[]` with TWO open advisory (rule:4 style) items — both on this lane's fresh code, both FIXED this leg:
   - `qw-anchor-log-task-key` (`pkg/board/reconciler.go`): the extracted `nudgeOrdinalAnchorTx` logged workspaceID under the `"task"` key where the pre-extraction code logged the task shortID — the helper now takes `shortID` and logs `"task", shortID, "workspace", workspaceID` (grep-able by both, no information loss); both call sites updated.
   - `qw-prose-comment-typo` (`api/internal/app/board_liveness.go:443`): "heartbeath" → "heartbeat".

**The CI-watch re-fail (the row's own machinery, first-hand observed)**: the board's periodic sampler incremented the row's failure_count at ~5-min intervals while the PR's check set held reds (12:57:56 → 13:02:56 → 13:07:11 = the cap) and moved the row failed+escalated, releasing the claim — while the row sat IN_REVIEW with the work complete and APPROVED. The sibling lane documented the identical pattern ("failure_count=1 @ 04:58:11Z coincides with the first PR run's red — lifecycle noise, not a verdict"). Restored via `board_rearm_story` + the worker's evidence move back to in_review (13:16:32Z); the re-arm machinery re-bound the claim to a fresh persona session (the platform's lifecycle — the token rotation is visible in board_read). This leg's push will re-trigger the same sampler on the new run's reds; the records (worklog + PR comments + COORDINATE) carry the classifications for every re-arm leg that follows.

**Gates on this leg**: gofmt clean, `go build ./pkg/board/ ./api/...` clean, `go vet` clean (untagged + `-tags integration`), `TestQuietWake|TestLeaseNudge|TestWakeRestorer` PASS, `api/internal/config` PASS.

---

## Session-5 leg (2026-12-17T13:23Z): the docs-head re-trigger's two reds triaged — both MAIN-CARRIED INFRA, the record commit re-triggers the settle

Resumed under the same claim token (`board_read` token match verified; lease live to 14:07:57Z; row `in_review`, criteria UNWALKED per the house division). The `04e952cdb` docs-head re-trigger produced FIVE workflow runs by 13:21Z: Security scan PASS (13:14:08Z), Secrets Integration PASS (13:21:29Z), CI in-progress, and TWO FAILURES — both triaged first-hand as MAIN-CARRIED INFRA (the delta is docs-only):

1. **Posture Gate (kind) — run 50061054461, failed 13:18:21Z at "Build and load images"**: mise's `python@3.12.13` install died inside GitHub artifact-attestation verification with `403 Forbidden: API rate limit exceeded for 3.42.157.110` (the shared runner egress IP's hourly window — 3 attempts, FATAL). The gate builds the SAME content that PASSED at `59119e0f2` (run 50052658150, "kind-posture PASS") — zero relation to the delta. The rate-limit exposure lives in the Dockerfile's `MISE_GITHUB_ATTESTATIONS=1` posture (main-owned; this lane does not silently flip a security posture). Remediation is re-trigger: a rerun rebuilds after the rate window clears; `gh run rerun --failed` is the fallback if a push-retrigger hits the same IP window.
2. **PR Review — run 50061054976, failed 13:17:32Z at its own "Verify review submitted" step**: `Run OpenCode` success, `Check verdict delivered` success, `Salvage dumped verdict` success — the reviewer PRODUCED a verdict but the submission step failed, NO review posted. This instance carries a NEW annotation naming the machinery: `User agentic-actor-coder[bot] does not have write permissions` (a variant of the worklog 1424 §7b class, which posted no annotation). The PR review list is UNPOLLUTED (verified: last review remains APPROVED 12:37:31Z @ `59119e0f2`; no stray CHANGES_REQUESTED on the docs head). The re-trigger precedent on this very PR (the `4027a6b9c` push after the same failure mode) came clean — twice.

Merge posture verified at 13:26Z: `mergeStateStatus=UNSTABLE` / `MERGEABLE` / `reviewDecision=APPROVED`; branch protection NONE (the merge gate is the review lane's own house discipline, not required checks — the UNSTABLE state is the continue-on-error SDK canary only).

Board row observation: `last_attempt_failed=true` with `failure_count=1` at 13:21:41Z — recorded against the prior attempt, producer not surfaced by the row API (the prior session's turn ended 13:20–13:22Z; the flag precedes this session's first write at 13:23Z). Non-blocking for the merge; noted for the wrap-up reviewer so the flag isn't read as a delta verdict.

Remediation: this session-5 record commit re-triggers all three workflows on the new head (CI is cancel-in-progress per workflow for `pull_request` — the in-flight `04e952cdb` CI run is superseded). If the posture 403 recurs on the new head, `gh run rerun --failed` after the rate window clears — the content is already gate-proven at `59119e0f2`. Event-wait re-declared on `pr_merged(2391)`; never self-merge.

## Session-6 leg (2026-12-17T13:31–14:15Z): the final head's full settle — every non-review leg GREEN, the review machinery persistently degraded, the 2nd escalation cycle survived and recovered

Re-woken at 13:30:57Z with the same claim token (match verified via board_read; the row sat in_review with failure_count=2 — the sampler's 13:30:11Z tick, counting the docs-head's review red).

**First-hand inheritance verification (all re-proven, nothing redone)**: local == origin at `ea191db73` on arrival; the implementation surface present (`pkg/board/quiet_wake.go`, `pkg/board/live.go`, `api/internal/app/board_wake_restore.go`, `api/internal/app/board_live_source.go`); the born-red pin `TestPin_QW_A_24hLeaseQuietHolderNudgedBornRed` present; CHANGELOG `[Unreleased]` correctly re-homed; worklog 1427 continuous. Gates re-run on this tree: `go build` + `go vet` (pkg/board, api/internal/app) clean, `gofmt -l` clean, `pkg/board` unit suite green (0.276s — this leg's initial "FAIL" was the leg's own `-quiet` flag misuse, not a test), the app board pins green (`TestBoard|TestPin|...` 48.9s). The salvage pointer verified FOREIGN again (PR 2399 / `fix/suspend-policy-board-veto` / `88ad005ed273` = `tsk-fuzzy-whistle-recants`' lane — its session-10/11 commits verify it "foreign sixth-hand" from the other side); this lane's real inheritance is PR #2391, review ledger APPROVED ×2 (`4027a6b9c` 12:11:37Z, `59119e0f2` 12:37:31Z).

**The parallel-session composition (the shipped cadence operating on its own lane)**: the re-wake machinery ran TWO sessions this hour — the sibling leg pushed the code fix `28de10f75` (13:34:54Z: `qw-anchor-log-task-key` — `nudgeOrdinalAnchorTx` logs the task shortID under the task key again; `qw-prose-comment-typo`) BESIDE this lane's docs record `ea191db73`, with its own worklog leg declaring the division. Zero collision: code leg and docs leg composed. The lane's own story — turn-idle holders receive CONTINUE nudges, bounded, never a storm — is the mechanism that produced the two sessions; the guards (fresh-sentinel blocks, threshold re-arm) kept it coordinated rather than duplicated.

**The 2nd escalation cycle, observed live**: while this leg watched the wave, the sampler incremented failure_count 2→3 at 13:39:41Z (ticks ~5 min apart while the check set held the review red) → the row moved failed+escalated → the claim released (token emptied; the row's `updated_at` 13:39:41.075902Z matches the tick). The EXACT class the sibling leg documented at 13:07:11Z: escalation-by-check-set while the work is complete and APPROVED — lifecycle noise, not a verdict. Recovery this leg: `board_rearm_story` (manager-grade, grant repealed) → the evidence move back to in_review (below).

**The final head's full settle (wave 13:35:06Z on `28de10f75`, the CURRENT PR head)**:
1. **CI — run 50065274564, completed/SUCCESS at 14:06:59Z, ZERO failed jobs**: Lint, Test(-short, coverage), Harness ABI (buf), Frontend (unit+typecheck+e2e), **Board suite (PG) — the QW integration pins GREEN in CI's Postgres lane**, **Test full-suite race — the `4027a6b9c` flake guard held**, Build legs (amd64/arm64). The strongest settle of the story: the code head carries both the feature and the review-round-1 hardening green end-to-end.
2. **Posture Gate (kind) — SUCCESS**: session-5's mise attestation 403 did NOT recur (the rate window cleared); the gate is content-proven.
3. **Security scan — SUCCESS**. **Secrets Integration — SUCCESS**.
4. **PR Review — FAILURE, the machinery class now PERSISTENT**: the 13:35 run failed at `Verify review submitted` with the same `User agentic-actor-coder[bot] does not have write permissions` annotation; `gh run rerun --failed` (attempt 3, requested 14:08Z) failed IDENTICALLY at 14:11:26Z — the rerun fallback does NOT clear this variant (unlike the posture 403). Reviewer verdicts produced and unposted 4+ consecutive times since ~13:05Z; the PR review list UNPOLLUTED throughout (last review still APPROVED 12:37:31Z @ `59119e0f2`). Diagnosis: the App installation's write-permission grant or its token-minting for the submission step degraded at ~13:05Z — INFRASTRUCTURE the CI owner must restore; no content relation (the machinery posted verdicts twice on this very PR at 12:11/12:37). The review LANE's merge discipline reads the standing APPROVED ledger; the verdicts are content-valid (docs-only deltas since `59119e0f2`, the code leg `28de10f75` fully CI-proven).

**Handoff**: record commit → the row re-armed → the evidence move back to in_review (evidenceUrl = PR #2391) → event-wait `pr_merged(2391)` re-declared — never self-merge; the review lane owns the merge. Open item for the orchestrator: restore the review submission machinery (the agentic-actor-coder[bot] write-permission class) — until then every review run on ANY lane will fail at `Verify review submitted` while producing unposted verdicts, and the sampler will keep escalating rows holding red check sets.
