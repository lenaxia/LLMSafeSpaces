# Worklog: Session anti-entropy S8 — the top-level quota counts the user's own sessions

**Date:** 2026-12-28
**Session:** Board task tsk-vibrant-sweater-blooms (session anti-entropy root cause, story S8; N7, inventory-A G1/G2/G14)
**Status:** Complete (PR #2625, review round 0 addressed)

---

## Objective

`/workspace/session-antientropy/01-root-cause.md` §5 S8:

- `CountTopLevelSessions` excludes `origin IN ('worker','routine','workflow')`;
- preserved routine sessions get a retention cap like workers;
- the quota strip shows each cap's count.

Before this, board workers (spawned parent-less) and every preserved routine
session were top-level rows, and the count filtered only on
`parent_session_id`. Up to 50 retained workers plus every PreserveAlways
routine session consumed the user's 75, so users saw 429 "delete sessions to
make room". An hourly PreserveAlways routine filled the 75 in about 3 days.
The count's own doc comment ("children/workers ride their own caps") already
described the intended semantics.

## Work completed

### Count (criterion 1)
- `database.Service.CountTopLevelSessions`: adds
  `NOT EXISTS (session_origins … origin IN ('worker','routine','workflow'))`,
  joined workspace-scoped with the `::text` cast that `ListSessionIndex` uses.
  The kind is ignored on purpose: a carrier mark is a delete in flight, never
  a user session. Manual or unmarked sessions still count, and archived ones
  still count.
- The doc comments on both interfaces and on the sessionindex wrapper are
  updated to match.

### Routine retention (criterion 2)
- New `pkg/workflows` store reads, all sharing one SQL predicate
  (`origin='routine' AND kind='session'`, live, unarchived, parent-less):
  `ListRoutineSessions`, `IsRoutineSession` (the pre-delete
  re-verification) and `ListRoutineSessionWorkspaces` (the sweep population).
- New `routineSessionRetainer` (`api/internal/app/routine_session_retention.go`).
  It mirrors the #1966 worker retainer: oldest first, only down to the cap,
  and the just-preserved session is never a candidate. It also follows the
  worker retainer's safety rules: the raw signals are re-checked, a fresh
  single-row read runs before each delete, archived rows are skipped, and rows
  inside the 1 h grace floor are skipped. Deletes go through
  `DeleteSessionAuthorized`, the #1882 core; the carrier mark's origin resolves
  to `routine`.
- Triggers:
  - `Scheduler.RetainPreserved` runs after every fire that preserves a session
    (detached, with a 2-minute bound, using the fire's pod IP);
  - a 15-minute sweep covers every workspace that holds a preserved routine
    session (the board's claim-active listing would miss routine-only
    workspaces). It skips pods with no IP.
- Config: `board.routineSessionCap` / `board.routineSessionGraceSeconds`, with
  env overrides `LLMSAFESPACES_BOARD_ROUTINESESSIONCAP` /
  `…_ROUTINESESSIONGRACESECONDS`. Defaults are 25 / 3600 s. 25 is one day of
  an hourly routine plus one, and is below the 75.

### Quota surface (criterion 3)
- `GET /workspaces/:id/session-quota` now adds `retainedWorkerSessions` /
  `maxRetainedWorkerSessions` (the #1966 cap of 50, which was never displayed
  before; G14) and `routineSessions` / `maxRoutineSessions`. The counts come
  from `Store.CountSessionClasses`, which uses the same predicates the
  retainers enforce. The caps are the retainers' own clamped caps. A count
  error degrades the surface and leaves the count out, so the strip never
  shows a silent 0.
- `SessionQuotaStrip` renders one entry per cap, for example:
  `Sessions 4/75 · Workers 3/25 · Kept workers 50/50 · Routine sessions 10/25`.
  Each entry has a tooltip. A class the server does not report is left out.

## Decisions
- **The exclusion keys on the origin mark, not on parenting the workers.**
  That is the root cause's first option. It is one WHERE clause and needs no
  backfill. Making workers parented would change tree deletes and the Workers
  folder.
- **The routine cap is per workspace, not per trigger.** This bounds the total
  the same way the worker cap does. A per-trigger cap would leave the total
  unbounded as the number of triggers grows.
- **The workflow origin is excluded but gets no new cap.** Its marks are only
  ever transient carriers today (`engine.go` DAG reconciler and the node-retry
  delete).
- **The TLA+ model (`SessionIndexReconcile.tla`, #2610) is unchanged.** S8
  does not touch the reconcile protocol (no probe, reap or tombstone
  changes). The model's `Counted` is about real versus ghost rows, which this
  story does not alter.

## Tests
- `count_session_index_origin_integration_test.go` (database, integration):
  3 user sessions, 1 manual-marked session, 50 workers (1 archived),
  10 preserved routine sessions and 2 carriers give a count of 4. It is RED
  on the old query (`expected 4, actual 66`) and GREEN with the fix.
- `routine_session_quota_integration_test.go` (app, integration): a week of
  hourly PreserveAlways fires (168) next to 50 workers and 3 user sessions.
  The top-level count is 3 after every fire, the preserved set peaks at 25 and
  settles there, and 143 sessions are deleted.
- `routine_session_retention_test.go` (unit): oldest-first down to the cap;
  refusals (non-routine, parented, archived, keep id, grace floor, failed
  re-verification); default clamps; the week-long hourly simulation.
- `engine_routine_retention_hook_test.go`: a preserved fire calls the hook
  with (workspace, pod IP, keep id) and a bounded context. PreserveNever does
  not call it.
- `store_integration_test.go`: the routine projection, the re-verification,
  the sweep population, and `CountSessionClasses` agreeing with
  `ListWorkerSessions`.
- `proxy_quota_test.go`: the class legs present, degraded on error, and
  absent when unwired.
- `config_test.go`: the env overrides.
- `SessionQuotaStrip.test.tsx`: each cap's count, an unreported class left
  out, and a degraded class showing its cap alone.

## Blockers
- None for S8.
- Observed while addressing review round 0: `go test ./tests/ghaworkflows/`
  fails on `origin/main` itself
  (`TestSecretsIntegrationPathGate_EveryPGStoreHandlerRunsTheLane`:
  `api/internal/handlers/admin_workspace_defaults_test.go`, added by #2580,
  imports a PG-backed store but the path gate skips `_test.go` handlers).
  Not touched by this PR; reported to the orchestrator.

## Tests Run
Run on head `9c0ff4fcc` (attempt 1, then independently re-run by the round-0
reviewer against Postgres 16 via the testharness). Round 1 changes only the
workflow file and this worklog; CI re-executes every leg below on the new head.
- `go build ./... && go vet ./api/... ./pkg/workflows/...` — clean.
- `go test -count=1 -run TestRoutineRetention ./api/internal/app/` — PASS.
- `go test -count=1 -run 'TestExecuteRoutine_Preserve' ./api/internal/workflows/` — PASS.
- `go test -count=1 -run TestSessionQuotaHandler ./api/internal/handlers/` — PASS.
- `go test -count=1 ./api/internal/config/` — PASS.
- `go test -tags=integration -count=1 -run TestIntegration_CountTopLevelSessions_ExcludesWorkerRoutineWorkflowOrigins ./api/internal/services/database/`
  — RED on the old query (`expected 4, actual 66`), PASS with the fix.
- `go test -tags=integration -count=1 -run TestStoreIntegrationSuite -testify.m TestListRoutineSessions_IsRoutineSession_CountSessionClasses ./pkg/workflows/` — PASS.
- `go test -tags=integration -count=1 -run TestIntegration_HourlyPreserveAlwaysRoutineCannotExhaustTopLevelQuota ./api/internal/app/`
  — PASS (~0.8 s). Round 1 wires it into `secrets-integration.yml` as its
  own step, so CI now executes it.
- `npx vitest run src/components/session/SessionQuotaStrip.test.tsx` (frontend) — 8/8 PASS.
- Round 1: `go test -count=1 ./tests/ghaworkflows/` — one failure, pre-existing
  on `origin/main` (see Blockers); no workflow-shape pin failed on the new step.

## Next Steps
- Orchestrator merges once the PR is approved with CI green.
- Follow-ups belong to other stories: unlinked children (S7) and
  kept-for-operator ghosts (S5) still count toward the 75.

## Files Modified
- `api/internal/services/database/database.go` — origin exclusion in `CountTopLevelSessions`.
- `api/internal/interfaces/interfaces.go`, `api/internal/services/sessionindex/service.go` — doc comments.
- `pkg/workflows/store.go` — `ListRoutineSessions`, `IsRoutineSession`, `ListRoutineSessionWorkspaces`, `CountSessionClasses`.
- `api/internal/app/routine_session_retention.go`, `api/internal/app/app.go` — retainer, on-preserve hook, 15-min sweep.
- `api/internal/workflows/engine.go` — `RetainPreserved` hook after a preserving fire.
- `api/internal/config/config.go` — `routineSessionCap` / `routineSessionGraceSeconds`.
- `api/internal/handlers/proxy.go` — session-quota payload class legs.
- `frontend/src/api/workspaces.ts`, `frontend/src/components/session/SessionQuotaStrip.tsx` — one entry per cap.
- `.github/workflows/secrets-integration.yml` — the criterion-2 integration pin step.
- Tests: `count_session_index_origin_integration_test.go`, `routine_session_quota_integration_test.go`,
  `routine_session_retention_test.go`, `engine_routine_retention_hook_test.go`,
  `store_integration_test.go`, `proxy_quota_test.go`, `config_test.go`, `SessionQuotaStrip.test.tsx`.
