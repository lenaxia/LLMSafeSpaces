# Worklog: A pi turn that outlives the admission deadline is delivered and stays supervised

**Date:** 2026-12-31
**Session:** tsk-rested-sodium-pricks. Cluster report (9e2704ef): an outbox entry was marked a delivery failure when the 3-minute Admit context expired, though the message was delivered (transcript entry 638) and the turn ran on until 23:43 PT.
**Status:** Complete

---

## Objective

Record a prompt pi accepted as delivered even if the settle wait outlives the Admit context. Keep
that turn tracked, watchdog-covered and stoppable. Never retry the delivered message into a second
run.

---

## Work Completed

### Root cause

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

### Fix

- `cmd/workspace-agentd/sessionstate_pi_wiring.go`: when `SendForDelivery` fails after a `started`
  or `deduped-started` disposition, admit (`admitAcceptedPastSettle`). The correlation id comes
  from the session file (`GetHistoryFromFile`, the same read the promotion sweep uses), on its own
  10 s budget. A failed read logs a Warn and admits without an id. The oracle match is factored into
  `piMatchAdmittedEntry`.
- TLA+: dated scope notes in the `spec/tla/SessionPropagation.tla` header and `spec/tla/README.md`.
  The change conforms the code to the model's queued → delivered abstraction, and no invariant
  changes. This follows the #2745 precedent.

---

## Key Decisions

- I left the API outbox unchanged. Making an unreadable prior status transient broke the pinned
  fail-open re-POST (`TestTerminus_StatusWireDrift_FailsOpenToKeyedRePOST`). With the delivered row
  ADMITTED, agentd's cross-attempt dedup already makes that re-POST safe.
- The settle wait still runs inside the Admit context, so the existing single-flight ordering is
  unchanged. Only its expiry after acceptance changed meaning: it is no longer a delivery outcome.
- The correlation id comes from the session file, not the RPC `get_entries`, which pi answers only
  after the turn.

---

## Blockers

None.

---

## Tests Run

- New `TestPiAdmitOutlivingAdmissionDeadlineIsDeliveredAndSupervised`: a fake pi turn that never
  settles, a 600 ms Admit budget, and `get_entries` failing while the turn runs. It checks:
  - the row is ADMITTED, and stays so past the old ladder;
  - the session is busy in the projection, and `InFlightDeliveries` is 1;
  - the same-attempt re-POST and the attempt+1 re-arm leave one prompt in total;
  - a turn-conditional user Stop succeeds and its abort reaches the child.

  It fails when the fix is disabled.
- `TestPiReDriveAfterFailedAttemptDoesNotDuplicate` and `TestPiRedeliveryAfterAnsweredTurnNoOps` now
  lose the prompt's answer to produce the FAILED attempt 1 they pin. Both pass.
- `go test ./cmd/workspace-agentd/...` passes, except three tests that also fail on main in this
  sandbox (`TestPiRefreshEnv_AppliesDeltaToChildEnv`, `TestSupervisePiSubprocess_GracefulShutdown`,
  `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce`). `golangci-lint run ./cmd/workspace-agentd/`
  reports 0 issues.

---

## Next Steps

- After the in-flight stall watchdog (#2761) and the pi kill escalation (tsk-ember-pelican-supports)
  merge, a turn that outlives the deadline is covered by both, since it keeps an ADMITTED row and a
  busy projection.

---

## Files Modified

- `cmd/workspace-agentd/sessionstate_pi_wiring.go`
- `cmd/workspace-agentd/admit_outlives_deadline_pi_test.go` (new)
- `cmd/workspace-agentd/sessionstate_pi_wiring_test.go`
- `cmd/workspace-agentd/admission_redelivery_2257_test.go`
- `spec/tla/SessionPropagation.tla`, `spec/tla/README.md`
- `CHANGELOG.md`
