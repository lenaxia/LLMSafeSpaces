# Sprint Board & Session-Propagation TLA+ Models

Formal models of the platform's two core distributed mechanisms, written and
**machine-checked with TLC** (complete state-space exploration, no errors):

| Model | States | Verified |
|---|---|---|
| `SprintBoard.tla` | 30,103 distinct | 10 safety invariants + 1 transition-safety property + 1 liveness property |
| `SessionPropagation.tla` | 56,613 distinct | 11 safety invariants + 4 temporal properties |

Run them:

```sh
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation
```

(TLC 1.8.0; both configs bound the state space via `StateConstraint` —
SprintBoard `now < 3 /\ nextToken < 7`, SessionPropagation
`nextId < 3 /\ nextMsg < 3` — for finite complete checking.)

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
(1,085:3,600 over 30,103 states), `"failed"` is reachable, `Rearm` fires
(109:192), and the cooldown is load-bearing (Fail writes it, Rearm honors
it, Tick advances the clock past it). Every action fires — the one delete
was the redundant `LeaseLapse` (0:0 in every profile: the Tick sweep is
atomic and strictly stronger). `Heartbeat` shows 0:1,887 in the profile —
fingerprint-redundant, not dead: a lease renewed to `now + LeaseTime` is
indistinguishable from the same claim minted at `now`, so every renewal
lands on an already-reachable state (the identical reading holds on the
pre-extension model: 0:452 there).

| Invariant | The production property it pins |
|---|---|
| `ClaimExclusivity` | at most one live claim per story; tokens globally unique — the claim-token write guard (the 409 semantics) is structurally honored |
| `DoneGuard` | `done` ⇒ all criteria met AND evidence — the reviewer Done guard (#1946) |
| `NoClaimWhenDone` | terminal rows hold no claim |
| `BlockedStaysBacklog` | dependency-blocked stories are never claimed (the ready-set predicate) |
| `LeaseSanity` | lapsed claims are cleared by the sweep that observes them — **modeling finding:** the clock tick had to BE the lease-ladder sweep (the supervisor's periodic poll); a purely async lapse leaves stale claims observable |
| `SlotSanity` | **IC-SG1** — the occupancy counter never exceeds `worker_slots`, at every state, under every claim/clear interleaving (#2339: "in_use never exceeds worker_slots") |
| `NoClaimWhenFull` | **IC-SG1** — at every full state no mint is enabled: the gate's dispatch-refusal is structural. Checked via `ENABLED` over the whole mint surface (EngineClaim, Reclaim, ReviewerClaim — the reviewer mint is a spawn too and counts against the same slots) |
| `SlotCounterTracksClaims` | **IC-SG1** — the counter is HONEST: it equals the live-claim count (the ONE occupancy arithmetic, every consumer). A clear that forgets its decrement reddens THIS while SlotSanity may stay green — the drift starves the gate instead of oversubscribing it |
| `SuspendVeto` | **IC-SG3** — the idle-suspend heuristic's suspend never coexists with pending non-terminal rows: the heuristic cannot fire on the INDUCED idleness of a starved-but-pending board. `suspByHeuristic` marks the heuristic's own path — an external/user suspend legitimately carries pending work and is NOT the veto's subject |

Plus the transition-safety property:

| Property | The production property it pins |
|---|---|
| `NoClaimOnTerminal` (transition safety, in `PROPERTIES`) | **IC-SG4** — a claim is never MINTED on a done/failed row (the worker-minted-2m36s-after-done race; #2339's stage predicates at every claim-mint write). **Modeling finding:** the STATE form (`terminal ⇒ no claim`) cannot see the race — the mint atomically moves the settled row to in_progress, so no state ever shows a terminal row holding a claim; mutation-verified: the state form stays GREEN under the gate-revert mutation while the transition property REDS. The checked form: at every step, a row terminal in the PRE-state carries no token in the POST-state — the only exits from a terminal row are claim-less (Rearm's failed → backlog), never a mint |

### The 2026-12-15 extension: the slot gate, the resume reconcile, the suspend veto

The 2026-12-15 incident: an 8-hour dispatch starvation — two 24h leases from
refresh-killed sessions held both slots, the dispatcher minted zero claims,
and the idle-suspend heuristic then fired on the INDUCED idleness. The fix
(#2339's slot gate + the resume-reconcile story) needed a proof that the
class is structurally impossible, not just patched. The model now carries
the whole chain:

- **The slot gate (IC-SG1).** `slotInUse` counts live slots; EVERY mint
  (EngineClaim, Reclaim, ReviewerClaim) is gated on `slotInUse < WorkerSlots`
  and consumes one; EVERY claim clear (ToReview, Approve, both Fail arms, the
  Tick sweep, the Resume reap) releases one. `SlotSanity` bounds the counter,
  `NoClaimWhenFull` pins the refusal, `SlotCounterTracksClaims` pins the
  arithmetic's honesty.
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
- **The resume-time lease reconcile (IC-SG2).** `Resume` reaps every lease
  whose holder session is gone BEFORE the dispatch resumes — the reap and the
  unsuspend are ONE atomic step, so no post-resume state exists where the
  dispatch is awake and a pre-suspend dead lease still holds a slot.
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
| M1a | the slot gate deleted from all three mints | `SlotSanity` **VIOLATED** (two claims oversubscribe the single slot) |
| M1b | the slot gate deleted from all three mints | `NoClaimWhenFull` **VIOLATED** (a mint enabled at a full state) — note `SlotCounterTracksClaims` stays green under M1: the counter arithmetic is not the gate |
| M2 | the Resume reap emptied (`reaped == {}`) | `ResumeUnstarves` **VIOLATED** — the counter-example IS the incident verbatim: story 2 claimed → `RefreshKill` (session dead, lease survives, slot held) → suspend → Resume-without-reap → story 3 ready, zero mints forever |
| M3 | `~PendingRows` deleted from `SuspendIdle` | `SuspendVeto` **VIOLATED** — the heuristic suspends with pending rows (the induced-idleness firing) |
| M4 | the ready-set stage predicate deleted (`stage[s] # "in_progress"`) | `NoClaimOnTerminal` **VIOLATED** — the dispatch mints on a done row (the 2m36s-after-done race); the state-form terminal hygiene stays green under M4, which is why the pin is a transition property |
| M5 | ToReview's slot decrement forgotten | `SlotCounterTracksClaims` **VIOLATED** — the counter-drift class (the gate starves instead of oversubscribing) |

### The coverage profile (30,103 distinct states, TLC complete)

`EngineClaim` 352:1,324 · `Heartbeat` 0:1,887 (fingerprint-redundant — see
above; identical reading on the pre-extension model: 0:452) · `ToReview`
386:1,887 · `ReviewerClaim` 435:2,730 · `CheckCriterion` 1,182:7,200 ·
`AttachEvidence` 183:3,600 · `Approve` 135:450 · `Reclaim` 603:3,443 ·
`Fail` 1,085:3,600 · `Rearm` 109:192 · `Tick` 3,472:16,237 ·
`RefreshKill` 5,487:10,974 · `SuspendIdle` 3:3 · `SuspendExternal`
15,050:16,237 · `Resume` 1,620:18,117.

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

## Scope notes

- Small bounded models (the `CONSTRAINT` in each `.cfg` bounds the state
  space; the ack loss is bounded once per id by `lostIds`); the shapes are the
  production ones, the bounds keep TLC's exploration complete.
- `SessionPropagation` models one session/child; the aggregator and poll are
  per-session cells in production, composable. The #2319 extension's bounds
  (MaxEventId/MaxMsgId = 2, MaxRestarts/MaxTears = 1) keep the window spans,
  the restart bump, and the tear/reconnect cycle all reachable in the
  complete space — the 2-key bound is what makes the six-copy class,
  the multi-turn order contract, and the cross-tear FIFO checkable at all.
- The #2257 fix semantics modeled here (no-op-as-ack) is the *target* the
  in-flight idempotency epic implements; the pre-fix system is the model
  WITHOUT the `ackedIds` guard — reproducing the starvation lasso above.
- `SprintBoard` models ONE workspace's board; the slot gate, the resume
  reconcile, and the suspend veto are per-workspace in production (the
  occupancy counter is per-board, `worker_slots` is board config), composable
  the same way. The wedge shapes modeled — the refresh kill, the external
  suspend with pending work, the resume-time reap — are the 2026-12-15
  incident's own coordinate system; the veto'd heuristic and the atomic
  reap-then-unsuspend are the fix's semantics, now proven.
