# Worklog: spec — TLA+ models of the sprint-board engine and session-state propagation (TLC-verified)

**Date:** 2026-12-09 (rounds 1–2) — 2026-12-11 (review remediation rounds 3–6)
**Session:** Formal models of the two core distributed mechanisms (the board engine, the session-state propagation chain), machine-checked with TLC, iterated against the automated PR reviewer through six review rounds.
**Status:** Complete

---

## Objective

Pin the platform's orchestration and propagation semantics in executable
TLA+ specs with complete state-space verification: the Sprint Board engine
(claims, leases, verdicts, escalation, rearm, deps, cooldowns) and the
session-state propagation chain (the settle contract, at-least-once delivery,
the idempotent consumer, the restart machinery) — every invariant mapped to
the live-incident class it pins (#2257 the 11× redelivery, #2223 the busy
inversion, #1632 the settle contract, #1946 the Done guard, #1747 the
claim discipline).

---

## Work Completed

### Round 1–2 (2026-12-09): the models, born and stabilized

- `SprintBoard.tla` + `MC_SprintBoard.cfg`: the engine model — stage machine,
  claim-then-spawn FIFO, tokens/leases/heartbeats, verdicts with the Done
  guard, fail-bounce, rearm, dependency edges, cooldowns; six safety
  invariants.
- `SessionPropagation.tla` + `MC_SessionPropagation.cfg`: the propagation
  model — the settle contract, the aggregator, snapshot-at-emit, FIFO
  at-least-once delivery, the idempotent consumer, the restart arm/execute,
  the corroboration poll; safety + two WF liveness properties.
- The dead-action and vacuous-passing findings of rounds 1–2 (Consume
  unsatisfiable; `UNCHANGED ackedIds` conflicts) fixed in 24f334b45.

### Round 3–5 remediation (2026-12-11): unmask FeConsistent, revive the retry

- `FeConsistent` moved from TLC `CONSTRAINT` (a pruning directive that can
  never fail — 12 violating states silently dropped) to a checked
  `INVARIANT`.
- The bug it masked, fixed at the root: `Consume` picked ANY unacked event,
  allowing out-of-order consumption (e1 busy=FALSE, e2 busy=TRUE delivered
  FIFO, consumed in reverse, `feBusy` reverting TRUE→FALSE — the stale
  revert). `Consume` now applies the delivered stream in FIFO id order (the
  replay-ordering contract, #2275's `TestSSEReplayOrdering` class).
- The dead at-least-once machinery revived: `LoseAck` (the #2257 premise,
  bounded once per id by `lostIds` — unbounded loss survives the
  no-op-as-ack fix as the retry-starvation lasso, so the bound is the
  environment assumption the liveness claim is made under). `Redeliver`
  and the no-op-as-ack arm went from 0:0 to 84:600 and 504 firings.

### Round 6 remediation (2026-12-11): the SprintBoard escalation ladder, the vacuous invariant, docs truth

- `Reclaim` now increments `attempts` (the claim counter that drives Fail's
  cap arm): the escalation ladder is live — Fail-escalate fires, stage
  `failed` reachable, `Rearm` 15:48 (was 0:0 across every prior profile),
  `Cooldown` written and honored (`Rearm` gained the `cooldown[s] \leq now`
  guard — the cooldown is load-bearing end-to-end).
- `PayloadImmutable` was type-true (asserted `e.busy \in {TRUE, FALSE}`,
  pins nothing). Replaced with the falsifiable form: an `emitted` history
  variable records every minted record at emit; the invariant checks
  `pending \cup delivered \subseteq emitted` — a later-consult re-derivation
  of the payload (the #2223 shape) mints a record the history never saw and
  FAILS (mutation MutD verified).
- The dead `LeaseLapse` action removed (0:0 in every profile — the Tick
  sweep is atomic and strictly stronger; historical note in the model).
- Garbled comment blocks (Fail/Reclaim/BlockedReclaim) rewritten; the
  duplicated `BlockedReclaim` alias folded into `Reclaim`'s guard.
- README/worklog counts made honest (1,520 / 1,002 measured; the actual
  bounds `now < 4 /\ nextToken < 8` and `nextId < 3`).

---

## Key Decisions

- **FeConsistent as INVARIANT, never CONSTRAINT** — a constraint silently
  prunes violating states; the reviewer's `feconsistent-masked` finding
  measured 12 pruned states. The FIFO guard on `Consume` is what makes it
  hold; MutA (unordered consume) and MutB (the pre-#2257 re-apply) both
  violate it.
- **The one-ack-loss-per-id bound (`lostIds`)** — unbounded loss reproduces
  the starvation lasso even WITH the no-op-as-ack fix (WF(Deliver) is
  satisfied by the retry's own deliveries); the bound is the documented
  environment assumption. MutC (bound removed) violates `QueueDrainsNewWork`.
- **`attempts` counts CLAIMS** (EngineClaim and Reclaim each consume one) —
  without the Reclaim increment the escalation ladder is dead code (measured:
  Fail-escalate 0/480, `failed` unreachable, `Rearm` 0:0).
- **`emitted` history variable** rather than deleting `PayloadImmutable`:
  the write-once payload contract deserves a falsifiable pin — MutD (Deliver
  re-deriving busy from the current aggregator, the #2223 later-consult)
  violates it.
- **`LeaseLapse` removed** rather than kept dead: the Tick sweep IS the
  lease-ladder sweep (README finding #2); a dead action advertises machinery
  that never runs.

---

## Blockers

None.

---

## Tests Run

- `java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard`
  — **no errors**, 1,520 distinct states, complete; coverage: Reclaim 144,
  Fail 104, Rearm 15:48, Tick 923, EngineClaim 56, Approve 7 — every action
  live.
- `java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg
  SessionPropagation` — **no errors**, 1,002 distinct states, complete
  (safety + liveness); coverage: LoseAck 84, Redeliver 84, Consume 132, the
  no-op-as-ack arm 504 — every action live.
- Mutations (all caught, run on the round-6 head):
  - MutA: unordered `Consume` → `Invariant FeConsistent is violated.`
  - MutB: pre-#2257 re-apply on redelivery → `Invariant FeConsistent is violated.`
  - MutC: `lostIds` bound removed → `Temporal property QueueDrainsNewWork was violated.`
  - MutD: Deliver re-derives payload from current aggregator → `Invariant PayloadImmutable is violated.`
- Mutation modules live under gitignored `spec/tla/mutations/` (scratch, per
  the b6a171466 ruling); the review rounds re-ran them independently.

---

## Next Steps

- The #2257 board story (merged) implements the no-op-as-ack semantics this
  model specifies — its acceptance pin now has a formal counterpart.
- If the board grows new machinery (the subscriptions epic's wake
  deliveries), extend `SessionPropagation` with the subscription edges — the
  dedup/ack discipline is the same shape (at-least-once queue + idempotent
  consumer + event-id dedup).
- The #2275 message-integrity suite's `TestSSEReplayOrdering` is the Go-side
  twin of the FIFO `Consume` guard — keep them in lockstep.

---

## Files Modified

- `spec/tla/SprintBoard.tla` — Reclaim attempts increment; Rearm cooldown
  guard; LeaseLapse removal; comment rewrites (round 6).
- `spec/tla/SessionPropagation.tla` — LoseAck + lostIds; FIFO Consume;
  emitted history variable; PayloadImmutable falsifiable form (rounds 3–6).
- `spec/tla/MC_SessionPropagation.cfg` — FeConsistent to INVARIANT (round 3).
- `spec/tla/README.md` — counts, bounds, invariant rows, findings 3–5.
- `.gitignore` — TLC state artifacts and mutation scratch (b6a171466).
- This worklog — restructured to the mandated template (round 6).
