# Worklog: Retention claim shield + the phantom reap's event-wait hold

**Date:** 2026-12-30 (rebased 2026-12-31)
**Session:** tsk-thematic-cathedral-squeals: stop the worker retainer and the phantom reap from striking a claim that idles on CI
**Status:** Complete

---

## Objective

Close the chain the cluster side (worker 264) found while tracing S4a's strikes. It was still open after #2727 (reviewer event-waits):

1. `api/internal/app/board_worker_retention.go` hard-deletes the oldest
   worker sessions past 50 per workspace, with only a 1h grace floor. It
   pruned at 03:44, 04:05 and 04:36 PT on 12-30.
2. A reviewer or worker idling on CI (`board_wait{waitOn:event}`) for over
   an hour can lose its session, and the session_index row with it.
3. The resume reconcile's event-wait exemption keys on that row, so it
   lapses. The phantom reap (`pkg/board/phantom_reap.go`) had no event-wait
   consult, so it struck the live claim.

Two independent safety nets were asked for. The first is that retention
never deletes a claim-referenced session (design 0082 §12 Q8 condition 2).
The second is that the phantom reap honours an active event-wait, bounded
by EventWaitMax.

---

## Work Completed

### Retention claim shield

- `pkg/workflows/store.go`: added `workerClaimReferencedSQL`. It matches any
  task whose stage is not `done`/`failed` and that names the session as
  `assignee_session` or `implementer_session`. A raw-id match works across
  workspaces. A phrase (`short_id`) match is scoped to the project's
  target workspace.
  - `ListWorkerSessions` returns it as `WorkerSessionRow.ClaimReferenced`.
  - `IsWorkerSession` (the pre-delete re-verification) refuses it.
- `api/internal/app/board_worker_retention.go`: the retainer skips
  `ClaimReferenced` rows. A shielded row still counts toward the cap.
- Design 0082 §12 Q8 condition 2 is marked as implemented.

### Active event-wait hold in both live-lease reapers

- `pkg/board/event_wait_hold.go`: added `activeEventWaitSQL(task, boundParam)`.
  It requires `wait_on='event'` plus a `wait_declared` row younger than
  EventWaitMax. This is the ladder's clock and bound. A missing
  declaration row is never active.
- `pkg/board/phantom_reap.go`: the scan excludes active waits, and the
  guarded UPDATE re-checks this.
- `pkg/board/resume_reconcile.go`: the chain check's exemption is now:
  session still indexed OR active declared wait. It holds in both the scan
  and the write.

### TLA+ (SprintBoard IC-PW, folded onto #2727's reviewer-wait model)

- `PhantomReap(s)` is a new action for implementer claims.
- `ReviewerReap`'s dead-session leg now carries `~PhantomSheltered(s)`.
- New constant `PhantomWaitHold`.
- New properties: `NoPhantomReapWhileWaitingOnEvent` (transition) and
  `PhantomReapAfterBound` (invariant, covering both roles).
- New negatives: `NEG_PhantomReapsEventWaiter` and `NEG_PhantomHoldUnbounded`.

---

## Key Decisions

- **The chain check got the same hold as the phantom reap.** It runs right
  after the phantom reap in the same sweep. Without its own leg it would
  have struck the claim the phantom reap had just held. With only the
  phantom leg, `TestReapers_ActiveEventWaitHoldsGoneSession_ThenBoundReaps`
  is red.
- **How a gone-session waiter is released.** Its claim is released by
  whichever comes first. One is the wake's dead-subscriber verdict when the
  awaited event fires (`dead_subscriber.go` clears the wait). The other is
  the wait aging past EventWaitMax. Holding a dead holder this long costs a
  slot for that time. That is preferable to striking a healthy waiter, and
  the retention shield makes the dead-holder case rare.
- **What "non-terminal" means.** I used "stage not done/failed" rather than
  "carries a claim token", so queued or bounced rows also shield their
  identities. This is the conservative side, and it matches Q8's "any
  claim row".
- **Model scope.** The retainer is below the model's grain: `sessGone` is
  the environment's verdict, whatever deleted the session. The model's
  `Resume` remains the suspend-edge reap.

---

## Blockers

None.

---

## Tests Run

- **PG** (Postgres 16 local, `TEST_DATABASE_URL`):
  - `go test -tags integration ./pkg/board/ ./pkg/workflows/` passed.
  - `go test -tags integration ./api/internal/app/ -run Integration` passed.
- **`TestIntegration_WorkerRetentionNeverDeletesClaimReferencedSession`**:
  55 sessions against a cap of 50.
  - The raw-id in_progress holder and the phrase-form in_review implementer
    are both kept.
  - The done task's session is evicted.
  - The test is red with the predicate stubbed to FALSE.
- **Event-wait tests**, each held and then reaped once the wait is aged past
  EventWaitMax:
  - `TestPhantomReap_ActiveEventWaitHoldsGoneSession_ThenBoundReaps`
    (in_progress and in_review)
  - `TestReapers_ActiveEventWaitHoldsGoneSession_ThenBoundReaps`
  - `TestResumeReconcile_ActiveEventWaitHoldsGoneSession_ThenBoundReaps`
  - Each is red with its leg reverted.
- **`TestPhantomReap_UndeclaredEventWaitStillReaped`** passed.
- **TLC.** The full lane (`spec/tla/run-tlc-lane.sh`) passed.
  - Both new negatives fail on their pinned property, and
    `NEG_ReviewerEventWaitReaped` still does.
  - A mutation that drops only `ReviewerReap`'s shelter violates
    `NoPhantomReapWhileWaitingOnEvent` with the incident's reviewer trace.

---

## Next Steps

- None for this story. PR review and merge are done by the orchestrator.
- Possible follow-up: split the model's `sessGone` into "process gone" and
  "session deleted". That would let `Resume` model the chain check's
  session-exists hold (see the scope note on `Resume`).

---

## Files Modified

- `api/internal/app/board_worker_retention.go`
- `api/internal/app/board_worker_retention_test.go`
- `api/internal/app/board_worker_retention_integration_test.go` (new)
- `pkg/workflows/store.go`
- `pkg/board/event_wait_hold.go`
- `pkg/board/phantom_reap.go`
- `pkg/board/resume_reconcile.go`
- `pkg/board/phantom_event_wait_integration_test.go` (new)
- `design/0082_2026-12-29_board-admission-hierarchy.md`
- `spec/tla/SprintBoard.tla`
- `spec/tla/MC_SprintBoard.cfg`
- `spec/tla/NEG_EventWaitNoHold.cfg`
- `spec/tla/NEG_EventWaitUnbounded.cfg`
- `spec/tla/NEG_RefusedVerdictStrike.cfg`
- `spec/tla/NEG_VerdictBounceGated.cfg`
- `spec/tla/NEG_ReviewerEventWaitReaped.cfg`
- `spec/tla/NEG_PhantomReapsEventWaiter.cfg` (new)
- `spec/tla/NEG_PhantomHoldUnbounded.cfg` (new)
- `spec/tla/README.md`
- `spec/tla/models.tsv`
- `spec/tla/negatives.tsv`
- `CHANGELOG.md`
- `worklogs/NNNN_2026-12-30_retention-claim-shield-phantom-event-wait.md`
