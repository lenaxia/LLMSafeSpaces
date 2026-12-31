# Worklog: a reviewer's fail verdict re-queues the story to backlog

**Date:** 2026-12-30
**Session:** Board task `tsk-torrid-pulley-types` (owner decision 2026-12-30; cluster-side review's six required additions adopted).
**Status:** Complete (PR open; CI pending)

---

## Objective

Owner: "why doesn't it go back to the backlog? It'd be picked up almost immediately again since it has no blockers, and we can even prioritize requeued stories. That would simplify that whole case away." On main after #2720 a fail verdict ran `moveStageTx(in_review → in_progress, verdictBounce=true)`, whose implementer claim was exempt from the slot gate, so a project could run over `worker_slots`, and design 0082 needed a continuation admission class (M4/M5) with 2× project bounds to account for it.

## Work Completed

- **Requeue (`pkg/board/requeue.go`).** `verdictRequeueTx` (fail verdict) and `requeueStoryTx` (shared with RC2's closed-unmerged drift re-entry) end the reviewer's claim and move the row in_review → backlog in one guarded write. They keep `implementer_session`, stamp `requeued_at`, increment `review_rounds`, and poke the drive. Nothing is minted, so nothing is gated and nothing is exempt. `moveStageTx` loses its `verdictBounce` parameter; the manager bounce (a drag or a token-less `board_move_stage`) stays and stays gated.
- **Ordering, not priority (`engine.go` `candidateSQL`).** `ORDER BY (t.requeued_at IS NULL), COALESCE(t.requeued_at, t.created_at), t.id`: re-queued rows first, FIFO among them, inside one project's candidate selection. `eligibleProjectsSQL` (cross-project fair share) is unchanged. #1747 / design 0082 Q7 stand; the code comment says so.
- **One claim mint (`claimMintSQL`).** `claimOnce` and `TaskStart` share it. A re-queued row's claim consumes no attempt (`claim_incremented_attempts=false`) and clears `requeued_at`. TaskStart's attempts-cap escalation skips re-queued rows (the review-round cap bounds them).
- **Affinity (`implementerAffinity`, `dispatchClaim`).** A re-queued claim is stamped for the previous implementer and re-dispatched (`redispatchBounce`, latest fail findings first) unless the session is provably gone: death mark, archive marker, the 000073 tombstone (the #1966 retainer's reap), the record seam, or the live-truth seam reporting it gone. Otherwise, or if the re-dispatch fails, it spawns fresh. It never waits. `bounceImplementerGone` became `implementerGone` (archive + tombstone added); the dead-implementer fallback block in the bounce arm is deleted, and the manager bounce uses the same affinity rule.
- **Review-round cap.** `EngineConfig.ReviewRoundCap` (default 5; `board.reviewRoundCap` → `LLMSAFESPACES_BOARD_REVIEWROUNDCAP`). The fail verdict that reaches the cap lands the story `failed`, `pending_origin='escalated'`, with an `escalate` event (`reason=review_round_cap`, "review-round cap reached"). `rearm` and the pending-exit reclaim reset `review_rounds`.
- **Idle before the seat is released (`haltRunningImplementer`).** If the busy seam reports the implementer mid-turn, the verdict applies the pause-mode abort (`agent.WithPauseAbort`; pi's `Abort` does not re-queue drained steering in that mode) and then HALT, before the row moves. Only positive mid-turn evidence triggers it, so it never attaches to (or spawns) a non-live pi child.
- **Review round 1 (PR #2730).** The drive's attempts-cap escalation now exempts a re-queued candidate, matching TaskStart, so the attempts cap never ends a review loop. A re-queued claim's audit event id carries the review round (`claimEventID`): its claim mints no attempt, so the old task+attempts id repeated the earlier claim's id and `ON CONFLICT DO NOTHING` dropped the event. Pinned by `TestVerdictRequeue_AttemptsCapRequeuedClaimGranted`, red on each half reverted.
- **Charter.** `RenderVerdictChain` leads with "LATEST REVIEW FAILED … fix them first" and the latest applied fail's findings, for both the re-dispatch turn and a fresh spawn's charter.
- **Accounting.** No `failure_count` increment, no #1813 overlay write, no attempt. #2720's no-strike for refused verdicts and the refusal reporting are unchanged.
- **Slot panel.** `verdict_bounces` and `verdictBounceClaimWhere` are removed; `slotGateCondition` is back to `in_use ≤ worker_slots`.
- **Migration `000074_board_fail_requeue`** (api + helm copies): `tasks.requeued_at`, `tasks.review_rounds`. No backfill.
- **Design 0082** (§1.3.5, §1.4, §3, §4.1, §4.2, §4.3, §4.4.3-4, §4.6-4.8, §6, §7, §8.1, §8.2, §11, §12 items 3-4, new §13.7): M4 and M5 leave the continuation class, M7 is the only continuation; the bounds become project `worker_slots`, owner `C_O + reserve + P`, instance `C_I + P`; rules 1-3, `continuation_credit`, `continuation_pending_at`, `continuation_pending`, `OneContinuationPerAdmission`, `BounceEventuallyLands`, `NEG_BounceGated` and test 9 are removed. §12 item 3 notes that a re-queued story goes through `Admit` with no reserve unless a human acts, and that Q3's worker-declared-wait gap is unchanged.
- **TLA+.** `SprintBoard.tla`: `FailRequeue` (in_review → backlog) and `RoundCapTerminus` replace `FailBounce`/`FailRefused`/`FailTerminus`; `rounds`, `requeuedAt`, `RequeueClaimable`, `ReviewRoundCap`; `EngineClaim` picks the `OrderedBefore`-least candidate; `RequeuePriority` (action property) and `RequeuedEventuallyRepicked` (liveness, on its own 2-story config `MC_SprintBoardRequeue`, because the per-story liveness branches pushed the 3-story model past the lane's 600 s wall clock). Born-red `NEG_RequeueNeverRepicked`. `NEG_VerdictBounceGated` and `BounceOvershootBounded` are deleted. New `RequeueFairness.tla` checks both directions on a clock-free model where the requeue loop is a real cycle (born-red `NEG_RequeueUncapped`: without the cap a failing story loops ahead of a never-started one forever). `FailureAccounting.tla`: `Bounce` → `Requeue`.

## Key Decisions

- The manager bounce stays: it is a human-surface move with its own gate and loud 409. Only the verdict and the drift re-entry re-queue.
- A drift re-entry counts as a review round (same cap), as the review asked ("the same ordering key, cap and affinity").
- A paused row re-queues on a fail verdict (its paused flag keeps it out of candidacy until resume); a pending_input row refuses, as before.
- `MC_SprintBoard` keeps `RequeuePriority` (an action property, cheap) and drops the liveness check to `MC_SprintBoardRequeue`, keeping the main model within the lane's wall clock.
- Migration number 000074 is contended by four open PRs (#2709, #2717, #2723, #2726); whichever merges later renumbers.

## Tests Run

- PG 15 (local, migrated to 000074), `TestBoardSuite` (full, 145 s) passes, including the new `TestVerdictRequeue_*` pins:
  - `AtCapToBacklogThenNextPickResumesImplementer`: project at 1/1, fail verdict → backlog, claim ended, failure_count 0, attempts unchanged, in_use 1/1, SlotGate OK, no candidate while full; when the holder completes, the re-queued story is picked ahead of an older never-started one, stamped for the same implementer, re-dispatched (no fresh spawn), with "LATEST REVIEW FAILED" and the finding in the turn; the never-started story is next.
  - `FIFOAmongRequeuedAheadOfNeverStarted`, `GoneImplementerFallsBackToFreshSpawn`, `ReviewRoundCapFailsForAHuman`, `RunningImplementerPauseAbortThenHalt`.
  - Updated: KILL-TEST 22 (RC2 closed-unmerged requeues), the suspend drift pin, the verdict refusal and bounce pins.
- `go test -tags integration ./api/internal/app/ -run 'Board|Verdict|Bounce'` passes (the phrase-form production wiring now re-dispatches on the next claim).
- Unit: `pkg/board/...`, `pkg/agent/...`, `pkg/mcp/...`, `api/internal/config/...`, `api/internal/handlers`, `helm/...`, `spec/tla`, `cmd/workspace-agentd`, `pkg/lint/...` pass. `golangci-lint` 0 issues; `make repolint` passes.
- `spec/tla/run-tlc-lane.sh`: see the PR description for the lane result.
