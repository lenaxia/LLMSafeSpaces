# TLA+ Models of the Platform's Distributed Mechanisms

Formal models of the platform's distributed mechanisms (the board, session state,
turns, the image factory and the workspace phase machine), written and
**machine-checked with TLC** (complete state-space exploration, no errors). Every
`MC_*.cfg` row in `models.tsv` runs in the CI lane:

| Model | States | Verified |
|---|---|---|
| `SprintBoard.tla` | 1,402,083 distinct (`MC_SprintBoard`) + 177,188 (`MC_SprintBoardRequeue`, the requeue liveness leg) | 17 safety invariants + 12 transition-safety properties + 1 liveness property, plus `RequeuedEventuallyRepicked` on the requeue leg; 12 counterexample regressions (`NEG_EventWait*.cfg`, `NEG_LapseOverridesBusy.cfg`, `NEG_NoClaimToken.cfg`, `NEG_NoSlotCheck.cfg`, `NEG_NoResumeReconcile.cfg`, `NEG_BlindSourceAdmits.cfg`, `NEG_RequeueNeverRepicked.cfg`, `NEG_RefusedVerdictStrike.cfg`, `NEG_ReviewerEventWaitReaped.cfg`, `NEG_PhantomReapStrikesEventWaiter.cfg`, `NEG_ReviewerReapStrikesEventWaiter.cfg`) that must keep failing |
| `SessionPropagation.tla` | 56,613 distinct | 11 safety invariants + 4 temporal properties |
| `GenerationBreaker.tla` | 8,244 distinct | 8 safety invariants + 4 liveness properties |
| `FailureAccounting.tla` | 4,704 distinct | 4 safety invariants + 1 transition property + 1 liveness property (one claim episode, one failure count; no verdict from an absent registry); 1 counterexample regression (`NEG_AnsweredStrike`) that must keep failing |
| `TurnLifecycle.tla` | 141,689 distinct | 7 safety invariants + 3 liveness properties ([design 0081](../../design/0081_2026-12-27_server-authoritative-turn-lifecycle.md), amended, with the PR-3 window fixes); 0081 as written and PR-3 as built fail some (recorded below); 1 counterexample regression (`NEG_RestartUnobserved`, #2596) that must keep failing |
| `TurnLifecycle.tla` | 190,507 distinct | 7 safety invariants + 1 action property + 4 liveness properties (design 0081, amended, with the PR-3 window fixes, the #2585 provider deadline against a provider that may never answer, and the #2596 restart signal); 0081 as written and PR-3 as built fail some (recorded below); 2 counterexample regressions (`NEG_NoTurnDeadline`, `NEG_RestartUnobserved`) that must keep failing |
| `SessionTurnLifecycle.tla` | 213,824 distinct | 6 safety invariants + 1 liveness property (fixed protocol); the buggy protocol's counterexamples recorded below |
| `TriggerFiring.tla` | 7,592 distinct | 6 safety invariants + 1 action property + 2 liveness properties (cron claim and fire across replicas, the run status machine, the breaker); 4 counterexample regressions (`NEG_*.cfg`) that must keep failing |
| `KeyRotation.tla` | 2,318 distinct | 5 safety invariants + 2 liveness properties (KEK rotation, keyrewrap CAS, retained wraps); 3 counterexample regressions (`NEG_*.cfg`) that must keep failing |
| `ImageBuildLifecycle.tla` | 136,440 / 1,088,218 / 1,264 / 5,944 distinct (4 configs) | 7 safety invariants + 1 action property + 2 liveness properties, against a faulty provider; 4 counterexample regressions (`NEG_*.cfg`) that must keep failing |
| `BoardSweepConcurrency.tla` | 149,008 distinct | 3 safety invariants + 3 liveness properties (the #2535 board-pool deadlock class); 3 counterexample regressions (`NEG_NestedAcquire`, `NEG_NoAcquireTimeout`, `NEG_BusyBeltInSweepTx`) that must keep failing |
| `WorkspaceLifecycle.tla` | 2,021 distinct | 5 safety invariants + 2 action properties + 4 liveness properties (the controller's workspace phase machine); 5 counterexample regressions (`NEG_*.cfg`) that must keep failing |
| `SessionIndexReconcile.tla` | 369,044 distinct (bound 480,000) | 3 safety invariants + 3 liveness properties (the fixed anti-entropy protocol); 4 counterexample regressions (`NEG_*.cfg`) that must keep failing |
| `SessionIndexReconcile.tla` | 357,732 distinct (bound 480,000) | 5 safety invariants + 3 liveness properties (the fixed anti-entropy protocol; since tsk-glassy-snorkel-rockets an instance of `AntiEntropy.tla`, same state space); 7 counterexample regressions (`NEG_*.cfg`) that must keep failing |
| `RequeueFairness.tla` | 448 distinct | 4 safety invariants + 1 action property + 2 liveness properties (the fail-verdict requeue's ordering in both directions); 1 counterexample regression (`NEG_RequeueUncapped.cfg`) that must keep failing |
| `HarnessOffer.tla` | 241 distinct | 6 safety invariants + 1 liveness property (the harness offer/bind across API and controller); 1 counterexample regression (`NEG_HarnessOfferNoDeliverability.cfg`) that must keep failing |
| `AntiEntropy.tla` (generic) via `AE_ConfigDelivery.tla` / `AE_WorkspaceLifecycle.tla` / `AE_SessionRuntime.tla` | 55,094 (bound 72,000) / 15,730 (bound 21,000) / 10,938 (bound 14,500) distinct | per plane: safety + liveness properties of the generic reconcile protocol; 12 counterexample regressions |
| `PresenceOrdinal.tla` | 1,934 distinct | 2 safety invariants + 2 action properties + 1 liveness property (the presence ordinals' Lamport rule and the bounded boot re-derivation window); 3 counterexample regressions (`NEG_Ordinal*.cfg`, `NEG_IdleOnReadError.cfg`) that must keep failing |
| `WorkspaceOrchestrator.tla` | 4,874 distinct | 3 safety invariants + 4 action properties + 1 liveness property (the workspace orchestrator pointer: designation, guarded delete/archive, cleanup exemption, heal); 6 counterexample regressions (`NEG_*.cfg`) that must keep failing |
| `ResumeDispatch.tla` | 2,704 distinct (`MC_ResumeDispatch`, with a PR host) + 3,136 (`MC_ResumeDispatchNoHost`, no host — production today) | 2 safety invariants + 2 action properties (the resume-time merged-PR hold: a resumed story whose recorded PR is merged is never handed to the claim pool unless rerun, failing closed when the merge state is unreadable); 2 counterexample regressions (`NEG_ResumeNoMergedCheck.cfg`, `NEG_ResumeNoHostFailOpen.cfg`) that must keep failing |
| `StaleLeaseReap.tla` | 311 distinct | 2 safety invariants (the stale-lease reap against a concurrent heartbeat — a fresh heartbeat is never reaped); 1 counterexample regression (`NEG_ReapAfterHeartbeat.cfg`) that must keep failing |

Run them:

```sh
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation
java -cp tla2tools.jar tlc2.TLC -config MC_GenerationBreaker.cfg GenerationBreaker
java -cp tla2tools.jar tlc2.TLC -config MC_FailureAccounting.cfg FailureAccounting       # also NEG_AnsweredStrike (EXPECTED to fail)
java -cp tla2tools.jar tlc2.TLC -config MC_SessionTurnLifecycle.cfg SessionTurnLifecycle
java -cp tla2tools.jar tlc2.TLC -config MC_TurnLifecycle.cfg TurnLifecycle
java -cp tla2tools.jar tlc2.TLC -config MC_ImageBuildLifecycle_Poll.cfg ImageBuildLifecycle   # also _Push, Live_Poll, Live_Push
java -cp tla2tools.jar tlc2.TLC -config NEG_NoVerifyGate.cfg ImageBuildLifecycle              # EXPECTED to fail (negatives.tsv)
java -cp tla2tools.jar tlc2.TLC -config MC_SessionIndexReconcile.cfg SessionIndexReconcile     # also NEG_ListOnlyReap, NEG_ProbeIndeterminateForever, NEG_SidebarOnlyTrigger, NEG_DeleteWithoutTombstone
java -cp tla2tools.jar tlc2.TLC -config NEG_EventWaitNoHold.cfg SprintBoard                    # EXPECTED to fail (negatives.tsv)
java -cp tla2tools.jar tlc2.TLC -config NEG_VerdictBounceGated.cfg SprintBoard                 # EXPECTED to fail (also NEG_RefusedVerdictStrike)
java -cp tla2tools.jar tlc2.TLC -config NEG_RestartUnobserved.cfg TurnLifecycle               # EXPECTED to fail (also NEG_NoTurnDeadline)
java -cp tla2tools.jar tlc2.TLC -config MC_SessionIndexReconcile.cfg SessionIndexReconcile     # also NEG_ListOnlyReap, NEG_ProbeIndeterminateForever, NEG_SidebarOnlyTrigger, NEG_DeleteWithoutTombstone, NEG_ReapWithoutTombstone
java -cp tla2tools.jar tlc2.TLC -config MC_SessionIndexReconcile.cfg SessionIndexReconcile     # also NEG_ListOnlyReap, NEG_ProbeIndeterminateForever, NEG_SidebarOnlyTrigger, NEG_DeleteWithoutTombstone, NEG_ReapWithoutTombstone, NEG_OrphanWithoutProbe, NEG_DecidedReprobed
java -cp tla2tools.jar tlc2.TLC -config MC_AE_ConfigDelivery.cfg AE_ConfigDelivery             # also MC_AE_WorkspaceLifecycle / MC_AE_SessionRuntime and their NEG_*.cfg
java -cp tla2tools.jar tlc2.TLC -config MC_WorkspaceLifecycle.cfg WorkspaceLifecycle       # also its 5 NEG_*.cfg (EXPECTED to fail; negatives.tsv)
java -cp tla2tools.jar tlc2.TLC -config MC_SessionIndexReconcile.cfg SessionIndexReconcile     # also NEG_ListOnlyReap, NEG_ProbeIndeterminateForever, NEG_SidebarOnlyTrigger, NEG_DeleteWithoutTombstone
java -cp tla2tools.jar tlc2.TLC -config NEG_EventWaitNoHold.cfg SprintBoard                    # EXPECTED to fail (negatives.tsv; also NEG_ReviewerEventWaitReaped)
java -cp tla2tools.jar tlc2.TLC -config NEG_LapseOverridesBusy.cfg SprintBoard                 # EXPECTED to fail (negatives.tsv)
java -cp tla2tools.jar tlc2.TLC -config MC_BoardSweepConcurrency.cfg BoardSweepConcurrency
java -cp tla2tools.jar tlc2.TLC -config NEG_NestedAcquire.cfg BoardSweepConcurrency            # EXPECTED to fail (negatives.tsv)
java -cp tla2tools.jar tlc2.TLC -config MC_TriggerFiring.cfg TriggerFiring
java -cp tla2tools.jar tlc2.TLC -config NEG_NoRowLock.cfg TriggerFiring                        # EXPECTED to fail (negatives.tsv)
java -cp tla2tools.jar tlc2.TLC -config NEG_PhantomReapStrikesEventWaiter.cfg SprintBoard      # EXPECTED to fail (also NEG_ReviewerReapStrikesEventWaiter)
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoardRequeue.cfg SprintBoard                  # the requeue liveness leg
java -cp tla2tools.jar tlc2.TLC -config NEG_RequeueNeverRepicked.cfg SprintBoard               # EXPECTED to fail (also NEG_RefusedVerdictStrike)
java -cp tla2tools.jar tlc2.TLC -config MC_RequeueFairness.cfg RequeueFairness                 # also NEG_RequeueUncapped (EXPECTED to fail)
java -cp tla2tools.jar tlc2.TLC -config MC_KeyRotation.cfg KeyRotation
java -cp tla2tools.jar tlc2.TLC -config NEG_DestroyBeforeRewrap.cfg KeyRotation                # EXPECTED to fail (negatives.tsv); also NEG_BlindWriteRewrap, NEG_BlindRotateWrite
java -cp tla2tools.jar tlc2.TLC -config NEG_RestartUnobserved.cfg TurnLifecycle               # EXPECTED to fail (negatives.tsv)
java -cp tla2tools.jar tlc2.TLC -config MC_PresenceOrdinal.cfg PresenceOrdinal                 # also NEG_OrdinalPlainMax, NEG_OrdinalDecreasesOnRestart, NEG_IdleOnReadError (EXPECTED to fail)
java -cp tla2tools.jar tlc2.TLC -config MC_ResumeDispatch.cfg ResumeDispatch                   # also MC_ResumeDispatchNoHost; NEG_ResumeNoMergedCheck, NEG_ResumeNoHostFailOpen (EXPECTED to fail)
java -cp tla2tools.jar tlc2.TLC -config MC_StaleLeaseReap.cfg StaleLeaseReap                   # also NEG_ReapAfterHeartbeat (EXPECTED to fail)
```

(TLC 1.8.0; each config bounds the state space via `StateConstraint` —
SprintBoard `now < 3 /\ nextToken < 7`, SessionPropagation `nextId < 3 /\ nextMsg < 3`,
GenerationBreaker `now <= 8 /\ prior <= 2` — for finite complete checking.)

## The CI lane — the checks are a gate, not a manual ritual

The `java -cp tla2tools.jar …` invocations above were run BY HAND until
2026-12-17 — and a manually-run model rots silently: nothing reddens when an
edit breaks an invariant or blows the bounded state space. The models are now
machine-checked in CI:

- **The lane** — `.github/workflows/tla-model-checking.yml` triggers on every
  PR touching `spec/tla/**` (or the workflow itself), nightly on all models
  against `main` (cron `23 2 * * *`, slotted away from the repo's other cron
  lanes), and on demand (`workflow_dispatch`). Superseded PR runs cancel;
  scheduled runs complete — they are the "models never rot" backstop. TLC logs
  (and any violation traces) upload as CI artifacts on a red lane.
- **The check** — `spec/tla/run-tlc-lane.sh` runs EVERY `MC_*.cfg` against its
  module with **tla2tools v1.8.0, vendored in `spec/tla/vendor/` and pinned
  by a committed sha256** verified before use (see "The checker jar" below).
  The same script is the local entry point (`make tla`), so CI checks exactly
  what a developer can check.
- **Every failure mode is loud** — TLC nonzero exit (12 = invariant/property
  violation, 151 = config error, 124 = wall-clock guard), a missing "No error
  has been found." line, or an unparseable summary line all fail the lane
  (TLC 1.8.0 exits 0 on some config errors, so the lane parses the output and
  never trusts the exit code alone).
- **The state-space bounds are enforced, not just documented** —
  `spec/tla/models.tsv` pins, per model, three machine-checked numbers
  (mirroring the state-count table above):

  | Model | `distinct` (current) | `max_distinct` (hard bound) | `max_prunes` (allowance) |
  |---|---|---|---|
  | `MC_SprintBoard` | 1,402,083 | 1,830,000 | 1,580,000 |
  | `MC_SprintBoardRequeue` | 177,188 | 231,000 | 157,000 |
  | `MC_SessionPropagation` | 56,613 | 75,000 | 147,000 |
  | `MC_GenerationBreaker` | 8,244 | 11,000 | 3,200 |
  | `MC_SessionTurnLifecycle` | 213,824 | 280,000 | 1,000 |
  | `MC_TurnLifecycle` | 190,507 | 248,000 | 1,000 |
  | `MC_ImageBuildLifecycle_Poll` | 136,440 | 180,000 | 100 |
  | `MC_ImageBuildLifecycle_Push` | 1,088,218 | 1,420,000 | 100 |
  | `MC_ImageBuildLifecycleLive_Poll` | 1,264 | 1,700 | 100 |
  | `MC_ImageBuildLifecycleLive_Push` | 5,944 | 7,800 | 100 |
  | `MC_BoardSweepConcurrency` | 149,008 | 194,000 | 100 |
  | `MC_BoardSweepConcurrency_NoTimeout` | 149,008 | 194,000 | 100 |
  | `MC_TriggerFiring` | 7,592 | 10,000 | 100 |
  | `MC_KeyRotation` | 2,318 | 3,000 | 100 |
  | `MC_WorkspaceLifecycle` | 2,021 | 2,700 | 100 |
  | `MC_HarnessOffer` | 241 | 320 | 100 |
  | `MC_SessionIndexReconcile` | 357,732 | 480,000 | 100 |
  | `MC_AE_ConfigDelivery` | 55,094 | 72,000 | 100 |
  | `MC_AE_WorkspaceLifecycle` | 15,730 | 21,000 | 100 |
  | `MC_AE_SessionRuntime` | 10,938 | 14,500 | 100 |
  | `MC_PresenceOrdinal` | 1,934 | 2,600 | 100 |
  | `MC_RequeueFairness` | 448 | 600 | 100 |
  | `MC_WorkspaceOrchestrator` | 4,874 | 6,400 | 100 |
  | `MC_ResumeDispatch` | 2,704 | 3,500 | 100 |
  | `MC_ResumeDispatchNoHost` | 3,136 | 4,100 | 100 |

  A row's optional fifth column names the module when several configs check
  one module (the four `MC_ImageBuildLifecycle*` rows: `ImageBuildLifecycle`);
  omitted, the module is the `MC_<Model>` stem.

  - `distinct` drift (a run's count ≠ the documented count) = the docs are
    stale — update the TSV row AND this README table in the same PR; the lane
    is red until they agree.
  - `max_distinct` exceeded = the model outgrew its documented bound (~30%
    headroom over current) — the exploration is no longer what the review
    approved. Raising it is a deliberate, reviewed diff.
  - `max_prunes` exceeded = the `StateConstraint` pruned more candidates than
    the allowance (the constraint's coverage `fires:evals` line, minus) — the
    bound is MASKING the state space instead of bounding it, i.e. the
    exploration is silently incomplete, the exact failure this machinery
    exists to prevent (~2× the current prune count: SprintBoard 786,878 / SprintBoardRequeue 78,370,
    SessionPropagation 73,109, GenerationBreaker 1,588).
- **The model set is closed and every model is bounded** — every `MC_*.cfg`
  must have a `models.tsv` row and every row a live cfg + module; a cfg
  without a `CONSTRAINT` line is an unbounded model and fails the lane before
  any check runs. A new model without a bounds row cannot sneak into CI.
- **Counterexample regressions stay red** — every `NEG_*.cfg` is an EXPECTED
  violation pinned in `spec/tla/negatives.tsv` (config, module, property).
  The lane runs each and passes it only if TLC exits 12/13 with exactly one
  violation, of the pinned property; a NEG config that passes, fails on
  another property, or errors out fails the lane. The set is closed the same
  way (every `NEG_*.cfg` needs a row; every row a live cfg, module,
  `CONSTRAINT`, and the pinned property listed in the cfg). `Buggy_*.cfg`
  files stay outside the lane (hand-run, one invariant at a time).

### Per-model budgets and workers

Every TLC run is wrapped in `timeout <budget>`. A run that exceeds its budget
exits 124 and fails the lane (`WALL-CLOCK BUDGET EXCEEDED: <config> ran past
its N s budget`). The budget is a wall-clock guard only. The state-space
checks (`distinct`, `max_distinct`, `max_prunes`) are the same under any
budget.

- **Default: 600 s** (`TLA_MODEL_TIMEOUT_SECS`). A config without a row in
  `spec/tla/timeouts.tsv` runs under it.
- **Per-config override:** a `timeouts.tsv` row (`config timeout_secs`) sets
  one config's budget, for `MC_*.cfg` and `NEG_*.cfg` alike. The env var only
  changes the default; a row always wins. The table is validated before any
  model runs: positive integers, two columns, no duplicates, no rows for
  configs that do not exist. The current overrides:

  | Config | Budget | Why |
  |---|---|---|
  | `MC_SprintBoard` | 1800 s | The largest model, and it is still growing: 474,765 distinct took 343 s on one CI worker; #2689 took it to 633,005 (536 s); #2716's reap split takes it past 1,000,000 |

- **The CI job's `timeout-minutes` (60)** covers the largest budget plus the
  rest of the lane (about 7 min on the 4-core runner). Otherwise a model
  inside its budget could be killed by the job timeout, which has no
  per-model message. `TestTimeoutsTSV_JobTimeoutCoversLargestBudget` pins
  `timeout-minutes × 60 ≥ largest budget + 600`. Raise the job timeout in the
  same PR as a budget.

**Workers.** `MC_*.cfg` runs pass `-workers $TLA_WORKERS` (default `auto`,
one TLC worker per core; the GitHub runner has 4). `NEG_*.cfg` runs always
use `-workers 1`. TLC stops at the first violation it reaches, and a NEG
config checks several properties. With N workers, which violating state is
reached first is a race, so "exactly the pinned property" could flip between
runs. The NEG runs are short anyway (the longest is about 45 s).

Multiple workers keep the lane's exact pins exact. Distinct and generated
counts are properties of the explored graph, not of the thread schedule.
Verified 2026-12-30, `-workers 1` against `-workers 4`, same jar, same configs:

| Config | `-workers 1` | `-workers 4` |
|---|---|---|
| `MC_SprintBoard` (main) | 474,765 distinct / 3,106,510 generated | identical |
| `MC_SprintBoard` (#2716 resolved WIP, the procGone/sessDeleted split) | 1,081,143 distinct / 7,554,769 generated, 1,215 s (partly sharing the pod's 4 cores) | identical, 431 s on an idle 4-core pod |
| all other 12 `MC_*.cfg` (incl. the liveness configs) | the `models.tsv` counts | identical (full lane: LANE PASS) |

One number is not exact under N workers: the `StateConstraint` coverage
counters (`fires:evals`, the prune check's input). Under N workers they
depend on the thread schedule and move by a few hundredths of a percent, in
either direction (single-worker runs reproduce CI's numbers exactly). In the
verification above, SprintBoard's prune count read 329,100 with 1 worker and
328,956 with 4 (−144, −0.04%), and #2716's WIP read 680,526 and 680,433;
SessionPropagation read 73,109 and 73,106;
every other model's prune count was unchanged. The prune check is an upper
bound with about 2× headroom (SprintBoard's allowance is 660,000), not a
pin, so a deviation that size cannot change its verdict. To reproduce the
exact single-worker coverage numbers, run with `TLA_WORKERS=1`.


### The checker jar (vendored, immutable)

The lane runs `spec/tla/vendor/tla2tools-v1.8.0.jar` (sha256
`660e7b331afbf57249801377f8352d12d953c838bf94e1dedd6b4c42bc6766c8`, 4,515,185
bytes, MIT — `vendor/LICENSE-tla2tools`). It is committed, not downloaded:

- The upstream `v1.8.0` GitHub release is **mutable**. Its release API object
  reports `"immutable": false`, so maintainers can delete and re-upload its
  assets. They have: the jar the lane originally pinned (`b6cd3c35…`) stopped
  being served, and every run from 2026-12-24 failed the pin. v1.8.0 was then
  re-published as a final release (prerelease → final) on 2026-12-27. Its
  current `tla2tools.jar` (`660e7b33…`) was uploaded 2026-12-27T01:47Z.
  #2543 re-pinned that digest, and vendoring keeps it from moving again.
  tla2tools is not published to Maven Central (`org.lamport:tla2tools` has no
  release artifact there), so there is no immutable upstream URL to pin.
- `run-tlc-lane.sh` verifies the vendored jar (or a `TLA2TOOLS_JAR` override)
  against `TLA2TOOLS_SHA256` before any model runs. It never touches the
  network. A missing or mismatched jar is a lane error, never a re-fetch.
  `lane_script_test.go` (`TestVendoredJar_MatchesPin`) checks that the
  committed jar hashes to the script's pin and that the script has no
  download path.
- **Upgrading the checker:** download the new release's `tla2tools.jar`, check
  its sha256 against the release API's asset `digest`, commit it as
  `vendor/tla2tools-<version>.jar`, delete the old jar, and bump
  `TLA2TOOLS_VERSION` and `TLA2TOOLS_SHA256` in the same PR. The lane is red
  if any model's distinct or prune count moves. Update `models.tsv` and the
  tables above if the new checker legitimately changes them.

## SprintBoard.tla — the orchestration engine

Models the engine as built: the stage machine (`backlog → in_progress →
in_review → done`, with `failed` as the attempts-exhaustion terminus),
claim-then-spawn with FIFO ready-set selection, claim tokens with leases and
heartbeats, the reviewer verdicts (approve requires ALL criteria + evidence —
the Done guard; fail re-queues to backlog or, at the review-round cap, fails), rearm, dependency edges, and
cooldowns. The 2026-12-15 extension adds the slot machinery: the occupancy
counter against `worker_slots`, the refresh-kill that orphans a lease from
its session, the idle-suspend heuristic with its board-state veto (and the
external suspend that legitimately bypasses it), and the resume-time lease
reconcile. The escalation ladder is LIVE and measured: attempts counts
CLAIMS (EngineClaim and Reclaim each consume one), Fail's cap arm fires
(1,573:13,952 over 65,861 states), `"failed"` is reachable, `Rearm` fires
(173:296), and the cooldown is load-bearing (Fail writes it, Rearm honors
it, Tick advances the clock past it). Every action fires into NEW distinct
states — the one delete was the redundant `LeaseLapse` (0:0 in every
profile: the Tick sweep is atomic and strictly stronger). `Heartbeat` is
LIVE in the r2 profile (168:3,963): the ungated reviewer mint (the r2
fleet-member ruling, below) gives lease renewals fresh reachable
successors. In the v1 gating shape it read 0:1,887 — fingerprint-redundant,
not dead: a lease renewed to `now + LeaseTime` was indistinguishable from
the same claim minted at `now`, so every renewal landed on an
already-reachable state (0:452 on the pre-extension model).

| Invariant | The production property it pins |
|---|---|
| `ClaimExclusivity` | at most one live claim per story; tokens globally unique — the claim-token write guard (the 409 semantics) is structurally honored |
| `DoneGuard` | `done` ⇒ all criteria met AND evidence — the reviewer Done guard (#1946) |
| `NoClaimWhenDone` | terminal rows hold no claim |
| `BlockedStaysBacklog` | dependency-blocked stories are never claimed (the ready-set predicate) |
| `LeaseSanity` | lapsed claims are cleared by the sweep that observes them — **modeling finding:** the clock tick had to BE the lease-ladder sweep (the supervisor's periodic poll); a purely async lapse leaves stale claims observable |
| `SlotSanity` | **IC-SG1** — the occupancy counter never exceeds `worker_slots`, at every state, under every claim/clear interleaving (#2339: "in_use never exceeds worker_slots") |
| `NoClaimWhenFull` | **IC-SG1** — at every full state no STORY-claim mint is enabled: the gate's dispatch-refusal is structural. Checked via `ENABLED` over the story-claim mint surface (EngineClaim, Reclaim); the reviewer mint is NOT in the surface — per #2339's decided ruling (`pkg/board/slots.go:27-31`: "REVIEWER CLAIMS ARE NOT PROJECT-SLOT MEMBERS") a reviewer mint consumes workspace FLEET capacity, a different composable counter, and legitimately fires when the project slots are full |
| `SlotCounterTracksClaims` | **IC-SG1** — the counter is HONEST: it equals the live STORY-claim count (the ONE occupancy arithmetic, every consumer; the fleet members ride the workspace counter, #2339 deliverable 3). A clear that forgets its decrement reddens THIS while SlotSanity may stay green — the drift starves the gate instead of oversubscribing it |
| `SuspendVeto` | **IC-SG3** — the idle-suspend heuristic's suspend never coexists with pending non-terminal rows: the heuristic cannot fire on the INDUCED idleness of a starved-but-pending board. `suspByHeuristic` marks the heuristic's own path — an external/user suspend legitimately carries pending work and is NOT the veto's subject |

Plus the transition-safety property:

| Property | The production property it pins |
|---|---|
| `NoClaimOnTerminal` (transition safety, in `PROPERTIES`) | **IC-SG4** — a claim is never MINTED on a done/failed row (the worker-minted-2m36s-after-done race; #2339's stage predicates at every claim-mint write). **Modeling finding:** the STATE form (`terminal ⇒ no claim`) cannot see the race — the mint atomically moves the settled row to in_progress, so no state ever shows a terminal row holding a claim; mutation-verified: the state form stays GREEN under the gate-revert mutation while the transition property REDS. The checked form: at every step, a row terminal in the PRE-state carries no token in the POST-state — the only exits from a terminal row are claim-less (Rearm's failed → backlog), never a mint |

### The 2026-12-15 extension: the slot gate, the resume reconcile, the suspend veto

The 2026-12-15 incident: an 8-hour dispatch starvation — two 24h leases from
refresh-killed sessions held both slots, the dispatcher minted zero claims,
and the idle-suspend heuristic then fired on the INDUCED idleness. The fix
(#2339's slot gate + the sweep-cadence phantom reap) needed a proof that the
class is structurally impossible, not just patched. The model now carries
the whole chain:

- **The slot gate (IC-SG1).** `slotInUse` counts live STORY-claim slots; the
  dispatch's mints (EngineClaim, Reclaim) are gated on
  `slotInUse < WorkerSlots` and consume one; every IMPLEMENTER-slot clear
  releases one — ToReview releases the implementer's slot at review entry,
  and the Tick sweep and the Resume reap release each swept IMPLEMENTER
  lease's slot (the reviewer claim holds NO slot, so its clears — Approve,
  both Fail arms — touch no slot arithmetic; the re-queued row re-claims
  THROUGH the gate).
  The reviewer mint is NOT gated and consumes NO slot: per #2339's decided
  ruling (`pkg/board/slots.go:27-31`, deliverable 3) reviewer claims are
  WORKSPACE FLEET members, never project-slot members — the fleet counter is
  a different, composable cell out of this per-project arithmetic.
  `SlotSanity` bounds the counter, `NoClaimWhenFull` pins the refusal (over
  the story-mint surface), `SlotCounterTracksClaims` pins the arithmetic's
  honesty.
- **The refresh kill + the wedge (IC-SG2's premise).** `RefreshKill` is the
  environment's wholesale session kill: the claim — the 24h lease — SURVIVES
  the kill (`sessGone[s] = TRUE` while the claim record lives), the slot stays
  counted, and the Tick sweep does not observe it (it is expiry-based). The
  work actions are gated on `~sessGone`: a dead holder session cannot act, so
  the wedge rows sit frozen — the lease outlives the session and nothing else
  can free the slot.
- **The suspend veto (IC-SG3).** `SuspendIdle` (the heuristic) is gated on
  `~PendingRows` — no non-terminal row exists. `SuspendExternal` (user pause,
  maintenance, node drain) has NO board-state gate: it legitimately suspends
  with pending work, and it is the path that makes the resume-time reconcile
  REACHABLE with a backlog (the veto'd heuristic can no longer produce a
  suspend-with-backlog state, so a wedged board escapes only through a
  deliberate suspend/resume cycle — exactly the production shape).
  **Scope note (2026-12-29, tsk-visioned-toybox-restricts, #2718):**
  production's heuristic now has two more gating inputs that the model does
  not carry. (1) An agent-activity hold: a session frame or live-claim
  heartbeat younger than the idle timeout means the workspace is not idle.
  (2) A `BoardClaimsHeld` deferral: live claims or declared waits on paused
  rows (`controller/internal/workspace/idle_suspend_veto.go`,
  `pkg/board/idle_activity.go`). Both only STRENGTHEN `SuspendIdle`'s
  precondition (production fires on `~PendingRows /\ ~recentActivity /\
  ~claimsHeld`), so the heuristic's reachable suspends are a subset of the
  modeled ones and `SuspendVeto` is preserved by monotonicity. The model
  keeps the weaker `~PendingRows` gate on purpose: it is the
  veto the invariant needs, and M3's born-red mutation (deleting it) still
  removes the gate production relies on. The inputs are environment facts
  (agent activity, pause state), not engine transitions, so modeling them
  would add nondeterministic booleans and no new interleaving. The
  max-age expiry (`--idle-suspend-max-deferral`) predates this note and
  stays out of scope: it bounds the deferral by wall-clock time, which the
  model's `now` abstraction does not measure against the heuristic.
- **The resume-time lease reconcile (IC-SG2) — the model IDEALIZES the
  sweep-cadence reap.** `Resume` reaps every lease whose holder session is
  gone BEFORE the dispatch resumes: the reap and the unsuspend are ONE atomic
  step. Production has no atomic resume-time reconcile: the phantom reap runs
  on sweep cadence, skips frozen workspaces while suspended, and reaps on the
  FIRST sweep after resume (`pkg/board/phantom_reap.go:57-59,163-168`), and
  the drive re-enters the scan after resume (`pkg/board/reconciler.go:1950-1953`).
  The model collapses that sweep delay into the resume instant. What the
  proof pins is the CLASS: the wedge is unrecoverable only if nothing ever
  reaps — the slot gate (no mint while a dead lease holds the slot, so the
  starvation cannot WORSEN) plus a reap that converges (the first
  post-resume sweep) together exclude it; the interim a real deployment
  waits through is exactly the gate's domain.
  **Scope note (2026-12-29, #2699): the event-wait hold in the chain check is
  NOT modeled.** Production (`pkg/board/resume_reconcile.go`) holds an
  event-waiting claim while its session still exists in the session index,
  because no process runs during an event-wait and the board's event wake
  resumes the session. The model has a single `sessGone` bit ("process gone"
  and "session deleted" are one fact), so `Resume` still reaps every
  `DeadLease`. The hold is pinned by the PG integration tests
  `TestResumeReconcile_ActiveEventWaitHoldsClaim` and
  `TestResumeReconcile_EventWaitDeadHolder`. Follow-up: split `sessGone` so
  TLC can check the hold.
  **Scope note (2026-12-29, #2717): the same-generation leg is NOT modeled
  either.** Production also holds a claim whose session has a non-dead
  presence row published under the harness generation (one run of the
  supervised opencode/pi child) that is still the workspace's live channel
  generation, when that generation started at or before the claim mint
  (migration `000076`). This is how an idle agentd-spawned worker with no
  declared wait survives: such workers are never in the wsstate ACTIVE set.
  The model's `sessGone` already reads as "the process that hosted the claim
  is gone". In production that is a generation change, which this leg treats
  as no evidence, so the model's `Resume` reaps exactly the claims the leg
  stops holding. The divergence is the interval while the generation is live
  and the session idle. There, production holds and the model has no state
  to express it. Unlike the event-wait hold there is no max-wait clock: the
  hold lasts exactly as long as the evidence (the child keeps running and
  the channel keeps beating), with the lease TTL and the quiet-wake ladder
  owning the episode meanwhile. Pinned by the PG integration tests
  `TestResumeReconcile_SameGenerationIdleWorkerHeld_RefreshKilledReaped`,
  `TestResumeReconcile_SameGeneration_InGenerationReseedDoesNotVouch` and
  `TestResumeReconcile_SameGenerationLeg_DegradedShapesAreNoEvidence`. The
  same `sessGone` split would let TLC check it.
  TLC can check the hold. The hold's release by the wake's dead-subscriber
  verdict (`pkg/board/dead_subscriber.go`: a provable wake 404 or
  session-index miss clears `wait_on`, so the next sweep reaps) is unmodeled
  for the same reason; it is pinned by
  `TestDropDeadSubscriber_ReleasesEventWaitThenChainCheckReaps` and
  `TestIntegrationBoardWakeDeadSubscriberReleasesEventWait`. Once `sessGone`
  is split, that release is a transition from "session index live, process
  gone" that disables the hold.
- **The starvation-freedom liveness (IC-SG2).** `ResumeUnstarves`: whenever
  the board is suspended with dispatchable work and the slots are usable
  after the reconcile (free now, or held by a dead lease the Resume will
  reap), the dispatcher eventually mints — `LiveFreshClaim` (a live claim
  whose holder session is ALIVE) is false exactly on the wedge states, so
  the property has teeth there. Fairness: WF on `Resume`, SF on the dispatch
  mints (EngineClaim, Reclaim) — STRONG fairness is load-bearing, not
  decoration: the SuspendExternal/Resume flicker breaks ENABLED's
  continuity, and weak fairness would let the dispatch refuse every awake
  window. The Tick sweep is deliberately UNFAIR: the property must not need
  the expiry sweep — the incident sat entirely inside the 24h lease window,
  and the proof is stronger for not assuming the poll arrives.

**The checker-forced shape finding.** The original linear dependency chain
(s+1 blocked by s) SERIALIZED claims so totally that at most one claim was
ever live — a ready row implied zero live claims, the slot gate could never
bind, and the born-red leg was IMPOSSIBLE (reverting the gate reddened
nothing: there was never a third mint to refuse). The dependency shape is
now a fan-out (story 1 feeds every other story), which admits two
simultaneous claims at `WorkerSlots = 1` — the gate binds (the second mint
is refused), and the incident shape (a dead lease holding the slot while a
ready row starves) is reachable. `WorkerSlots = 1` (not the incident's 2)
keeps the state space TLC-complete: at 3 stories the maximum simultaneous
claim set is 2, so `WorkerSlots = 2` would leave the gate unbindable (no
third mint exists to refuse) — the class is the counter-vs-gate discipline,
not the constant. The 4-story/WorkerSlots=2 shape was measured (947k+
distinct states at depth 24 and climbing) and rejected as beyond complete
checking.

**The attempts finding.** The resume-reap's re-claim path drives `attempts`
past `MaxAttempts` (TypeOK's old `0..MaxAttempts` bound was an artifact of
the chain shape, where every re-claim passed through in_review and the cap
arm terminated it; a reap-re-claim never does). `attempts` is the CLAIM
counter (EngineClaim and Reclaim each consume one — the r2 ruling), so a
reap-re-claim consumes an attempt like any other; the cap arm still fires
at the next in_review (`attempts ≥ MaxAttempts`), so the ladder is intact.
TypeOK now types `attempts` as `Nat`.

**Born-red: the model proves the fix, not the wish.** Each fix piece was
reverted in a scratch copy and re-checked (TLC 1.8.0, same config, complete
exploration):

| Mutation | The reverted fix | Result |
|---|---|---|
| M1a | the slot gate deleted from the dispatch's story-claim mints (EngineClaim, Reclaim) | `SlotSanity` **VIOLATED** (two claims oversubscribe the single slot) |
| M1b | the slot gate deleted from the dispatch's story-claim mints (EngineClaim, Reclaim) | `NoClaimWhenFull` **VIOLATED** (a mint enabled at a full state) — note `SlotCounterTracksClaims` stays green under M1: the counter arithmetic is not the gate |
| M2 | the Resume reap emptied (`reaped == {}`) | `ResumeUnstarves` **VIOLATED** — the counter-example IS the incident verbatim: story 2 claimed → `RefreshKill` (session dead, lease survives, slot held) → suspend → Resume-without-reap → story 3 ready, zero mints forever |
| M3 | `~PendingRows` deleted from `SuspendIdle` | `SuspendVeto` **VIOLATED** — the heuristic suspends with pending rows (the induced-idleness firing) |
| M4 | the ready-set stage predicate deleted (the dispatch's stale read: its ready set computes `~Blocked(s) /\ cooldown[s] \leq now /\ IsNoClaim(claim[s])` with no stage clause) | `NoClaimOnTerminal` **VIOLATED** — the dispatch mints on a done row (the 2m36s-after-done race); the state-form terminal hygiene stays green under M4, which is why the pin is a transition property |
| M5 | ToReview's slot decrement forgotten | `SlotCounterTracksClaims` **VIOLATED** — the counter-drift class (the gate starves instead of oversubscribing) |

### The 2026-12-27 extension: the wedge verdict keys on session activity (IC-WL)

The 2026-12-27 incident: three workers were failed by the reconciler's wedge
verdict while they were executing tool calls (lint/test steps that took ~12
minutes each on a CPU-starved pod). The pre-fix ladder keyed the verdict's
eligibility on the BOARD progress clock (`last_progress_at` stale past
`HeartbeatLapseThreshold`, 90m — `pkg/board/reconciler.go`, the #2043 lapse
arm), which suppressed the session's busy evidence; an unanswerable sentinel
(the worker was mid-turn) then became a wedge. The model now carries:

- `working[s]` — the holder session is actively executing (busy, or a
  worker-activity frame inside the activity window): the platform's session
  signal, never the board progress clock. Set/cleared by the environment
  action `WorkerActivity(s)`; every claim clear and every `RefreshKill`
  resets it (a dead session emits nothing).
- `Wedge(s)` — the verdict itself: a lease-due implementer claim whose
  session is NOT working is failed outright (claim, slot, session die with
  it). The production nudge/measure-window rung is collapsed into the guard.
- `Tick`'s active-session deferral — a lapsed claim whose session is working
  is renewed in place instead of cleared (production: the `session_active`
  defer, bounded by the busy cap, then the `stuck_turn` owner question with
  the claim HELD — never a clear).

| Invariant / property | The production property it pins |
|---|---|
| `WorkingNeedsLiveSession` | **IC-WL0** — only a live, un-killed implementer claim on an in_progress row can be working |
| `NoWedgeWhileWorking` (transition safety) | **IC-WL1** — a row never leaves in_progress for failed while its session is working (the incident: progress stale 100m, session mid-lint 5m ago) |
| `ActiveClaimNeverTaken` (transition safety) | **IC-WL2** — the platform never clears a working session's claim; the only clear of a working claim is the worker's own in_progress → in_review |
| `StuckIsWedgeable` | **IC-WL3** — detection is preserved: a lease-due claim whose session is idle, tool-silent, or dead is still wedge-able |

Born-red (TLC 1.8.0, same config, complete exploration):

| Mutation | The reverted fix | Result |
|---|---|---|
| M6 | `~working[s]` deleted from `Wedge` (the pre-fix verdict, blind to session activity) | `NoWedgeWhileWorking` **VIOLATED** |
| M7 | `Tick` clears every lapsed claim (`Cleared(s) == Lapsed(s)` — the lapse ignores session activity) | `ActiveClaimNeverTaken` **VIOLATED** |

### The 2026-12-27 extension: board backpressure (the lease clock freezes, admission defers)

The 2026-12-27 incident: three actively working stories were wedge-failed
during sustained 100% CPU / 98% memory pressure on their own pod, while
twelve ready stories sat unclaimed. The memory guard was already deferring
admission; the lease ladder did not know, and read the starved workers'
slowness as a wedge. The fix (`pkg/board/pressure_state.go`,
`pkg/board/pressure_hold.go`) makes the pod's DEBOUNCED backpressure state
one fact that both the admission gate and the lease sweep honor. The model
carries it as one boolean:

- **`pressured`** — the environment's debounced state (the engine's start
  and clear dwell over the reporter's hysteresis latches). `PressureStart`
  (only on a running, unsuspended pod) and `PressureClear` flip it; both
  suspends reset it (the pod is gone, its sample goes stale — silence heals).
- **The admission deferral.** Every mint (`EngineClaim`, `Reclaim`,
  `ReviewerClaim`) is gated on `~pressured` — production's
  `admissionDeferred` folds the debounced state in, so the gate holds for the
  whole announced episode, including the clear dwell.
- **The lease-clock freeze.** `Tick` (the lease sweep) clears a lapsed claim
  only when `~pressured` (`Cleared(s)`, beside #2554's `~working[s]`); under pressure it RENEWS the lapsed
  claim in place — production's backpressure hold (`freezeLeaseSQL`,
  `source=backpressure`, before the ladder's nudge/wedge arms). Production also
  excludes the pressured interval from the heartbeat-lapse arm's progress-clock
  age, and bounds one hold episode by `PressureHoldMax`; both are finite-trace
  refinements the model's 3-tick horizon collapses.
- **Fairness.** `PressureClear` is weak-fair: a pressure that never clears
  starves dispatch by design (that is the guard working, not a wedge), and
  production bounds it from the environment side (the reporter's hysteresis
  releases at real headroom; a dead reporter's sample expires).

| Check | Kind | The production property it pins |
|---|---|---|
| `NoMintUnderPressure` | invariant | **IC-BP3**: under backpressure no story-claim mint is enabled (`ENABLED` over `EngineClaim` and `TheReclaim`). This is the memory guard's deferral at every mint site |
| `NoLapseUnderPressure` | transition property | **IC-BP1** (the incident): every clock advance under pressure preserves every live claim. The sweep never takes a claim from a starved worker |
| `NoWedgeUnderPressure` | transition property | **IC-BP1**: no in_progress row is failed under pressure, because the wedge verdict never fires on a held victim |
| `PressureAgingResumes` | transition property | **IC-BP2**: the freeze is scoped to the pressure. Once it clears, a lapsed claim of a non-working session is cleared by the next sweep exactly as before, so the freeze is never a permanent lease |

Born-red (TLC 1.8.0, same config, scratch copies):

| Mutation | The reverted fix | Result |
|---|---|---|
| M8 | `~pressured` deleted from `Cleared` (the sweep ignores the pressure) | `NoLapseUnderPressure` **VIOLATED** |
| M9 | `Cleared(s) == FALSE` (the sweep renews regardless of pressure) | `PressureAgingResumes` **VIOLATED** |
| M10 | `~pressured` deleted from `EngineClaim` | `NoMintUnderPressure` **VIOLATED** |
| M11 | `~pressured` deleted from `Wedge` | `NoWedgeUnderPressure` **VIOLATED** |

Coverage: `PressureStart` 29,835:34,069 (every pressured state is new; the
state space grows from 65,861 to 98,769), `PressureClear` 0:32,968 (clearing
always lands on an already-reachable unpressured state).

**The blind memory source (IC-MB, 2026-12-28, the 0.44.80 sidecar canary).**
`memBlind` models a workspace whose pressure reporter cannot read the
workspace's memory (agentd `memory_source.go`: the sidecar's control-socket
source down, or no cgroup/meminfo). The sample then carries
`mem_source_unavailable` and the engine DEFERS (`PressureSample.MemoryDeferred`)
— never "no pressure". `AdmissionGated == pressured \/ (BlindSourceDefers /\ memBlind)`
gates every mint (`EngineClaim`, `Reclaim`, `ReviewerClaim`);
`MemSourceLost`/`MemSourceRestored` are the environment.

| Check | Kind | The production property it pins |
|---|---|---|
| `NoMintWhileMemoryBlind` | invariant | **IC-MB1**: while blind, no claim of any kind is enabled. Born-red: `NEG_BlindSourceAdmits.cfg` (`BlindSourceDefers = FALSE`, the pre-fix silence read as open — "blind source admits unbounded spawns") must violate exactly this invariant |

Blind and pressured are explored as alternating (non-overlapping) deferral
causes: both gate admission identically and a blind reporter has no memory
figures to latch pressure on, so the overlap adds no admission behavior —
only ~1.7× states and a liveness tableau past the lane's 600 s guard. The
liveness promise (`ResumeUnstarves`) additionally assumes
`WF_vars(MemSourceRestored)`: a permanently blind workspace defers forever by
design. The state space grows from 193,089 to 257,437 distinct.

**Composition with the session-activity veto (#2554, IC-WL).** The two
freezes are conjuncts of ONE sweep predicate:
`Cleared(s) == Lapsed(s) /\ ~working[s] /\ ~pressured`. `Wedge(s)` is
also gated on `~pressured` because production's hold removes a victim
before the ladder runs, so the wedge arm never sees it. For the same
reason `StuckIsWedgeable` (IC-WL3) now assumes `~pressured`. Outside
backpressure, detection is unchanged.

### The typed event-wait hold (2026-12-27, IC-EW)

The incident: `tsk-suave-textile-paints` declared
`board_wait{waitOn:event, condition:ci_green(2579)}` after pushing, CI sat
pending for 4h+ in a saturated runner queue, and the reconciler escalated
`stuck_turn` twice ("tool activity but no board advance for … (the 4h0m0s
advance-lapse bound)"). The event-wait was a full ladder citizen: the lapse
nudged, the tool answer past the advance-lapse bound took the F4 rule's
stuck_turn arm (v2: the #2554 veto's busy cap). The fix
(`pkg/board/event_wait_hold.go`) holds an ACTIVE event-wait's lease before
the ladder, bounded by `EngineConfig.EventWaitMax` (default 24h) — past it the
wait escalates "wait expired" (the owner question, claim held).

- **`waitUntil` / `escalated`** — the declared wait's deadline (`now +
  MaxWait` at `DeclareEventWait`; 0 = none) and the owner-question park
  (pending_input, origin stuck_turn). Every claim clear resets both
  (`ToReview` — the worker's advance; `Tick`'s clear; `Wedge`; `Resume`'s
  reap). `EventFires` (the condition resolves) and `OwnerResolve` (the
  owner answers) are the environment's exits.
- **`StuckTurn(s)`** — the stuck_turn arms, collapsed: a lease-due working
  implementer claim may be parked (the model carries no progress clock, so
  the advance-lapse bound is nondeterminism). `WaitExpire(s)` — the bound's
  terminus on a lease-due expired wait.
- **The hold** — `Sheltered(s)` (armed by `EventWaitHold`, bounded by
  `EventWaitBounded`) is a conjunct of `Cleared`, `Wedge` and `StuckTurn`,
  the model of the arm running before the ladder. Parked rows are not
  victims (`~escalated[s]` in `Cleared`/`Wedge`/`StuckTurn`).
- **Composition with backpressure** — the pressure hold runs first in
  production (a pressured victim never reaches the wait arm); in the model
  both are conjuncts of the same predicates, and `WaitExpire` is gated on
  `~pressured`. `PressureAgingResumes` and `StuckIsWedgeable` gain
  `~escalated[s] /\ ~Sheltered(s)` in their antecedents (the two other
  renew-in-place classes); `EventWaitAgingResumes` pins the wait's own
  aging.

| Check | Kind | The production property it pins |
|---|---|---|
| `EventWaitWellFormed` | invariant | **IC-EW0**: a wait / a park lives only on a live implementer claim of an in_progress row (IC-RW: a wait also on a reviewer's in_review claim); the deadline never exceeds `now + MaxWait`; never both waiting and parked |
| `NoEscalationWhileWaitingOnEvent` | transition property | **IC-EW1** (the incident): while the wait is ACTIVE no step parks the row (stuck_turn), fails it (wedge), or lapses its claim (the sweep's clear). The worker's own advance and the resume-time reap of a dead session stay open |
| `EventWaitExpiryEscalates` | invariant | **IC-EW2**: a lease-due expired wait can always be escalated "wait expired" (outside the suspension/pressure freezes) — the bound still escalates |
| `EventWaitAgingResumes` | transition property | **IC-EW3**: the hold is wait-scoped — a lapsed non-working claim whose wait is not active is cleared by the next sweep, never renewed by the hold |

Born-red, lane-enforced (`negatives.tsv`): `NEG_EventWaitNoHold`
(`EventWaitHold = FALSE`) violates `NoEscalationWhileWaitingOnEvent`;
`NEG_EventWaitUnbounded` (`EventWaitBounded = FALSE`) violates
`EventWaitExpiryEscalates` (traces in the NEG table below).

### The 2026-12-29 refused-verdict extension (IC-RV, tsk-salted-hurdle-covers)

The incident: a reviewer's fail verdict on a project at `worker_slots` — the
bounce re-claim passed the slot gate and was REFUSED (a recorded 200 outcome,
`applied=false`, `refused:backpressure`); nothing held the idle reviewer's
claim, the stale-lease reaper took it with a strike, and fresh reviewers
re-failed the story to the attempts cap (tsk-dual-snorkel-covers: 4 reaps in
23 minutes). The approve twin: an unchecked criterion refused every approve
by the Done guard (tsk-wooden-nutmeg-stencils, escalated at failure_count 5).

New state: `failures` (the #1813 failure_count a reaper charges — the persona
re-arm stops at the cap, so `ReviewerClaim` is guarded `failures < MaxAttempts`)
and `answered` (the live reviewer claim's verdict was RECORDED but REFUSED:
`"none" | "fail" | "approve"` — production's `claimRef` marker, the token hash
on the `review_verdict` event). `RefusedVerdictNoStrike` is the reaper
exemption. `ApproveRefused` is the Done guard's recorded refusal;
`ReviewerReap(s)` is the stale-lease reaper on a reviewer claim whose session
is gone or which already answered (idle after its verdict), charging a strike
unless `RefusedVerdictNoStrike` and the claim answered. The per-episode failure
counter itself is `FailureAccounting.tla`'s jurisdiction: its review-stage
extension composes the same answered gate into the reclaim arms' accounting
(`AnsweredNeverStrikes`, born-red `NEG_AnsweredStrike`), so this module's
`ReviewerReap` is the orchestration-level view of those arms.

The 2026-12-29 fix also made the fail-verdict bounce slot-gate exempt
(`BounceSlotExempt`, the claim's `bounce` field, `FailBounce`/`FailRefused`,
`BounceOvershootBounded`, born-red `NEG_VerdictBounceGated`). That half is
**replaced** by the 2026-12-30 requeue below and its model state is gone.

| Check | Kind | The production property it pins |
|---|---|---|
| `SlotSanity` | invariant | the story claims never exceed `worker_slots` (no exempt claim exists any more: the health panel's `in_use <= worker_slots`) |
| `FailVerdictNeverRefused` | invariant | **IC-RV1**: a valid fail verdict always applies (it re-queues; nothing can refuse it but a pause, which the model does not reach in review) |
| `ValidFailNeverCostsAStrike` | transition property | **IC-RV2** (the incident): no step raises `failures` on a row whose live reviewer claim answered `"fail"` |
| `RefusedVerdictNeverCostsAStrike` | transition property | **IC-RV3** (the second instance): the same for ANY recorded refusal — the Done guard's refused approve included |

Born-red, lane-enforced: `NEG_RefusedVerdictStrike` (the reaper exemption
disarmed) violates `RefusedVerdictNeverCostsAStrike`.

### The 2026-12-30 fail-verdict requeue (IC-RQ, tsk-torrid-pulley-types)

The owner's simplification: a fail verdict no longer mints an implementer
claim. It ends the reviewer's claim and **re-queues the story to backlog**
(`pkg/board/requeue.go`), where dispatch picks it **ahead of never-started
backlog, FIFO among the re-queued** (`candidateSQL`'s ORDER BY
`(requeued_at IS NULL), COALESCE(requeued_at, created_at), id` — an ordering
key inside one project's candidate selection, not a priority field), through
the normal slot gate. A per-story review-round cap ends the loop.

New state: `rounds` (`tasks.review_rounds`) and `requeuedAt` (`tasks.requeued_at`
as an order key; 0 = never re-queued, else the `nextToken` clock at the
requeue, so FIFO among re-queued rows is the key order). Two constants:
`ReviewRoundCap` (the cap) and `RequeueClaimable` (the candidate set includes
re-queued rows — `FALSE` is the NEG). The old fail arms become
`FailRequeue` (in_review → backlog, the reviewer claim ended, nothing minted,
`rounds + 1`, `requeuedAt` stamped) and `RoundCapTerminus` (the fail verdict
that reaches the cap lands `failed`). `EngineClaim` picks the
`OrderedBefore`-least `Candidate` and clears `requeuedAt`; a re-queued row's
claim consumes no attempt (production: `claim_incremented_attempts=false`).

| Check | Kind | The production property it pins |
|---|---|---|
| `RequeuePriority` | action property (both configs) | a backlog row is claimed only if no other candidate orders before it: re-queued rows first, FIFO by `requeued_at`, then never-started rows by id |
| `RequeuedEventuallyRepicked` | liveness (`MC_SprintBoardRequeue`) | a re-queued story that keeps seeing a free seat is eventually claimed again — the requeue is not a parking lot |
| `SlotSanity`, `NoClaimWhenFull` | invariants | the requeue mints nothing, and the re-queued row's claim passes the gate: no overshoot |

`RequeuedEventuallyRepicked` is checked on its own config, `MC_SprintBoardRequeue`
(2 stories, 106,402 distinct): its per-story liveness branches multiply TLC's
tableau work on the 3-story `MC_SprintBoard` space past the lane's per-model
wall clock, and two stories are enough for a re-queued story to wait behind
or ahead of a never-started one. Born-red, lane-enforced:
`NEG_RequeueNeverRepicked` (`RequeueClaimable = FALSE`): story 1 fails review,
re-queues, and is never claimed again while the seat stays free.

Coverage (`MC_SprintBoard`, 871,579 distinct with the reviewer event-wait
extension, `fires:evals`): `FailRequeue` 3,760:239,232 · `RoundCapTerminus`
240:2,560 · `EngineClaim` 1,914:33,313 · `ApproveRefused` 4,335:211,568 ·
`ReviewerReap` 18,447:237,304 · `DeclareEventWait` 37,116:147,428. (Production keeps attempts unchanged across a review round; so
does the model now — the re-queued claim consumes no attempt, and the round
cap, not the attempts cap, ends the loop.)

The other direction — a never-started story is not starved by requeues that
always sort ahead of it — needs an **unbounded** requeue loop, and this
model's token bound (`nextToken < 7`) cuts every loop short, so it is
unexpressible here. `RequeueFairness.tla` checks both directions on a model
with no clock and no counter, where the loop is a real cycle.

Coverage at the event-wait extension (193,089 distinct, depth 30 — superseded by the refused-verdict extension's 474,765, then the requeue and the reviewer event-wait's 871,579): `DeclareEventWait` 5,877:21,120 ·
`StuckTurn` 620:1,926 · `WaitExpire` 1,034:3,996 · `EventFires` 0:84,924 and
`OwnerResolve` 0:12,204 (each lands on a state reachable otherwise — the
never-declared / never-parked twin — so they add no fingerprints; they are
evaluated everywhere and keep the exits honest). `PressureClear` stays
0:64,398 as before.

### The 2026-12-29 reviewer event-wait extension (IC-RW, tsk-tonal-sitar-generates)

The incident (091fa3f6, v0.44.82): a reviewer on an `in_review` claim waited
for CI and went idle; `board_wait` refused event-waits outside `in_progress`,
so the stale-lease chain check reaped the reviewer 300 s after its claim clock
(+1 strike) and every replacement reviewer hit the same wall up to the cap.
The fix lets the reviewer declare `board_wait{waitOn:event}` on its in_review
claim (`pkg/board/wait.go`), holds it in the persona lapse pass
(`holdReviewerEventWait`) and the chain check (stage-agnostic), releases it
past `EventWaitMax` (the in_review terminus is a release, never the owner
question — the flag's exits would move the story without a verdict), and
clears it on the reviewer's verdict, applied or refused (`verdict.go`
`clearVerdictWaitTx`).

- **`DeclareEventWait(s, w)`** gains the reviewer arm (stage `in_review`, role
  `reviewer`, before its verdict — production also admits a re-declaration
  after a refused verdict, which the same hold covers).
- **The lease sweep** — `Cleared` keys on `WaitHeld(s)`: the implementer's
  `Sheltered(s)`, or for a reviewer claim `ReviewerWaitHeld(s)` (its own knob
  `ReviewerEventWaitHold`, so the ladder's negatives stay specific). Past the
  deadline the sweep clears the reviewer claim (the bound;
  `EventWaitAgingResumes` is role-agnostic).
- **`ReviewerReap(s)`** — an event-waiting reviewer idles by design (no live
  process: the chain check's premise), so it is reapable exactly when the
  hold is disarmed (`WaitDeclared(s) /\ ~ReviewerEventWaitHold`); a dead
  session is reaped either way.
- **The verdict clears the wait** — every verdict action (`Approve`,
  `ApproveRefused`, `FailRequeue`, `RoundCapTerminus`) resets
  `waitUntil`, and so does `ReviewerReap`.

| Check | Kind | The production property it pins |
|---|---|---|
| `EventWaitWellFormed` (extended) | invariant | **IC-RW0**: a wait lives on an in_progress implementer claim OR an in_review reviewer claim (a park only on the former); a recorded verdict leaves no wait (`answered # "none" => ~WaitDeclared`) — dropping the clear from `ApproveRefused` reddens it |
| `NoEscalationWhileWaitingOnEvent` (4th clause) | transition property | **IC-RW1** (the incident): no step ends an active-wait claim in place (same stage) while its session lives — the reap arm's hold |
| `EventWaitAgingResumes` | transition property | **IC-RW2**: the reviewer's hold is wait-scoped too — past the deadline the sweep releases the claim |

Born-red, lane-enforced: `NEG_ReviewerEventWaitReaped`
(`ReviewerEventWaitHold = FALSE`) violates `NoEscalationWhileWaitingOnEvent`
(the incident's trace, in the NEG table below). State space: 474,765 →
833,277 distinct at main (the in_review rows' wait deadline × the reviewer's
held lease); composed with the fail-verdict requeue (IC-RQ) it is 871,579
(`MC_SprintBoard`) and 106,402 (`MC_SprintBoardRequeue`); the bounds are
raised with it (`models.tsv`).

### The 2026-12-30 phantom-reap-of-a-waiter extension (IC-PW, tsk-thematic-cathedral-squeals)

The incident chain: a reviewer idled on CI (a declared event-wait) past the
#1966 worker retainer's 1h grace. The retainer hard-deleted its session (the
oldest past the 50-per-workspace cap) and the session_index row with it. The
phantom reap then struck the live claim.

The primary fix is the retainer's claim shield: it never deletes a session a
live claim names (design 0082 §12 Q8 condition 2). That is below this model's
grain: `sessGone` is the environment's verdict, whatever deleted the session.
The belt is modelled. A claim whose session is definitively gone is NOT held
(nobody can finish it, and holding it to `EventWaitMax` would stall the story
for a day). #2727's "a dead session is reaped" rule stands. When the claim's
wait was still ACTIVE, the reap releases it WITHOUT a strike (reason
`session_lost_while_waiting`; `phantom_reap.go`, `resume_reconcile.go`).

- **`PhantomReap(s)`** (new): a live, unlapsed implementer claim whose session
  is gone is reaped (outside the suspension freeze and the owner park); a
  strike unless `PhantomLossNoStrike /\ WaitActive(s)`.
- **`ReviewerReap(s)`**: the dead-session reap costs no strike when the
  reviewer's wait is active (`ReviewerLossNoStrike`).

| Check | Kind | The production property it pins |
|---|---|---|
| `NoStrikeForReapWhileWaitingOnEvent` | transition property | **IC-PW1** (the incident): no step raises `failures` on a row whose event-wait is ACTIVE — a reap of a waiting claim releases it without billing the story |

Born-red, lane-enforced: `NEG_PhantomReapStrikesEventWaiter`
(`PhantomLossNoStrike = FALSE`: EngineClaim → DeclareEventWait → RefreshKill
→ **PhantomReap** strikes) and its reviewer twin
`NEG_ReviewerReapStrikesEventWaiter` (`ReviewerLossNoStrike = FALSE`:
EngineClaim → ToReview → ReviewerClaim → DeclareEventWait → RefreshKill →
**ReviewerReap** strikes, the incident's exact shape) both violate
`NoStrikeForReapWhileWaitingOnEvent`.

State space, composed with the fail-verdict requeue (IC-RQ): `MC_SprintBoard`
871,579 → 1,051,566 distinct and `MC_SprintBoardRequeue` 106,402 → 132,934
(the implementer strike counter now moves on the phantom reap's struck
branch). With the lane's flags (`-coverage 1`, `-workers auto`), the
`MC_SprintBoard` run took 1,218 s on a 16-core arm64 host, inside its
1,800 s budget (`timeouts.tsv`).

Scope: the model's `Resume` remains the suspend-edge reap (its scope note).
The chain check's twin release is pinned by
`TestResumeReconcile_GoneSessionActiveWait_ReleasedWithoutStrike`, and the
retainer's shield by
`TestIntegration_WorkerRetentionNeverDeletesClaimReferencedSession`.

With the blind-memory-source extension (IC-MB, `memBlind`) composed on top
(and IC-PW's no-strike release), the model is **1,402,083 distinct**
(`MC_SprintBoard`, depth 29; the constraint pruning 786,878 candidates,
`10,101,029:10,887,907`) and 177,188 (`MC_SprintBoardRequeue`, 78,370
pruned). The extensions are independent: `memBlind` gates only the claim
mints (`AdmissionGated`; the requeue's `SeatOpen` counts a blind instant
as no open seat, like backpressure); the reviewer event-wait hold gates
only the reap arms and the lease sweep; IC-PW's no-strike release changes
only a reap's `failures` arithmetic, and a released row re-enters through
the gated mints. Locally `MC_SprintBoard` takes 1,304 s with `-workers
auto` (16 cores), inside its 1,800 s `timeouts.tsv` budget.

### Counterexample regressions (SprintBoard): the guards the lane keeps load-bearing

The born-red mutation tables above (M1–M11) were run on scratch copies and
never committed, so CI could not tell when a guard stopped mattering (coverage
audit 2026-12-28, gap 1). Four of those defenses are now **lane-enforced**:
each is a `CONSTANT` of `SprintBoard.tla`, `TRUE` in `MC_SprintBoard.cfg`
(with every one TRUE the state space is unchanged: `MC_SprintBoard` explores the same 1,402,083 distinct states), and one `NEG_*.cfg` sets
exactly one of them `FALSE` and must keep failing on its pinned property
(`negatives.tsv`; traces in the NEG table under ImageBuildLifecycle below).

| Constant (model site) | NEG config → pinned property | Invariant / property it keeps load-bearing | Go code site (the defense) |
|---|---|---|---|
| `SessionActivityVeto` (`Cleared`'s and `Wedge`'s `~working[s]` conjunct) | `NEG_LapseOverridesBusy` → `NoWedgeWhileWorking` | IC-WL1: a row never leaves in_progress for failed while its session is working | `pkg/board/session_activity.go:208` (`vetoWedgeOnSessionActivity`: an active session turns `ladderWedge` into `ladderDefer` at `:221`, or the stuck_turn escalation); invoked from the v3 and v2 ladders at `pkg/board/reconciler.go:1111` and `:1116`; the active classification is `ClassifySessionActivity`, `session_activity.go:130` |
| `FreshClaimToken` (`MintToken(w)`, used by `EngineClaim`, `Reclaim`, `ReviewerClaim`) | `NEG_NoClaimToken` → `ClaimExclusivity` | live claim tokens are globally unique, so a token-authorized write lands on exactly one claim | the mints: `pkg/board/engine.go:368` and `:645` (`claim_token=gen_random_uuid()`), `pkg/board/persona.go:340` (the persona re-claim mint, fresh token `$2`); the writes the token authorizes, e.g. `pkg/board/criteria_met.go:105`, `pkg/board/generation_health.go:404`, the spawn-stamp re-check `pkg/board/engine.go:977` |
| `SlotGate` (`EngineClaim`'s and `Reclaim`'s `slotInUse < WorkerSlots`) | `NEG_NoSlotCheck` → `NoClaimWhenFull` | IC-SG1: no story-claim mint is enabled while the project's slots are full | the drive's gate: `pkg/board/engine.go:47-50` (`eligibleProjectsSQL`, `… ) < p.worker_slots`) and its twin at `engine.go:258`; the non-drive mints: `pkg/board/slots.go:179` (`storyClaimGateBlockedSQL`) via `storyClaimGateTx`, `slots.go:193` |
| `ResumeReap` (`Resume`'s `reaped` set) | `NEG_NoResumeReconcile` → `ResumeUnstarves` | IC-SG2: a suspended board with dispatchable work and reapable slots eventually mints a live claim | `pkg/board/resume_reconcile.go:168` (`rcResumeReconcile`) and `pkg/board/phantom_reap.go:108` (`rcPhantomReaps`), run each sweep at `pkg/board/reconciler.go:331` and `:298` |

Notes on the mapping:

- **`NEG_LapseOverridesBusy` removes the veto at both model sites.** The
  production veto is one post-decision rewrite: it vetoes the wedge verdict
  and renews the lease in place (`ladderDefer`). The model splits that into
  `Cleared` (the sweep's clear) and `Wedge` (the verdict), and the one flag
  gates both. Removing only `Cleared`'s conjunct is born-red M7, which
  violates `ActiveClaimNeverTaken`, not `NoWedgeWhileWorking`: `Tick` never
  moves a stage, so a Tick-only mutation cannot fail a row. The pre-#2554
  incident (#2553) failed the row, which is `Wedge`'s conjunct (M6). The
  plain `MC_SprintBoard` run also reddens if either conjunct is deleted
  outright (M6 → `NoWedgeWhileWorking`, M7 → `ActiveClaimNeverTaken`).
- **`NEG_NoClaimToken` models "no per-claim token" as a holder-keyed claim.**
  With `FreshClaimToken = FALSE` a mint writes the holder's id as the token.
  Two live claims of one worker (an implementer claim on one story and a
  reviewer claim on another) then share one identity, and a write
  authorized by that identity cannot tell them apart. The token counter still
  advances so that `StateConstraint` bounds the space the same way.
- **`NEG_NoResumeReconcile` is a liveness counterexample** (TLC exit 13).
  The resume reconcile is the only reap the property may rely on: `Tick` is
  deliberately unfair (see `ResumeUnstarves`).

### The coverage profile (65,861 distinct states before the backpressure extension, TLC complete)

`EngineClaim` 534:2,332 · `Heartbeat` 336:7,992 · `ToReview` 525:7,992 ·
`ReviewerClaim` 825:7,132 · `CheckCriterion` 3,502:27,904 ·
`AttachEvidence` 440:13,952 · `Approve` 224:1,744 · `Reclaim` 753:8,303 ·
`Fail` 1,573:13,952 · `Rearm` 173:296 · `Tick` 7,806:34,273 ·
`RefreshKill` 10,844:43,888 · `SuspendIdle` 45:45 · `SuspendExternal`
32,908:34,273 · `Resume` 3,263:37,583 · `WorkerActivity` 1,737:7,992 ·
`Wedge` 372:1,380. Every action fires into NEW distinct
states — the v1 profile's `Heartbeat` fingerprint-redundancy (0:1,887 there;
0:452 pre-extension) was an artifact of the v1 reviewer-gating shape and is
retired with it: with the reviewer mint ungated, renewals reach fresh
successors (168 distinct).

## SessionPropagation.tla — state propagation

Models the chain: harness child (the settle contract: busy clears ONLY on
`agent_settled`; `agent_end` is a diagnostic) → agentd aggregator → turn-end
emission (payload snapshotted at emit time) → FIFO at-least-once delivery →
**idempotent consumer** → the frontend projection. Plus the restart machinery
(arm → execute) and the corroboration poll.

The #2319 extension adds the PROMPT plane and the STREAM plane: the queued
window (admission → ledger row → boundary flush), the generation-scoped
delivery ledger (reset on every restart), and the reconnect replay across a
stream tear. The #2319 contract is PROVEN at the protocol level, not just
pin-tested: every piece below is born-red under its mutation.

| Property | The incident class it pins |
|---|---|
| `NoBusyInversion` (safety) | the aggregator never reports idle while the child is busy — the #2223 busy-inversion shape is structurally excluded by the settle contract |
| `PayloadImmutable` (safety) | every queued/delivered record is byte-identical to the record the mint wrote at emit (the `emitted` history) — a delivery that re-derives the payload from the CURRENT aggregator (the #2223 later-consult) mints a record the history never saw and FAILS; mutation `MutD` is the pin |
| the consumer guard (safety) | a redelivered event applies **nothing** — the exactly-once effect (#2257, the 11× redelivery); the `ackedIds`/`consumedIds` guards, pinned by mutations `MutB`/`MutC` |
| `FeConsistent` (safety) | the projection always matches the **highest-id consumed** event's payload — a stale low-id event applying after a higher-id one (the out-of-order consumer, or the pre-#2257 re-apply) reverts the frontend view; checked as an INVARIANT, never a CONSTRAINT (a constraint silently prunes the violating states — the `feconsistent-masked` review finding) |
| `ArmedResolves` (liveness) | an armed restart cannot persist forever — the 05:14 armed-but-not-executed marker class |
| `QueueDrainsNewWork` (liveness) | the effectful pipeline drains; retries churn idempotently |
| `QueuedVisibility` (safety) | **the queued-window plane (#2319)** — a message waiting in the window ALWAYS has a live "queued" truth row in the current generation's ledger, and no row claims queued after its key left the window: the render-during-gap invariant. The pre-#2319 blindness — the admission's settle-wait outliving its budget INSIDE the window, the row going FAILED (a dead row, not a queued truth) — has no mintable state (mutation MutQ writes the failed row and reddens this + TypeOK) |
| `LedgerScoped` (safety) | **the generation ledger (#2319's bridgeDedupeState)** — every row in the live ledger was minted by the CURRENT generation: the restart bump resets the ledger, so no old-gen row survives observable |
| `LedgerWellFormed` (safety) | **the ledger row is the delivery truth** — one row per key (the six-copy row-shape), `queued ⇔ the key awaits the boundary`, `delivered ⇔ the key has landed in the current generation`. A rewrite that re-admits a live key (MutK) or a flush that leaves the row queued reddens this |
| `ExactlyOnceWithinGeneration` (safety) | **#2319's six-copy delivery class** — no key lands twice within one generation; across generations the key MAY land again (the generation-scoped reset IS the contract — PostBumpRedriveDelivers obligates the re-landing). The keyed-admission no-op is the guard; mutation MutK (the duplicate re-admitted instead of no-op'd) reddens this |
| `OrderAcrossWindow` (safety) | **the owner's multi-turn order-preservation assertion** — the landing log is strictly increasing in each landing's window-arrival stamp within a generation: the queued window spanning 2+ turns delivers in ARRIVAL order, whether the window accumulated across one boundary or many (the flush lands the queue position-for-position; mutation MutF, the reverse-order flush, reddens this) |
| `ApplyMonotone` (safety) | **the FIFO id contract extends across tears (#2275 over the reconnect)** — the consumer's apply log is strictly id-increasing; the tear+replay machinery (whole-window drop, deliveries halted while down, since-cursor re-queue, FIFO Deliver) preserves the order. Mutation MutR (highest-id-first consume) reddens this exactly as it reddens FeConsistent |
| `NoLossAcrossTear` (liveness) | **the 2026-12-15 incident class (the ABI Events lane torn mid-stream)** — every minted event is EVENTUALLY APPLIED: the tear may drop the in-flight window, but the replay ring retains it and the reconnect (WF over ReplayTorn, the bounded-tears premise) re-queues it; the silent-drop mutant (MutT — the reconnect that discards torn) reddens this |
| `PostBumpRedriveDelivers` (liveness) | **the bridgeDedupeState contract's teeth** — every key admitted in an older generation and not yet landed in the current one EVENTUALLY LANDS: the reset ledger means the re-drive is never behind a retained key; a stale key can never swallow a post-respawn re-drive (the LOST-message anti-pattern). Mutation MutG — the bump that does NOT clear the ledger — leaves the stale key permanently behind the retained row and reddens this together with LedgerScoped |

### Scope note: the held queued window (tsk-level-seasoning-seizes, PR #2745)

The model's `"queued"` ledger row is the agentd row while pi holds the prompt
in the child's in-memory queue. Since PR #2745 that row stays **LEDGERED
(held)** for the whole window and reaches ADMITTED only once pi has persisted
the user entry. A deduped repeat no longer admits unless its first forward
started a run. This narrows the code to the model's existing abstraction
(queued until the boundary lands it, then delivered); no invariant changes.

Out of the model's scope, pinned by tests:

- the outbox removing its entry on admission;
- the held-row re-drive (2 s → 60 s backoff, 24 h horizon, exempt from the
  sweep's admission deadline);
- the abort's `clear_queue` → `abort` → `clear_queue` drain and its re-queue
  (order, retry against a fresh child, the bridge carrying drained keys across
  a restart);
- the pause-mode `AbortHold`;
- the reap / fleet-cap guard on a child holding queued input.

Pins: `pkg/agent/pi/abort_requeue_test.go`,
`cmd/workspace-agentd/pi_abort_requeue_test.go`, `pi_queue_hold_test.go`,
`sessionstate/held_admission_test.go`, `queued_window_suite_test.go`.

### The four findings the checker forced out

1. **The retry-starvation theorem (the model proved it before the fix):**
   with an unbounded lost-ack retry and no ack-termination, a redelivered
   low-id event **permanently starves all later work** under FIFO delivery —
   the checker produced the starvation lasso. The fix's semantics, now
   encoded: **the consumer's dedup no-op IS the ack** — the retry loop
   terminates after the one lost-ack retry, and the queue drains.
   (#2257's board story implements exactly this at the delivery seam.)
   The unbounded-loss lasso survives the no-op-as-ack fix — WF(Deliver)
   is satisfied by the retry's own deliveries — so the `lostIds` bound
   (one ack loss per id) is the load-bearing environment assumption;
   removing it is mutation `MutC`, caught by `QueueDrainsNewWork`.

2. **The sweep observation:** lease lapse must be observed by the periodic
   sweep for `LeaseSanity` to hold — matching the supervisor's poll-based
   ladder, not an instantaneous drop.

3. **The masked invariant (round-3 review finding):** `FeConsistent` wired
   as a TLC CONSTRAINT never fails — it silently prunes the violating
   states instead of reporting them. Checked as a real INVARIANT, it
   caught the model's own out-of-order `Consume`: e1 busy=FALSE and e2
   busy=TRUE delivered FIFO, consumed in reverse, `feBusy` reverting
   TRUE→FALSE. The guard: `Consume` applies the delivered stream in FIFO
   id order (the replay-ordering contract — #2275's
   `TestSSEReplayOrdering` class). Mutation `MutA` (unordered consume)
   and `MutB` (the pre-#2257 re-apply) are both caught by `FeConsistent`.

4. **The dead escalation ladder (round-6 review finding):** `Reclaim`
   originally listed `attempts` UNCHANGED — attempts stayed at 1, the
   Fail-escalate arm never evaluated, `"failed"` was unreachable, `Rearm`
   fired 0:0, and the cooldown was write-only. The fix: `Reclaim`
   consumes an attempt (attempts is the CLAIM counter), Fail's cap arm
   escalates at `MaxAttempts`, and `Rearm` honors the cooldown. The
   round-6 coverage profile pins the ladder live: Reclaim 144:144, Fail
   104:504, Rearm 15:48, over 1,520 distinct states.

### The #2319 extension: the queued window, the generation-scoped ledger, the reconnect replay

The #2319 contract (exactly-once per harness message id, generation-scoped
ledger, queued-window render) was pin-tested at the suite level; this model
proves it at the PROTOCOL level. Three planes, composed onto the pre-existing
payload/settle/replay model:

**Plane 1 — the queued window** (`pi_bridge.go` /
`queued_window_suite_test.go`): a prompt arriving against a BUSY child enters
the delivery ledger in the QUEUED state — the queued flag RIDES the ledger row
(the harness-agnostic LEDGERED/ADMITTED shape both legs serve) — so the
platform view renders the queued truth for the WHOLE window
(`QueuedVisibility`). At the boundary (`agent_settled`) the whole window
flushes as user entries in ARRIVAL order (the window is a FIFO queue; a
re-drive re-arrives at its wake-retry position), each landing appending
`(gen, key, seq)` to the landing log — exactly-once per harness message id
within the generation (`ExactlyOnceWithinGeneration`), across as many turns as
the window spans (`OrderAcrossWindow`).

**Plane 2 — the generation-scoped ledger** (`pi_bridge_dedupe.go`,
`bridgeDedupeState`): a child restart bumps the generation and CLEARS the
ledger (`dedupeLedgerFor` resets on any generation change) — a stale key can
never swallow a post-respawn re-drive. `LedgerScoped` pins the scope;
`LedgerWellFormed` pins the row shape; `PostBumpRedriveDelivers` is the
contract's teeth (liveness): every old-generation key not yet landed in the
current generation EVENTUALLY LANDS, via the wake layer's re-drive
(`RedriveStale`) re-admitting it into the reset ledger.

**Plane 3 — the reconnect replay** (the 2026-12-15 tear — the ABI Events lane
torn mid-stream): a stream tear drops the WHOLE in-flight window (every
delivered-but-unapplied event — the lane's frames die with the connection);
the broker's replay ring retains them; the reconnect re-queues from the
cursor BEFORE new work flows. `NoLossAcrossTear`: every minted event is
eventually applied. `ApplyMonotone`: the apply log stays FIFO-id-ordered
ACROSS tears.

#### Modeling premises (the bounds are the environment assumptions)

- **Disruptions are BOUNDED**: at most `MaxRestarts` child restarts and
  `MaxTears` stream tears per behavior — unbounded disruption starves every
  protocol; the production mirror is the B6 contract's bounded
  disconnect/reconnect cycles. These bounds are what make the liveness claims
  checkable (the same role the lostIds one-loss bound plays for the ack
  retry).
- **The tear is WHOLE-WINDOW**: everything in flight drops together. A
  partial-drop tear would let the consumer apply a high id ahead of a torn
  low one — an artifact the production stream cannot produce (the replay ring
  serves since-cursor).
- **Deliveries HALT while the stream is down** (`streamUp`): no new frame
  crosses a dead lane; the reconnect replays before new work flows — the
  since-cursor discipline.
- **The prompt plane models the WINDOW path**: prompts arrive against a busy
  child (the idle-session direct-execution path is the trivial no-window
  case, out of scope). The dedupe key IS the harness message id (one id
  space per plane: event ids from `nextId`, prompt keys from `nextMsg`).

#### TLC-complete state space

`StateConstraint == nextId < 3 /\ nextMsg < 3` bounds both id spaces (event
ids and prompt keys 1..2); generations are bounded by `MaxRestarts = 1` (the
Arm/Execute counters decrement in the actions); the arrival-stamp counter
`qSeq` moves only with bounded admissions and resets on the bump. The result:
**56,613 distinct states, depth 27, complete exploration, no errors** (up
from 1,002 pre-#2319). Every action fires over the complete space — the
two 0:N rows are fingerprint-redundant PURE STUTTERS, not dead code:

`AgentStart` 7,316:56,676 · `AgentEnd` 0:56,676 (the diagnostic event — pure
stutter by definition, the same documented shape as SprintBoard's Heartbeat) ·
`AgentSettled` 5,633:29,061 · `EmitTurnEnd` 581:56,676 · `Deliver` 720:24,007 ·
`LoseAck` 1,466:16,950 · `Redeliver` 1,578:33,900 · `Consume` 2,170:33,448 ·
`AdmitPrompt` 4,485:29,061 · `DedupeNoOp` 0:71,157 (the duplicate-collapse —
a pure stutter BY CONSTRUCTION, that being the fix's semantics; MutK replaces
it with a re-admission and reddens ExactlyOnceWithinGeneration — the 0-count
is the no-op, not a dead action) · `RedriveStale` 14,355:18,084 (the most-
fired action — the re-drive obligation is heavily exercised) ·
`TearStream` 6,041:18,934 · `ReplayTorn` 1,233:18,871 · `Arm` 4,509:4,517 ·
`Execute` 4,509:4,510 · `PollReconcile` 2,016:7,046.

#### Born-red: the six-mutation matrix (all RED, complete exploration)

| Mutation | The reverted fix | Result |
|---|---|---|
| MutG | the Execute bump does NOT clear the ledger | `LedgerScoped` **VIOLATED** (old-gen rows observable); layered re-run: `LedgerWellFormed` **VIOLATED**; layered re-run: `PostBumpRedriveDelivers` **VIOLATED** (the retained row permanently hides the stale key from the re-drive's selectable set — the silent-swallow shape verbatim); layered re-run: `QueuedVisibility` **VIOLATED** (the retained queued row outlives its window) |
| MutK | the duplicate key re-admitted instead of no-op'd | `LedgerWellFormed` **VIOLATED** (a second row mints after the flush re-opens the key); layered re-run: `ExactlyOnceWithinGeneration` **VIOLATED** — the ledger-row uniqueness alone is NOT the guard; the keyed admission is |
| MutQ | the admission writes a FAILED row (the pre-#2319 blindness) | `TypeOK` **VIOLATED**; layered re-run: `LedgerWellFormed` **VIOLATED**; layered re-run: `QueuedVisibility` **VIOLATED** — the failed row is the dead-row render, the exact incident shape |
| MutF | the boundary flush lands the window in REVERSE order | `OrderAcrossWindow` **VIOLATED** |
| MutR | the consumer consumes highest-id-first (unordered) | `ApplyMonotone` **VIOLATED** (and `FeConsistent` reddens the same way — the two pins share the guard) |
| MutT | the reconnect silently DISCARDS the torn window | `NoLossAcrossTear` **VIOLATED** (temporal) — the counter-example is the torn event never re-applied: the loss the incident class forbids |

(The layered re-runs exist because TLC halts at the FIRST violated invariant
per run; each pass strips the already-proven-red invariants so the deeper
violations surface. The mutation targets — the ones the new model exists to
prove — are the temporal properties and the plane invariants: all six hit.)

## GenerationBreaker.tla — the empty-turn circuit breaker's policy

Models the breaker as built: the agentd-side detection fold (the per-session
streak of consecutive zero-part turns, threshold-crossing observed) and the
platform-side cause-class-to-policy map (#2335's delta — the charter's
"#2315 contract" citation resolves there) that routes a tripped claim:

- **retryable** (a capacity 429 WITH a Retry-After signal) on the FIRST
  episode → the **cooldown** requeue — backlog, the provider's window on the
  task, the claim's attempt increment rolled back, the engine re-claims after
  the window;
- **persistent** (exhaustion recurring after a cooldown episode),
  **unresolvable** (a bad model/config id), and **unknown** (everything else —
  the bare quota-429, the 5xx, the silent empty completion, and a provider
  POLICY refusal even when a 429/retry-after shape wraps it: the
  `refusal429` verbatim, pinned by `PolicyRefusalNeverRetried`, red under
  mutation M7 that maps it retryable — 2026-12-27 aacdc929) → the
  **escalation park** — pending_input with the typed
  `provider/generation unhealthy: <cause>` condition, the claim lifecycle
  SUSPENDED (attempts stop burning).

The classifier mirrors `ClassifyGenerationCause`'s order (unresolvable
outranks; only a Retry-After-carrying capacity 429 is retryable) and is TOTAL
over the observed verbatim universe — the model's `unclassified` arm is the
error vocabulary that the closed universe makes unreachable; that
unreachability IS the no-silent-overflow content.

The 2026-12-14 incident mapping (the module header carries it verbatim): an
exhausted gateway turned worker generations into consecutive zero-part turns
— the session surface rendered them completed-empty, so the board saw only
lease-quiet and the re-claim wedge burned an attempt per re-claim until four
stories failed with empty overlays. **The wedge interaction** is load-bearing
in the model: an empty turn renews no lease and mints no part, so the wedge's
re-claim consumes an attempt WITHOUT touching the streak — the session
persists across re-claims, the blanks keep counting across the burn. The
detection counts what the wedge cannot see. Park-before-starve does NOT rest
on a margin between the threshold and the ladder's budget (production's
default AttemptsCap is 3, `pkg/board/board.go:260` — the same number as the
trip threshold); it rests on the in-step fold — the crossing applies its
policy in the same step, so no burn reaches the terminus on a crossed
episode. `MaxAttempts = 2` is the model's state-space bound (the sibling
SprintBoard.tla's shape); the properties verified green at 3 (11,529
distinct) — cap-insensitive.

| Invariant | The production property it pins |
|---|---|
| `NoUnclassifiedTurn` | every zero-part turn carries a cause from the closed vocabulary; a live episode always carries its classified cause; the classifier is total over the observed universe — no turn is ever lost unclassified (the B0 restated) |
| `NoSilentOverflow` | the streak never reaches the trip threshold unresolved — every crossing is met by the policy map in the same step (the atomic fold: detect + report + apply is one step; the production report is best-effort with an at-least-once re-fire, pinned by the breaker decision pins, and the re-trip is an idempotent no-op) |
| `TerminusPrecededByPolicy` | the `failed` terminus (the wedge verdict / the refusal) never fires on an episode whose counter crossed the threshold — the breaker's policy resolves the exhausted episode BEFORE any burn can reach the terminus: the breaker parks before the platform starves |
| `CooldownOnce` | the cooldown exit fires at most once per task and its episode is ledgered (`prior ≥ 1`) — the second acted trip escalates: the cooldown/escalate ladder terminates (no infinite cooldown loop) |
| `ParkedWaitsOnUser` | a parked row always carries its typed cause — never a bare park (the escalation's own diagnosis) |
| `ParkSuspendsBurn` | a parked row's attempt count is frozen at the park-time value — attempts stop burning the moment the breaker escalates |
| `TypeOK` | the state typing (streak, cdTaken, prior natural; attempts within the ladder's bounds; the row in the lifecycle set) |

| Liveness (under fairness) | The production property it pins |
|---|---|
| `CooldownReleases` | a cooldown window is bounded (≤ `MaxWindow`) and the clock is fair — the window always releases: the cooldown is a pause, never a dead end |
| `BacklogResumes` | a backlogged row always exits the backlog — the engine re-claims it (the lifecycle resumes) or the ladder's own refusal terminalizes it: **a healthy cause-class eventually resumes** — the cooldown never strands the row |
| `ClaimedProgress` | a claimed row always eventually exits the claimed state — the breaker's policies never wedge a claim in place |
| `ExhaustionTerminates` | from a second-episode claimed state under the exhausted gateway (`cdTaken = 1`), the row eventually parks (the map's escalate arm — the second trip cannot cooldown again), completes (the gateway healed), or terminuses (the wedge's own budget): **under persistent exhaustion the ESCALATION is the terminus** |

**The fairness contract.** WF on the system's own cadence (Tick, EmptyTurn,
HealthyTurn, EngineClaim, Complete); the ENVIRONMENT is unfair — the gateway
may stay down forever (persistent exhaustion), the wedge ladder may burn
whenever it likes, the manager may never answer a park — so it can delay
every outcome but never force a bad one. No liveness property claims a park
resolves (pending_input waits for a human BY DESIGN).

### State space and bounds

`MC_GenerationBreaker.cfg`: `TripThreshold = 3` (production's
`LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD` default), `MaxAttempts = 2`
(the ladder's terminus at the cap), `MaxWindow = 2` (the tick-quantized
Retry-After windows — production parses the provider's own seconds and caps
at 1h), `MaxDegrades = 1` (the bounded-gateway premise — one exhaustion
window per behavior, the lostIds-style environment bound that keeps the
exploration complete), `StateConstraint now <= 8 /\ prior <= 2`. One row, one
session: the breaker is per-session and the policy per-task; the project-slot
cooldown and the multi-row pool are SprintBoard.tla's lane. The exploration
is COMPLETE: 30,133 states generated, **8,244 distinct**, depth 24, no
errors — every invariant and every temporal property green, in ~2s.

### The coverage profile (8,244 distinct states, TLC complete)

`Degrade` 19:56 · `Heal` 937:3,416 · `Tick` 168:8,431 · `EngineClaim`
207:842 · `EmptyTurn` 936:10,350 · `HealthyTurn` 54:1,711 · `Complete`
1,710:1,711 · `WedgeReclaim` 1,593:1,717 · `WedgeTerminus` 1,701:1,719 ·
`ResumePark` 306:612 · `RequeuePark` 612:612. Every action fires; the ladder
is live (the `failed` terminus reachable — `TerminusPrecededByPolicy` has
teeth), the park and both of its exits reachable.

### Born-red: the model proves the fix, not the wish

Each mutation was applied to a scratch copy (none committed), re-checked with
TLC (same config, complete exploration), and reverted:

| Mutation | The reverted fix | Result |
|---|---|---|
| M0 | the breaker's platform arm absent — the crossing applies NO policy (the pre-#2313 system) | `NoSilentOverflow` **VIOLATED** (the streak grows past the threshold) and `TerminusPrecededByPolicy` **VIOLATED** — the counter-example IS the incident verbatim: degrade → claim → 3 empty turns (streak 3, no policy) → the wedge re-claims (attempts 2) → the terminus, `row = "failed"` with the episode unresolved — the four failed-with-empty-overlays stories, reproduced |
| M1 | the silent-empty class dropped from the classifier (falls to the OTHER arm) | `NoUnclassifiedTurn` **VIOLATED** — on the classifier-totality conjunct (the universe is no longer covered), and with the totality conjunct isolated out, the turn-carries-cause leg also REDS on the first silent empty turn (`lastClass = "unclassified"`) — the incident's silent shape lost |
| M2 | the cooldown arm loses its first-episode guard (the map's cooldown→escalate override deleted) | `CooldownOnce` **VIOLATED** — a recurring retryable 429 cooldown-loops forever: the trace shows the second re-claim tripping into a SECOND cooldown (`cdTaken = 2`) — the infinite cooldown loop the ladder exists to preclude |
| M4 | the park without its typed cause (`waitCause' = "none"`) | `ParkedWaitsOnUser` **VIOLATED** — the bare park |
| M5 | the wedge burn not refusing parked rows (the lifecycle suspension dropped) | `ParkSuspendsBurn` **VIOLATED** — attempts burn under the park |

M3 (the report-failure re-fire dropped) is DESCRIBED, not mutation-run: a
lost report strands the episode below the platform, and the model's atomic
fold deliberately hides the loss — the class is pinned in production by the
breaker decision pins (`cmd/workspace-agentd/board_generation_breaker_test.go`:
the re-fire on report failure, the idempotent per-episode platform arm).

### Modeling choices (documented abstractions, not shortcuts)

- **The trip is ATOMIC with the threshold-crossing observation** (detect +
  report + apply-policy is one step). The production report is best-effort
  with an at-least-once re-fire (a failed POST re-arms; the next observation
  re-reports; the platform arm is idempotent per claim episode — a re-trip is
  an ON CONFLICT no-op). The atomic fold is the honest cadence abstraction
  (the report is sub-second, the poll is not).
- **The streak is EPISODE-SCOPED**: a parts-bearing turn, a policy
  application, or a new claim episode re-arms it. The platform's observable
  is identical to the per-session streak that persists across re-claims (one
  acted report per episode either way — the re-fire contract's whole point);
  the absolute count rides the ledger payload only.
- **The `failed` terminus is reachable ONLY through the wedge ladder's own
  budget** (the plain-hang path with zero empty turns, or a post-requeue
  refusal) — the reviewer-verdict ladder is SprintBoard.tla's lane. Its
  reachability is what makes `TerminusPrecededByPolicy` meaningful: the
  terminus EXISTS in the model, and the breaker's policy still precedes it on
  every exhausted episode.

Production sources: `cmd/workspace-agentd/board_generation_breaker.go` (the
detection fold), `pkg/board/generation_health.go` (`ClassifyGenerationCause`,
the record path), #2313 + #2335.

## FailureAccounting.tla — the failure accounting and the verdict honesty

The formal leg of the 2026-12-19/20 pickup-starvation storm (the board-consumption
twin of IC-4): the per-episode failure counter under its competing reclaim arms, and
the evidence consults that decide them. The storm's live chain, modeled exactly as
production composes it: the phantom reap clears a live ghost-owned claim — the
ghost is the ABSENT owner, the scan's own `NOT EXISTS … deleted_at IS NULL` shape
(`phantom_reap.go:146-153`; the never-registered session, the storm's exact
precondition) — the row STAYS `in_progress` with lease NULL, and RC1's lapse arm
matches `lease IS NULL` the
very next sweep — the same episode counted TWICE (the live 6-vs-3 shape:
`failure_count=6` against `attempts=3`); the verdicts minted from an ABSENT truth
plane (the feed dead since 20:31:46Z — `board_turn_evidence.go`'s `(0, nil)` and
`board_death.go`'s `(true, nil)`, the phrase-form refs never looked up).

**What it proves** (TLC-complete, 26,068 generated / **4,704 distinct** — 4,156 at the
2026-12-29 review-stage extension, 1,624 / 304 before it):

| Property | The production discipline it pins |
|---|---|
| `AccountingSanity` | `failure_count <= attempts + verdictMints` at EVERY state under EVERY arm interleaving — one claim episode, one count: the mint-anchor gate (`failure_episode_gate.go`) counts an episode's FIRST failure only; the requeue always lands. `verdictMints` counts the episodes that consume no attempt (reviewer mints + the claims of re-queued rows, 2026-12-30); with no review stage it is the original `failure_count <= attempts`. **THE invariant the storm broke.** |
| `AnsweredNeverStrikes` (transition property) | **2026-12-29 (tsk-salted-hurdle-covers):** no step raises `failure_count` on a row whose live claim ANSWERED with a recorded-but-refused verdict — the answered gate (`verdict_refusal.go`) composed into the phantom reap, the persona lapse and the chain reconcile. Born-red, lane-enforced: `NEG_AnsweredStrike` (`AnsweredExempt = FALSE`): Claim → ToReview → RefuseVerdict → ResumeReap, failures 0 → 1. |
| `NoVerdictFromUnknown` | the witness never mints: no death VERDICT from an absent-registry consult — unknown is never death, never zero (the honest adapters' mapping). The phantom's action on the ABSENT registry is the ghost RECLAIM (the scan's own NOT EXISTS shape), not a verdict — the verdict-shaped terminal (`DeposeEscape`) structurally refuses the unknown. |
| `NoClaimOnTerminal` | the terminus holds no live claim. |
| `CooldownBounded` | the park is a pause, never a dead end (the one-hour cap's shape). |
| `CooldownReleases` (liveness, WF on Tick) | every cooldown window releases — the storm's end state (parked, unclaimable, invisible) is structurally unreachable. |

**State space:** `MaxClock = 2`, `MaxAttempts = 3` (production's cap,
`pkg/board/board.go:278`), `NullClock = 99` (the SQL-NULL sentinel, disjoint from the
clock range); the CONSTRAINT bounds the space, the exploration is complete —
**4,704 distinct / 6,100 max_distinct / 500 max_prunes** (pruned 6; the `MC_FailureAccounting`
models.tsv row; the mass-prune tripwire keeps the bound honest, never masking the
space).

**Born-red: the matrix IS the unhappy-path coverage.** A TLA+ model that proves only
the happy path is decoration — the unhappy paths are the model's JOB. Each mutation
is a scratch copy (none committed), each RED trace is the storm's own shape:

| Mutation | The deleted discipline | The violated property |
|---|---|---|
| **M0** | the gate deleted — the arms count unconditionally (the pre-fix shape) | `AccountingSanity` RED: the phantom reap then RC1 reclaim on ONE episode lands `failure_count = 2` against `attempts = 1` |
| **M1** | the pre-fix VERDICT mappings restored — the death consult answers GONE on the ABSENT registry (`DeposeEscape` widened to absent + the witness minted there; the phantom's absent-reap is the committed shape, not a mutation — a reclaim, never a verdict) | `NoVerdictFromUnknown` RED: the absent-consult false fire terminals sessions the truth plane never saw (the gate keeps `AccountingSanity` green under the same churn — the disciplines are independent, cross-run recorded) |
| **M2** | both deleted (the storm's exact code) | both paths RED together — the churn reachable end-to-end: rearm → dispatch → false death → double count → the cap with one healthy episode burned twice |

**The 2026-12-29 review-stage extension** (the answered-claim exemption,
`verdict_refusal.go`): the module gains `in_review` and the arms that can take a
reviewer claim — `ToReview` (the forward exit's `reset_overlay` + the reviewer
persona mint in one transaction), `RefuseVerdict` (the recorded refusal: `answered`,
production's token-bound `claimRef`), `Requeue` (the applied fail verdict, since
2026-12-30: in_review → backlog, the reviewer claim ended, nothing minted, no strike; the
row's next `Claim` consumes no attempt and counts as a `verdictMints` episode — it was
`Bounce`, a fresh implementer claim, under #2720), `PersonaLapse` (mint-anchor gate + answered
gate), `ResumeReap` (the census's ungated first-writer arm — answered gate only;
the owner resolves but shows no live process) and `ReviewerRearm` (under the cap).
`PhantomReap` now takes in_review claims too (its scan's own stage set). The
answered gate and the mint-anchor gate are independent disciplines: under
`NEG_AnsweredStrike` `AccountingSanity` stays green (a strike per reviewer EPISODE
is still one count per episode — the incident's loop was legal accounting, billed
to the wrong party).

**Modeling choices (documented abstractions, not shortcuts):** ONE row, TWO arms (the
phantom→RC1 pair is the composition the storm lived in; the persona-lapse and depose
arms are the same gate at their own predicates); the registry is an environment
variable with four states (present / presentQuiet / absent / deleted — "the feed
lagged", "never registered", and "the wrong identity form" are indistinguishable to
the consult, which is the whole point); the gate reads the row's own columns at write
time (atomic under the row lock, the production CASE's own discipline); the
spawn-error class (the C1 fleet-cap / gateway 429 boot failures) is OUT OF SCOPE —
the provider-availability retry budget (#2420 item 2) is a different lever.

## SessionTurnLifecycle.tla — abort authority, outcome labels, pending input across restarts

The formal leg of the 2026-12-26 "session was interrupted while waiting for your
input" incident. One session's turn across four layers: opencode (runs the
turn), agentd (projection, store, turn-resume supervisor), the stateless API,
and two clients, each with its own stale view. Each client view has two
channels that update independently: the fold snapshot (BUSY, pending inputs,
input revision) and the history refetch (whether a question tool part is
still `running`).

The constant `Protocol` selects the code under check:

- `"buggy"` is the shipped protocol: the client-view-based auto-abort, which
  the server applies unconditionally; `V2Message` dropping
  `error{type:"aborted"}`; pending input held only in opencode's memory.
  `Buggy_SessionTurnLifecycle.cfg` runs it **outside the lane** (it is not an
  `MC_*.cfg`) and is expected to fail.
- `"fixed"` is the protocol designed with the implementation thread:
  1. agentd holds abort authority. An auto-abort carries the client's
     observed input revision, and agentd applies it only if that revision is
     current and agentd itself sees the question tool open, no pending input,
     and nothing generating.
  2. The full outcome taxonomy (`completed`, `aborted_user`,
     `aborted_system`, `interrupted_awaiting_input`, `provider_error`,
     `empty_completion`) is carried unchanged through every layer.
  3. Pending input is persisted in agentd's store. After a restart the
     opencode turn ends `interrupted_awaiting_input` and the session is not
     BUSY. The question stays answerable, and answering it resumes the turn.
  4. The client shows the interrupted banner only when agentd reports that
     the abort was applied.

  `MC_SessionTurnLifecycle.cfg` checks this protocol in the lane.

**What it proves for `"fixed"`** (TLC-complete, 1,178,917 generated /
**213,824 distinct**, prune count 0: every bound is a counter its own action
guards):

| Property | What it requires |
|---|---|
| `NoAbortAfterAnswer` | No automatic abort is ever applied to a turn whose question was answered. |
| `NoAutoAbortOfLiveInput` | No automatic abort is ever applied while opencode still holds a live question. This is the reverse race: the fold lags the history. |
| `LabelFidelity` | A turn is labeled `provider_error`/`empty_completion` only if the provider actually failed or returned empty. |
| `OutcomeMatchesCause` | The label the user sees equals the true cause, and no client shows the interrupted banner falsely. |
| `PendingInputNotLost` | Across any restart, an asked-and-unanswered question is still answerable: opencode holds it, or agentd's store re-surfaces it and the answer resumes the turn. |
| `NoStuckBusy` (liveness) | `[]<>Actionable`: the session always returns to a state the user can act on (not BUSY, generating, or showing a pending input). Fairness applies only to the system's own progress (resume, step end, delivery of an in-flight request). Users, clients and restarts are unfair. |

**The buggy protocol's counterexamples** (`Protocol = "buggy"`, same bounds;
one invariant per run with `TypeOK`):

| Property | Shortest trace TLC finds | Production shape |
|---|---|---|
| `NoAbortAfterAnswer` | Prompt → Ask → FoldSync(c1) → Refetch(c1) → **Answer(c1)** → FoldSync(c1) (BUSY, no pending; cached history still shows the tool running) → AutoAbort(c1) → DeliverAbort(c1). The answered turn is killed, labeled `provider_error`, and the banner is shown. | B1, the incident itself (a slow mobile refetch) |
| `NoAutoAbortOfLiveInput` | Prompt → FoldSync(c1) (BUSY, no pending) → Ask → Refetch(c1) (tool running) → AutoAbort(c1) → DeliverAbort(c1). A **live, unanswered** question is killed. | the mirror race (the fold lags the history); the 1.5 s dwell does not order the two channels |
| `LabelFidelity` | Prompt → FoldSync(c1) → UserAbort(c1) → DeliverAbort(c1): cause `aborted_user`, label `provider_error` | B2 (the abort error is dropped, then the zero-part repair runs) |
| `OutcomeMatchesCause` | Prompt → Finish(`empty_completion`): label `provider_error` | B2's twin: an honest empty completion and an abort share one code |
| `PendingInputNotLost` | Prompt → Ask → **OpencodeRestart**. opencode lost the question while agentd's projection still shows it pending, so the answer has nowhere to go. | B3, a deferred `env_secrets_changed` restart |
| `NoStuckBusy` | Prompt → Ask → **OpencodeRestart**, then stuttering: BUSY, opencode idle, and a pending input that no answer can reach. With `OpencodeRestart` removed from `Next` (scratch), TLC finds the same lasso through **AgentdRestart**: the reseed has no pending input and the store still says BUSY. No fair action leaves either state. The only way out is a client auto-abort, which a closed tab never sends, an API restart can drop, and fires once per mount. That exit also mislabels the turn. | B3, the opencode-only and pod/drain/OOM restarts |

**Born-red: the fixed protocol's guards are load-bearing.** Each mutation is
a scratch copy of the fixed protocol (none committed):

| Mutation | Removed | Result |
|---|---|---|
| **M1** | agentd's own evidence check; only the revision check stays | `NoAbortAfterAnswer` RED. The client's post-answer request carries the *current* revision. A revision alone cannot tell "answered" from "lost". |
| **M2** | the revision check; agentd's evidence check stays | GREEN within the bound. agentd re-evaluates its evidence at delivery. The revision only matters for an ABA history (input lost → re-surfaced → lost again), which the bound does not reach. It is kept as defense in depth. |
| **M3** | outcome taxonomy carried through (the buggy `Translate`) | `OutcomeMatchesCause` RED first (empty completion → `provider_error`). Run alone, `LabelFidelity` is RED (user abort → `provider_error`). |
| **M4** | persistence (`stored` never set) | `PendingInputNotLost` RED: the restart loses the question. |
| **M5** | banner only on an applied abort (the `.catch` path also sets it) | `OutcomeMatchesCause` RED: the banner shows for a rejected abort. |

**Design finding.** A probe on the fixed protocol (a witness raised on *any*
applied auto-abort) stays GREEN over the complete space: once pending input
is persisted and re-surfaced, the stuck state the frontend auto-abort exists
for ("tool running, no pending input, BUSY") is unreachable, so agentd
refuses every auto-abort request. The client-side auto-abort can be deleted
outright. The server-side guard is the backstop.

**Action → code map** (`main` at `fd2f4e5a5`):

| Spec action / operator | Code |
|---|---|
| `AutoAbort(c)` | `frontend/src/pages/ChatPage.tsx` — the stuck-session auto-abort effect (~L914–983): `stuckToolPresent` over `history ?? lastHistoryRef`, `foldViewedSession.status === BUSY`, `pendingInputs.length === 0`, `AUTO_ABORT_DWELL_MS` |
| `DeliverAbort(c)` banner | `ChatPage.tsx` L979–980: `setSessionWasInterrupted(true)` in both `.then` and `.catch` |
| `UserAbort(c)`, `DeliverAbort(c)` server side | `api/internal/handlers/proxy_handlers.go` `AbortSession` (L707) → `proxy_sessions_act.go` `actAbort` (L93) / `pkg/agent/opencode/adapter.go` `Abort` (L612) |
| `FoldSync(c)` | the agentd contract stream fold (`cmd/workspace-agentd/sessionstate/projection.go`, `PendingInputs` L58/L192) consumed by `ChatPage.tsx` `contractStream.sessions` |
| `Refetch(c)` | `ChatPage.tsx` history query (`history`, `lastHistoryRef`) |
| `Ask`, `Answer(c)` | `api/internal/handlers/proxy_input.go` `ListQuestions` (L36) / `QuestionReply` (L65); the projection's pending set |
| `Translate` (buggy) | `pkg/agent/opencode/client_v2.go` `V2Message` (L284, no `Error` field) → `pkg/agent/opencode/translate.go` L978 → `pkg/session/turnfailure.go` `AttachTurnFailure` (L84, `ErrCodeProviderError` / `ZeroPartTurnReason`) |
| `Finish` | opencode step end, translated by `translate.go` (V2 outcome fold) |
| `Resume` | `cmd/workspace-agentd/turn_resume.go` — one bounded re-prompt of an infra-cut turn |
| `OpencodeRestart` | `cmd/workspace-agentd/restart_reason.go` L393 (`env_secrets_changed`), the deferred opencode-only restart |
| `AgentdRestart` | `cmd/workspace-agentd/refresh_workspace.go` (restartGeneration drain, L451), pod OOM/arch change; the boot reseed `sessionstate/projection.go` `seedLocked` (L441, `SessionSeed.PendingInputs` L29/L450) |
| `ApiRestart` | API pod move (Spot rebalance): in-flight requests dropped |
| `stored` (fixed) | **new**: the persisted pending input the fixed protocol requires (the seed path already carries `SessionSeed.PendingInputs`) |

**Modeling choices (documented abstractions):** one session; one turn, one
question, one opencode/agentd restart and one API restart per run (the
counterexamples need no more). agentd mirrors opencode synchronously while
both live: the B1 race is between the two *client* channels. Lost or late
updates are syncs that have not yet run, and the abort request is a message
in flight that may be delayed indefinitely or dropped by an API restart. Pod
restart, drain, OOM and arch change are one action (`AgentdRestart`: agentd
and its opencode child restart together). A user abort is explicit intent and
is applied without a revision check. `CHECK_DEADLOCK FALSE`: the bounded run
ends quiescent.

## TurnLifecycle.tla — the server-authoritative turn lifecycle (design 0081, PR-3/PR-4 spec)

This is the implementation spec for design note 0081
(`design/0081_2026-12-27_server-authoritative-turn-lifecycle.md`). `SessionTurnLifecycle.tla`
(above) reproduces the 2026-12-26 incident and checks an abstract fix. This module
checks the concrete protocol: the code for PR-3 (the interrupt protocol) and PR-4
(durable asks) is written against its invariants.

The protocol:
- agentd's per-session revision.
- `Interrupt USER(if_turn)`: executes only if the in-flight turn is `if_turn`.
- `Interrupt SYSTEM_STUCK_INPUT(if_rev)`: issued only by the lost-input reaper, after
  two sweeps that see the same stuck state with a sweep interval between them. It is
  checked under the session lock against a live harness registry read.
- Durable asks, with recovery on every generation change: the turn ends
  `INTERRUPTED_AWAITING_INPUT` and the ask stays answerable.
- An idempotent answer-resume (`msg_answer_<id>`).
- The #1732 infra-loss auto-resume.

The ask takes two harness steps (the tool part starts, then the registry holds the
ask), so a restart in between loses an ask agentd never saw. Environment faults:
- `Restart`: any generation change (env or credential reload, OOM, drain, pod restart).
- `RegistryDrop`: the harness loses an ask without a generation change that agentd
  observes.
- A Stop request delayed past its turn.

`Variant = "as_designed"` is 0081 as written (`Design_TurnLifecycle.cfg`, outside the
lane, expected to fail). `Variant = "amended"` adds A1–A3 (`MC_TurnLifecycle.cfg`,
lane):

| Amendment | Change |
|---|---|
| **A1** | #1732 does not resume a turn that ended `INTERRUPTED_AWAITING_INPUT`. That turn's resume belongs to the answer. |
| **A2** | Answering a recovered ask marks its durable row `answered`. The row is deleted only when the resume prompt is admitted, and agentd re-drives it after a restart (the `msg_answer_<id>` dedupe makes the re-drive idempotent). |
| **A3** | The reaper also recovers a **durable** ask that is missing from the live registry across two sweeps (the precondition then requires the live read to show no ask, rather than no pending input). |

**Amended, in the lane:** TLC-complete, 680,865 generated / **190,507 distinct**, 0
pruned (141,689 before #2585: the new `provider_timeout` outcome value is the growth). This includes the PR-3 interrupt-window fixes below, checked against a
non-atomic check/abort and queue-at-boundary prompts. All invariants and properties
hold:

| Property | 0081 id | What it requires |
|---|---|---|
| `NoAbortOfLiveInput` | I-A1 | No system interrupt executes while the harness holds a live ask. A stale `if_rev` is refused by the precondition. |
| `SysActsOnCheckedState` | I-A1 (window half) | The system interrupt's harness abort and re-present act on the state its precondition checked: the same turn, and an ask not answered in between. |
| `NoStaleUserAbort` | I-A2 | A user interrupt never stops a turn other than its `if_turn`. |
| `OutcomeFidelity` | I-B1 | Every ended turn has exactly one outcome, and `empty_completion` occurs only with no content. In this model that holds by construction, because the outcome writers are the ledger and harness-record arms. The translation layers are `SessionTurnLifecycle`'s and PR-2's fixture table's job. |
| `InputNeverSilentlyLost` | I-C1 | A projected, unanswered ask is always pending as `live` or `recovered`. |
| `NoDoubleResume` | (added) | No turn is resumed twice: #1732 and the answer-resume never both fire. |
| `RecoveredInputProgress` | L-C2 | Answering a recovered ask leads to its resume. With `NoDoubleResume`, that is exactly once. |
| `AskBecomesAnswerable` | (added) | An open ask eventually becomes answerable (live in the registry, or recovered). |
| `NoStuckBusy` | (added) | The session never stays BUSY with nothing running. |
| `GenerationBounded` | (#2585) | A generating turn eventually stops generating, **even when the provider never answers**. |
| `TimeoutOnlyWhileGenerating` | (#2585, action property) | `provider_timeout` is assigned only to the turn that is generating, never to a turn waiting on the user. |

**The provider deadline (#2585).** Until #2585 `Finish` (the provider ending the
step) carried weak fairness: every liveness property above silently assumed the
provider always answers. The S4 journey J4b showed it doesn't have to: an upstream
that accepts the request and never responds held the turn BUSY for 9+ minutes, and
only the user's Stop ended it. `Finish` is now **unfair** (the provider may hang
forever) and the model gains `ProviderTimeout`, the harness's own bound on the
provider request it holds. The platform renders `headerTimeout` (first-token
deadline), `chunkTimeout` (stall deadline) and `timeout` (per-request total) into
every opencode provider block (`pkg/agent/opencode/providerdeadlines.go`), and
opencode 2.5.1 ends the step itself after a short, finite retry ladder (measured:
four attempts) with `error{type:"provider.transport", message:"Timed out waiting
for response headers|data"}`, which the translation maps to `provider_timeout`.
Because the harness records the outcome, it is an ordinary step end: no
check/act window, no admission lock, no turn identity. It fires only in `gen`: a
question waiting on the user holds no provider request. With `ProviderTimeout`
fair and `Finish` unfair, all invariants and all four liveness properties hold.

| Mutation | Removed | Result |
|---|---|---|
| D0 (`NEG_NoTurnDeadline`, in the lane) | the deadline (`Deadline = FALSE`) | `GenerationBounded` RED: Prompt → the provider never answers → `gen` forever. J4b's hung turn. |
| D1 (scratch) | the deadline's `gen` guard (it may also fire in `ask`) | `TimeoutOnlyWhileGenerating` RED: a turn waiting on the user's answer is ended as a provider timeout. |

**As designed: counterexamples.** I-A1, I-A2, I-B1 and I-C1 hold. These fail:

| Property | Trace | Gap |
|---|---|---|
| `NoDoubleResume` | Ask registered → **Restart** → Reconcile (recovered, `INTERRUPTED_AWAITING_INPUT`) → **#1732 InfraResume** (turn 2 runs *without the answer*) → Finish → AnswerRecovered → **AnswerResume**: `resumes[1] = 2` | G1. #1732 detects the cut from the harness wire, not from the outcome, and the two inbox ids differ, so the dedupe can't catch it. Fixed by A1. |
| `RecoveredInputProgress` (L-C2) | Ask → Restart → Reconcile (recovered) → AnswerRecovered (row deleted, resume queued in memory) → **Restart** → nothing is left to resume, forever | G2. C1 deletes the row on answer. Fixed by A2. |
| `AskBecomesAnswerable`, `NoStuckBusy` | Ask registered → **RegistryDrop** → BUSY forever, with the ask shown but not answerable | G3. C2 runs only on a generation change, and C3 excludes asks the durable store holds. Fixed by A3. |

**Born-red (scratch mutations of the amended protocol):**

| Mutation | Removed | Result |
|---|---|---|
| R1 | the `rev = if_rev` check | GREEN within the bound. The second sweep re-reads every other conjunct under the lock. Kept as defense in depth for ABA histories beyond the bound. |
| R2 | the sweep interval between the two sightings | `NoAbortOfLiveInput` RED: ToolStart → Sweep → Sweep kills an ask in its registration gap. **Correctness rests on the timing assumption that registration completes within one sweep interval**. See the note below. |
| R3 | the live registry read (in the condition and in the precondition) | `NoAbortOfLiveInput` RED: a registered, live ask is reaped. Under A3 the live read is the only guard left. |
| R4 | the `if_turn` check | `NoStaleUserAbort` RED: Stop on turn 1 → Restart → #1732 resumes turn 2 → the delayed Stop kills turn 2. |
| A1/A2/A3 off (one at a time) | the amendment | the matching as-designed counterexample above (`NoDoubleResume`; `RecoveredInputProgress`; `AskBecomesAnswerable` + `NoStuckBusy`). |

**Timing note (R2).** The model disables the sweep-interval tick while the
tool-start-to-registration gap is open, so the reaper is safe only if the
harness registers an ask within 10 s of starting the tool part. A check that
doesn't depend on timing: also require the tail part's own `time.start` to be
older than the sweep interval, and treat a younger part as not stuck.

**Action → code map** (0081's targets; PR-3/PR-4 add the starred items):

| Spec action | Code |
|---|---|
| `ToolStart`, `Register` | the harness question/permission tool part, then `question.asked`/`permission.asked`; agentd's projection of `InputRequest` (`cmd/workspace-agentd/sessionstate/projection.go`) plus the durable write* (C1) |
| `AnswerLive`, `AnswerRecovered` | `api/internal/handlers/proxy_input.go` `QuestionReply`; the recovered branch is the answer-resume* (C4) |
| `UserStop`, `DeliverStop` | client Stop (`ChatPage.tsx`, `Sidebar`) with `if_turn_id`* → `AbortSession` → `actAbort` → the agentd `InterruptAction` precondition* |
| `Restart`, `Reconcile` | a generation change (`restart_reason.go`, `refresh_workspace.go` restartGeneration, pod restart) → the agentd boot/generation reconcile* (C2), the zombie sweep |
| `Finish` (unfair), `ProviderTimeout` (#2585) | the provider ends the step; or the harness's provider deadline (`headerTimeout`/`chunkTimeout`/`timeout`, rendered by `pkg/agent/opencode/providerdeadlines.go`) ends it, recorded `provider.transport` "Timed out waiting for response …" → `provider_timeout` (`pkg/agent/opencode/translate.go` `translateV2MessageError`) |
| `Sweep`, `Tick` | the lost-input reaper* (C3) |
| `InfraResume` | `cmd/workspace-agentd/turn_resume.go` (#1732); A1 is an eligibility exclusion there |
| `AnswerResume` | `turn_resume.go` `ResumeTurn` with inbox id `msg_answer_<id>`* |
| `RegistryDrop` | an ask lost by the harness without an observed generation change (environment fault) |

**Outside the model: the API routing and the recovered-ask TTL**
(tsk-granite-diagram-loses). The model's `AnswerRecovered` assumes every answer
to a recovered ask reaches agentd. Before the fix it did not: the API's inbox
late-answer path (an outbox chat message) answered it without agentd, so the
durable row stayed and every `Reconcile` re-surfaced the ask. It also assumes
the API can always address the ask: reply and reject resolved the session only
from the harness registry and the inbox, so once the inbox key expired they
returned 404. Now the API resolves the session from agentd's pending set too,
and sends any ask agentd still holds through `actAnswerInput` before the
late-answer path. agentd also retires a recovered ask 24h after it was first
asked (`recoveredAskTTL` in `asks.go`, fixed): at a reconcile, in the reaper,
and for a card already shown. That bounds `InputNeverSilentlyLost` to the TTL.
It is a wall-clock bound the model does not represent (it has no clock), and it
never applies to a live ask or to an answered row whose resume is still owed (A2).

**Bounds:** 2 user prompts, 3 turn ids (the prompt plus resumes), 1 ask, 2 generation
changes, 1 drop. At the turn-id bound a resume admission is still counted, but its
turn is not explored, so the liveness properties are not artifacts of the bound.
ADMIN and the board aborter are unconditional by design and outside I-A1.

### PR-3 as built: the check/abort window and turn identity

PR-3 checks the interrupt precondition under `a.mu`, releases the lock, then calls
the harness abort; the interrupt verb skips the session lock so it can preempt. The
USER interrupt names its turn by `turn_seq`, the count of folded busy→idle edges.
The module models both explicitly:
- `Atomic = FALSE` splits each interrupt into a check (`DeliverStop` / `Sweep`), which
  arms the abort, and an act (`StopAct` / `SysAct`), which applies to whatever state
  is current, any number of steps later.
- `Identity` selects `"message"` (the in-flight assistant message id) or
  `"turn_seq"`.
- `QueueNoIdle` lets a prompt queued while BUSY start at the step boundary with no
  idle edge in between (`QueuedContinue`).

`PR3_TurnLifecycle.cfg` is PR-3 as built (outside the lane, expected to fail):

| Property | Trace | Cause |
|---|---|---|
| `NoStaleUserAbort` (I-A2) | Prompt → Stop(turn 1, seq 0) → **QueuedContinue** (turn 1 completes, turn 2 starts, no idle edge, seq still 0) → check passes → abort kills **turn 2** | `turn_seq` doesn't change across a queue-at-boundary prompt. This fails even with an atomic check/abort (`Identity="turn_seq"`, `Atomic=TRUE`, `QueueNoIdle=TRUE`). |
| `NoStaleUserAbort` (I-A2) | Stop(turn 1) check passes (armed) → turn 1 finishes (seq 1) → a new turn starts (a queued prompt or a resume admitted the moment the session idles) → the armed abort kills **turn 2** | the window itself, with `QueueNoIdle = FALSE` too |
| `SysActsOnCheckedState` (I-A1, window half) | reaper check passes for turn 1 (armed) → **Restart** → reconcile (recovered, `INTERRUPTED_AWAITING_INPUT`) → the armed abort and re-present land on the reconciled state | the window plus a restart, the thing that makes asks stuck in the first place |
| `NoDoubleResume` | as above, then answer → answer-resume starts turn 2 → the late `SysAct` **kills turn 2** and re-presents the already-answered ask → answered again → second resume | the window lets the re-present resurrect an answered ask |

`NoAbortOfLiveInput` (a live ask killed) **holds** under the window (1,760,876
generated / 486,783 distinct). The argument that a stuck session can't gain a live ask
in the window is right. What it misses is everything else that can happen there.

**The fixes, checked in the lane** (`MC_TurnLifecycle.cfg`: `Atomic = FALSE`, still
the strict environment):
- **W1 `AdmissionLock`:** the interrupt holds the session admission lock from its check
  until the harness abort returns, so no turn (prompt, queued prompt, #1732, answer-resume)
  can start in the window. The system interrupt re-presents the ask only if the revision
  is still the one it checked (a restart's reconcile in the window bumps it).
- **W2 turn identity per turn:** `if_turn` must change on every new turn: the assistant
  message id, or a `turn_seq` bumped at each turn **admission** rather than each idle
  edge. With `Identity = "turn_seq"` the lane config fails I-A2 through the
  queue-at-boundary trace. It passes only if every queued prompt is preceded by a folded
  idle edge (`Identity="turn_seq"`, `QueueNoIdle=FALSE`, AdmissionLock: green, 102,941
  distinct).

The preemption PR-3 wants doesn't need the session lock: the admission lock only blocks
starting a NEW turn, so the abort still preempts the running one.

**Every restart is observed (#2596).** `Reconcile` (C2) only runs on a generation
change agentd saw. `RestartSignal` says how it sees one. With `"boot_id"` (the fix,
every lane config) the supervisor's per-boot id rides each control-socket status read,
so a restart of the whole workspace container (an OOM kill takes the supervisor down
with opencode) is a generation change like any other. With `"pid_epoch"` (before the
fix) a `Restart` may leave `genChanged` unset: the new supervisor's restart epoch starts
at 0 again and its early spawn can reuse the PID. The cut turn then never gets
`aborted_system` and the session stays BUSY with nothing running.
`NEG_RestartUnobserved.cfg` pins that as a `NoStuckBusy` counterexample (J3 in
`local/s4-failure-journeys-e2e.sh` is the same failure on the kind stack).
`MC_TurnLifecycle`'s state count is unchanged (190,507 with the #2585 deadline), because with `"boot_id"` the action is
the old `Restart`.

**Outside the model: the stop latch and the post-Stop resume hold
(tsk-spatial-coach-picnics, 2026-12-31).** The model's W1 interrupt always gets the
admission lock. Production waits for it for at most `InterruptLockWait` (3 s). A USER
stop that times out used to be refused 502 and forgotten, and the #1732 pi resume then
started a turn that ran for 2 h 45 min. `sessionstate/stop_intent.go` adds two
behaviours this module does not represent:
- **The latch.** A turn-conditional USER stop that times out on the lock is accepted.
  If its `if_turn` is in flight, it is aborted at once; that is `DeliverStop` with
  `StopPass` and no lock wait. If another turn is in flight, the stop is refused
  `stale_turn`, as `~StopPass` is. If nothing is in flight, it is latched, and the next
  turn to go busy, the one whose admission held the lock, is aborted once. The latch
  lasts 5 minutes and is cleared by a new send. **That last arm deliberately kills a
  turn other than `if_turn`, so it is an owner-directed exception to `NoStaleUserAbort`
  (I-A2).** It covers only a turn started by input sent before the stop (normally the
  admission that held the lock), never a turn from a later send: a new send clears the
  latch before its ledger write. R4's trace (a delayed Stop killing a #1732 resume) stays excluded,
  because #1732 cannot fire while the latch holds (next item). Modeling the arm needs an
  admission-in-progress state and a weakened I-A2 scoped to "input sent before the stop".
  That is not done; this note is the scope boundary.
- **The resume hold.** #1732 (`InfraResume`, and the pi scan twin) does not fire while
  a latch is pending or within 10 minutes of any USER stop. It only removes
  `InfraResume` transitions, and no safety invariant depends on #1732 firing.
  `RecoveredInputProgress` concerns `AnswerResume`, which the hold does not gate, so
  the checked properties are unaffected.

## ImageBuildLifecycle.tla — the image factory's provider-agnostic build lifecycle

The formal leg of the image-factory provider design (`01-design.md` §7,
story S0; the prototype lived outside the repo and is ported here). It lands
**before** the providers: the `buildsvc` state machine (S2/S3b) is this
module's core actions with the same guards, and the `providertest`
conformance suite (S1) replays its traces. **A change to the lifecycle
changes this model first** — a PR that adds a state or transition to
`buildsvc` without touching `ImageBuildLifecycle.tla` is out of process.

**Design source (out-of-repo).** Every `§` reference in this section, the
module header, the cfg headers and the S0 worklog refers to the image-factory
provider design `01-design.md` ("Image Factory on EKS — provider interface,
`codebuild-ecr`, and the ECR deployment path", approved 2026-12-27). It is
not yet in `design/`: it lives in the orchestrator's workspace
(`/workspace/image-factory/01-design.md`), and the in-repo image-factory
designs (0046–0048) number their sections differently. The sections cited
here: §3.5 completion delivery + `buildsvc.apply`, §3.8 `buildsvc`
responsibilities + the status mapping, §3.9 the conformance suite, §3.11 the
multi-arch contract, §4/§5 the two providers, §7 this model, §8 the stories.
The tables below are self-contained: each row names the code path or the
behaviour, not only a section number. When the design lands in `design/`,
replace this paragraph with its path.

Four actors share one content key (the worst case: coalescing raced,
retries and adopt-existing all contend for one immutable tag):

| Actor | State | Actions |
|---|---|---|
| core (API) | `core[b] ∈ {none, dispatching, abandoned, dispatched, verifying, succeeded, failed, cancelled, timed_out}`, `published[b]`, `wsRefs`, `up`, `crashes` | `StartDispatch`, `DispatchCall`, `Commit`, `Abandon`, `Deliver` (push) / `PollStatus` (poll) → `Observe`, `Verify`, `Cancel`, `Timeout`, `AdoptExisting`, `Launch`, `Crash`, `Recover` |
| backend | `runs[b]`, `be[b] ∈ {idle, running, succeeded, failed, stopped}`, `arch[b][a]`, `stopReq[b]` | `ArchPush`, `ArchFail`, `Merge` (final tag only after every arch; immutable-tag conflict → failed), `FaultyMerge` (success after pushing one arch or none), `BackendFail`, `BackendStop` |
| registry | `reg` (absent, or the platform set of the tag's index — immutable once written), `regUp` | `RegDown`, `RegRecover` |
| channel | `msgs`, `sent[b]` (delivery does not consume: duplicates and reordering are free) | `SendCallback`, `LoseCallback` |

Constants pick the provider shape (`Push`, `Poll`, `Strict`) and switch each
core defense on or off (`Deadline`, `Adopt`, `VerifyGate`, `Guarded`), so
one module both proves the design and reproduces the bugs it removes.
**`FaultyProvider = TRUE` in every lane config**: the proofs do not assume an
honest provider (pinned by `TestImageBuildLifecycle_ProofsAssumeAFaultyProvider`).

### What the lane checks (TLC-complete, tla2tools v1.8.0)

| Config | Shape | Builds | Checks | Distinct | `max_distinct` | Prunes |
|---|---|---|---|---|---|---|
| `MC_ImageBuildLifecycle_Poll` | codebuild-ecr: Poll, Strict, Deadline, Adopt, VerifyGate, Guarded, FaultyProvider; `MaxCrashes = 1`; `SYMMETRY` | 2 | 7 invariants + `TerminalAbsorbing` | 136,440 | 180,000 | 0 (allowance 100) |
| `MC_ImageBuildLifecycle_Push` | github-runner after S3b: Push, OutcomeOnly, Deadline, VerifyGate, Guarded, FaultyProvider; `MaxCrashes = 0`; `SYMMETRY` | 2 | 7 invariants + `TerminalAbsorbing` | 1,088,218 | 1,420,000 | 0 (allowance 100) |
| `MC_ImageBuildLifecycleLive_Poll` | as Poll, `MaxCrashes = 1`, no symmetry | 1 | 7 invariants + `TerminalAbsorbing`, `EveryBuildTerminates`, `BackendRunsEnd` | 1,264 | 1,700 | 0 (allowance 100) |
| `MC_ImageBuildLifecycleLive_Push` | as Push, `MaxCrashes = 1`, no symmetry | 1 | 7 invariants + `TerminalAbsorbing`, `EveryBuildTerminates`, `BackendRunsEnd` | 5,944 | 7,800 | 0 (allowance 100) |

The four configs check one module, so their `models.tsv` rows carry the
optional `module` column (`ImageBuildLifecycle`). The `CONSTRAINT`
(`crashes ≤ MaxCrashes`) never prunes: the bound is also an action guard,
every action is guarded, and the backend's non-terminal states are finite, so
no clock is needed. Liveness runs use one build (the properties are
per-build; symmetry is unsound with liveness). Safety runs use two builds
sharing the content key, where the cross-build races live.

**The properties** (design §7.2):

| Property | Kind | Statement |
|---|---|---|
| `NoWorkspaceOnUnsucceeded` | invariant | Every build a workspace references is `succeeded`. |
| `PublishedIsMultiArch` | invariant | `published[b] > 0 ⇒` the tag's index holds every platform in `Arches` — **the owner's multi-arch ruling** (design §3.11), against a provider that lies. |
| `PublishAtMostOnce` | invariant | The image ref is written at most once per build. |
| `PublishOnlyOnSuccess` | invariant | `published[b] > 0 ⇒ core[b] = succeeded`. |
| `CancelledNeverPublishes` | invariant | `core[b] ∈ {cancelled, timed_out, failed} ⇒ published[b] = 0`. |
| `StrictOneRun` | invariant | Under `Strict`, one backend run per BuildID however Dispatch is retried. The model's share of this is that no core path re-dispatches an abandoned BuildID; within the window, the backend's idempotency token absorbs the retry (`DispatchCall` stutters). |
| `TerminalAbsorbing` | action property | Terminal rows never change state. |
| `EveryBuildTerminates` | liveness | `core[b] ∈ {dispatched, verifying} ~> core[b] ∈ Terminal`. |
| `BackendRunsEnd` | liveness | `be[b] = running ~> be[b]` terminal — including an orphan run from an abandoned dispatch, and a run the core cancelled. |

Fairness is the world's, never the adversary's: the backend progresses or
its own timeout fires (`WF BackendFail/BackendStop`), the API recovers, the
reconciler ticks (`SF PollStatus/Verify/Timeout`), the registry recovers, the
save request finishes its dispatch. Callbacks get **no** fairness and may be
lost forever.

**The Push safety trim (`MaxCrashes = 0`).** With `MaxCrashes = 1` the Push
safety config is 3,013,762 distinct (~3.3 min on 1 worker locally; when the
trim was made the lane ran TLC single-worker under a 600 s per-model guard,
and CI runners are slower — see "Per-model budgets and workers"). With 0 it is 1,088,218 (~75 s). Nothing is lost: a crash's only
effect on the core is to abandon uncommitted dispatches, which `Abandon`
already reaches build by build (with `stop = FALSE`), and callbacks persist
across it (`Deliver` needs `up`; `msgs` is untouched). The crash
interleavings stay checked in `MC_ImageBuildLifecycle_Poll` (2 builds) and in
both Live configs. This is the trade-off the design (§7.3) left to S0.

**Ported vs the §7 prototype.** Two changes, both making the model match
`buildsvc` more closely (state counts therefore differ from the design's
§7.3 table, which was the prototype run):

- `Abandon(b)` is new: a save request gives up without a crash — Dispatch
  returned an error (503; Strict retries exhausted), or Dispatch succeeded and
  the commit lost the coalescing race, so the core cancels the run it just
  started (cancel-on-conflict, `handlers/imagefactory_create.go:296-311`). The
  prototype reached `abandoned` only through `Crash`.
- `DispatchCall` states the idempotency regime in the action (a Strict retry
  returns the same run: `runs` unchanged) instead of capping it with a
  constant, so `StrictOneRun` is checked against the action rather than
  implied by a bound. Same reachable states.
- `Deliver`/`LoseCallback` take `(b, o)` instead of a message record, so
  traces name them (`Deliver(b1,"failed")` rather than TLC's anonymous `Next`).
  Same transitions.

**Coverage** (TLC `-coverage`, `new distinct : evaluated`): every action fires
into new states in some lane config. In `MC_ImageBuildLifecycle_Poll`:
`AdoptExisting` 10:18, `Abandon` 2,419:49,244, `PollStatus` 1,694:16,224,
`Verify` 866:4,134, `Cancel` 899:32,448, `Timeout` 935:32,448, `Launch`
147:1,264, `Crash` 18,836:49,384, `Merge` 598:3,424, `FaultyMerge`
5,192:27,392. In `MC_ImageBuildLifecycle_Push`: `Deliver` 17,454:76,048,
`SendCallback` 143,717:567,960, `LoseCallback` 171,189:689,464, `Verify`
8,915:38,824, `FaultyMerge` 29,024:99,264. The zeros are by shape:
`AdoptExisting` in Push (`Adopt = FALSE`) and in Live (one build: no earlier
build can have written the tag), `PollStatus` in Push, the callback actions
in Poll, `Crash`/`Recover` in Push safety. `RegRecover` adds no new
fingerprint (it returns to a state `RegDown` left) but is evaluated
everywhere.

### Counterexample regressions — `NEG_*.cfg` (`negatives.tsv`)

Each `NEG_*.cfg` removes **one** defense and must keep **failing** with the
property it pins: TLC exits 12/13 and reports exactly one violation, of that
property. The lane is red if a NEG config passes, fails on another property,
or errors out (failure mode 7 of `run-tlc-lane.sh`; pinned by
`TestLane_NegativeFailureModes` and `TestNegativesTSV_*`). Each NEG cfg checks
only `TypeOK` plus its pinned property, so the reported violation is
deterministic; the set is closed like `models.tsv` (every `NEG_*.cfg` has a
row; every row has a live cfg and module, a `CONSTRAINT`, and lists the
property it pins).

| Config | Pinned property | Defense removed | Shortest trace TLC finds | Why the design has the defense |
|---|---|---|---|---|
| `NEG_NoVerifyGate` | `PublishedIsMultiArch` | `VerifyGate = FALSE` (Poll shape, FaultyProvider) | StartDispatch → DispatchCall → Commit → **FaultyMerge** (nothing pushed, success reported) → PollStatus: published with no complete index | the multi-arch check is the core's, never the provider's (§3.11) |
| `NEG_Unguarded` | `TerminalAbsorbing` | `Guarded = FALSE` (Push shape, honest provider) — today's `TransitionBuildSucceeded`, `database/imagefactory.go:931-950` | StartDispatch → DispatchCall → Commit → **Cancel** → BackendFail → SendCallback → **Deliver(b1,"failed")**: the cancelled row moves | every transition is one guarded UPDATE (§3.5 step 4) |
| `NEG_UnguardedPublish` | `PublishOnlyOnSuccess` | as `NEG_Unguarded`, invariant only | … → ArchPush ×2 → Merge → SendCallback → Deliver(b1,"succeeded") → Verify (published) → **Deliver(b1,"succeeded")** again: the row re-opens to `verifying` while its image ref is live | same |
| `NEG_EventWaitNoHold` | `NoEscalationWhileWaitingOnEvent` | SprintBoard: `EventWaitHold = FALSE` — the pre-2026-12-27 ladder (an event-wait a full ladder citizen) | EngineClaim → Tick → Tick (lease due) → **DeclareEventWait** (deadline 3) → **Wedge**: the row is failed while its wait is active | a worker that declared what it waits on is not stuck (`event_wait_hold.go`; the tsk-suave-textile-paints stuck_turn pages) |
| `NEG_EventWaitUnbounded` | `EventWaitExpiryEscalates` | SprintBoard: `EventWaitBounded = FALSE` — the hold ignores `EventWaitMax` | EngineClaim → DeclareEventWait (deadline 1) → Tick → Tick: the wait expired, the lease is due, and no expiry escalation is enabled | the condition grammar has no deadline; without the max-wait bound a never-firing event holds the lease forever, silently |
| `NEG_LapseOverridesBusy` | `NoWedgeWhileWorking` | SprintBoard: `SessionActivityVeto = FALSE` — the pre-#2554 ladder (the lapse overrides the busy evidence) | EngineClaim → **WorkerActivity** (the session is working) → Tick → Tick (lease due) → **Wedge**: the row is failed mid-turn | a mid-turn worker is alive; the board progress clock says nothing about it (#2553, `session_activity.go`) |
| `NEG_NoClaimToken` | `ClaimExclusivity` | SprintBoard: `FreshClaimToken = FALSE` — the claim is keyed by its holder, no `gen_random_uuid()` token | story 1 claimed → reviewed → Approve → EngineClaim(2) → ToReview(2) → EngineClaim(3) → **ReviewerClaim(2)**: the implementer claim on 3 and the reviewer claim on 2 both carry token 1 | every claim-scoped write is authorized by a per-claim token (`engine.go:368,645`) |
| `NEG_NoSlotCheck` | `NoClaimWhenFull` | SprintBoard: `SlotGate = FALSE` — the `in_use < worker_slots` predicate dropped from the story mints | story 1 claimed → reviewed → Approve → **EngineClaim**: story 2 holds the one slot and a mint for story 3 is still enabled | worker_slots is a claim-time hard gate (#2339; the 2026-12-15 oversubscription) |
| `NEG_NoResumeReconcile` | `ResumeUnstarves` | SprintBoard: `ResumeReap = FALSE` — Resume reaps nothing | story 1 done → EngineClaim(2) → SuspendExternal → **RefreshKill** (lease survives, slot held) → **Resume** (nothing reaped) → Tick → stuttering: no live claim is ever minted while story 3 is ready | a refresh-killed session's 24h lease outlives it; only the reap frees its slot (the 2026-12-15 8-hour starvation) |
| `NEG_BlindSourceAdmits` | `NoMintWhileMemoryBlind` | SprintBoard: `BlindSourceDefers = FALSE` — the pre-2026-12-28 shape: a reporter that cannot read the workspace's memory reads as an open guard | **MemSourceLost** → EngineClaim enabled: a mint into a workspace whose memory the board cannot see | the 0.44.80 sidecar canary: the sidecar read its own cgroup (or pushed nothing) and the board admitted unbounded spawns (the OOM busy-forever class, #2596); `mem_source_unavailable` defers (`PressureSample.MemoryDeferred`) |
| `NEG_PhantomReapStrikesEventWaiter` | `NoStrikeForReapWhileWaitingOnEvent` | SprintBoard: `PhantomLossNoStrike = FALSE` — the pre-2026-12-30 phantom reap charges a strike for a waiting claim | EngineClaim → **DeclareEventWait** (deadline 1) → RefreshKill (the session gone) → **PhantomReap**: failures 0 → 1 while the wait is active | losing a session while waiting by design is not a failed attempt (`phantom_reap.go`; the tsk-thematic-cathedral-squeals chain) |
| `NEG_ReviewerReapStrikesEventWaiter` | `NoStrikeForReapWhileWaitingOnEvent` | SprintBoard: `ReviewerLossNoStrike = FALSE` — the reviewer's dead-session reap charges a strike for a waiting claim | EngineClaim → ToReview → ReviewerClaim → **DeclareEventWait** (the reviewer: ci_green) → RefreshKill → **ReviewerReap**: failures 0 → 1 | the incident: a reviewer on CI whose session the retainer deleted mid-wait |
| `NEG_RequeueNeverRepicked` | `RequeuedEventuallyRepicked` | SprintBoard (2 stories): `RequeueClaimable = FALSE` — a candidate predicate that never re-picks a re-queued row | EngineClaim → ToReview(1) → ReviewerClaim(1) → … → **FailRequeue(1)** (backlog, requeued, the seat free) → Tick → PressureStart ⇄ PressureClear forever: story 1 is never claimed again | a fail verdict re-queues the story; it must come back (tsk-torrid-pulley-types; `candidateSQL`'s requeue ordering key, `engine.go`) |
| `NEG_RefusedVerdictStrike` | `RefusedVerdictNeverCostsAStrike` | SprintBoard: `RefusedVerdictNoStrike = FALSE` (the requeue armed) | EngineClaim → ToReview → ReviewerClaim → **ApproveRefused** (criteria unchecked: the Done guard's recorded refusal) → **ReviewerReap**: failures 0 → 1 | the approve twin (tsk-wooden-nutmeg-stencils): the reaper must not strike an answered reviewer, whatever the refusal code |
| `NEG_ReviewerEventWaitReaped` | `NoEscalationWhileWaitingOnEvent` | SprintBoard: `ReviewerEventWaitHold = FALSE` — the reviewer reap arms ignore a reviewer's event-wait | EngineClaim → ToReview → ReviewerClaim → **DeclareEventWait** (the reviewer, on its in_review claim: ci_green) → **ReviewerReap**: the idle waiting reviewer's claim is reaped while its wait is active and its session lives | a reviewer waiting on CI is the designed event-wait case (tsk-tonal-sitar-generates: reviewer western-sailboat-scores reaped 300s after its claim clock, +1 strike per replacement up to the cap) |
| `NEG_RequeueUncapped` | `NeverStartedEventuallyPicked` | RequeueFairness: `Capped = FALSE` — no per-story review-round cap | Claim (story 1) → ToReview(1) → **FailVerdict(1)** (re-queued, `rq = <<1>>`) → back to Claim: story 1 sorts ahead of never-started story 2 and loops claim → review → fail forever | the review-round cap (`ReviewRoundCap`, default 5) is what makes the requeue-first ordering starvation-free (`requeue.go`) |
| `NEG_ResumeNoMergedCheck` | `HoldSound` | ResumeDispatch: `HoldEnabled = FALSE` — the pre-fix `ResumeTask` (no merged-PR check) | Claim → Record → Merge → Pause → Lapse → **Resume(FALSE)**: the landed, recorded story re-enters the claim pool | thread 149: story 28 got a fresh worker after its PR had merged (`resume_merged.go`) |
| `NEG_ResumeNoHostFailOpen` | `HoldSound` | ResumeDispatch: `HostInstalled = FALSE`, `FailClosed = FALSE` — no PR host (production today) and an unreadable merge state treated as "resume" | Claim → Record → Merge → Pause → Lapse → **Resume(FALSE)**: the check cannot see the merge and the story re-enters the pool | the first cut of this fix: inert in production, where no PR host is installed (review of tsk-fallow-dune-slogs) |
| `NEG_AnsweredStrike` | `AnsweredNeverStrikes` | FailureAccounting: `AnsweredExempt = FALSE` — the pre-2026-12-29 reclaim arms | Claim → ToReview → **RefuseVerdict** (recorded, applied=false) → **ResumeReap**: failures 0 → 1 on a reviewer that had already answered | the answered claim's job is done; the refusal is never billed to the story (`verdict_refusal.go`; the failure-accounting owner of the SprintBoard IC-RV leg) |
| `NEG_PushNoDeadline` | `EveryBuildTerminates` | `Deadline = FALSE` (Push only: today's github-runner) | … → Commit → BackendFail → SendCallback → **LoseCallback** → then only RegDown/RegRecover forever: `dispatched` for good | hop 14 reproduced; S3b sets `MaxBuildDuration` for github-runner (§3.5, §4) |
| `NEG_NoTurnDeadline` | `GenerationBounded` | TurnLifecycle: `Deadline = FALSE` (the lane protocol otherwise) | Prompt → **the provider never answers** → the turn stays in `gen` forever, BUSY | #2585 / S4 J4b reproduced: the platform renders the provider deadlines into every harness provider block |
| `NEG_RestartUnobserved` | `NoStuckBusy` | TurnLifecycle: `RestartSignal = "pid_epoch"`: the pre-#2596 generation signal (child PID + in-process restart epoch, `cmd/workspace-agentd/generation_signal.go`) | Prompt (turn 1 BUSY) → **Restart** with `genChanged` left FALSE (the OOM-killed workspace container restarted the supervisor: epoch back to 0, PID reused) → stutter: BUSY with `hs = "idle"` and turn 1 never given an outcome | #2596 / J3: every restart must be observed (the supervisor's per-boot id rides the status read, `RestartSignal = "boot_id"` in `MC_TurnLifecycle.cfg`), so the Reconcile ends the cut turn `aborted_system` and clears BUSY |

### `buildsvc` transition → model action

The DB-side form is §3.8's: `verifying` = `dispatched` +
`verify_pending_since IS NOT NULL`; `cancelled`/`timed_out` = `failed` +
`failure_class`. Each guarded UPDATE's `WHERE` is the action's enabling
condition.

| `buildsvc` transition (design §3.5/§3.8) | Model action |
|---|---|
| `Start`: AdoptExisting — `ResolveImage` + `VerifyMultiArch` find a complete tag ⇒ success without a build | `AdoptExisting(b)` (needs `regUp`; with the gate, only a complete index) |
| `Start`: AdoptExisting finds nothing / incomplete / registry down ⇒ dispatch anyway | `StartDispatch(b)` (AdoptExisting not enabled) |
| `Start`: render → `provider.Dispatch` (dispatch-before-commit, 0046 #17) | `StartDispatch(b)` → `DispatchCall(b)` |
| `Start`: Strict retry on `ErrTransient` with the same BuildID | `DispatchCall(b)` again (Strict: same run, stutter; OutcomeOnly: second run) |
| `Start`: Dispatch error (transient exhausted, quota, unauthorized, invalid) ⇒ 503, request abandoned | `Abandon(b)` with `stop = FALSE` |
| `Start`: commit the row (`status='dispatched'`, `provider_ref`, `deadline_at`, `next_poll_at`) | `Commit(b)` |
| `Start`: commit conflict ⇒ `provider.Cancel(ref)` (cancel-on-conflict) | `Abandon(b)` with `stop = TRUE` (`stop = FALSE` for an empty Ref: github-runner) |
| API restart between Dispatch and commit | `Crash` (dispatching → abandoned, run orphaned) → `Recover` |
| `OnCallback` → `VerifyCallback` → `apply` | `Deliver(b, o)` → `Observe(b, o)` |
| reconciler tick → `Status` → `apply` | `PollStatus(b)` → `Observe(b, be[b])` |
| `apply`: non-terminal observation ignored | no step (stutter) |
| `apply`: guarded no-op (zero rows: another path won) | `Observe` not enabled (`movable` false under `Guarded`) |
| `apply` step 2: `PhaseSucceeded` ⇒ guarded set `verify_pending_since` | `Observe(b, "succeeded")`: `dispatched → verifying` |
| `apply` steps 2–4: `ResolveImage` + `VerifyMultiArch` OK ⇒ guarded `succeeded` + `image_ref` | `Verify(b)`, complete branch (`Publish`) |
| `apply` step 2: `ErrImageNotFound` / `ErrIncompleteImage` ⇒ `failed`/`infra` | `Verify(b)`, incomplete/absent branch |
| `apply` step 2: `ErrRegistryUnavailable` ⇒ stays verify-pending; reconciler retries (push providers too) | `Verify(b)` disabled while `~regUp`; `RegRecover` + `SF Verify` |
| `apply`: `PhaseFailed` (class `build`/`infra`, incl. the backend's own timeout) ⇒ guarded `failed` | `Observe(b, "failed")` (from `BackendFail`) |
| `apply`: `PhaseCancelled` ⇒ guarded `cancelled` | `Observe(b, "stopped")` (from `BackendStop`) |
| `apply` on a row already `verifying` (snapshot `verify_pending_since` set; a class-`build` failure is also SQL-guarded on `verify_pending_since IS NULL`) ⇒ ignored | `Observe` not enabled (`core[b] = "verifying"`) |
| `apply` on a stale snapshot: a classed (`infra`/`cancelled`/`timed_out`) observation lands on a row another observer just moved to `verifying` | abstracted like the reconciler row below: in-flight → terminal non-success, never published — `Timeout(b)`'s shape |
| reconciler: a claimed `verifying` row (`next_poll_at` due) ⇒ `ResolveImage` + `VerifyMultiArch` again, no `Status` call | `Verify(b)` |
| user/admin cancel ⇒ guarded `cancelled`, then `provider.Cancel` | `Cancel(b)` (sets `stopReq`) |
| reconciler deadline (`deadline_at` passed) ⇒ `Cancel` + `PhaseTimedOut` | `Timeout(b)` (only with `Deadline`) |
| reconciler: `ErrBuildNotFound` ×3 ⇒ `failed`/`infra`; non-active provider row past `2 × max(MaxBuildDuration, 2h)` ⇒ `failed`/`infra` | abstracted: a core-side in-flight → terminal-non-success guarded transition without publish — `Timeout(b)`'s shape (the extra `StopBuild` only constrains the backend; `BackendFail` stays enabled) |
| workspace resolve reads a `succeeded` build's `image_ref` | `Launch(b)` |
| step 5: LLM explainer / fixed explanation | not a state transition (side effect of the `failed` write) |

### §3.9 conformance case → model trace

The `providertest` suite (S1) names each case after the trace it replays.

| Conformance case (§3.9) | Model trace / action | Suite test name |
|---|---|---|
| Happy path | StartDispatch → DispatchCall → Commit → ArchPush ×2 → Merge → (PollStatus \| SendCallback → Deliver) → Verify (complete) → Launch | `TestTrace_HappyPath` |
| Failure (`build` / `infra`) | … → ArchFail → BackendFail → (PollStatus \| Deliver(b,"failed")) → `failed` | `TestTrace_BackendFails` |
| Timeout (Hang + deadline) | … → Commit → (no backend step) → Timeout → BackendStop. Push-only with `MaxBuildDuration = 0`: `NEG_PushNoDeadline` (stays non-terminal) | `TestTrace_HangThenDeadline`, `TestTrace_PushNoDeadlineStaysOpen` |
| Cancel | Commit → Cancel → BackendStop. Cancel when terminal: `Cancel` not enabled (nil, no transition). Unknown/empty Ref: `Abandon` with `stop = FALSE` / Cancel without a backend effect | `TestTrace_CancelWhileRunning` |
| Duplicate dispatch | DispatchCall → DispatchCall: Strict stutters (`StrictOneRun`); OutcomeOnly `runs = 2`, one terminal transition (`TerminalAbsorbing`, guarded `Observe`) | `TestTrace_DuplicateDispatch` |
| Lost completion | SendCallback → LoseCallback. Poll: PollStatus still observes `be` (recovered). Push: only Timeout ends it (`NEG_PushNoDeadline` without) | `TestTrace_LostCompletion` |
| Registry-read failure | Observe(succeeded) → RegDown → (Verify disabled: stays `verifying`) → RegRecover → Verify | `TestTrace_RegistryDownDuringVerify` |
| Multi-arch: one arch pushed / plain manifest / missing child / nothing pushed | ArchPush(amd64) → FaultyMerge → PollStatus → Verify → `failed`, never published (`PublishedIsMultiArch`; `NEG_NoVerifyGate` without the gate). A missing child = a platform absent from `reg`; a plain manifest or nothing pushed = an incomplete or absent `reg` | `TestTrace_OneArchSuccessRejected` |
| Multi-arch: attestations | not a lifecycle trace: `reg` is the set of **real** platforms (attestations excluded by construction); pinned by `VerifyMultiArch` table tests (S1) | — |
| Multi-arch: capability | input-side: `Arches` is the fixed `RequiredPlatforms`; `provider.New`'s capability check (S3b) | — |
| Cancel races completion | Commit → ArchPush ×2 → Merge → Cancel → PollStatus / Deliver(succeeded): `Observe` not enabled, nothing published; the unguarded counterpart is `NEG_Unguarded`'s trace | `TestTrace_CancelThenLateSuccess` |
| API restart mid-build | After Commit: Crash → Recover, the row (core state) survives and the build terminates. Before Commit: Crash abandons the dispatch; the orphan run ends (`BackendRunsEnd`) and is never published | `TestTrace_RestartMidBuild`, `TestTrace_CrashBetweenDispatchAndCommit` |
| Error taxonomy | Dispatch errors: `Abandon` (`stop = FALSE`); `ErrRegistryUnavailable` vs `ErrImageNotFound`: `regUp = FALSE` (Verify waits) vs `reg` absent (Verify fails) | `TestTrace_DispatchErrorAbandons` |
| Push auth (wrong token; replay after terminal) | A rejected callback never reaches `apply` (no step). A replay is re-delivery (`msgs` is not consumed) of a terminal build: guarded `Observe` not enabled; `NEG_UnguardedPublish` is the unguarded replay | `TestTrace_ReplayAfterTerminal` |
| Config | startup only (`provider.New`, no lifecycle state) | — |
| Isolation | startup only (`Deps.Getenv`) | — |

### Modeling choices (documented abstractions)

- **One content key** for all builds: the worst case for the immutable tag
  (adopt, duplicate content, a faulty earlier build blocking a later merge).
- **The tag's index is a platform set.** Present children only; a missing
  child manifest is a missing platform; attestation entries are not
  platforms. Digests are not modelled (the registry's digest is
  authoritative; the cross-check is S4's unit test).
- **OutcomeOnly's second run** increments `runs` but shares the build's one
  backend lifecycle and callback (`sent`): content addressing makes its push
  identical, and the guarded transition makes its outcome irrelevant once the
  first one landed. A second, *differently-ending* callback is not explored.
- **The backend's own timeout and infra faults** are `BackendFail` (a
  `failed` observation, class `timeout`/`infra` in code).
- **Time** is not modelled: deadlines are `Timeout`'s enabledness plus strong
  fairness ("a deadline eventually passes").

## BoardSweepConcurrency.tla — the board sweep against one shared connection pool

`SprintBoard.tla` treats a sweep as one atomic `Tick`, so it cannot see the
#2535 outage: the board reconciler deadlocked its own pgxpool and every board
API route sharing that pool hung (fixed by #2537, release 0.44.78). This model
is the resource view of one sweep (coverage audit 2026-12-28, gap 1, §7.2 M1).

**Processes.** `0` is the sweep goroutine: `rc1Reclaims` Begin()s its sweep
transaction, makes its presence consults inside it, commits, then runs the
post-commit nudge pass (#2129) and waits for it (`wg.Wait()`). `1..Fanout` are
the nudge-delivery goroutines: each `stampLadderNudgeTx` Begin()s, consults
presence (`nudgeOrdinalAnchorTx` → `ladderV3Active` → `ChannelState`), and
commits. `api` is one board API request that acquires a connection from the
same pool and releases it.

**State.** `pool` (idle connections), `pc[p]`, `held[p] ⊆ {"tx","q"}` (the
transaction's connection, and a second connection for a consult made on the
pool), `api ∈ {idle, want, has, served}`. The per-goroutine acquire deadline is
abstracted by the **deadline premise** `Stalled`: a timeout fires only when
the pool is empty and every holder is itself blocked on the pool. The 15s
deadline outlasts every healthy hold, so a progressing holder always
releases first.

| Constant | Defense (TRUE in `MC_BoardSweepConcurrency.cfg`) | Go code site |
|---|---|---|
| `NudgeThreaded` | the delivery's consult rides its own tx (`txQ{tx}`) | `pkg/board/reconciler.go:3482` (`nudgeOrdinalAnchorTx` → `ladderV3ActiveQ(ctx, txQ{tx}, …)`), reached from `stampLadderNudgeTx`'s Begin at `reconciler.go:3534` / `:3541`; `pkg/board/ladder_v3.go:135` (`ladderV3ActiveQ`) → `pkg/board/presence.go:438` (`ChannelStateQ`) |
| `BeltThreaded` | the sweep tx's busy-belt veto rides the sweep tx | `pkg/board/reconciler.go:1115` (`decideVictimV2(ctx, txQ{tx}, …)`) → `reconciler.go:1693` (`busyBeltRowVeto(ctx, q, v)`) → `pkg/board/ladder_v3.go:343` → `pkg/board/presence.go:486` (`RowForAssigneeQ`); the sweep tx is `reconciler.go:809`; the sibling in-tx consults are `reconciler.go:964` and `:1050` |
| `AcquireTimeout` | `NudgeAcquireTimeout` bounds the stamp path's acquires (delivery goroutines only) | `pkg/board/reconciler.go:3532` (`context.WithTimeout(ctx, s.cfg.nudgeAcquireTimeoutOrDefault())`); `pkg/board/board.go:371` (the field), `board.go:491-496` (default 15s). `rc1Reclaims` runs under the reconciler's root context (`reconciler.go:3234`), with no acquire deadline |
| `Fanout` | — (environment) the delivery concurrency | `pkg/board/reconciler.go:57` (`boardNudgeDeliveryConcurrency = 8`), the semaphore at `reconciler.go:3406`, `wg.Wait()` at `:3457`; `pkg/board/board.go:358` (`NudgeDeliveryConcurrency`) |
| `MaxConns` | — (environment) the pool size | `api/internal/app/app.go:1800` (`boardCfg.MaxConns = 16`; before #2537 it was pgxpool's default `max(4, NumCPU)`) |

| Check | Kind | The production property it pins | Go code site |
|---|---|---|---|
| `PoolConservation` | invariant | every connection is idle in the pool or held by exactly one owner | pgxpool's accounting; `defer tx.Rollback` on every path (`reconciler.go:813`, `:3540`) |
| `NoHoldAndWait` | invariant | no goroutine waits on the pool while holding a tx from it: the #2535 class | the static check `pkg/lint/txacquire` (`make txacquire-lint`, CI `ci.yml:157`) |
| `SweepTerminates` | liveness | the sweep's `wg.Wait()` returns | `pkg/board/reconciler.go:3457` |
| `EverySweepCompletes` | liveness | the sweep returns **and** every delivery stamped its row (none lapsed on a timed-out acquire) | `stampLadderNudgeTx`, `reconciler.go:3531-3566` |
| `ApiRouteServed` | liveness | a board API route that asks for a connection eventually gets one | the board pool shared by the handlers (`app.go:1800`) |

`MC_BoardSweepConcurrency.cfg` checks the post-#2537 design at the incident's
ratio (`Fanout = 8`, `MaxConns = 4`) with deadlock checking on:
149,008 distinct states, no deadlock, every check green. With the consults
threaded `Timeout` never fires (coverage 0), because no holder ever waits on
the pool.

Counterexample regressions (`negatives.tsv`; the NEG configs turn deadlock
checking off so that the wedge shows up as the pinned liveness violation, since
the lane matches violations by property name):

| Config | Pinned property | Defense removed | What TLC finds |
|---|---|---|---|
| `NEG_NestedAcquire` | `EverySweepCompletes` | `NudgeThreaded = FALSE` (pre-#2537 `ChannelState` on the pool inside the stamp tx), `Fanout = 8`, `MaxConns = 4` | sweep commits → 4 deliveries Begin and Consult into `wantQ` (each holds its tx; the pool is empty, `Stalled`) → **Timeout ×4** (three lapse in `begin`, one lapses holding its tx) → the survivors acquire their second connection and stamp → SweepReturns with 4 rows lapsed. `SweepTerminates` and `ApiRouteServed` hold; the deadlock became lost work |
| `NEG_NoAcquireTimeout` | `ApiRouteServed` | `NEG_NestedAcquire` plus `AcquireTimeout = FALSE`, which is the literal pre-#2537 code (it had neither defense) | ApiRequest → sweep commits → 4 deliveries Begin and Consult into `wantQ` → stutter: the pool is empty forever, the API request is never served (#2535's API-wide hang) |
| `NEG_BusyBeltInSweepTx` | `SweepTerminates` | `BeltThreaded = FALSE` (`busyBeltRowVeto` → `RowForAssignee` on the pool inside `rc1Reclaims`' tx), `MaxConns = 1`, `Fanout = 0` | ApiRequest → Begin(sweep) → Consult(sweep) into `wantQ` → stutter: the sweep holds the only connection and waits on it |

**Why `NEG_NoAcquireTimeout` removes two defenses.** The acquire timeout is
a backstop. With the consults threaded it is not load-bearing for any
property. `MC_BoardSweepConcurrency_NoTimeout.cfg` (`AcquireTimeout = FALSE`, everything else as the MC) passes every check, and the lane enforces that. It matters only when a nested acquire has come
back, which is the case it was added for ("pool exhaustion from ANY cause",
`board.go:359-371`). So it is checked against that regression.
`NEG_NestedAcquire` (timeout armed) keeps `ApiRouteServed` and
`SweepTerminates` green, because the backstop drains the pool, but it loses
deliveries. `NEG_NoAcquireTimeout` (no timeout) hangs the API route: that is
the #2535 outage.

**Modeling choices.** There is one sweep (the lane's finite space; a second
sweep restarts from the same shape). A finished run stutters explicitly (`Finished`),
so MC deadlock checking flags only a wedged pool. The
per-goroutine deadline is the `Stalled` premise above, not a clock. The
semaphore (`NudgeDeliveryConcurrency`) is folded into `Fanout`, the effective
concurrency. The quiet-wake lane (`dispatchQuietWakes` / `stampQuietWakeTx`,
the same shape) is the same model with another `Fanout`. The API is **one request** that arrives at any
point, not a loop, so every step advances a finite program counter, the graph
is acyclic apart from the terminal stutter (`Finished`), and weak fairness is
exact. A looping route under weak fairness admits a spurious lasso: the
route recycles the one free connection forever while a blocked delivery's
acquire flickers enabled. The first lane run found exactly that lasso for
`NEG_NestedAcquire`. pgxpool's FIFO acquire queue (puddle's
`x/sync/semaphore.Weighted`) excludes it, but strong fairness on every
acquire, the direct encoding, made TLC's liveness tableau run out of a 4g heap. `StateConstraint`
is `pool ≤ MaxConns`, a lane formality that prunes nothing: the space is
finite by construction.
## TriggerFiring.tla — cron trigger firing and the workflow-run status machine

Coverage audit `test-audit/01-matrix.md` §7.2 M5 (story S11, gap 10). Before
this model, cron firing across replicas, the run status machine and the
auto-disable breaker were unmodeled, and their defect shapes (audit findings
L1, L3, L4) had no counterexample.

**Code.** `pkg/workflows/store.go`: `ClaimDueCronTriggers` (the `FOR UPDATE
SKIP LOCKED` claim, the `next_fire_at` advance and the L3 unfired-tick account,
in one tx), `CreateWorkflowRunWithFire` (fire row and run row in one tx, behind
the single-in-flight partial unique index), `ClaimQueuedRuns`,
`UpdateWorkflowRunStatus`. `api/internal/workflows/engine.go`:
`Scheduler.tick` / `fireTrigger` / `fireWorkflowTarget` (the fire, after the
claim commits), `Reconciler.executeRun` (the #1834 disabled-trigger gate, the
node loop, the terminal writes) and `failRun` → `accountTriggerFailure` (the
breaker). `api/internal/handlers/workflows.go` `CancelRun` (read, terminal
check, write).

**Abstraction.** Every API replica runs a Scheduler and a Reconciler with no
leader election. Time is a slot counter: slot `s` is due once `now >= s`. A
claim is two steps, `ClaimBegin` (the locking `SELECT`) and `ClaimCommit` (the
advance), and the fire (`Fire`) is a third step after the commit. A replica
`Crash` rolls back an open claim tx, loses a committed but unfired claim (L3)
and orphans the runs its Reconciler was executing (L4). The pod restarts at
once. The executor's in-memory view of a run (`ex`) is separate from the
row's status (`st`), so a cancel can land while the last node runs. A run has
one node; the cancel API is `CancelRead` then `CancelWrite`.

| Check | Kind | The production property it pins |
|---|---|---|
| `AtMostOncePerSlot` | invariant | two replicas never both mint a run for one cron tick (`TestIntegration_CronClaim_TwoReplicasAtMostOncePerSlot`, ships with #2654) |
| `NoFireWhenDisabled` | invariant | no run starts its nodes while its trigger is disabled. A fire can still mint a queued run after a disable, because the claim committed first; the #1834 gate cancels it before it executes |
| `BreakerOpenBlocksFire` | invariant | at `auto_disable_after` consecutive failures the trigger is disabled, so the claim's `enabled` filter stops further ticks |
| `RunCreateAtomic` | invariant | no run row without its fire row (`CreateWorkflowRunWithFire`) |
| `CronTickAccounted` | invariant | every claimed tick older than the latest claim has a `trigger_fires` row, fired or skipped (L3, #2591, `TestCronTick_ClaimedButNeverFired_IsAccounted`) |
| `TerminalAbsorbing` | action property | a `succeeded`/`failed`/`canceled` run never changes status (L1; `TestRunStatus_CancelNotOverwrittenBySuccess` / `_StaleCancelAfterSuccess` ship with #2587, `TestIntegration_RunCanceledDuringLastNode_StaysCanceled` with #2655) |
| `RunEventuallyTerminal` | liveness | every run reaches a terminal status, including one orphaned by a crash: the stale-run sweep (L4; `TestIntegration_OrphanedRunningRunIsRecovered` ships with #2590) |
| `DueEventuallyFires` | liveness | a due tick of an enabled trigger is eventually claimed, or the trigger is disabled first |

`MC_TriggerFiring.cfg`: 2 replicas, 2 cron slots, 1 crash, breaker threshold
2, every defense on. 7,592 distinct states (0 pruned). The `StateConstraint`
(`nRuns <= MaxRuns`) is a tripwire, not a pruner: the actions already bound
every counter. `CHECK_DEADLOCK FALSE`, because the bounded run ends quiescent.

Counterexample regressions (`negatives.tsv`; each switches ONE defense off):

| Config | Must violate | Defense removed | TLC's shortest trace |
|---|---|---|---|
| `NEG_NoRowLock` | `AtMostOncePerSlot` | `RowLock = FALSE`: the claim `SELECT` without `FOR UPDATE SKIP LOCKED` | both replicas `ClaimBegin` slot 1 → A commits and fires run 1 → B commits → run 1 is canceled → B fires a second run for slot 1 |
| `NEG_RunUnguarded` | `TerminalAbsorbing` | `RunGuard = FALSE`: the pre-#2587 `UPDATE workflow_runs … WHERE id = $1` (L1) | run 1 claimed → its replica crashes → `CancelRead` → the sweep fails the run → `CancelWrite` overwrites `failed` with `canceled` (the cancel API's check-then-write; the late-success-over-cancel shape is the same write) |
| `NEG_DisableRace` | `NoFireWhenDisabled` | `DisableGate = FALSE`: no #1834 gate in `executeRun` | claim commits → owner disables → the fire mints a queued run → it is claimed and executes |
| `NEG_FireAfterCommit` | `CronTickAccounted` | `AccountUnfired = FALSE`: pre-#2591 (L3) | B claims slot 1 and has not fired → slot 2 is claimed with slot 1 still unrecorded. A crash in that window loses the tick for good |
| `NEG_NoSweep` | `RunEventuallyTerminal` (liveness) | `SweepOn = FALSE`: no stale-run sweep, pre-#2590 (L4) | a replica claims run 1 → it crashes mid-execution → the row stays `running` forever and the run never reaches a terminal status |

**Where the code is.** The model is the fixed protocol. `RunGuard` is #2587
and the sweep is #2590, both open at the time of writing; `AccountUnfired` is
#2591 (merged). Until #2587 lands, `UpdateWorkflowRunStatus` still has the
shape `NEG_RunUnguarded` reproduces.

**Not modeled; noted while modeling.**
- `accountTriggerFailure` is two statements (`IncrementTriggerFailures`, then
  `DisableTrigger`); the model trips the breaker in one step. A claim that
  commits between them mints one more run at the threshold. The #1834 gate
  cancels it only if the disable has committed by the time the run is
  claimed. At most one extra run per race; for triage, not reproduced against
  the code.
- With `AccountUnfired`, a replica that stalls longer than one interval
  between its claim commit and its fire gets a `skipped tick_not_fired` row
  from the next claim and then writes its own fire row, so the tick has
  two rows. `CronTickAccounted` allows this (it asks for at least one row);
  this is #2591's documented advisory.
- There is no half-open breaker state in the code (an auto-disabled trigger
  stays disabled until the owner re-enables it), so §7.2's
  `BreakerEventuallyHalfOpens` is not a property here. The owner's re-enable
  is not modeled.
- Routine (non-workflow) cron targets, webhook fires and the pending-routine
  drain are not modeled.
## KeyRotation.tla — KEK rotation, keyrewrap CAS and retained wraps

Coverage audit `test-audit/01-matrix.md` §7.2 M4 (story S9, gap 8). Before
this model the KEK rotation protocol was unmodeled, and the keyrewrap CAS race
pins ran in no lane.

**Code.** `cmd/rotate-kek` (`store.go` `UpdateRotationRow`) with
`pkg/secrets/rotation.go` `RotateTable` (the operator's rotator);
`api/internal/services/keyrewrap/service.go` `processRow` (the
login-independent re-wrap reconciler, one per API replica);
`pkg/secrets/{root_key,key_service}.go` (the multi-key provider); the runbook
`helm/KEK-ROTATION.md`.

**Abstraction.** A wrapped row is `[val, kek, n]`: the plaintext generation,
the wrapping KEK and a nonce. AES-GCM's random nonce makes every write's
ciphertext distinct, so "the row still byte-equals the listed ciphertext" (both
CASes) is "row = the listed record". KEK `k0` is a legacy KEK no provider
mounts (the 2026-08-28 June-era row): the provider cannot unwrap it, and
keyrewrap heals it from the warm-cache DEK. `k1` is rotated away from. `k2` is
unborn until runbook step 3 (`OpenWindow`; the chart redeploy restarts the API
pods, so a pre-window keyrewrap pass dies with them). `DestroyOld` is steps
6/7, guarded by step 5's check (no row still under `k1`). The live API writes
under the active KEK at any time, since the rotation is zero-downtime.

| Check | Kind | The production property it pins |
|---|---|---|
| `EveryDEKDecryptable` | invariant | every stored wrap is under a mounted KEK, or under the legacy KEK keyrewrap recovers; a destroyed KEK unwraps nothing |
| `CASNoLostUpdate` | invariant | two keyrewrap instances that listed the same wrap: at most one commits (`TestCompareAndSwapWrappedDEK_ConcurrentRaceExactlyOneWins`); with unique nonces this also covers a stale expected value (`…_StaleExpectedLoses`) |
| `NoLostUpdate` | invariant | no re-wrap replaces the plaintext the API last wrote (audit L2, `TestIntegration_Rotate_ConcurrentCredentialUpdateNotLost`, #2583) |
| `NoDestroyWhileReferenced` | invariant | a destroyed KEK wraps no row |
| `RotationCompletes` | liveness | every row ends up under `k2`: the legacy row is healed first, then rotated; a lost CAS is re-listed by a plain re-run |
| `RetainedWrapsExpire` | liveness | every W10 retained wrap is cleaned up (`DeleteExpiredRetainedWraps`) |

`MC_KeyRotation.cfg`: 2 rows (one under `k0`, one under `k1`), 2 concurrent
keyrewrap instances, 1 API write per row, `RetainTTL = 2`, every defense on.
2,318 distinct states (0 pruned). The `StateConstraint` (`nextNonce <= 30`) is a
tripwire, not a pruner: the actions already bound the nonce.

Counterexample regressions (`negatives.tsv`; each switches ONE defense off):

| Config | Must violate | Defense removed |
|---|---|---|
| `NEG_DestroyBeforeRewrap` | `EveryDEKDecryptable` | `DestroyGuard = FALSE`: `k1` destroyed without step 5, while a row is still under it |
| `NEG_BlindWriteRewrap` | `CASNoLostUpdate` | `CASRewrap = FALSE`: keyrewrap writes the heal blind; two replicas that listed the same legacy wrap both commit |
| `NEG_BlindRotateWrite` | `NoLostUpdate` | `CASRotate = FALSE`: the pre-#2583 `UPDATE … WHERE id = $3`. `RotList`, then an API credential update, then `RotRewrap` writes the stale plaintext back (finding L2) |

**Not modeled; noted while modeling.** rotate-kek re-wraps the main
ciphertext columns only. `user_keys.wrapped_dek_previous` (the W10 retained
wrap, migration 000030) is not re-wrapped, and runbook step 5 checks only
`key_version`. A keyrewrap heal in the 30 days before step 7 leaves a retained
wrap under the destroyed KEK, so that heal can no longer be reverted. The
main DEK is unaffected, so `EveryDEKDecryptable` does not cover this. A
`RetainedWrapRecoverable` invariant would fail on today's protocol. This is
for triage; it has not been reproduced against the code.

## WorkspaceLifecycle.tla — the controller's workspace phase machine

Coverage audit S8 / gap 7 (`test-audit/01-matrix.md` §7.2 M3). One Workspace
CR, its one deterministically-named pod, its PVC and the spec-side requests
the API writes (`spec.suspend`, `spec.restartGeneration`, the
`deletionTimestamp`), reconciled by `controller/internal/workspace`. One
reconcile is one atomic step: a handler reads, decides, writes status once; a
failed write is a stutter (the handler returns err, the next reconcile
re-reads). The model checks the handlers' **decisions**; the
consume/clear window of `clearSuspendRequest` (finding L5) is PR #2588's.

| Model action | Code |
|---|---|
| `RTerminate` | `handleDeletion` → `handleTerminating` (`phase_terminating.go`); the TTL path's `Terminating` |
| `RSuspendPreActive` | `suspendFromPreActive` (`phase_suspend.go`), called from `handlePending` / `handleCreating` |
| `RPending` | `handlePending` (`phase_pending.go`) — PVC create+bind is one step |
| `RCreating` | `handleCreating` (`phase_creating.go`), branches in the code's order: create (with the bump bookkeeping, `recordPodCreateRefused` / `clearPodCreateFailed`), terminating-wait, #935 Gap 3 bump rebuild, Ready promotion, F49 / FN3a / FN3b delete+recover, FN3d crashloop delete+recover, fall-through requeue |
| `RActive` | `handleActive` (`phase_active.go`): suspend request, restart generation, not-Running / CrashLoopBackOff → `enterRecovery` (no pod delete), terminating → Creating, steady state (`maybeResetConsecutiveFailures`) |
| `RSuspending` / `RSuspended` / `RResuming` | `handleSuspending` / `handleSuspended` / `handleResuming` |
| `Recover` / `ClearRecovery` | `enterRecovery` / `clearRecoveryState` (`recovery_policy.go`) |
| `IdleSuspend` / `TTLExpire` | `handleActive`'s idle/timeout tail; `handleSuspended`'s TTL expiry (unfair: they need time) |
| `PodSettle` (WF) / `PodCrash` / `PodRecover` / `PodReap` (WF) | the kubelet; WF on `PodSettle` stands for the Pending timeouts that guarantee a verdict |
| `AdmissionFlip` (unfair) | a LimitRange / ResourceQuota / webhook that may refuse forever |
| `UserSuspend` / `UserResume` / `UserRestart` / `UserDelete` | the API (suspend only from Pending/Creating/Active, resume only from Suspended, never over an outstanding request) |

**Checked** (`MC_WorkspaceLifecycle.cfg`, 2,021 distinct states, TLC
complete, MaxGen = 1, ExhaustionAfter = 2): invariants `TypeOK`,
`ActiveImpliesRunningPod` (after the controller has observed the latest
event, Active ⇒ a Running pod built from the observed generation — the
`seen` ghost is the bounded grace), `SuspendPreservesPVC`, `RecoveryBounded`
(`failures < ExhaustionAfter ∨ RecoveryExhausted`), `RefusalSurfaced`
(a refused create ⇒ `PodCreateFailed`), `ResumeRestoresState`; action
properties `AtMostOnePod` (a new pod appears only where no object of the name
exists), `TerminatingAbsorbing`; liveness `CreateResolves` (Creating ↝ Active
∨ Suspended ∨ Gone ∨ a surfaced `PodCreateFailed` / `RecoveryExhausted` —
never a silent eternal Creating), `SuspendResolves`, `DeleteResolves`,
`ResumeResolves`.

**Abstractions.** Failure classes collapse into one counter saturated at
`ExhaustionAfter`: the code's counters are class-agnostic and every decision
tests only `failures >= ExhaustionAfter`, so the quotient is exact. Backoff
and the 5/10-minute timeouts only delay; time is abstracted. The #761 drain
before an Active recycle is bounded and elided. Org suspension, relay staging,
the harness-binding gate and the overlay-verify detectors (surfaced, not
recovered) are out of scope.

### Counterexample regressions (`negatives.tsv`)

Each `NEG_*.cfg` sets ONE defense constant to FALSE and checks only the
pinned property (plus `TypeOK`).

| Config | Pinned violation | Defense dropped |
|---|---|---|
| `NEG_NoRecoveryCap` | `RecoveryBounded` | `MarkExhaustion`: no `RecoveryExhausted` on the crossing (pre-#760 Infrastructure class) |
| `NEG_RefusedPodRetriesForever` | `CreateResolves` | `SurfaceRefusal`: a refusal is a plain error, retried (pre-#2568) |
| `NEG_SuspendDeletesPVC` | `SuspendPreservesPVC` | `SuspendKeepsPVC`: `handleSuspending` deletes the PVC |
| `NEG_StaleGenerationActive` | `ActiveImpliesRunningPod` | `RebuildOnBump`: a bump in Creating stamps `ObservedRestartGeneration` without deleting the pod (pre-#935 Gap 3) |
| `NEG_CreatingIgnoresCrashloop` | `CreateResolves` | `RecoverCrashloop`: no FN3d |

### What the model found

- **FN3d — a main-container crash loop was a silent eternal Creating.** With
  `RestartPolicy: Always` a crash-looping user-plane container keeps the pod
  `Running` but never Ready. `handleActive`'s CrashLoopBackOff branch calls
  `enterRecovery`, which moves the CR to Creating **without deleting the
  pod**; a first-boot crash lands in Creating directly. No `handleCreating`
  branch matched (FN3c is inits only, the platform detectors platform
  containers only, the Pending timeouts Pending pods only), so the fall-through
  2s requeue ran forever with `ConsecutiveFailures` below the exhaustion
  threshold: no condition, no event. TLC's `CreateResolves` lasso is
  `NEG_CreatingIgnoresCrashloop`; the fix is `handleCreating`'s FN3d branch
  (same 10-minute timeout and Process class as FN3c), pinned by
  `creating_main_crashloop_test.go`.
- **L7 (not fixed here) — a workspace suspended before its PVC exists cannot
  come back.** `handlePending` honours `spec.suspend` before creating the PVC;
  the resume path (`handleResuming` → `handleCreating`) never ensures one, so
  the pod is built with `claimName: ""`, which apiserver validation refuses on
  every attempt (code-read; not yet reproduced against an apiserver). It is
  surfaced (`PodCreateFailed`), so `CreateResolves` holds, but it never heals.
  TLC's shortest `NEG_RefusedPodRetriesForever` lasso takes this path.
## SessionIndexReconcile.tla — the session-index ↔ harness anti-entropy (#1340 / #1850 / #1882 / #1901)
The formal leg of `tsk-marble-rosemary-dines`. Workspace `091fa3f6` showed
**Sessions 74/75** against a harness holding 8. 55 rows were count-zero rows
keyed by pi-format 32-hex ids, which the 2.x by-ID probe answers with `400
InvalidRequestError`. 11 rows were history-bearing subagent rows the harness
deleted. The model pins the protocol that converges both classes without ever
reaping a live session, and one counterexample regression for each defense
the incident (or its history) removed. The root-cause analysis and the
evidence are in the worklog `worklogs/1573_2026-12-27_session-index-antientropy-root-cause.md`.
**Bounds.** Three ids (`a`, `b` harness-shaped; `f` foreign), a miss
threshold of 2, a probe budget of **1 per pass** (so rows contend for the
budget), and at most `MaxEnv = 4` environment events: creates, deletes,
writes, visibility flips, and the partial delete failure. The bound is what
makes the liveness properties checkable. Environment activity stops, and the
reconciler must then converge. `StateConstraint` (`env <= MaxEnv`) is
redundant with the action guards, so it prunes nothing. Result:
**357,732 distinct states** (lane bound 480,000), depth 24, complete (368,784 before S4 added the
tombstone hard-clean branch and `DeleteEffectsFault`; 369,044 before ID1's reap started
writing a tombstone, which closes the late re-mint of a reaped id and so shrinks the
space); with the vendored TLC 1.8.0 on one worker the run takes about 1 minute.

### Actions ↔ code
| Action | Code (HEAD `fec864f71`) |
| `HarnessCreate` | in-pod spawns with no row yet: agentd `create_session`, the `task` subagent (`cmd/workspace-agentd/workflow_execute.go:1207`, the board spawner `api/internal/app/board_spawner.go:503`) |
| `CreateNew` | `POST /sessions/new` → `EnsureSession`: harness `CreateSession` first (`api/internal/services/workspace/workspace_service.go:1884`), then `Register` (`:1901`). The row is never born before the harness session exists (H6 refuted) |
| `HarnessDelete` | in-harness deletes the platform never hears of: the parent cascade of subagents, TUI deletes |
| `StoreReset` | the harness store loses every session (the `kept_for_operator` rationale, `api/internal/services/sessionindex/service.go:370-380`) |
| `ToggleVis` | the #1452 list-invisibility gap (live and readable by ID, absent from `GET /api/session`), `api/internal/handlers/proxy_session_index.go:372-385` |
| `MessageEvent` | **Since ID1** a row birth for an id the harness held, landing possibly late: the registry adopter's by-id probe then `Registry.Create` (`api/internal/services/sessionindex/adopter.go`), or a creator's `Create` (`POST /sessions/new`, the board spawner, the routine engine, the pod `session-register`). The observation legs themselves are UPDATE-only (`database.go` "observation legs"); an unknown id is queued for the adopter. Before ID1: the event-driven row-creating upserts that can land after a delete: the `RecordMessage` drain (`sessionindex/service.go:469-507`, with a tombstone consult at `:519`), usagestream context-used (`api/internal/handlers/proxy_usagestream.go:415-422`), and the count walks' `Register` + `RebuildMessageCount` (`proxy_session_index.go:696-700`, `:1075-1076`). `WriterAdmits`: since S4 each upsert's INSERT is tombstone-gated in-statement and answers `ErrSessionTombstoned` |
| `ArbitraryMint` | **Since ID1 no live writer**: every former caller became an update-only `Observe` (or the board sweep's probe-gated `Adopt`), and `Create` refuses a birth without existence evidence (`types.ErrNoExistenceEvidence`). The action stays as the source of the legacy rows those writers left (the 55 hex rows), which `NEG_ProbeIndeterminateForever` needs. Before ID1: `Register` on ANY id, with no harness-existence check and no tombstone consult: `MarkSessionSeen` (`workspace_service.go:2170-2180`), `RenameSession` (`:2248-2258`), the board gap sweep (`pkg/board/session_index_sweep.go:127`), `proxy_busy_snapshot.go:403`, `proxy_usagestream.go:547`. `EnsureSessionRegistered` inserts the row (`api/internal/services/database/short_session_ids.go:88-115`). `WriterAdmits`: since S4 that INSERT is tombstone-gated in-statement; `/seen` and `/title` answer 404 for a tombstoned id and the board sweep skips it |
| `DeleteRequest` | `HardDeleteSession` harness leg (`api/internal/handlers/proxy_handlers.go:792-803`). The 2.x delete treats a tagged 404 as success (`pkg/agent/opencode/client_245.go:381-404`); a non-ses id → 400 → error → no effects (`ForeignDeleteOK = FALSE` today). Reached from the REST DELETE (`proxy_handlers.go:748`) and the pod route `/internal/v1/session-delete` (`api/internal/handlers/pod_session_archive.go:175-220`), which the agent's `delete_session` / `session_delete_bulk` call (`cmd/workspace-agentd/mcp_tools.go:813`, `:1133`) |
| `DeleteEffects` | `PropagateSessionDeleted` (`proxy_handlers.go`): the wsstate tombstone (Redis TTL 30 min `api/internal/services/wsstate/redis.go:37`), then, since S4, `TombstoneSession` — the durable tombstones and the tree's row removal in one statement, then the register-LRU eviction. Pre-S4 it was the `deleted_at` mark followed by the hard `DeleteSessionTree`, which removed the mark with the row |
| `DeleteEffectsPartial` | a tombstone committed but a row survives it. Since S4, `TombstoneSessionTree` (`api/internal/services/database/database.go`) writes the tombstones and removes the rows in one statement, so this is the writer that raced the commit; the row is hidden (`ListSessionIndex` and `CountTopLevelSessions` exclude tombstoned ids) and the pass hard-cleans it. Pre-S4 it was the tail whose DB writes failed while the caller was told done |
| `DeleteEffectsFault` | S4: the tail's tombstone statement fails. `PropagateSessionDeleted` returns the error, so `HardDeleteSession` fails and the REST / pod delete answers 502 (`TestProxy_DeleteSession_TombstoneFaultIsNotDone`); nothing is marked done. Enabled only under `Tombstone` (without a commit point the unfixed tail swallows its errors) |
| `OperatorPurge` | the S5 purge of an orphaned row: `POST /workspaces/:id/sessions/orphaned/purge` (`PurgeOrphanedSessions`, `api/internal/handlers/proxy_session_orphans.go`). Each row is re-probed by ID and purged only on the definitive not-found verdict (the action's `~Live(s)` guard), through `HardDeleteSession` (since S4: the durable tombstone and the tree's row removal in one statement) |
| `StartPass` | `ReconcileSessionIndex` (`proxy_session_index.go:292-300`). At HEAD `fec864f71` its only trigger was the sidebar list (`api/internal/server/router.go:1585`), cadence-claimed at 30 s (`:278`, `:296`); S2 adds the background tick and the creation gate's pass (`proxy_session_index_tick.go`), all running `runSessionIndexPass` under the workspace's pass lock. The list snapshot is `adapter.ListSessions` (`:328`), walked to cursor exhaustion on 2.x (`pkg/agent/opencode/adapter_v2.go:167-185`, so H5 is refuted) |
| `Process` | ID1: the definitive-gone reap is `Registry.Reap` (`sessionindex.Service.Reap` → `TombstoneSessionRow`), a state transition that writes the durable tombstone and removes the row in one statement — on the pass's reap and the read-path `reapSessionIfGone` alike (`ReapTombstones`). `PlanReconciliation` (`sessionindex/service.go:381-412`) with `DefaultReapGuard` (`:459-467`, grace `:427`), the threshold (`proxy_session_index.go:283`), the #1850 probe (`:386-414`, `probeSessionAliveByID` `:491-500`), the reap (`:415`), and `kept_for_operator` / `kept_spawn_window` (`:441-453`). `ProbeBudget` abstracts the pass's 15 s timeout (`:306`) and its serial probes. S4's first branch is the pass's hard-clean (`CleanTombstoned` → `CleanTombstonedSessionRows`, at the top of the pass body `reconcileSessionIndexLocked`, so every trigger runs it): a tombstoned row is removed with no list, threshold, probe or history guard, which `TombNeverLive` justifies |
| `EndPass` | the pass returns (`:478-479`) |
### Knobs ↔ code (TRUE = the fixed protocol)
| Knob | Today | The fix |
| `Probe` | TRUE since #1850 (`proxy_session_index.go:386`) | keep it |
| `ProbeDefinitive` | **TRUE since S1.** Before it, `SessionGetV2` on a non-ses id → 400 `InvalidRequestError` → `classifyV2Error` left it untyped → `reap_deferred_probe` forever (`proxy_session_index.go:400-413`). Now the sessionID-param 400 (`isForeignSessionIDRejection`, `client_245.go`) classifies as `ErrSessionNotFound`; transport failures and 5xx stay indeterminate | done |
| `Background` | **TRUE since S2.** Before it, the pass ran only from the sidebar (`router.go:1585`) and quota denials never ran it. Now `sessionIndexTicker` (`api/internal/handlers/proxy_session_index_tick.go`, launched by `ProxyHandler.Start`) offers every Active workspace a pass each 30 s under the same cross-replica `ClaimReconcileTurn`, and `EnforceMaxActiveSessionsOnCreate` runs one bounded (5 s) synchronous pass at the top-level cap before refusing (`gateReconcile`). Both are more `StartPass` triggers of the same pass, serialized by the pass lock (`AcquireReconcilePass`) | done |
| `Tombstone` | **TRUE since S4** (migration `000073_session_tombstones`). Before it, `deleted_at` died with the hard delete, the wsstate mark expired after 30 min, `Register` never consulted it, and the pass never saw death-marked rows. Now `TombstoneSessionTree` commits the tombstones and the row removal in one statement and `HardDeleteSession` fails if it does; `EnsureSessionRegistered` and every `execWithMintedPhrase` leg insert only `WHERE NOT EXISTS` a tombstone (`sessionTombstoneGate`, `short_session_ids.go`); the register LRU is evicted on delete; the quota count and the listing exclude tombstoned ids; the board gap sweep skips them; the pass hard-cleans them | done |
| `ForeignDeleteOK` | **TRUE since S1**: `SessionDeleteV2` treats the sessionID-param 400 as the idempotent miss, so `HardDeleteSession` runs its effects and the REST DELETE answers 204 | done |
| `SurfaceKept` | **TRUE since S5.** Before it, **FALSE**: a kept history row got only the `kept_for_operator` metric plus a Warn (`proxy_session_index.go:451-465`), with no list and no purge. Now the orphaned list `GET /workspaces/:id/sessions/orphaned`, the sidebar's "Orphaned (n)" group and the purge `POST /workspaces/:id/sessions/orphaned/purge` (re-probe, then the normal session delete). A surfaced row is out of the quota: `CountTopLevelSessions` adds `orphaned_at IS NULL` (`QuotaCounted`) | done (an operator list with a purge) |
| `ProbeKept` | TRUE since S5: a kept history row is surfaced only on the by-ID probe's definitive not-found verdict, counted per pass in `session_index.orphan_confirmations`; `orphaned_at` is stamped at N = 2 (`reconcileOrphans`, `proxy_session_orphans.go`). A live verdict, or the row listed again, resets the count. A surfaced row is never re-probed by the pass (F1) | keep it |
| `ReapTombstones` | **TRUE since ID1**: `Registry.Reap` tombstones the probe-confirmed death (`TombstoneSessionRow`). Before it the reap was `DeleteSessionTree`, a hard delete that left no death record | done |

### Properties
| Property | Kind | Statement |
| `NoLiveReap` | invariant | the reconciler never deletes the row of a live harness session (`reaped` is a history variable; harness ids are never reused) |
| `ReapedTombstoned` | invariant | (ID1) every row the reconciler reaped on its own probe-confirmed verdict carries a durable tombstone: a harness-side death is never a silently missing row. The obligation `AE_SessionRuntime`'s `ExternalAuthDelete = FALSE` rests on (the runtime plane reads tombstone = Gone, absent = Indeterminate) |
| `TombNeverLive` | invariant | a tombstoned id is never a live session: the tombstone lands only after the harness side is gone, and ids are never reused. It is what lets S4's pass hard-clean a tombstoned row without a probe |
| `EventuallyConverges` | liveness | `<>[]` no ghost: every row is backed by a live session, or is a history-bearing, un-tombstoned row (the operator's call) |
| `NoLiveOrphaned` | invariant | a live session is never surfaced as orphaned, so it is never dropped from the quota or offered to the purge (S5 criterion 3) |
| `QuotaCountsOnlyReal` | liveness | `<>[]` every row `CountTopLevelSessions` counts (`QuotaCounted`: `deleted_at IS NULL AND orphaned_at IS NULL`) is live |
| `DeleteTombstones` | liveness | `<>[]` no session whose delete was reported **done** is counted |

### Counterexample regressions (`negatives.tsv`)

| Config | Fails with | Defense removed | The trace |
|---|---|---|---|
| `NEG_ListOnlyReap` | `NoLiveReap` | `Probe = FALSE` (pre-#1850) | `CreateNew(a)` → grace lapses → `ToggleVis(a)` → pass 1 misses → pass 2 reaps the LIVE row |
| `NEG_ProbeIndeterminateForever` | `EventuallyConverges` | `ProbeDefinitive = FALSE` (H1, as observed live) | `ArbitraryMint(f)` → grace lapses → every later pass: miss at threshold → probe → indeterminate → deferred, a lasso forever (the 55 hex rows) |
| `NEG_SidebarOnlyTrigger` | `EventuallyConverges` | `Background = FALSE` (H4) | a ghost row with no sidebar view open: `StartPass` is never enabled; WF is vacuous |
| `NEG_OrphanWithoutProbe` | `NoLiveOrphaned` | `ProbeKept = FALSE` (S5 without its probe gate) | `HarnessCreate(a)` → `ToggleVis(a)` (live, list-invisible) → `MessageEvent(a)` (history) → pass 1 misses → pass 2 surfaces the row on the list miss alone: a LIVE session listed as orphaned and dropped from the quota |
| `NEG_DeleteWithoutTombstone` | `DeleteTombstones` | `Tombstone = FALSE` | `CreateNew(a)` → `DeleteRequest(a)` → `DeleteEffects(a)` (done) → a late `MessageEvent(a)` re-mints the row WITH history → the guard keeps it, counted forever (the Dec-26 subagent class) |
| `NEG_ReapWithoutTombstone` | `ReapedTombstoned` | `ReapTombstones = FALSE` (pre-ID1 `DeleteSessionTree`) | `ArbitraryMint(a)` (a legacy row the harness never held) → pass 1 misses → grace lapses → pass 2: threshold → the probe answers gone → the row is reaped with no tombstone (rc 12) |

### Modeling finding F1: decided rows must not consume the probe budget
The first fixed model re-probed surfaced kept rows on every pass. TLC (367,424
distinct states) found a lasso that violates `EventuallyConverges` and
`QuotaCountsOnlyReal`. A surfaced history row is processed first and spends
the pass's one probe; the count-zero ghost behind it is never probed, pass after
pass. Production has the same shape: rows are processed in a deterministic
order (`ListSessionIndex` `ORDER BY last_message_at DESC NULLS LAST, created_at
DESC`, `database.go:1217`), and a 15 s pass deadline spent on rows that are
already decided (or permanently indeterminate) starves the tail. The fix in the
model is that a decided row (surfaced and kept) is never re-probed (`Process`,
the "decided" arm). The production fix must also rotate the probe order so
deferred rows go first.

**The production scheduler (session anti-entropy S3,
`api/internal/handlers/proxy_session_index_probe.go`).** The pass probes at
most 64 reap candidates (`ProbeBudget`), 8 in flight at a time, inside a 10 s
probe phase. Candidates go in rotation order: the row whose last probe, or
whose entry into the candidate set if never probed, is oldest goes first. The
rotation state persists across passes (`wsstate.ReconcileProbeProgress`).
`kept_for_operator` rows never reach the probe (the "decided" arm), and a row
the probe answers live or gone leaves the candidate set. This changes no
protocol step the model abstracts. `Process` already picks the next row in
`todo` nondeterministically, so a fixed rotation order is one of the
schedules TLC explores. The per-pass cap is `ProbeBudget`, and a row not
reached takes the `budget = 0` arm: no probe, miss pinned at `Threshold`.
The probes of one pass run in parallel, but the pass goroutine applies their
verdicts one at a time, which is the same sequence of `Process` steps. The
model therefore did not change for S3: `MC_SessionIndexReconcile` explored
the same 368,784 states and the four NEGs failed as before (ID1's
tombstoning reap later brought it to 357,732 states and added
`NEG_ReapWithoutTombstone`, the fifth NEG). The per-row pass streak and
the `reap_deferred_overdue` alert after K = 10 undecided passes are
observability. They change no verdict and are not modeled.
## RequeueFairness.tla — the fail-verdict requeue's ordering, both directions

`RequeueFairness.tla` (tsk-torrid-pulley-types) abstracts everything but the
requeue loop: one project, `Slots` seats, stories cycling backlog → working →
review → (done | backlog | failed). A fail verdict re-queues its story to the
tail of a FIFO (`rq`, by `requeued_at`); `Claim` takes the queue head when
re-queued rows are candidates, else the lowest-id never-started row
(`candidateSQL`'s ORDER BY). The reviewer is adversarial: fairness is on
*some* verdict being given, never on approval, so a story may fail forever.
With no clock and no token counter the requeue loop is a real cycle in the
state graph, which `SprintBoard.tla`'s token bound cannot express.

| Check | Kind | What it pins |
|---|---|---|
| `TypeOK`, `QueueWellFormed` | invariants | the queue holds exactly the re-queued backlog rows, each once |
| `SeatsWithinSlots` | invariant | no overshoot: the requeue mints nothing and every claim passes the gate |
| `RoundsBounded` | invariant | the review-round cap bounds every story's rounds |
| `RequeuePriority` | action property | a never-started row is picked only when no re-queued row waits; a re-queued row only as the queue head |
| `RequeuedEventuallyRepicked` | liveness | direction 1: a re-queued story is eventually picked again |
| `NeverStartedEventuallyPicked` | liveness | direction 2: a never-started story is eventually picked despite requeues sorting ahead of it — true **only** because of the cap |

`MC_RequeueFairness` (3 stories, 1 seat, cap 2): 448 distinct, TLC-complete,
nothing pruned. Born-red, lane-enforced: `NEG_RequeueUncapped`
(`Capped = FALSE`): story 1 loops claim → review → fail → requeue at the head
of the queue forever while never-started story 2 waits. `NEG_RequeueNeverRepicked`
is the SprintBoard twin of direction 1.

## HarnessOffer.tla — offer only what the controller can build
The formal leg of tsk-crimson-tanker-endures (owner directive 2026-12-28:
"pi harnesses supported by default"). The failure it retires is "offered
but unbuildable". pi was in `harness.enabled` while the controller ran the
single-container topology, so the API offered pi and accepted the bind.
The controller then refused the pod build: `validateWorkspaceHarness`
requires the agentd sidecar topology for pi. The workspace stayed bound
for life to a harness the deployment could not build.
The fixed protocol (#2660): the controller publishes its build verdicts
(the `llmsafespaces-controller-harnesses` ConfigMap, from the same
`harnessBuildError` its pod build uses) and the API reads them. The offer is enabled ∩ deliverable. A
bind to an undeliverable harness (create, `PUT /harness`, first session) is
refused at the API with the typed 422 `workspace_harness_unbuildable`. The unset
default is `{opencode, pi}`.
The constant `ApiChecksDeliverability` selects the code. `TRUE` is the fix
(`MC_HarnessOffer.cfg`). `FALSE` is the pre-fix API: offer = enabled, and a
bind is admitted on enablement alone. `NEG_HarnessOfferNoDeliverability.cfg`
runs `FALSE` and must keep failing `NoOfferedButUnbuildable` (lane-enforced,
`negatives.tsv`).
| Property | The production discipline it pins |
| `NoOfferedButUnbuildable` | No workspace is accepted and then refused by the controller. **The invariant the incident broke.** |
| `OfferDeliverable` | The offer (`EnabledHarnesses`, the catalog's `enabled`) never contains an undeliverable harness. |
| `WithheldIsUndeliverable` | An enabled harness missing from the offer is exactly an undeliverable one. The catalog lists it with its reason, so the omission is never silent. |
| `DefaultOffersDeliverablePi` | With the setting untouched, pi is offered wherever the deployment can deliver it. No operator action is needed. |
| `OpencodeLocked` | opencode stays enabled through every operator write. |
| `AcceptedRuns` (liveness, WF on Build) | Every accepted workspace is built and runs. |
**State space:** two workspaces. The topology (sidecar on/off, pi overlay
image present) is chosen at Init and fixed for the run, because the API and
the controller share one verdict set (the API's fail-open on an absent
ConfigMap is not modelled; the pi e2e lane's P0 requires the ConfigMap). The operator toggles pi freely.
Clients may ask for any harness, offered or not, because the API is not
the picker. **241 distinct / 320 max_distinct / 100 max_prunes.** The
constraint prunes nothing.
**The counterexample regression** (lane-enforced, `negatives.tsv`):
| Config | Violated property | Removed defense | Trace |
| `NEG_HarnessOfferNoDeliverability` | `NoOfferedButUnbuildable` | `ApiChecksDeliverability = FALSE`: the pre-fix API (offer = enabled, bind on enablement only) | Init (single-container, pi enabled by default) → **Request(w, pi)**, accepted → **Build(w)**, refused by the controller |
**Born-red mutations.** Each was a scratch copy and none is committed:
| Mutation | Deleted discipline | Violated property |
| **M0** (the NEG cfg) | the API's deliverability check, in both the offer and the bind | `NoOfferedButUnbuildable`: pi enabled on a single-container controller is accepted, then refused at build |
| **M1** | the new default (`Default == {"opencode"}`) | `DefaultOffersDeliverablePi`, violated in the initial state on a sidecar + pi-image deployment |
| **M2** | the offer filter only (`Offer == enabled`) | `OfferDeliverable`, violated in the initial state on a single-container deployment |

## AntiEntropy.tla — the generic reconcile model every state plane instantiates

The formal leg of `tsk-glassy-snorkel-rockets` (the consolidation design:
`worklogs/NNNN_2026-12-28_session-antientropy-consolidation.md`). The 20
platform mirrors collapse into four state planes. Each one runs the same
reconcile protocol, which is `SessionIndexReconcile.tla`'s protocol with the
session-index specifics lifted into plane-shape constants (`Adopt`,
`TwoLevel`, `GoneNeedsTomb`, `ExternalAuthDelete`, `LateWriters`,
`HistWriters`, `ArbitraryWriters`, `TombCommit`). Its defenses are kept as knobs: the six
PR #2610 knobs, plus `SkipDecided` (F1), `ReapTombstones` (ID1, #2714),
`ScanTombstoned`, `ApplyRemoves`, `HintFromAuthority`, `HonorRestart` and
`Rotate` (F2). `ReapTombstones` is TRUE only on the identity instance (its
removal is the registry's tombstoning `Reap`); the other planes' removals
write no registry tombstone, so their configs set it FALSE. `ProbeKept`
(session anti-entropy S5, #2709) surfaces a Keep-class entry only on the
probe's definitive gone verdict, and a surfaced entry leaves the quota
count (`QuotaCounted`; `NoLiveOrphaned`). TRUE is the pre-S5 behavior of
every plane, so every config sets it TRUE; only `NEG_OrphanWithoutProbe`
flips it.

| Instance | Plane | Shape |
|---|---|---|
| `SessionIndexReconcile.tla` | session identity | `INSTANCE AntiEntropy WITH auth <- h, mir <- row, …`. Constants, variables, configs and NEGs are as before, plus `SkipDecided`; S4's durable tombstone (#2706: `DeleteEffectsFault`, the pass's hard-clean, `TombNeverLive`) is the `TombCommit` plane shape, TRUE here only; ID1's tombstoning reap (#2714: `ReapedTombstoned`, `NEG_ReapWithoutTombstone`) is the `ReapTombstones` knob, TRUE here only; S5's orphan gate (`NoLiveOrphaned`, `NEG_OrphanWithoutProbe`) is the `ProbeKept` knob. **Same state space as the standalone model on main: MC_SessionIndexReconcile explores 357,732 distinct states** (369,044 before ID1, 368,784 before S4) |
| `AE_ConfigDelivery.tla` | config delivery | Adopt (apply) and TwoLevel (the rendered file vs what opencode has loaded; `Reload`, `ApplyRestart`, the `conv` report). Keys `m` (MCP binding) and `c` (credential entry). Threshold 1 |
| `AE_WorkspaceLifecycle.tla` | workspace lifecycle | Adopt. The CR is the authority, `Pods = {p}` and `Rows = {r}` are its mirrors. Threshold 1 |
| `AE_SessionRuntime.tla` | session runtime | GoneNeedsTomb (death is provable only from the registry tombstone). Deaths arrive only through the registry. Late writers carry no history. `Claims = {c}`, `Asks = {q}`. Threshold 1 |

All four use a probe budget of 1 and `MaxEnv = 4`. `StateConstraint`
(`env <= MaxEnv`) is redundant with the action guards, so it prunes nothing.

### Plane properties

| Property | Plane | Kind | Statement |
|---|---|---|---|
| `NoDesiredRemoved` | config | invariant | the loop never removes a still-desired entry |
| `RemovedNeverLive` | config | invariant | a converged report never coexists with a removed entry still loaded |
| `RemovedEntryEventuallyGone` | config | liveness | `<>[]` a removed entry is gone from the file and the process |
| `DesiredEventuallyLoaded` | config | liveness | `<>[]` every desired, delivered entry is applied and loaded |
| `NoLiveWorkspaceReaped` | lifecycle | invariant | the sweep never deletes the pod or row of a live CR |
| `NoOrphanPod` | lifecycle | liveness | `<>[]` no pod outlives its CR's Active intent |
| `DBRowMatchesCR` | lifecycle | liveness | `<>[]` no ghost row and no CR without a row |
| `NoLiveClaimReaped` | runtime | invariant | the orphan reaper never removes a live session's claim or ask |
| `NoClaimOnDeadSession` | runtime | liveness | `<>[]` no claim outlives its session |
| `NoZombieAsk` | runtime | liveness | `<>[]` no ask record outlives the harness ask |

### Counterexample regressions (`negatives.tsv`)

| Config | Fails with | Defense removed |
|---|---|---|
| `NEG_DecidedReprobed` | `EventuallyConverges` | `SkipDecided = FALSE` on the identity instance: modeling finding F1 (a surfaced kept row spends the only probe each pass) |
| `NEG_ConfigPartialManifestRemoves` | `NoDesiredRemoved` | `Probe = FALSE`: a removal on a batch miss alone (the zero-provider resync, B-G3) |
| `NEG_ConfigRestartRequiredDropped` | `RemovedNeverLive` | `HonorRestart = FALSE`: restartRequired dropped and a file-level report (B-G1) |
| `NEG_ConfigAddOnlyApply` | `RemovedEntryEventuallyGone` | `ApplyRemoves = FALSE`: an add-only apply (`PushCredentials`, B-G2) |
| `NEG_ConfigNoRotation` | `RemovedEntryEventuallyGone` | `Rotate = FALSE`: modeling finding F2 (below) |
| `NEG_ConfigNotifyOnly` | `DesiredEventuallyLoaded` | `Background = FALSE`: delivery only on an unfair notify |
| `NEG_LifecycleCacheMissReaps` | `NoLiveWorkspaceReaped` | `Probe = FALSE`: a sweep trusting the watcher cache (B-G14) |
| `NEG_SuspendIgnoresPodDelete` | `NoOrphanPod` | `ScanTombstoned = FALSE`: the ignored pod-delete error under a Suspended CR (B-G4) |
| `NEG_LifecycleNoRotation` | `NoOrphanPod` | `Rotate = FALSE`: F2 |
| `NEG_FireAndForgetSoftDelete` | `DBRowMatchesCR` | `Background = FALSE`: no DB↔CR sweep (B-G8) |
| `NEG_RuntimeListOnlyReap` | `NoLiveClaimReaped` | `Probe = FALSE`: reaping on an ACTIVE-set or list miss |
| `NEG_RuntimeDeathUnprovable` | `NoClaimOnDeadSession` | `Tombstone = FALSE`: an absent row reads as UNKNOWN (A-G4) |
| `NEG_RuntimeSnapshotUnion` | `NoZombieAsk` | `HintFromAuthority = FALSE`: the inbox snapshot union (B-G12) |

### Modeling finding F2: rotation

The first plane runs had every defense on and no rotation. TLC found a lasso
in both `MC_AE_ConfigDelivery` and `MC_AE_WorkspaceLifecycle`: a LIVE entry
that is missing from the hint is vetoed live on every pass and spends the
pass's only probe, so the dead entry behind it is never probed. The fix is
`Rotate`: a key probed this round yields its next slot, i.e. probing in
oldest-probed order. The identity instance keeps `Rotate = FALSE` to keep
the standalone model's exact state space. There, the miss threshold of 2 makes a vetoed
row skip the following pass, which gives the same alternation.
## PresenceOrdinal.tla — timestamp ordinals that never stall, a boot window that ends
The formal leg of tsk-windy-magnet-pearls (owner report 2026-12-29: a
workspace showed "recovering from a fault … (1 remaining)" for a day). The
boot re-derivation recounted a session's WHOLE history under a 2000-message
page budget; an unproven count kept the row `unknown` until agentd
restarted, and the API's banner read that one row as a permanent fault.
The fixed protocol (`cmd/workspace-agentd/sessionstate/presence_ordinal.go`):
`reaction_seq`/`turn_seq` are timestamp-based, Lamport-style — every update,
each live event AND the boot derivation, is `new = max(prev + 1, ts)`. The
boot derivation reads only the store's newest page (≤10 messages, metadata
only) and lifts the durable high-water mark (`presence-ordinals.json`, the
last PUBLISHED pair). A failed tail read keeps the row unknown, retried with
backoff; after the bound it degrades to the fold's store-attested state.
The model: one session, one ordinal (both ordinals follow the same rule),
synchronous publication (`pub` is both the consumers' value and the durable
mark), timestamps drawn freely from `0..MaxTs` (skew both ways, same-ms
ties, `0` = no clock / an empty session), reverts that lower the store's
newest timestamp, and agentd crashes that lose the in-memory ordinal. The
constants `Rule` / `FloorOnBoot` / `IdleOnError` select the code under check.
| Property | The production discipline it pins |
| `PublishedNeverDecreases` (action) | A published ordinal never decreases — across skew, reverts and restarts. The board's reaction rung compares the live value against a stamp-time anchor. |
| `ActivityAlwaysAdvances` (action) | Every live activity event strictly increases the published ordinal, whatever its timestamp. |
| `NoIdleOnReadError` | An idle publication after a boot is backed by a successful tail read or by the expired failure bound — never by a failed read inside the window. |
| `BootWindowBounded` (liveness, WF on the re-derivation) | A running agentd's unknown row always leaves the boot window. Never a permanent unknown. |
**State space:** `MaxTs = 3`, `MaxEvents = 3`, `MaxBoots = 2`, `Bound = 2`.
**1,934 distinct / 2,600 max_distinct / 100 max_prunes.** The constraint
prunes nothing (every action is bounded by the constants; `Done` is the
explicit end-of-run stutter).
**The counterexample regressions** (lane-enforced, `negatives.tsv`):
| Config | Violated property | Removed defense | Trace |
| `NEG_OrdinalPlainMax` | `ActivityAlwaysAdvances` | `Rule = "plainmax"`: `new = max(prev, ts)` | **LiveEvent(3)** (a skewed-ahead clock) → **LiveEvent(ts ≤ 3)**: the real event moves nothing — the stall |
| `NEG_OrdinalDecreasesOnRestart` | `PublishedNeverDecreases` | `FloorOnBoot = FALSE`: the boot derives from the store tail alone | **LiveEvent** publishes ahead of the store clock → **Crash** → **Boot**: the unknown row publishes the unfloored ordinal, below the published one |
| `NEG_IdleOnReadError` | `NoIdleOnReadError` | `IdleOnError = TRUE`: a failed tail read publishes the fold's state at once | **Crash** → **Boot** → **ReadErr** (fails 1 < Bound): idle published on a read error |

## WorkspaceOrchestrator.tla — one orchestrator per workspace, never lost silently

The formal leg of tsk-junior-henna-wounds (owner directive 2026-12-29: every
workspace has an orchestrator by default). The workspace row carries one
pointer column, `workspaces.orchestrator_session_id`, so "at most one" is
structural: a column holds one value. The pointer is unset (a legacy
workspace before its backfill pass), `pending` (being provisioned), or a
session id. Every move is a compare-and-set.

The constants select the code. `MC_WorkspaceOrchestrator.cfg` turns every
guard on; each `NEG_*.cfg` turns one off and must keep failing its pinned
property (lane-enforced, `negatives.tsv`).

| Property | The production discipline it pins |
|---|---|
| `OrchestratorPresent` | A set pointer always names a live session. Unset or `pending` only while it is being created (backfill, provisioning, a heal's re-provision). |
| `PtrEligible` | The pointer names only a top-level, non-board/routine/child, unarchived session (`orchestrator_ineligible` otherwise). |
| `NeverUnset` (action) | Once set, the pointer never returns to unset. |
| `NoSilentCleanup` (action) | No step deletes the pointer session while it stays the pointer: the janitor, ghost reap, archive sweep and limit pruning all skip it, and a user delete moves the pointer in the same step. |
| `NoHealOnIndeterminate` (action) | The pointer is healed only when the harness really lost the session (a definitive by-key not-found), never on an indeterminate probe. |
| `CreateNeverMovesPtr` (action) | Creating a session never moves the pointer. |
| `EventuallyLive` (liveness; WF on provision, backfill, probe, heal) | Under finitely many user moves and faults, the workspace eventually has a live orchestrator, for good. |

**State space:** one plain user session, one board-owned session, three
platform-provisioned ids, `MaxEnv = 2` user moves / faults (the guards
enforce the bound, so the constraint prunes nothing). Workspace deletion
takes the orchestrator with it and needs no guard, so it is not modelled.
**4,874 distinct / 6,400 max_distinct / 100 max_prunes.**

**The counterexample regressions** (lane-enforced, `negatives.tsv`):

| Config | Violated property | Removed defense |
|---|---|---|
| `NEG_DeleteWithoutSuccessor` | `OrchestratorPresent` | `DeleteGuard = FALSE`: deleting the orchestrator without `successor` / `replace=fresh` leaves the workspace with none |
| `NEG_JanitorDeletesOrch` | `NoSilentCleanup` | `CleanupGuard = FALSE`: an automatic cleanup path does not skip the pointer session |
| `NEG_HealOnIndeterminate` | `NoHealOnIndeterminate` | `HealOnlyGone = FALSE`: an indeterminate probe replaces a live-but-unreachable orchestrator |
| `NEG_DesignateBoardSession` | `PtrEligible` | `EligibleGuard = FALSE`: a board-owned session may be designated |
| `NEG_FreshDeletesFirst` | `OrchestratorPresent` | `FreshOrdered = FALSE`: `replace=fresh` deletes the old session before the new one is provisioned and CASed in |
| `NEG_NoProvisionRetry` | `EventuallyLive` | `ProvisionFair = FALSE`: a failed provision is never retried, so the pointer can stay `pending` forever |
## ResumeDispatch.tla — a resumed story whose PR merged is not re-dispatched

The formal leg of tsk-fallow-dune-slogs (owner report, thread 149: story 28
got a fresh worker after its work had merged). A paused story whose lease
lapsed sits in backlog, parked by the paused flag; `ResumeTask`
(`pkg/board/pause.go`) lifts the flag and the row re-enters the FIFO claim
pool (`candidateSQL`, `engine.go`). `SprintBoard.tla` models claims but not
the task-level pause, so this model abstracts everything but pause / lapse /
resume / claim and the two external facts: the board holds a PR record for
the story (`pr:N` tag, salvage PR, `pr_merged`/`ci_green` wait reference) and
that PR merged. `HoldEnabled` selects the code under check
(`pkg/board/resume_merged.go`). `HostInstalled` says whether a PR host
answers the merge state; `FALSE` is production today (`WithPRDriftSource`
unset), and a host error reads the same. `FailClosed` makes an unreadable
merge state hold (`409 merge_state_unknown`).

| Property | The production discipline it pins |
|---|---|
| `HoldSound` (action) | A resume that lifts a pooled story's pause while its recorded PR is merged is always the explicit rerun (`ResumeOptions.Rerun`), with or without a PR host. Without it the resume refuses (409 `already_merged`, or `merge_state_unknown` when no host can answer) and the story stays paused. |
| `HoldNeedsRecord` (action) | A hold is raised only on a recorded PR that is merged or whose merge state is unreadable. A story with no PR record resumes exactly as before (the board never guesses). |
| `HeldStaysParked` | A held story back in the pool unpaused got there by an explicit rerun. |
| `TypeOK` | the types hold. |

**State space:** `NStories = 2`. `MC_ResumeDispatch`: **2,704 distinct / 3,500
max_distinct / 100 max_prunes**. `MC_ResumeDispatchNoHost`: **3,136 distinct /
4,100 max_distinct / 100 max_prunes**. The constraint prunes nothing (every
variable is boolean or a three-value stage; `Terminated` is the explicit
all-done stutter). The cost of failing closed is visible: with no host, an
*open* recorded PR holds too (rerun is the way through), and
`HoldNeedsRecord` bounds that to recorded stories.

**Scope:** the check judges the host's answer at the resume step. A PR that
merges after the resume and before the claim is not caught (`Merge` is enabled
in every stage; the properties judge the resume step only), and a merge the
board never recorded is dispatched as today — both are documented gaps, not
defenses.

**The counterexample regression** (lane-enforced, `negatives.tsv`):

| Config | Violated property | Removed defense | Trace |
|---|---|---|---|
| `NEG_ResumeNoMergedCheck` | `HoldSound` | `HoldEnabled = FALSE`: the pre-fix `ResumeTask` | Claim → Record (the PR recorded) → Merge → Pause → Lapse (back to backlog, parked) → **Resume(FALSE)**: the pause lifts and the landed story re-enters the pool — story 28 |
| `NEG_ResumeNoHostFailOpen` | `HoldSound` | `HostInstalled = FALSE`, `FailClosed = FALSE`: no host, and an unreadable merge state lets the resume through (the first cut, inert in production) | the same trace: with no host the check cannot see the merge, and **Resume(FALSE)** hands the landed story to the pool |

## StaleLeaseReap.tla — a fresh heartbeat is live-process evidence

The formal leg of tsk-solvent-sunrise-verifies (the 2026-12-30 restart
incident): the restart cut a worker's turn and the boot presence republish
marked it idle; the worker answered its lease nudge (`board_heartbeat` 200
`extended:true`, 12:54:24) and the stale-lease chain reconcile reaped it 7s
later for "no live-process evidence". The reap
(`pkg/board/resume_reconcile.go`) is not atomic: it SCANS the row, CONSULTS
the live session set outside any transaction, then WRITES under the row lock,
and a heartbeat can land between any two steps. `SprintBoard.tla` cannot see
this race (its reaper reads the `sessGone` oracle atomically and its
`Heartbeat` requires `~sessGone`), so the race is modeled here. The model:
one row, discrete time, the claim mint, the nudge response (lease extended,
`last_heartbeat_at` stamped), the scan (snapshots token + lease), and the
guarded write. `ScanHonorsHeartbeat` / `RecheckUnderLock` select the code under check.

| Property | The production discipline it pins |
|---|---|
| `NoReapOfFreshHeartbeat` | No reap lands on a claim whose heartbeat is inside the window. The guarded write re-checks under the row lock that the row is the snapshot the scan acted on (same token, same lease) and that `last_heartbeat_at` is outside the window. |
| `TypeOK` | the types hold. |

**State space:** `MaxTime = 4`, `MaxTokens = 2`, `LeaseTime = 2`, `Window = 2`.
**311 distinct / 410 max_distinct / 100 max_prunes.** The constraint prunes
nothing (every action is bounded by the constants; `Done` is the explicit
end-of-run stutter).

**Scope:** the reaped worker's typed `claim_reaped` answer
(`pkg/board/claim_reaped.go`) is a response-shape property with no
interleaving to explore. It is pinned by the PG test
`TestPin_ClaimReaped_TypedAnswer`, not modeled.

**The counterexample regression** (lane-enforced, `negatives.tsv`):

| Config | Violated property | Removed defense | Trace |
|---|---|---|---|
| `NEG_ReapAfterHeartbeat` | `NoReapOfFreshHeartbeat` | `RecheckUnderLock = FALSE`: the pre-fix write re-checked only the token and a live lease | **Claim** → **ReapScan** (no fresh heartbeat) → **Heartbeat** (the nudge answered) → **ReapWrite**: the live worker reaped |

## Scope notes


- Small bounded models (the `CONSTRAINT` in each `.cfg` bounds the state
  space; the ack loss is bounded once per id by `lostIds`); the shapes are the
  production ones, the bounds keep TLC's exploration complete.
- `SessionPropagation` models one session/child; the aggregator and poll are
  per-session cells in production, composable.
- The #2257 fix semantics modeled here (no-op-as-ack) is the *target* the
  in-flight idempotency epic implements; the pre-fix system is the model
  WITHOUT the `ackedIds` guard — reproducing the starvation lasso above.
- `SprintBoard` models ONE workspace's board; the slot gate, the resume
  reconcile, and the suspend veto are per-workspace in production (the
  occupancy counter is per-board, `worker_slots` is board config), composable
  the same way. The wedge shapes modeled — the refresh kill, the external
  suspend with pending work, the resume-time reap — are the 2026-12-15
  incident's own coordinate system; the veto'd heuristic is the fix's
  discipline, and the resume reap is the model's atomic IDEALIZATION of
  production's first-sweep-after-resume phantom reap (the gate covers the
  interim — see the reconcile section above).
