# Worklog: the pre-#2257 counterexample — the mutation-test gold standard

**Date:** 2026-12-10
**Session:** tsk-quixotic-woodland-mows (epic: TLA model implications — the architectural findings formal analysis proved; branch `tla-impl/counterexample`, stacked from `tla-impl/restart-deadline`)
**Status:** Complete (spec + variant config + the red/green proof)

---

## Objective

The gold standard the task charter demands: a TLA+ spec that models the **pre-#2257 delivery** (no consumer dedup, no `ackedIds`) and proves the checker **reproduces the 11x redelivery as a `FeConsistent` violation** — the proof that the formal method would have caught the incident before it shipped. Deliverable: `spec/tla/MC_SessionPropagation_bug.cfg`, a variant config that swaps the `Consume` action for the pre-fix version; the invariant (already in the spec) must FAIL against the bug model and the fixed model must stay clean.

## What the current model actually guaranteed: nothing (the two vacuity holes)

Running the existing model with `FeConsistent` promoted from its cfg slot to a checked invariant exposed that the clean runs were **vacuous twice over**:

1. **`FeConsistent` was a state CONSTRAINT, not an invariant.** A constraint PRUNES violating states from exploration — it hides exactly the bug it was written to catch. Promoted to an invariant against the unmodified fixed model, TLC fails `FeConsistent` in 8 states — not via the #2257 shape but via **out-of-order consumption**: `Consume == \E e \in delivered` (a set) lets the consumer apply id 2 before id 1, after which the projection matches the last-applied event, not the highest-id one. The constraint had been silently pruning those states, and would have pruned the bug states too. (This is the task charter's anticipated branch: "if it doesn't, the invariant needs strengthening" — here the invariant needed to become real, and the spec needed the discipline that makes it hold.)
2. **`Redeliver` was dead in the fixed model** (coverage `0:0`): `Consume`'s apply arm acked atomically (`consumed ⟺ acked`), so Redeliver's guard `e.id \in consumedIds /\ e.id \notin ackedIds` was unsatisfiable. The at-least-once retry machinery — the very thing #2257 is about — was modeled but unreachable; the "no-op IS the ack" story was never exercised.

## The restructure (one discipline, three moves)

- **The consumer's arrival inbox.** New variable `inbox` (a sequence): `Deliver` = ARRIVAL (append to the inbox tail + the append-only `delivered` log); `Consume` drains the inbox head, FIFO. That is the queued-prompt seam — arrivals apply in the order they landed, one per turn. Out-of-order consumption becomes structurally impossible, which is what makes `FeConsistent` a *provable* invariant rather than a pruning assumption.
- **The ack window opens at apply, closes at the no-op.** The apply arm no longer acks (the ack is in flight, it may be lost — `ackedIds` is the sender's certainty, not the consumer's); the no-op arm on a redelivered id is the ack, exactly as the spec's own comments described. `Redeliver` (guard: consumed ∧ unacked) is now LIVE in the fixed model — 5,082 distinct states exercise the retry-and-absorb path.
- **One outstanding retry at a time** (`~InFlight(e)` — no copy already queued in the inbox or re-queued in `pending`): the ladder's sequential attempts. This is also the finiteness guard (without it, Redeliver/Deliver cycles can stack copies in the inbox forever).

And the variant switch: `CONSTANT PreFixConsumer` —

```
Consume == IF PreFixConsumer THEN ConsumePreFix ELSE ConsumeFixed
```

- `ConsumePreFix` (the pre-#2257 consumer): no dedup, no acks — every arrival applies. `MC_SessionPropagation_bug.cfg` sets `PreFixConsumer = TRUE`; `MC_SessionPropagation.cfg` sets it `FALSE`. One cfg line swaps the action; everything else — environment, queue, projection, restart machinery, bounds — is shared. That is the mutation discipline: the bug is the ONLY difference between the two runs.

`FeConsistent` moves from the cfg's `CONSTRAINT` list to the `INVARIANT` list in BOTH configs: checked, never pruned.

## The two runs, side by side (the acceptance evidence)

| | bug model (`MC_SessionPropagation_bug.cfg`) | fixed model (`MC_SessionPropagation.cfg`) |
|---|---|---|
| `FeConsistent` | **VIOLATED** — `Error: Invariant FeConsistent is violated.`, error trace of depth 11, halts after 2,900 distinct states | holds — checked invariant |
| everything else | (halted at the safety violation) | **no error** — 15,609 distinct states (31,218 with liveness tableau), 7 safety invariants + 2 liveness properties, complete exploration |
| the retry path | the window never closes: `ackedIds = {}` at every state; retries unbounded | live (5,082 distinct states), closes after the one lost-ack retry |

The counterexample — TLC's shortest error trace, 11 states, the 11x redelivery in minimal form:

```
State 1:  Init                                   nextId=0, all idle
State 2:  EmitTurnEnd   e1 = [id=1, busy=FALSE]  (emitted while idle)
State 3:  AgentStart    child/agg busy=TRUE
State 4:  EmitTurnEnd   e2 = [id=2, busy=TRUE]   (the newer truth)
State 5:  Deliver       e1 -> inbox = <<e1>>
State 6:  Deliver       e2 -> inbox = <<e1, e2>>
State 7:  Consume(e1)   feBusy=FALSE, consumedIds={1}      pre-fix: applies
State 8:  Redeliver(e1) pending={e1}                        the lost-ack retry
State 9:  Deliver(e1)   inbox = <<e2, e1>>                   retry JUMPS AHEAD of new work (FIFO, stable id)
State 10: Consume(e2)   feBusy=TRUE, consumedIds={1,2}      pre-fix: applies
State 11: Consume(e1)   feBusy=FALSE                        VIOLATION
```

At state 11 the highest-id consumed event is `e2` (`busy=TRUE`) but the projection re-applied the redelivered `e1` and reverted to `FALSE` — **the frontend reports idle while the child is mid-turn**: the incident's user-visible shape, formally reproduced before it shipped. States 8–9 are the live churn (the retry re-queues the already-consumed event and FIFO jumps it ahead of new work — the 11 landings the incident stacked over 3 minutes). The multiplicity is the unbounded window: in the bug model nothing ever acks, so the trace's one retry generalizes to any count — 11 is where the incident's observation window ended, not a bound the model needs.

Reproduce (TLC 2026.12, from `spec/tla/`):

```sh
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation_bug.cfg SessionPropagation   # RED: FeConsistent violated
java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg     SessionPropagation   # GREEN: no error, 15,609 states
java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg            SprintBoard            # regression: clean, 1,414 states
```

## The liveness half (the starvation lasso, verified as a supplementary run)

The incident's other half is the starvation shape: the redelivered low-id event churning in front of unconsumed work under FIFO. Verified: with the safety invariant demoted and `WF(Sweep)` lifted in a scratch variant of the bug model (`spec/tla/scratch/`, gitignored), TLC reports `Temporal property QueueDrainsNewWork was violated` — the lasso is exactly `Redeliver(e1) → Deliver(e1) → Consume(e1)` cycling while an unconsumed `e2` waits in `pending` forever (the stable low id always wins the FIFO head). The canonical bounded model cannot show the *infinite* churn to the liveness checker because the clock wall (`now < 8`, the deadline story's bound) truncates fair behaviors — the same truncation wall that story documents for armed states. Hence the safety violation is the gold standard: complete in the dimension that matters (retry multiplicity is not state-space-bounded — the violation appears at the first re-application), and red exactly when the code is. The fixed model passes both halves: the no-op-as-ack breaks the churn after the one retry (no lasso), and the dedup guard holds the projection (no violation).

## Regression posture

- `SprintBoard.tla` untouched; its run is unchanged and clean (1,414 distinct states).
- The fixed `SessionPropagation` model: all 7 invariants + 2 liveness properties hold with `FeConsistent` promoted to a checked invariant and `Redeliver` live — the clean run is now *earned*, not pruned.
- No production code touched: this story is the formal-methods gold standard (spec + variant config + README evidence). The production fix itself was #2257 (merged: PR #2260); this is the counterexample that would have caught it pre-ship.

## The implementation ↔ model correspondence

| Model | Production (#2257) |
|---|---|
| `inbox` (arrival queue, FIFO drain) | the pi admitter's queued prompts — one prompt per turn, arrival order |
| `ConsumePreFix` (every arrival applies) | the fail-open idempotence oracle: blind to queued prompts, each attempt queues a fresh prompt |
| `Redeliver` unbounded while unacked | the terminus/sweep re-POST ladder: `ackedIds = {}` forever — nothing ever tells the sender to stop |
| `ConsumeFixed` no-op arm = the ack | the keyed dedup marker + fail-closed oracle: a retry no-ops and resolves the row |
| `FeConsistent` (checked invariant) | the projection never reverts to a stale snapshot after a redelivery |

## Scope notes

- The variant is one constant: any future consumer change (a third arm, a keyed marker shape) gets its own constant value and cfg — the mutation-test pattern is now standing infrastructure.
- `MC_SessionPropagation_bug.cfg` is expected-RED by design; it is not part of a green gate — it is the documented evidence run (the README's side-by-side section).
- The one-outstanding-retry guard is a modeling bound on the *outstanding window* (the ladder's sequential attempts), not on the retry *count*: the bug model's retries remain unbounded over time, which is the point.
