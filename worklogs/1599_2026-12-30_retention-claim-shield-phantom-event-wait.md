# Worklog: Retention claim shield + the phantom reap's event-wait hold

**Date:** 2026-12-30 (revised 2026-12-31)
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
- `worklogs/1599_2026-12-30_retention-claim-shield-phantom-event-wait.md`

---

## Revision (2026-12-31): no hold for a gone session, no strike instead

The review bounced the PR. Main had gained #2727 (reviewer event-waits),
whose model reaps a dead reviewer session "whether or not it waits". The
orchestrator then decided the design:

- A claim whose session is definitively gone is NOT held to EventWaitMax.
  Nobody can finish it, so a hold only stalls the story for a day.
- Part 1, the retention claim shield, is the primary fix. It is unchanged.
- Part 2 changes. When the phantom reap or the chain check finds a claim
  whose session is gone while its declared event-wait is still active, it
  releases the claim and re-queues the story without a strike. The reason
  is `session_lost_while_waiting`, and the log says "session lost while
  waiting on <wait_reason>". A gone session without an active wait keeps
  today's strike.

### Work Completed

- The holds were reverted. `phantom_reap.go` and `resume_reconcile.go` are
  back to main's scan and write predicates.
- `eventWaitActiveTx` (`event_wait_hold.go`) reads `activeEventWaitSQL` under
  the reaper's row lock. `noStrike = answered || waiting` feeds the existing
  strike-exempt accounting helpers.
- New reason `ReclaimReasonSessionLostWhileWaiting` (`lease_events.go`). The
  audit payload carries `waiting_on` and a `detail` field.
- **SprintBoard model.**
  - `PhantomReap(s)` reaps a dead-session implementer claim, with a strike
    unless its wait is active. It is gated by `PhantomLossNoStrike`.
  - `ReviewerReap`'s dead-session strike carries the same exemption, gated
    by `ReviewerLossNoStrike`.
  - New property: `NoStrikeForReapWhileWaitingOnEvent`.
  - New negatives: `NEG_PhantomReapStrikesEventWaiter` and the reviewer twin
    `NEG_ReviewerReapStrikesEventWaiter`. `NEG_PhantomReapsEventWaiter` and
    `NEG_PhantomHoldUnbounded` are removed, since there is no hold to bound.
- Merged origin/main normally rather than force-pushing a rebase.
- The worklog was reformatted to the README-LLM template.

### Tests Run

- **PG.** `go test -tags integration ./pkg/board/ ./pkg/workflows/` passed,
  and so did `./api/internal/app/ -run Integration`.
  - New tests:
    - `TestPhantomReap_GoneSessionActiveWait_ReleasedWithoutStrike` (also
      checks that the story re-queues to backlog)
    - `TestPhantomReap_GoneSessionExpiredWait_Strikes`
    - `TestPhantomReap_GoneSessionNoWait_Strikes`
    - `TestPhantomReap_GoneSessionUndeclaredWait_Strikes`
    - `TestReapers_GoneSessionActiveWait_ReleasedOnceWithoutStrike`
    - `TestResumeReconcile_GoneSessionActiveWait_ReleasedWithoutStrike`
    - `TestReviewerEventWait_GoneSession_ReleasedWithoutStrike` (the
      incident's reviewer shape)
  - With `noStrike` reduced to `answered`, the four release tests are red.
- **TLC.** `MC_SprintBoard` is clean at 1,003,727 distinct states. The
  pruned count is 880,612, within the 1,530,000 allowance.
  - Both new negatives fail on `NoStrikeForReapWhileWaitingOnEvent`.
    `NEG_ReviewerEventWaitReaped` and `NEG_EventWaitNoHold` still fail as
    pinned.
- **Runtime.** These are the lane's exact flags (1 worker, `-coverage 1`),
  run side by side on this arm64 host: main's model 790 s, this model
  946 s.
  - Both exceed the local 600 s guard, and main's does too.
  - CI ran main's model in 398 s, so the estimate on CI is about 475 s.
  - The per-model budget story tsk-swarthy-cyclone-verifies may not have
    merged yet.

### Files Modified (revision)

- `pkg/board/phantom_reap.go`, `pkg/board/resume_reconcile.go`,
  `pkg/board/event_wait_hold.go`, `pkg/board/lease_events.go`
- `pkg/board/phantom_event_wait_integration_test.go`
- `spec/tla/SprintBoard.tla`, `spec/tla/MC_SprintBoard.cfg`, every
  SprintBoard `NEG_*.cfg`, `spec/tla/NEG_PhantomReapStrikesEventWaiter.cfg`
  (new), `spec/tla/NEG_ReviewerReapStrikesEventWaiter.cfg` (new),
  `spec/tla/models.tsv`, `spec/tla/negatives.tsv`, `spec/tla/README.md`
- `CHANGELOG.md`, `design/0082_2026-12-29_board-admission-hierarchy.md`

---

## Revision (2026-12-31, second round): lock the wait read; merge #2730

### Work Completed

- **Review finding `eventwait-read-unlocked-in-progress`.**
  - The bug: for an in_progress victim, `verdictAnsweredTx` takes no lock (its
    SQL is guarded on `stage='in_review'`), and the wait read was a plain
    SELECT. A `board_wait` committing between that read and the guarded
    UPDATE was missed, and the strike was charged.
  - `eventWaitActiveTx` now locks the task row (`SELECT 1 … FOR UPDATE`) for
    every stage first, then reads the wait in a separate statement.
  - Why separate: under READ COMMITTED that statement takes a fresh
    snapshot, so it sees both the committed `wait_on` and its
    `wait_declared` row. A single `FOR UPDATE` statement would evaluate the
    `board_events` subquery against the pre-wait snapshot.
- **Merged origin/main**, bringing in #2737 (per-config TLC budgets and
  `-workers auto`) and #2730 (fail-verdict requeue). Conflict changes:
  - `NEG_VerdictBounceGated` is removed upstream.
  - `PhantomReap` carries the new `rounds` and `requeuedAt` variables.
  - The new `MC_SprintBoardRequeue` and `NEG_RequeueNeverRepicked` configs
    get both no-strike constants.

### Tests Run

- **Race window:** `TestPhantomReap_WaitCommittedInReadToWriteWindow_NoStrike`
  holds a concurrent declaration (`wait_on` plus `wait_declared`) on the row,
  starts the sweep, and commits mid-sweep. The release then costs no strike.
  The test is red with the lock statement removed.
- **TLC, lane flags** (`-coverage 1`, `-workers auto`):
  - `MC_SprintBoard`: 1,051,566 distinct states, 558,575 pruned, 1,218 s.
  - `MC_SprintBoardRequeue`: 132,934 distinct states, 53,068 pruned.
