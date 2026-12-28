# Worklog: Session anti-entropy S8 — the top-level quota counts the user's own sessions

**Date:** 2026-12-28
**Session:** Board task tsk-vibrant-sweater-blooms (session anti-entropy root cause, story S8; N7, inventory-A G1/G2/G14)
**Status:** Complete (PR open, awaiting review)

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
