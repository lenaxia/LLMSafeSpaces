# Worklog — a user's Stop is remembered: the stop latch and the post-Stop resume hold

Lane: `tsk-spatial-coach-picnics`. Found 2026-12-30 by the cluster side
(worker 267) in workspace 9e2704ef, session pallid-stallion-dines.

## What happened

- 09:33:09 PT: the owner pressed Stop. `sessionstate/actions.go` (W1, #2572)
  waits up to 3 s for the session admission lock. The lock was held by an
  admission, so the stop was refused 502 ("a turn is being admitted for this
  session; retry the stop"). The frontend shows nothing on a 502 (only 409
  gets a notice), and nothing remembered the stop.
- 09:33:13 PT: the pi turn-resume scan (`turn_resume_pi.go`) classified the
  session tail as interrupted (no abort marker, because no abort happened)
  and the live status as not busy. It fired the resume prompt, a turn that
  ran until 12:17 PT.

## Fix

- `sessionstate/stop_intent.go` (new): per-session stop memory under `a.mu`.
  - Every USER/UNSPECIFIED Act interrupt stamps `stoppedAt`.
  - A turn-conditional user stop that times out on the lock goes to
    `latchUserStop`: if the named turn is in flight, abort it now (no lock,
    like Force Stop). If another turn is in flight, 409 stale as before. If
    nothing is in flight, latch it. `applyHarnessEventLocked` calls
    `applyStopLatchLocked` on busy-rising, which fires the abort once and
    consumes the latch. The latch window is 5 min.
  - `UserStopHold(sid, who)` is true while a latch is pending or within
    10 min of the last user stop. It logs once per stop.
  - Cleared by a Deliver whose entry the ledger has never seen (a re-arm of
    a pre-stop entry does not count) or by an Act send.
- Both supervisors take a `userStopHold` func (wired in `sidecar_mode.go`
  and `main.go`). pi checks it in the scan and again at fire time. A held
  interrupted tail is memoed clean at its mtime, so the end of the window
  cannot resurrect the stopped turn. opencode checks it in
  `resumeWithIDCtx`, which covers runtime and boot replay.
- Frontend: `QueueSection` shows "Waiting for the running turn" on pending
  entries the outbox lists as `blockedByInFlight` (#1019 D, already on the
  wire, previously ignored by the UI).

## Opencode parity

Same hole. A refused stop lands no `session.error` or
`execution.interrupted`, so the abort-marker clock never sees it. The
window is smaller (2.x admission holds the lock for milliseconds), but V1
admission is synchronous. It is fixed the same way, with the same authority
hold.

## Coordination with the P1 abort-loss story (tsk-level-seasoning-seizes)

No overlap. P1 owns what happens to messages pi has queued when a turn is
aborted (held admissions, the abort's drain and re-queue). This change only
decides when an abort fires and when auto-resume may fire. The latched abort
goes through the same actor `Abort`, so P1's guarantees apply to it
unchanged. The frontend Stop still clears pending outbox pills
(`queue.clearAll`, unchanged). Entries already delivering are not deletable
(503) and still send.

## Limits

- The stop memory is in-memory: an agentd restart forgets it. A stop that
  became an abort leaves pi's durable `stopReason: aborted` marker, which
  the classifier already honors.
- Any new delivery (owner or board) counts as a new send, because the
  delivery wire carries no origin.

## Tests

- `sessionstate/stop_intent_test.go`: stop during admission → 200, no
  abort until busy, abort on busy, one-shot, hold kept; named-live → abort
  now; stale → 409; admin → still 502; window expiry; latch expiry; new
  send clears (a re-arm does not); Act send clears.
- `turn_resume_stop_hold_test.go`: pi stub (suppressed, stays settled,
  new write resumable); pi end to end via the real authority and Act
  (red without the hold); opencode hold.
- Frontend: `useMessageQueue.test.ts`, `QueueSection.test.tsx`.
- Pre-existing failures also seen on origin/main in this environment:
  `TestPiRefreshEnv_AppliesDeltaToChildEnv`,
  `TestSupervisePiSubprocess_GracefulShutdown`,
  `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce`.
