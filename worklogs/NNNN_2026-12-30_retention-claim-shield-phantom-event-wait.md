# Retention claim shield + the phantom reap's event-wait hold

2026-12-30 · branch `fix/retention-phantom-eventwait` · tsk-thematic-cathedral-squeals

## The chain (found by the cluster side, worker 264, tracing S4a's strikes)

1. `api/internal/app/board_worker_retention.go` hard-deletes the oldest
   worker sessions past 50 per workspace, with only a 1h grace floor (it
   pruned at 03:44, 04:05 and 04:36 PT on 12-30).
2. A reviewer or worker idling on CI (a declared `board_wait{waitOn:event}`)
   for over an hour can lose its session, and the session_index row with it.
3. The resume reconcile's event-wait exemption keys on the session still
   being in session_index, so it lapses; the phantom reap
   (`pkg/board/phantom_reap.go`) had no event-wait consult at all, so it
   struck the live claim as a phantom.

## The fix (two independent safety nets)

- **Retention claim shield** (design 0082 §12 Q8 condition 2). A session
  that a non-terminal task (stage not `done`/`failed`) names as
  `assignee_session` or `implementer_session`, by raw id or phrase, is
  never deleted, whatever its age. `ListWorkerSessions` returns the
  `ClaimReferenced` signal and the retainer refuses it. `IsWorkerSession`
  (the pre-delete re-verification) refuses it too, which covers a claim
  minted between the listing and the delete. A shielded session still counts
  toward the cap.
- **Active event-wait hold in both live-lease reapers.** A shared predicate,
  `activeEventWaitSQL` (`event_wait_hold.go`): `wait_on='event'` with a
  `wait_declared` row younger than EventWaitMax. This is the ladder's clock
  and bound, and a missing declaration row is never active. The phantom reap
  skips such a claim in its scan and re-checks in its guarded write. The
  chain check (`resume_reconcile.go`) also holds it when the session is gone.
  Without that second leg, the chain check, which runs right after the phantom
  reap in the same sweep, would strike the claim the phantom reap had just
  held. `TestReapers_ActiveEventWaitHoldsGoneSession_ThenBoundReaps` is red
  with only the phantom leg. An event-waiter whose session is gone is
  released by the first of two things. One is the wake's dead-subscriber
  verdict when the awaited event fires (`dead_subscriber.go` clears the wait).
  The other is the wait aging past EventWaitMax.

## Tests

- PG: `TestIntegration_WorkerRetentionNeverDeletesClaimReferencedSession`
  uses 55 worker sessions past a cap of 50 at the production defaults. The
  oldest is held by an in_progress claim (raw id). The second oldest is an
  in_review row's implementer (phrase form). Both are kept. The third oldest
  is named only by a done task and is evicted. The test fails with the
  predicate stubbed to FALSE.
- PG: `TestPhantomReap_ActiveEventWaitHoldsGoneSession_ThenBoundReaps` covers
  in_progress and in_review. `TestPhantomReap_UndeclaredEventWaitStillReaped`,
  `TestReapers_…` and `TestResumeReconcile_ActiveEventWaitHoldsGoneSession_ThenBoundReaps`
  each check that the claim is held, then reaped once the wait is aged past
  EventWaitMax. They fail with the respective leg reverted.
- Unit: `TestBoardWorkerRetention_ClaimReferencedWorkerIsShielded`.
- TLA+ (SprintBoard IC-PW): a new `PhantomReap` action with the
  `PhantomWaitHold` gate, plus `NoPhantomReapWhileWaitingOnEvent` and
  `PhantomReapAfterBound`. Must-fail checks: `NEG_PhantomReapsEventWaiter`
  and `NEG_PhantomHoldUnbounded`. The state space is now 586,223 distinct
  states (was 474,765), and the bound was raised to 760,000.
