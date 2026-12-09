# Sprint Board & Session-Propagation TLA+ Models

Formal models of the platform's two core distributed mechanisms, written and
**machine-checked with TLC** (complete state-space exploration, no errors):

| Model | States | Verified |
|---|---|---|
| `SprintBoard.tla` | 1,414 distinct | 6 safety invariants |
| `SessionPropagation.tla` | 4,235 distinct (8,470 with liveness tableau) | 7 safety invariants + 2 liveness properties |

Run them:

```sh
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation
```

(TLC 2026.12; both configs bound the state space via `StateConstraint` —
SprintBoard `now < 4`, SessionPropagation `nextId < 3 / now < 8` — for finite
complete checking; the SessionPropagation bound leaves room for every
admitted arm to resolve inside the explored space, so the liveness check
stays honest.)

## SprintBoard.tla — the orchestration engine

Models the engine as built: the stage machine (`backlog → in_progress →
in_review → done`, with `failed` as the attempts-exhaustion terminus),
claim-then-spawn with FIFO ready-set selection, claim tokens with leases and
heartbeats, the reviewer verdicts (approve requires ALL criteria + evidence —
the Done guard; fail bounces or escalates), rearm, dependency edges, and
cooldowns.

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
(arm → execute, **arm → deadline → sweep enforcement**) and the corroboration
poll.

| Property | The incident class it pins |
|---|---|
| `NoBusyInversion` (safety) | the aggregator never reports idle while the child is busy — the #2223 busy-inversion shape is structurally excluded by the settle contract |
| `PayloadImmutable` + the consumer guard (safety) | event payloads are write-once; a redelivered event applies **nothing** — the exactly-once effect (#2257, the 11× redelivery) |
| `ArmBounded` (safety) | the arm never outlives its TTL — the deadline's safety form: `armed ⇒ armDeadline > now`, inductive over every action (a mutation that drops the sweep's enforcement violates it in 3 states — Init → Arm → Sweep) |
| `NeverSilent` (safety) | a resolved arm always leaves its typed outcome on the restart marker — `~armed ⇒ marker ≠ "armed"`; the silent clear is structurally excluded |
| `ArmedResolves` (liveness) | an armed restart cannot persist forever — the 05:14 armed-but-not-executed marker class; holds with **no fairness on Execute** (the guarantee is the supervisor's sweep, not a hope) |
| `QueueDrainsNewWork` (liveness) | the effectful pipeline drains; retries churn idempotently |

### The three findings the checker forced out

1. **The retry-starvation theorem (the model proved it before the fix):**
   with an unbounded lost-ack retry and no ack-termination, a redelivered
   low-id event **permanently starves all later work** under FIFO delivery —
   the checker produced the starvation lasso. The fix's semantics, now
   encoded: **the consumer's dedup no-op IS the ack** — the retry loop
   terminates after the one lost-ack retry, and the queue drains.
   (#2257's board story implements exactly this at the delivery seam.)

2. **The sweep observation:** lease lapse must be observed by the periodic
   sweep for `LeaseSanity` to hold — matching the supervisor's poll-based
   ladder, not an instantaneous drop.

3. **The armed-restart deadline (the 05:14 liveness hole, closed):** the
   pre-deadline model needed `WF(Execute)` to make `ArmedResolves` hold —
   but that fairness is an **assumption production never provided**
   (nothing guarantees the deferred restart fires; the deferral is
   unbounded while any session progresses). The fix, now encoded: `Arm`
   sets a bounded TTL alongside the flag (`ArmTTLs`, the clamped operator
   knob); the supervisor's **sweep** — whose tick IS the clock, per
   finding 2 — enforces it atomically: EXECUTE the restart (the
   conservative default) or CLEAR the arm with a typed outcome on the
   restart marker. `WF(Execute)` is gone; `WF(Sweep)` (a real scheduled
   poll) carries the guarantee, and `ArmBounded`/`NeverSilent` pin it
   structurally. Mutations: dropping the sweep's enforcement violates
   `ArmBounded` in 3 states (Init → Arm → Sweep); a clear leg without its marker stamp
   violates `NeverSilent`. (The board story implements this at the
   session-aware restart decision: the arm/deadline/typed-reason ride
   `last-restart-reason.json`.)

## Scope notes

- Small bounded models (the `CONSTRAINT` in each `.cfg`); the shapes are the
  production ones, the bounds keep TLC's exploration complete.
- `SessionPropagation` models one session/child; the aggregator and poll are
  per-session cells in production, composable.
- The #2257 fix semantics modeled here (no-op-as-ack) is the *target* the
  in-flight idempotency epic implements; the pre-fix system is the model
  WITHOUT the `ackedIds` guard — reproducing the starvation lasso above.
- The armed-restart deadline modeled here (TTL + sweep enforcement + the
  typed marker outcome) is the *target* the tla-impl story implements at the
  session-aware restart decision; the pre-fix system is the model WITHOUT
  `Sweep`'s enforcement — the mutation run violates `ArmBounded`, the
  formal reproduction of the 05:14 armed-but-not-executed marker.
