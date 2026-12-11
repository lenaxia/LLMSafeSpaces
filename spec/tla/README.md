# Sprint Board & Session-Propagation TLA+ Models

Formal models of the platform's two core distributed mechanisms, written and
**machine-checked with TLC** (complete state-space exploration, no errors):

| Model | States | Verified |
|---|---|---|
| `SprintBoard.tla` | 1,520 distinct | 6 safety invariants |
| `SessionPropagation.tla` | 1,002 distinct | 5 safety invariants + 2 liveness properties |

Run them:

```sh
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation
```

(TLC 1.8.0; both configs bound the state space via `StateConstraint` —
SprintBoard `now < 4 /\ nextToken < 8`, SessionPropagation `nextId < 3` —
for finite complete checking.)

## SprintBoard.tla — the orchestration engine

Models the engine as built: the stage machine (`backlog → in_progress →
in_review → done`, with `failed` as the attempts-exhaustion terminus),
claim-then-spawn with FIFO ready-set selection, claim tokens with leases and
heartbeats, the reviewer verdicts (approve requires ALL criteria + evidence —
the Done guard; fail bounces or escalates), rearm, dependency edges, and
cooldowns. The escalation ladder is LIVE and measured: attempts counts
CLAIMS (EngineClaim and Reclaim each consume one), Fail's cap arm fires
(104 firings over 1,520 states), `"failed"` is reachable, `Rearm` fires
(15:48), and the cooldown is load-bearing (Fail writes it, Rearm honors
it, Tick advances the clock past it). Every action fires — the one
delete was the redundant `LeaseLapse` (0:0 in every profile: the Tick
sweep is atomic and strictly stronger).

| Invariant | The production property it pins |
|---|---|
| `ClaimExclusivity` | at most one live claim per story; tokens globally unique — the claim-token write guard (the 409 semantics) is structurally honored |
| `DoneGuard` | `done` ⇒ all criteria met AND evidence — the reviewer Done guard (#1946) |
| `NoClaimWhenDone` | terminal rows hold no claim |
| `BlockedStaysBacklog` | dependency-blocked stories are never claimed (the ready-set predicate) |
| `LeaseSanity` | lapsed claims are cleared by the sweep that observes them — **modeling finding:** the clock tick had to BE the lease-ladder sweep (the supervisor's periodic poll); a purely async lapse leaves stale claims observable |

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

## Scope notes

- Small bounded models (the `CONSTRAINT` in each `.cfg` bounds the state
  space; the ack loss is bounded once per id by `lostIds`); the shapes are the
  production ones, the bounds keep TLC's exploration complete.
- `SessionPropagation` models one session/child; the aggregator and poll are
  per-session cells in production, composable.
- The #2257 fix semantics modeled here (no-op-as-ack) is the *target* the
  in-flight idempotency epic implements; the pre-fix system is the model
  WITHOUT the `ackedIds` guard — reproducing the starvation lasso above.
