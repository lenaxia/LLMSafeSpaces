# Sprint Board, Session-Propagation & Generation-Breaker TLA+ Models

Formal models of the platform's three core distributed mechanisms, written and
**machine-checked with TLC** (complete state-space exploration, no errors):

| Model | States | Verified |
|---|---|---|
| `SprintBoard.tla` | 56,263 distinct | 10 safety invariants + 1 transition-safety property + 1 liveness property |
| `SessionPropagation.tla` | 1,002 distinct | 5 safety invariants + 2 liveness properties |
| `GenerationBreaker.tla` | 8,244 distinct | 7 safety invariants + 4 liveness properties |

Run them:

```sh
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation
java -cp tla2tools.jar tlc2.TLC -config MC_GenerationBreaker.cfg GenerationBreaker
```

(TLC 1.8.0; each config bounds the state space via `StateConstraint` —
SprintBoard `now < 3 /\ nextToken < 7`, SessionPropagation `nextId < 3`,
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
  module with **tla2tools v1.8.0, pinned by a committed sha256** (downloaded
  from the tlaplus release and verified before use — a repainted release
  asset cannot inject a checker). The same script is the local entry point
  (`make tla`), so CI checks exactly what a developer can check.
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
  | `MC_SprintBoard` | 56,263 | 74,000 | 58,000 |
  | `MC_SessionPropagation` | 1,002 | 1,400 | 1,800 |
  | `MC_GenerationBreaker` | 8,244 | 11,000 | 3,200 |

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
    exists to prevent (~2× the current prune count: SprintBoard 12,678,
    SessionPropagation 914).
- **The model set is closed and every model is bounded** — every `MC_*.cfg`
  must have a `models.tsv` row and every row a live cfg + module; a cfg
  without a `CONSTRAINT` line is an unbounded model and fails the lane before
  any check runs. A new model without a bounds row cannot sneak into CI.

## SprintBoard.tla — the orchestration engine

Models the engine as built: the stage machine (`backlog → in_progress →
in_review → done`, with `failed` as the attempts-exhaustion terminus),
claim-then-spawn with FIFO ready-set selection, claim tokens with leases and
heartbeats, the reviewer verdicts (approve requires ALL criteria + evidence —
the Done guard; fail bounces or escalates), rearm, dependency edges, and
cooldowns. The 2026-12-15 extension adds the slot machinery: the occupancy
counter against `worker_slots`, the refresh-kill that orphans a lease from
its session, the idle-suspend heuristic with its board-state veto (and the
external suspend that legitimately bypasses it), and the resume-time lease
reconcile. The escalation ladder is LIVE and measured: attempts counts
CLAIMS (EngineClaim and Reclaim each consume one), Fail's cap arm fires
(1,526:12,576 over 56,263 states), `"failed"` is reachable, `Rearm` fires
(133:240), and the cooldown is load-bearing (Fail writes it, Rearm honors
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
  both Fail arms — touch no slot arithmetic; the bounced row re-claims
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

### The coverage profile (56,263 distinct states, TLC complete)

`EngineClaim` 517:2,284 · `Heartbeat` 168:3,963 · `ToReview` 498:3,963 ·
`ReviewerClaim` 742:6,578 · `CheckCriterion` 3,388:25,152 ·
`AttachEvidence` 421:12,576 · `Approve` 212:1,572 · `Reclaim` 729:8,107 ·
`Fail` 1,526:12,576 · `Rearm` 133:240 · `Tick` 6,205:29,373 ·
`RefreshKill` 10,587:33,078 · `SuspendIdle` 3:3 · `SuspendExternal`
28,130:29,373 · `Resume` 3,003:32,641. Every action fires into NEW distinct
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

| Property | The incident class it pins |
|---|---|
| `NoBusyInversion` (safety) | the aggregator never reports idle while the child is busy — the #2223 busy-inversion shape is structurally excluded by the settle contract |
| `PayloadImmutable` (safety) | every queued/delivered record is byte-identical to the record the mint wrote at emit (the `emitted` history) — a delivery that re-derives the payload from the CURRENT aggregator (the #2223 later-consult) mints a record the history never saw and FAILS; mutation `MutD` is the pin |
| the consumer guard (safety) | a redelivered event applies **nothing** — the exactly-once effect (#2257, the 11× redelivery); the `ackedIds`/`consumedIds` guards, pinned by mutations `MutB`/`MutC` |
| `FeConsistent` (safety) | the projection always matches the **highest-id consumed** event's payload — a stale low-id event applying after a higher-id one (the out-of-order consumer, or the pre-#2257 re-apply) reverts the frontend view; checked as an INVARIANT, never a CONSTRAINT (a constraint silently prunes the violating states — the `feconsistent-masked` review finding) |
| `ArmedResolves` (liveness) | an armed restart cannot persist forever — the 05:14 armed-but-not-executed marker class |
| `QueueDrainsNewWork` (liveness) | the effectful pipeline drains; retries churn idempotently |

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
  the bare quota-429, the 5xx, the silent empty completion) → the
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
