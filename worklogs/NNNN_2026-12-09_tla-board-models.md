# Worklog: spec — TLA+ models of the sprint-board engine and session-state propagation (TLC-verified)

**Date:** 2026-12-09
**Related:** #2257 (the redelivery incident the propagation model pins), #2223 (the busy inversion), #1632 (the settle contract), #1946 (the Done guard), #1747 (claim-then-spawn), the delivery-core design 0075, the live board operation of 2026-12-07..09 (workspace 08d4585f)

---

## What was built

Two TLA+ specifications with TLC model-checking configs, machine-verified with **complete state-space exploration** (`spec/tla/`):

1. **`SprintBoard.tla`** — the orchestration engine: stage machine, claim-then-spawn FIFO, claim tokens + leases + heartbeats, reviewer verdicts with the Done guard, fail-bounce/escalation, rearm, dependency edges, cooldowns. Six safety invariants verified over 1,422 distinct states.
2. **`SessionPropagation.tla`** — the propagation chain: the settle contract (busy clears only on `agent_settled`), the aggregator cell, turn-end emission (payload snapshot at emit), FIFO at-least-once delivery, the idempotent consumer with no-op-as-ack, the restart arm/execute machinery, the corroboration poll. Four safety invariants + two liveness properties (WF) verified over 68 distinct states.

## The findings the checker forced out

1. **Retry starvation (proven before the fix was modeled):** an unbounded lost-ack retry under FIFO delivery **starves all later work** — TLC produced the starvation lasso (the redelivered low-id event forever occupies the queue head while satisfying WF on the compound delivery action). The encoded fix semantics: the consumer's dedup no-op IS the ack — the retry terminates, the queue drains. This is exactly #2257's design, now with a machine-checked argument for WHY the ack termination is load-bearing.
2. **The sweep observation:** lease lapse must be cleared by the periodic sweep (the tick IS the sweep) for lease sanity to hold — matching the supervisor's poll-based ladder.
3. **FIFO + stable ids:** retries re-queue at their original position (the stable event id), so a retry can legitimately jump ahead of new work once — bounded by the ack termination.

## Verification

- `java -cp tla2tools.jar tlc2.TLC -config MC_SprintBoard.cfg SprintBoard` — **no errors**, 1,422 distinct states, complete.
- `java -cp tla2tools.jar tlc2.TLC -config MC_SessionPropagation.cfg SessionPropagation` — **no errors**, 68 distinct states, complete (safety + liveness).
- TLC 1.8.0, state spaces bounded by `StateConstraint` (`now < 6`, `nextId < 3`).

## Mapping

`spec/tla/README.md` maps every action and invariant to the production mechanism and the live-incident class it pins (the #2223 inversion, the #2257 redelivery, the armed-not-executed restart, the #1946 Done guard, the #1747 claim discipline).

## Next steps

- The #2257 board story (in flight) implements the no-op-as-ack semantics this model specifies — its acceptance pin now has a formal counterpart.
- If the board grows new machinery (the subscriptions epic's wake deliveries), extend `SessionPropagation` with the subscription edges — the dedup/ack discipline is the same.
