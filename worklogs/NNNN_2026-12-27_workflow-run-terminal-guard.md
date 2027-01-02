# Worklog: workflow run terminal-status guard (audit L1)

**Date:** 2026-12-27
**Session:** Triage of coverage-audit latent defect L1 (`test-audit/01-matrix.md` §7.1b) — reproduce, then fix.
**Status:** Complete

---

## Objective

Confirm or refute L1: "workflow run status UPDATE has no state guard, so a
cancel can be overwritten by success; `CancelRun` is also check-then-write."
If real, reproduce with a failing PG integration test and land the minimal fix.

---

## Work Completed

### Confirmation (code read)

- `pkg/workflows/store.go:766-781` (pre-fix): `UPDATE workflow_runs SET status
  = $2 … WHERE id = $1` — any status over any status.
- `api/internal/handlers/workflows.go:772-792`: `CancelRun` reads the run,
  checks `IsTerminalRunStatus`, then writes `canceled` — a TOCTOU window.
- `api/internal/workflows/engine.go:539-565`: the reconciler checks only the
  in-memory `isCanceled` map (populated by `Reconciler.Cancel`, not by the
  HTTP cancel handler, and per-replica) before each node, then writes
  `succeeded` unconditionally after the last node. `failRun` (`:730`) also
  writes unconditionally and then runs fire mirroring + trigger failure
  accounting.
- No other writer moves a run out of a terminal status (`ClaimQueuedRuns`
  claims only `queued`; `git grep "UPDATE workflow_runs"` → 3 sites), so
  making terminal absorbing removes no legitimate transition.

### Reproduction (red)

`pkg/workflows/run_terminal_guard_test.go` (StoreIntegrationSuite, real PG):
- `TestRunStatus_CancelNotOverwrittenBySuccess`: claim → cancel → success ⇒
  pre-fix the row read `succeeded` with the late output.
- `TestRunStatus_StaleCancelAfterSuccess`: claim → success → cancel ⇒ pre-fix
  the row read `canceled` with an error code.

Engine-level: `TestReconciler_CanceledMidRun_OutcomeNotRecorded` — pre-fix
the canceled run's fire was mirrored `delivered` (success) / `failed`
(node failure) and the trigger breaker was reset / incremented.

### Fix (green)

- Store: `AND status NOT IN ('succeeded','failed','canceled','timed_out')` on
  the UPDATE; a zero-row result is disambiguated into the new
  `ErrRunTerminal` (row exists) or `ErrNotFound`.
- Engine: success and `failRun` return early on `ErrRunTerminal` (logged at
  info) — no fire mirror, no trigger reset/increment.
- Handler: `ErrRunTerminal` from the write ⇒ 409 (same as the fast-path
  check) and no fire mirror.
- Engine mock store gained the same guard (store parity); the re-drive pin
  in `engine_fire_terminal_status_test.go` that asserted a terminal run row
  could flip `failed`→`succeeded` now asserts it stays `failed`.

---

## Key Decisions

- **Guard in SQL, not a SELECT … FOR UPDATE transaction.** The single guarded
  UPDATE is evaluated under the row lock (READ COMMITTED re-checks the
  predicate on the newest tuple), so concurrent writers serialize and exactly
  one terminal write lands, with no extra round trip on the happy path.
- **First terminal wins, including over `timed_out`/`failed`.** That is the
  `TerminalAbsorbing` property the M5 model will check; there is no
  terminal→terminal transition the product relies on.
- **Losing writers skip side effects.** A canceled run must not count as a
  trigger failure (it is a user decision) nor reset the breaker.

---

## Blockers

None.

---

## Tests Run

- Red: `go test -count=1 -run 'TestStoreIntegrationSuite/TestRunStatus' ./pkg/workflows/`
  (pre-fix store, a placeholder `ErrRunTerminal`) → FAIL `expected "canceled",
  actual "succeeded"`; `expected "succeeded", actual "canceled"`.
- Red: `go test -run CanceledMidRun ./api/internal/workflows/` with pre-fix
  `engine.go` → FAIL `got "delivered"` / `got "failed"`.
- Green: `go test -count=1 ./pkg/workflows/` and `-tags integration
  ./pkg/workflows/...` (local PG 16) → ok; `go test -count=1
  ./api/internal/workflows/` → ok; `go test -run TestWorkflow
  ./api/internal/handlers/` → ok.

---

## Next Steps

- M5 TriggerFiring / run-lifecycle TLA+ story can encode the pre-fix write as
  `NEG_RunUnguarded` violating `TerminalAbsorbing`.
- L4 (orphaned `running` runs) is a separate PR.

---

## Files Modified

- `pkg/workflows/store.go`
- `pkg/workflows/run_terminal_guard_test.go` (new)
- `api/internal/workflows/engine.go`
- `api/internal/workflows/engine_test.go`
- `api/internal/workflows/engine_fire_terminal_status_test.go`
- `api/internal/handlers/workflows.go`
- `api/internal/handlers/workflows_test.go`
- `CHANGELOG.md`
- `worklogs/NNNN_2026-12-27_workflow-run-terminal-guard.md` (new)
