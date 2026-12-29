# Worklog: SprintBoard.tla — the resume-time reap's event-wait hold

**Date:** 2026-12-29
**Session:** Story tsk-gusty-okra-drills. The #2699 hold in `pkg/board/resume_reconcile.go` was out of the model's reach. This story makes TLC check it.
**Status:** Complete (PR open; the orchestrator merges on approval)

---

## Objective

#2699 made the stale-lease chain check hold an event-waiting claim while its session exists (not tombstoned) in `session_index`, and reap it once the session is gone. `SprintBoard.tla` could not express this: one `sessGone` bit meant both "process gone" and "session deleted". The `Resume` scope note and README IC-SG2 recorded the gap.

## Work Completed

- `sessGone` → `procGone` (process gone; `RefreshKill` sets only this, because session-index rows survive a pod recreation) plus `sessDeleted` (session tombstoned; the new environment action `SessionDelete(s)` sets both). Every mint and every claim clear resets both.
- `ReapHeld(s) == ReapHoldsEventWait /\ WaitDeclared(s) /\ ~sessDeleted[s]` is excluded from `DeadLease`, so `Resume` keeps the claim. The predicate keys on `WaitDeclared` because production keys on `wait_on = 'event'` regardless of the deadline; `EventWaitMax` ends an over-long wait.
- `EventFires` models the event wake: when the engine is up and the session still exists, a held claim gets a live process back.
- New checks: `SessionFactsWellFormed` (invariant), `EventWaitHeldWhileSessionExists` and `DeletedSessionReaped` (transition properties on the unsuspending step).
- `NEG_ReapActiveEventWait` (`ReapHoldsEventWait = FALSE`) is born-red on `EventWaitHeldWhileSessionExists`. Trace: EngineClaim → DeclareEventWait → RefreshKill → SuspendExternal → Resume reaps the waiting claim.
- Removed the scope notes (`Resume` comment, README IC-SG2). Updated the README tables, `models.tsv` and `negatives.tsv`.

## Evidence

- `MC_SprintBoard`: green, 406,869 distinct states (was 193,089), depth 29, 207,335 pruned. Bounds raised deliberately to 530,000 / 420,000. Takes about 3 minutes on 4 workers.
- `NEG_ReapActiveEventWait`: TLC rc 13, `Action property EventWaitHeldWhileSessionExists is violated` (6-state trace).
- `spec/tla/run-tlc-lane.sh`: full local lane (see PR).
- `go test ./spec/tla/`: ok.
