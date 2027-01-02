# Worklog: orphaned workflow-run recovery sweep (audit L4)

**Date:** 2026-12-27
**Session:** Triage of coverage-audit latent defect L4 (`test-audit/01-matrix.md` §7.1b) — reproduce, then fix.
**Status:** Complete

---

## Objective

Confirm or refute L4: "orphaned `running` workflow runs after a replica crash:
no recovery sweep, so `HasInFlightRun` can block the workflow forever."

---

## Work Completed

### Confirmation (code read)

- The only writers of `workflow_runs.status` (`git grep "UPDATE workflow_runs"`):
  `ClaimQueuedRuns` (queued→running, `pkg/workflows/store.go:698-716`),
  `UpdateWorkflowRunStatus` (called only by the in-process executor and the
  cancel API), `UpdateRunWorkspace` (workspace_id only). Nothing moves a
  `running` row whose executor is gone.
- The executor is an in-process goroutine of the claiming replica
  (`api/internal/workflows/engine.go:456-472`), run on EVERY API replica
  without leader election (`api/internal/app/app.go:2945-2948`).
- On a rollout the run ctx is canceled: the node fails, and `failRun`'s status
  write uses the same canceled ctx, so the row stays `running` — the
  reproduction's precondition shows this.
- `uq_workflow_run_single_inflight` (migration 000016:278) then rejects every
  new run of the workflow; cron fires record `skipped/already_running`.
- The design documents the intended recovery — "on restart, running runs are
  marked failed (error_code=api_restart)" (epic-64 README edge case 11;
  ENGINE-MIGRATION-DESIGN.md "the documented behaviour today") — and
  `RunErrorCodeAPIRestart` exists, but no code emits it.
- Second orphan path: `claimAndDispatch` claimed `cap(sem)` runs and then
  blocked on a full semaphore, so claimed runs could sit `running` unexecuted.

### Reproduction (red)

`api/internal/workflows/orphaned_run_recovery_integration_test.go` (real
`Reconciler` + real PG store): replica A claims the run, its node blocks, A's
ctx is canceled (rollout) → run stays `running`; replica B ticks for 10s →
pre-fix still `running`, `HasInFlightRun` true.

### Fix (green)

- Store: `HeartbeatWorkflowRun` (touch `updated_at` while `running`; reports
  whether it still is) and `FailStaleRunningRuns(staleAfter)` (guarded
  `running` + stale → `failed`/`api_restart`, RETURNING the rows).
- Engine: `executeRun` holds a heartbeat (default 30s); a heartbeat that finds
  the run no longer running cancels it in-process so the node loop stops.
  `claimAndDispatch` runs the sweep (default stale window 5m) every tick, then
  claims only free semaphore slots. Swept runs' fires are mirrored `failed`
  with the cause; no trigger-failure accounting (platform failure).
- CI: the new PG pin runs in `secrets-integration.yml`'s workflows step;
  `^api/internal/workflows/` added to the lane's path gate.

### Review round 0 (request-changes) — addressed

- `heartbeat-lease-revoked-cancel-untested`:
  `TestReconciler_HeartbeatStopsRunWhenLeaseRevoked` (canceled + failed
  variants) — the lease is revoked while node 1 runs, heartbeats at 10ms; the
  run must not dispatch node 2 and the in-process cancel mark must be cleared.
  Verified it FAILS (`[start end]`) with the `r.Cancel` wiring removed.
- `orphan-sweep-fire-mirror-mock-only`: the PG integration run is now
  trigger-minted (`CreateWorkflowRunWithFire`, breaker threshold 1) and asserts
  through the real store that the fire row ends `failed` with the
  `api_restart` payload and the trigger keeps `consecutive_failures = 0`,
  `enabled = true`.

### Review round 1 (request-changes) — addressed

- `heartbeat-error-continue-untested`:
  `TestReconciler_HeartbeatErrorDoesNotStopRun` — a store wrapper fails the
  first 3 heartbeats (returning `alive=false` alongside the error, so reading
  the verdict on the error path is caught too) and then recovers; node 1 is
  held open until >3 beats have landed. Asserts both nodes dispatch, the run
  ends `succeeded`, and a vacuity guard that all errors plus a recovered beat
  happened during the live run. Born red: with the error branch's `continue`
  mapped to `r.Cancel(runID); return` it FAILS `dispatched [start], want
  [start end]`; with `continue` removed (falling through to `!alive`) it
  fails the same way.

---

## Key Decisions

- **Heartbeat lease, not a startup sweep.** The design's "mark running runs
  failed on restart" is unsafe with N active replicas: one replica's boot
  would fail its siblings' live runs. A lease ages out only runs nobody drives.
- **Fail, do not re-queue.** Re-queueing re-executes nodes whose side effects
  (agent prompts, scripts) may already have happened; the design's D3 is "no
  resume". The user (or the next cron tick) starts a fresh run.
- **5m / 30s defaults.** Ten missed heartbeats before recovery; long nodes are
  fine because the heartbeat runs beside them. `updated_at` is trigger-stamped
  on every UPDATE (`trg_workflow_runs_updated_at`), so it is a reliable lease.
- **Interaction with L1 (#2587).** Once L1's terminal guard is in, a late
  executor's status write after a sweep is refused; without it the heartbeat's
  in-process cancel still stops the node loop at the next node.

---

## Blockers

None.

---

## Tests Run

- Red: pre-fix store/engine, `go test -tags integration -run
  TestIntegration_OrphanedRunningRunIsRecovered ./api/internal/workflows/` →
  FAIL `expected "failed", actual "running"` after 10s.
- Green: same with `-race` → ok; `go test ./api/internal/workflows/
  ./pkg/workflows/` → ok; `-tags integration ./pkg/workflows/` → ok (new
  `TestFailStaleRunningRuns_OnlyStaleRunning`,
  `TestHeartbeatWorkflowRun_KeepsRunLiveUntilTerminal`); unit
  `TestReconciler_OrphanSweep_MirrorsFireWithoutAccounting`.

---

## Next Steps

- M5 TriggerFiring TLA+ story: liveness `RunEventuallyTerminal`.
- L3 (cron tick committed before the fire) is a separate PR.

---

## Files Modified

- `pkg/workflows/store.go`
- `pkg/workflows/run_orphan_sweep_test.go` (new)
- `api/internal/workflows/engine.go`
- `api/internal/workflows/engine_test.go`
- `api/internal/workflows/engine_fire_terminal_status_test.go`
- `api/internal/workflows/orphaned_run_recovery_integration_test.go` (new)
- `.github/workflows/secrets-integration.yml`
- `CHANGELOG.md`
- `worklogs/1629_2026-12-27_workflow-orphaned-run-sweep.md` (new)
