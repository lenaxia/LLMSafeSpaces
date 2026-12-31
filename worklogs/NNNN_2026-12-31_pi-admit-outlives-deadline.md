# Worklog: A pi turn that outlives the admission deadline is delivered and stays supervised

**Date:** 2026-12-31
**Session:** tsk-rested-sodium-pricks. Cluster report (9e2704ef): an outbox entry was marked a delivery failure when the 3-minute Admit context expired, though the message was delivered (transcript entry 638) and the turn ran on until 23:43 PT.
**Status:** Complete (PR open, waiting on CI and review)

---

## Objective

Record a prompt pi accepted as delivered even if the settle wait outlives the Admit context. Keep
that turn tracked, watchdog-covered and stoppable. Never retry the delivered message into a second
run.

## Findings

- `piAdmitter.Admit` calls `SendForDelivery`, which waits for `agent_settled` under the Admit
  context (`sessionstate/ledger.go`, 3 min + the 429 reserve). When the context expired after pi
  answered `started`, the admitter returned the settle error. The prompt had been accepted.
- The driver re-drove the row. Each re-drive's idempotence oracle (`piResolveAdmittedEntry`) reads
  `get_entries`, which pi answers only after the in-flight turn. The read failed closed (#2257's
  posture), the five-attempt ladder ran out, and the row went FAILED.
- A FAILED row is outside the ledger's in-flight set (`InFlightDeliveries`), its stall checks and
  its turn-end tracking. The turn ran with nothing tracking it.
- The outbox terminus re-arms attempt+1 on FAILED, and on an unreadable prior status it re-POSTs
  (a pinned fail-open choice). Both reach agentd as attempt+1. `admittedAnywhere` resolves them
  only when a prior attempt is ADMITTED, so keeping the delivered row ADMITTED also closes the
  duplicate path.

## Changes

- `cmd/workspace-agentd/sessionstate_pi_wiring.go`: when `SendForDelivery` fails after a `started`
  or `deduped-started` disposition, admit (`admitAcceptedPastSettle`). The correlation id comes
  from the session file (`GetHistoryFromFile`, the same read the promotion sweep uses), on its own
  10 s budget. A miss admits without an id. The oracle match is factored into
  `piMatchAdmittedEntry`.
- No change to the API outbox: the duplicate guard is agentd's cross-attempt dedup over an
  ADMITTED row.

## Tests

- New `TestPiAdmitOutlivingAdmissionDeadlineIsDeliveredAndSupervised`: a fake pi turn that never
  settles, a 600 ms Admit budget, and `get_entries` failing while the turn runs (the incident's
  read shape). It checks that the row is ADMITTED and stays so past the old ladder, the session is
  busy in the projection, `InFlightDeliveries` is 1, the same-attempt re-POST and the attempt+1
  re-arm both resolve with one prompt in total, and a turn-conditional user Stop succeeds and its
  abort reaches the child. Before the fix it fails: the row never admits.
- `TestPiReDriveAfterFailedAttemptDoesNotDuplicate` and `TestPiRedeliveryAfterAnsweredTurnNoOps`
  relied on the settle expiry to fail attempt 1. They now lose the prompt's answer instead (the
  bridge takes the prompt, the admitter gets a 503), which keeps their FAILED → re-arm and
  fail-closed oracle checks.
- `go test ./cmd/workspace-agentd/...` passes, except three tests that also fail on main in this
  sandbox (`TestPiRefreshEnv_AppliesDeltaToChildEnv`, `TestSupervisePiSubprocess_GracefulShutdown`,
  `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce`).
