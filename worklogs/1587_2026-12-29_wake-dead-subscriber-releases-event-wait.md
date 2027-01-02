# Worklog: a dead wake subscriber releases its claims' event-waits (#2699 review residual)

**Date:** 2026-12-29
**Task:** tsk-mild-signal-types
**Status:** Complete (PR open)

## Objective
Since #2699 the stale-lease chain check holds an event-waiting claim while its assignee session has a live `session_index` row. If the row outlives the harness session, the wake's POST gets a 404 and the wake drops the subscriber, but `wait_on='event'` stays set, so the claim and its worker slot are held until `EventWaitMax` (24h). Fix that, and add the two ALSO items (the tombstone filter in `boardPhraseLookupFor`, and a pin for the chain check's own `deleted_at` branch).

## Work Completed
- `pkg/board/dead_subscriber.go`: `Service.DropDeadSubscriber(ws, subscriber)` runs in one transaction. It drops the subscriber's every board edge and clears every active event-wait (`wait_on='event'`, not flagged, live claim, `in_progress`/`in_review`) held by that session in that workspace. The session can be the assignee by raw id or by a phrase the index maps to it, tombstoned rows included. Each clear is audited as `wait_cleared {cleared: subscriber_dead, subscriber, assignee}` and published after commit.
- `api/internal/app/board_wake_worker.go`: the wake DB seam's `DeleteSubscriberEdges` is replaced by `DropDeadSubscriber` (wired to the engine in `app.go`; a nil engine falls back to dropping edges only). Resolve errors are now classified: a registry miss (the new typed `boardSessionRefMissError`) counts as dead, while a registry lookup error is transient and takes the bounded retry. Before this change every resolve error was treated as dead.
- `api/internal/app/board_worker_comms.go`: `boardPhraseLookupFor` filters `deleted_at IS NULL`, so a tombstoned phrase is a miss and the subscriber is declared dead before any POST.

## Key Decisions
- **Clear the wait, don't reap.** The chain check stays the only writer that reaps (failure accounting, cooldown, LeaseEvent, slot-state log all unchanged). Clearing is fail-safe because it removes only the hold. A session that is actually alive keeps its claim through the chain check's own live-process evidence, and a lapsed lease goes down the normal ladder. The wake's verdict never reaps by itself.
- Only provable verdicts clear the wait: an index miss, `agent.ErrSessionNotFound`, or HTTP 404/410 (`isProvablyDeadSession`). 5xx, transport errors and registry outages keep the wait.
- **TLA+:** the model never gained the hold (one `sessGone` bit), so there is no transition to add. The scope notes in `SprintBoard.tla` and `spec/tla/README.md` now name the release too, along with its PG pins.
- **The chain check's `deleted_at` branch is reachable** by widening the phantom arm's grace (its `PhantomReapGrace` config seam) past the row's mint age. That pin is `TestResumeReconcile_TombstonedEventWaiterReapedByChainCheck`.

## Tests Run
Local PG 16 (`TEST_DATABASE_URL`, port 5447) + miniredis:
- `TestBoardSuite/TestDropDeadSubscriber_ReleasesEventWaitThenChainCheckReaps`: the event-waits start out held. After the drop, only the dead session's wait is cleared (raw-id and phrase holders) and it is audited. The drop is idempotent. The next sweep's `ResumeReaps==1` with `PhantomReaps==0`, and the bystander stays held.
- `TestBoardSuite/TestDropDeadSubscriber_WrongWorkspaceAndUserWaitUntouched`.
- `TestBoardSuite/TestResumeReconcile_TombstonedEventWaiterReapedByChainCheck`.
- `TestIntegrationBoardWakeDeadSubscriberReleasesEventWait` (api/internal/app, integration): drives the real wake worker `deliver` with the production phrase resolution. A harness 404 clears the wait and the next sweep reaps the claim. A 503 and a dial error keep the wait and the claim, and both attempts are booked. A tombstoned phrase resolves to a miss and the subscriber is declared dead with zero POSTs.
- `TestBoardWake_ResolveOutageIsNotDeadButMissIs` (unit).
- Born red: with the clear disabled, the lookup filter removed, and the chain check's `deleted_at` predicate removed, these pins fail (4 subtests); they pass once the fix is restored.
- `go test ./api/internal/app/` (unit), the app integration subset (`Phrase|WakeDead|BoardSubWake`), and the full `TestBoardSuite` integration run: green.

## Files Modified
- `pkg/board/dead_subscriber.go` (new), `pkg/board/resume_reconcile.go`, `pkg/board/event_wait_hold.go` (docs)
- `pkg/board/resume_reconcile_integration_test.go`
- `api/internal/app/board_wake_worker.go`, `board_worker_comms.go`, `app.go`
- `api/internal/app/board_wake_dead_subscriber_integration_test.go` (new), `board_wake_dead_subscriber_test.go` (new), `board_subscription_matcher_test.go`, `board_sub_wake_e2e_integration_test.go`
- `spec/tla/SprintBoard.tla`, `spec/tla/README.md`, `CHANGELOG.md`
