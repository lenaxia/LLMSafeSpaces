# Sprint Board & Session-Propagation TLA+ Models

Formal models of the platform's two core distributed mechanisms, written and
**machine-checked with TLC** (complete state-space exploration, no errors):

| Model | States | Verified |
|---|---|---|
| `SprintBoard.tla` | 1,414 distinct | 6 safety invariants |
| `SessionPropagation.tla` | 15,609 distinct (31,218 with liveness tableau) | 7 safety invariants + 2 liveness properties |
| `SessionPropagation.tla` + `MC_SessionPropagation_bug.cfg` | halted at the FeConsistent violation | **the pre-#2257 counterexample** (see below) |

Run them:

```sh
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation_bug.cfg SessionPropagation   # expect RED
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
poll. The consumer drains its arrival inbox FIFO (the queued-prompt seam —
arrivals apply in the order they landed, one per turn), and the sender's
at-least-once retry is live: an event's ack window opens at apply and closes
when a redelivery's no-op IS the ack.

| Property | The incident class it pins |
|---|---|
| `NoBusyInversion` (safety) | the aggregator never reports idle while the child is busy — the #2223 busy-inversion shape is structurally excluded by the settle contract |
| `PayloadImmutable` + the consumer guard (safety) | event payloads are write-once; a redelivered event applies **nothing** — the exactly-once effect (#2257, the 11× redelivery) |
| `FeConsistent` (safety — the gold standard) | the projection always matches the highest-id consumed payload; a redelivered low-id event re-applying would revert it — **checked, not constrained**: red against `MC_SessionPropagation_bug.cfg` (the pre-fix consumer), green against the shipped model |
| `ArmBounded` (safety) | the arm never outlives its TTL — the deadline's safety form: `armed ⇒ armDeadline > now`, inductive over every action (a mutation that drops the sweep's enforcement violates it in 3 states — Init → Arm → Sweep) |
| `NeverSilent` (safety) | a resolved arm always leaves its typed outcome on the restart marker — `~armed ⇒ marker ≠ "armed"`; the silent clear is structurally excluded |
| `ArmedResolves` (liveness) | an armed restart cannot persist forever — the 05:14 armed-but-not-executed marker class; holds with **no fairness on Execute** (the guarantee is the supervisor's sweep, not a hope) |
| `QueueDrainsNewWork` (liveness) | the effectful pipeline drains; retries churn idempotently |

### The pre-#2257 counterexample — the mutation-test gold standard

The question this answers: **would the formal method have caught #2257
before it shipped?** The spec carries the pre-fix consumer as a
config-selected variant — the `PreFixConsumer` constant — so the bug is
ONE cfg line, not a forked spec: `MC_SessionPropagation_bug.cfg` swaps
`Consume` for the pre-fix version (no consumer dedup, no `ackedIds`, no IF
guard — every arrival applies). Same environment, same at-least-once
queue, same projection: **one action apart.** The two runs, side by side:

| | the bug model (pre-#2257) | the fixed model (shipped) |
|---|---|---|
| Config | `MC_SessionPropagation_bug.cfg` (`PreFixConsumer = TRUE`) | `MC_SessionPropagation.cfg` (`PreFixConsumer = FALSE`) |
| `FeConsistent` | **VIOLATED — the counterexample below** | holds (checked as an INVARIANT, not a constraint) |
| Full result | halts at the safety violation (2,900 distinct states explored, error trace of depth 11) | **no error** — 15,609 distinct states, 7 safety invariants + 2 liveness properties |
| `Redeliver` (the retry path) | the window never closes: `ackedIds = {}` at every state — the sender never learns, the retries are unbounded | live (5,082 distinct states exercise it), closes after the one lost-ack retry |

The counterexample — TLC's shortest error trace (11 states, the 11×
redelivery in its minimal form):

```
State 1:  Init                                   nextId=0, all idle
State 2:  EmitTurnEnd   e1 = [id=1, busy=FALSE]  (emitted while idle)
State 3:  AgentStart    child/agg busy=TRUE
State 4:  EmitTurnEnd   e2 = [id=2, busy=TRUE]   (the newer truth)
State 5:  Deliver       e1 -> inbox = <<e1>>
State 6:  Deliver       e2 -> inbox = <<e1, e2>>
State 7:  Consume(e1)   feBusy=FALSE, consumedIds={1}      pre-fix: applies
State 8:  Redeliver(e1) pending={e1}                        the lost-ack retry
State 9:  Deliver(e1)   inbox = <<e2, e1>>                   the retry JUMPS AHEAD of new work (FIFO, stable id)
State 10: Consume(e2)   feBusy=TRUE, consumedIds={1,2}      pre-fix: applies
State 11: Consume(e1)   feBusy=FALSE                        VIOLATION
```

At state 11 the highest-id consumed event is `e2` (`busy=TRUE`) but the
projection re-applied the redelivered `e1` and reverted to `FALSE` — the
frontend reports **idle while the child is mid-turn**. That is the
incident's user-visible shape, formally reproduced: the redelivered
low-id event re-applies its stale snapshot after a newer event applied.
States 8–9 are the live churn — the retry re-queues the already-consumed
event and FIFO jumps it ahead of new work (the 11 landings the incident
stacked over 3 minutes, each after the previous turn's answer). The
multiplicity is the unbounded window: in the bug model nothing ever
acks, so the trace's one retry generalizes to any count. The fixed
model's no-op-as-ack is the one line that closes it.

**Why `FeConsistent` is an INVARIANT here and not a state constraint:** a
`CONSTRAINT` prunes violating states from exploration — it HIDES exactly
this bug (the pre-variant cfg used it as a constraint, which made the
clean runs vacuous). As an `INVARIANT` the checker reports the violation
and prints the trace: the counterexample. The fixed model earns its clean
run with the same invariant list.

The liveness half of the incident — the retry-starvation lasso — is
verified as a supplementary run: with the safety invariant demoted and
`WF(Sweep)` lifted in a scratch variant of the bug model, the checker
exhibits `QueueDrainsNewWork`'s violation directly — an unconsumed `e2`
waits in `pending` forever while the redelivered `e1` cycles
Redeliver → Deliver → Consume in front of it (FIFO: the stable low id
always wins the head). The canonical bounded model cannot exhibit the
infinite churn to the liveness checker because the clock wall (`now < 8`,
the deadline bound) truncates the fair behaviors — the same truncation
wall the deadline story documents for armed states — so the SAFETY
violation is the gold standard: complete, unbounded in the dimension
that matters (the retry multiplicity), and red exactly when the code is.

### The three findings the checker forced out

1. **The retry-starvation theorem (the model proved it before the fix):**
   with an unbounded lost-ack retry and no ack-termination, a redelivered
   low-id event **permanently starves all later work** under FIFO delivery
   — the checker exhibits the starvation lasso against the bug model (the
   supplementary run above; the fixed model's bounded run cannot host the
   infinite churn, the clock wall truncates it). The fix's semantics, now
   encoded: **the consumer's dedup no-op IS the ack** — the retry loop
   terminates after the one lost-ack retry, and the queue drains.
   (#2257's board story implements exactly this at the delivery seam; the
   safety half — the stale replay — is the gold-standard counterexample
   above.)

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
  in-flight idempotency epic implements; the pre-fix system is
  `MC_SessionPropagation_bug.cfg` — the same spec with `PreFixConsumer =
  TRUE` — and it fails `FeConsistent` with the counterexample above: the
  formal method catches the incident before it ships.
- The armed-restart deadline modeled here (TTL + sweep enforcement + the
  typed marker outcome) is the *target* the tla-impl story implements at the
  session-aware restart decision; the pre-fix system is the model WITHOUT
  `Sweep`'s enforcement — the mutation run violates `ArmBounded`, the
  formal reproduction of the 05:14 armed-but-not-executed marker.
