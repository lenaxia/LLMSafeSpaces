# Worklog: the pre-#2257 counterexample — the mutation-test gold standard

**Date:** 2026-12-10
**Session:** tsk-quixotic-woodland-mows — the pre-#2257 counterexample spec (epic: TLA model implications; branch `tla-impl/counterexample`, stacked from `tla-impl/restart-deadline`)
**Status:** Complete (spec + variant config + the red/green proof)

---

## Objective

The gold standard the task charter demands: a TLA+ spec that models the **pre-#2257 delivery** (no consumer dedup, no `ackedIds`) and proves the checker **reproduces the 11x redelivery as a `FeConsistent` violation** — the proof that the formal method would have caught the incident before it shipped. Deliverable: `spec/tla/MC_SessionPropagation_bug.cfg`, a variant config that swaps the `Consume` action for the pre-fix version; the invariant (already in the spec) must FAIL against the bug model, and the fixed model must stay clean.

---

## Work Completed

### What the current model actually guaranteed: nothing (the two vacuity holes)

Running the existing model with `FeConsistent` promoted from its cfg slot to a checked invariant exposed that the clean runs were **vacuous twice over**:

1. **`FeConsistent` was a state CONSTRAINT, not an invariant.** A constraint PRUNES violating states from exploration — it hides exactly the bug it was written to catch. Promoted to an invariant against the unmodified fixed model, TLC fails `FeConsistent` in 8 states — not via the #2257 shape but via **out-of-order consumption**: `Consume == \E e \in delivered` (a set) lets the consumer apply id 2 before id 1, after which the projection matches the last-applied event, not the highest-id one. The constraint had been silently pruning those states, and would have pruned the bug states too. (This is the task charter's anticipated branch: "if it doesn't, the invariant needs strengthening" — here the invariant needed to become real, and the spec needed the discipline that makes it hold.)
2. **`Redeliver` was dead in the fixed model** (coverage `0:0`): `Consume`'s apply arm acked atomically (`consumed ⟺ acked`), so Redeliver's guard `e.id \in consumedIds /\ e.id \notin ackedIds` was unsatisfiable. The at-least-once retry machinery — the very thing #2257 is about — was modeled but unreachable; the "no-op IS the ack" story was never exercised.

### The restructure (one discipline, three moves)

- **The consumer's arrival inbox.** New variable `inbox` (a sequence): `Deliver` = ARRIVAL (append to the inbox tail + the append-only `delivered` log); `Consume` drains the inbox head, FIFO. That is the queued-prompt seam — arrivals apply in the order they landed, one per turn. Out-of-order consumption becomes structurally impossible, which is what makes `FeConsistent` a *provable* invariant rather than a pruning assumption.
- **The ack window opens at apply, closes at the no-op.** The apply arm no longer acks (the ack is in flight, it may be lost — `ackedIds` is the sender's certainty, not the consumer's); the no-op arm on a redelivered id is the ack, exactly as the spec's own comments described. `Redeliver` (guard: consumed ∧ unacked) is now LIVE in the fixed model — 5,082 distinct states exercise the retry-and-absorb path.
- **One outstanding retry at a time** (`~InFlight(e)` — no copy already queued in the inbox or re-queued in `pending`): the ladder's sequential attempts. This is also the finiteness guard (without it, Redeliver/Deliver cycles can stack copies in the inbox forever).

### The variant switch

`CONSTANT PreFixConsumer` —

```
Consume == IF PreFixConsumer THEN ConsumePreFix ELSE ConsumeFixed
```

- `ConsumePreFix` (the pre-#2257 consumer): no dedup, no acks — every arrival applies. `MC_SessionPropagation_bug.cfg` sets `PreFixConsumer = TRUE`; `MC_SessionPropagation.cfg` sets it `FALSE`. One cfg line swaps the action; everything else — environment, queue, projection, restart machinery, bounds — is shared. That is the mutation discipline: the bug is the ONLY difference between the two runs.

`FeConsistent` moves from the cfg's `CONSTRAINT` list to the `INVARIANT` list in BOTH configs: checked, never pruned. The README documents both runs side by side with the full counterexample trace.

---

## Key Decisions

- **Invariant over constraint.** The invariant-vs-constraint distinction is the whole gold standard: a constraint would have hidden the bug (as it had been). Both cfgs now CHECK `FeConsistent`; the fixed model earns its clean run.
- **The consumer discipline = the queued-prompt seam.** Modeling the consumer's inbox as a FIFO arrival queue (rather than a set-membership consume) is what makes the projection property provable — and it is the production shape (the pi admitter's queued prompts, one per turn, arrival order).
- **The no-op IS the ack** (not "apply then ack atomically"): this is what makes the at-least-once retry path live in the FIXED model — the fixed model must exercise redelivery and absorb it, or the green run proves nothing about the retry machinery.
- **The safety violation is the gold standard, not the liveness one.** The retry-starvation lasso needs an infinite fair behavior; the bounded model's clock wall (`now < 8`, the deadline story's bound) truncates fair behaviors, so the liveness check cannot host it — the SAFETY violation (the stale replay) is complete in the dimension that matters (retry multiplicity is not state-space-bounded) and red exactly when the code is. The lasso is verified as a supplementary run instead.
- **No production code touched.** This story is the formal-methods gold standard; the production fix itself was #2257 (merged, PR #2260). The counterexample is what would have caught it pre-ship.

The implementation ↔ model correspondence:

| Model | Production (#2257) |
|---|---|
| `inbox` (arrival queue, FIFO drain) | the pi admitter's queued prompts — one prompt per turn, arrival order |
| `ConsumePreFix` (every arrival applies) | the fail-open idempotence oracle: blind to queued prompts, each attempt queues a fresh prompt |
| `Redeliver` unbounded while unacked | the terminus/sweep re-POST ladder: `ackedIds = {}` forever — nothing ever tells the sender to stop |
| `ConsumeFixed` no-op arm = the ack | the keyed dedup marker + fail-closed oracle: a retry no-ops and resolves the row |
| `FeConsistent` (checked invariant) | the projection never reverts to a stale snapshot after a redelivery |

---

## Blockers

None.

---

## Tests Run

All TLC 2026.12.06.053005, from `spec/tla/` (full outputs: the evidence gist, linked below):

| Run | Command | Result |
|---|---|---|
| the bug model (pre-#2257) | `java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation_bug.cfg SessionPropagation` | **`Error: Invariant FeConsistent is violated.`** — 11-state counterexample (the 11x redelivery in minimal form), halts at depth 11 after 2,900 distinct states |
| the fixed model (shipped) | `java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation` | **no error** — 15,609 distinct states (31,218 with liveness tableau), 7 safety invariants + 2 liveness properties, complete exploration |
| starvation lasso (supplementary, scratch variant: `WF(Sweep)` lifted, liveness-only) | `java -cp tla2tools.jar tlc2.TLC -config scratch/MC_bug_nosweep.cfg SessionPropagationNoSweep` | **`Temporal property QueueDrainsNewWork was violated`** — the churn lasso: an unconsumed `e2` waits forever while the redelivered `e1` rides the FIFO head |
| SprintBoard regression | `java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard` | **no error** — 1,414 distinct states, untouched |

The counterexample — TLC's shortest error trace, 11 states:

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

At state 11 the highest-id consumed event is `e2` (`busy=TRUE`) but the projection re-applied the redelivered `e1` and reverted to `FALSE` — **the frontend reports idle while the child is mid-turn**: the incident's user-visible shape, formally reproduced before it shipped. States 8–9 are the live churn (the retry re-queues the already-consumed event and FIFO jumps it ahead of new work — the 11 landings the incident stacked over 3 minutes, each after the previous turn's answer). The multiplicity is the unbounded window: in the bug model nothing ever acks, so the trace's one retry generalizes to any count — 11 is where the incident's observation window ended, not a bound the model needs.

Evidence gist (full TLC outputs, all four runs): https://paste.thekao.cloud/mike/77daa0bb1ab84c9fb56554a9279f049a
PR (README side-by-side + the spec): https://github.com/lenaxia/LLMSafeSpaces/pull/2270

---

## Next Steps

- Merge the stack: PR #2259 (the models) → PR #2262 (the deadline) → PR #2270 (this) — retarget to the parent branch as each lands.
- The variant pattern is standing infrastructure now: any future consumer change gets its own constant value and cfg, with the same red/green discipline.

---

## Files Modified

- `spec/tla/SessionPropagation.tla` — the inbox discipline, the ack window, the variant switch (`PreFixConsumer`), TypeOK/FeConsistent updates
- `spec/tla/MC_SessionPropagation_bug.cfg` — NEW: the pre-#2257 variant config (expected RED)
- `spec/tla/MC_SessionPropagation.cfg` — `PreFixConsumer = FALSE`; `FeConsistent` promoted from CONSTRAINT to INVARIANT
- `spec/tla/README.md` — the side-by-side gold-standard section (both runs + the full counterexample trace + the starvation note)
- `.gitignore` — TLC artifacts (`spec/tla/scratch/`, `tla2tools.jar`, `*_TTrace_*`)
- `worklogs/NNNN_2026-12-10_pre2257-counterexample-gold-standard.md` — this worklog
