# Worklog: the stale-lease chain check reaped event-waiting claims (P0)

**Date:** 2026-12-29
**Session:** orchestrator (rational-abbey-wiggles), workspace 091fa3f6
**Status:** Complete (PR open)

## Objective
Stop `rcResumeReconcile` reaping claims whose worker declared `board_wait{waitOn:event}`.

## Work Completed
- Root cause (cluster-side orchestrator, from 091fa3f6's 6 reaps after the 0.44.81 unpark): a worker declares an event-wait (ci_green/pr_merged), ends its turn and publishes `idle`. ~30 s later, past the 5-min mint grace, `rcResumeReconcile` finds no working presence and no live-set entry (board workers are never in the wsstate ACTIVE set, which is admitted only on the user proxy path), so it reaps the claim, clears the wait, charges a failure, and dispatch re-feeds it. The sibling arms (`reconciler.go` ask-loop and refresh legs) already guard `wait_on IS DISTINCT FROM 'event'`; this arm didn't.
- Added the guard to the candidate scan and to the guarded UPDATE (so a concurrent wait declaration between scan and write also holds).

## Key Decisions
- **Dead-holder posture (review r1):** an event-waiter runs no process by design, live or after a pod refresh, so process evidence can't distinguish them. The discriminator is the session: held while the assignee session exists in `session_index` (the event wake resumes it by prompting the session), reaped once the session is gone. Residual: if the wake can't deliver into a surviving session after a refresh, the wait is bounded by `EventWaitMax` (24h) and then escalates; that path is the wake-delivery layer's, not this arm's.
- **TLA+:** scope note in SprintBoard.tla and spec/tla/README.md (the single `sessGone` bit conflates 'process gone' and 'session deleted'); splitting it is a follow-up.
- An over-long wait is bounded by `EventWaitMax` (#2611), not by this arm.

## Blockers
None.

## Tests Run
- `go build ./pkg/board/`, `go vet -tags integration ./pkg/board/`: clean.
- `TestResumeReconcile_ActiveEventWaitHoldsClaim` (integration, PG lane in CI): an event-waiting claim with an idle session and an empty live set is NOT reaped, and the control (same row, no wait) IS reaped. Born red: the test-only draft PR runs without the fix.

## Next Steps
Release as 0.44.82 and unpark 091fa3f6's board.

## Files Modified
- `pkg/board/resume_reconcile.go`
- `pkg/board/resume_reconcile_integration_test.go`
- `CHANGELOG.md`
- `worklogs/1566_2026-12-29_resume-reconcile-event-wait.md`
