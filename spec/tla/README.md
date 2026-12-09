# Sprint Board & Session-Propagation TLA+ Models

Formal models of the platform's two core distributed mechanisms, written and
**machine-checked with TLC** (complete state-space exploration, no errors):

| Model | States | Verified |
|---|---|---|
| `SprintBoard.tla` | 1,422 distinct | 6 safety invariants |
| `SessionPropagation.tla` | 68 distinct | 4 safety invariants + 2 liveness properties |

Run them:

```sh
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation
```

(TLC 1.8.0; both configs bound the state space via `StateConstraint` —
`now < 6` / `nextId < 3` — for finite complete checking.)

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
(arm → execute) and the corroboration poll.

| Property | The incident class it pins |
|---|---|
| `NoBusyInversion` (safety) | the aggregator never reports idle while the child is busy — the #2223 busy-inversion shape is structurally excluded by the settle contract |
| `PayloadImmutable` + the consumer guard (safety) | event payloads are write-once; a redelivered event applies **nothing** — the exactly-once effect (#2257, the 11× redelivery) |
| `ArmedResolves` (liveness) | an armed restart cannot persist forever — the 05:14 armed-but-not-executed marker class |
| `QueueDrainsNewWork` (liveness) | the effectful pipeline drains; retries churn idempotently |

### The two findings the checker forced out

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

## Scope notes

- Small bounded models (the `CONSTRAINT` in each `.cfg`); the shapes are the
  production ones, the bounds keep TLC's exploration complete.
- `SessionPropagation` models one session/child; the aggregator and poll are
  per-session cells in production, composable.
- The #2257 fix semantics modeled here (no-op-as-ack) is the *target* the
  in-flight idempotency epic implements; the pre-fix system is the model
  WITHOUT the `ackedIds` guard — reproducing the starvation lasso above.
