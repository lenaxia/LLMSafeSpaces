# Worklog: tsk-basic-abbey-rambles — every Stop outcome is visible; a failed stop never clears the queue

**Date:** 2026-12-31
**Session:** Branch `fix/ui-stop-outcomes`
**Status:** Complete (awaiting review/CI)

---

## Objective

On 2026-12-31 at 00:17 PT the owner of workspace 9e2704ef (session
pallid-stallion-dines) pressed Stop eight times. Each press got a 502: "a turn
is being admitted for this session; retry the stop". There were two bugs in
`ChatPage.tsx`:
1. Only a 409 was shown, so any other failure was swallowed. Nothing fell back
   to an unconditional stop.
2. `onAbort` called `queue.clearAll()` even when the stop failed, which
   deleted the queued messages.

## Work Completed

- **ABI:** added `InterruptResult.latched`. agentd's `latchUserStop` sets it
  in the latch branch only: nothing was in flight, so the admitted turn is
  aborted as it goes live. An executed stop leaves it false.
- **API (`AbortSession`):** a latched result returns `202 {"latched":true}`.
  An executed stop still returns 204. Added the request body, 202 and 409 to
  `sdks/openapi.yaml`.
- **Frontend:**
  - `runStop` in `ChatPage.tsx` replaces the inline `onAbort`, and the header
    Force Stop uses it as well.
  - A conditional stop that fails retryably (5xx, 429, or a network error) is
    retried once with no precondition. The unconditional stop never waits on
    the admission lock (`actions.go` W1). A 409 is not retried, because 0081
    §3A says a stale view must never stop the next turn; Force stop is offered
    instead.
  - A sequence ref keeps a late response from overwriting a newer outcome or
    leaking across a session switch.
  - `StopOutcomeBanner` (new) has these states: stopping, stopped, latched,
    stale, retryable (with Retry stop and Force stop) and error. The Force
    stop button appears when the failed attempt was conditional only.
  - The queue is cleared only when the user picked **Stop and discard queued
    messages**, and only after the stop succeeds or is latched. A retry keeps
    that choice. `QueueSection` shows the choice while a turn runs and the
    queue is not empty, together with "Stop keeps queued messages — they run
    after the turn stops."

## Key Decisions

- The 409 is not retried automatically. Doing so would undo design 0081 §3A.
  The task's "or offer it" is met by the Force stop button.
- The latched state needs a server signal, because a 200 or 204 alone cannot
  tell it from an executed stop. The new proto field is additive (wire
  compatible), and the HTTP 204 contract is unchanged for executed stops.

## Tests

- `ChatPage.stopPrecondition.test.tsx`: stopped; latched; a conditional 502
  falls back to a single unconditional stop; a persistent 502 shows an alert
  with Retry stop that works; a network failure can be retried; a 400 shows
  the error and Force stop; Dismiss works; a 409 shows Force stop and makes no
  automatic retry.
- `ChatPage.queue.test.tsx`: Stop keeps the queue and says so; a failed stop
  leaves the queue intact; a failed "Stop and discard" also keeps it, and a
  retry that succeeds then clears it; an explicit discard clears it.
- `QueueSection.test.tsx`: the discard choice appears only while a turn runs.
- `ChatPage.test.tsx`: the header Force Stop shows its failure in the banner.
- Go: `TestStopLatch_ResultSaysLatchedOnlyWhenLatched` (agentd) and
  `TestSessionsAct_AbortSession_LatchedIs202` (API).

## Files Modified

`pkg/abi/llmsafespaces/abi/v1/action.proto` and the regenerated
`pkg/abi/v1/action.pb.go` and `frontend/src/abi/.../action_pb.ts`;
`cmd/workspace-agentd/sessionstate/stop_intent.go` (+test);
`api/internal/handlers/proxy_handlers.go`, `proxy_sessions_act.go` (+test);
`sdks/openapi.yaml`; `frontend/src/api/workspaces.ts`;
`frontend/src/pages/ChatPage.tsx`;
`frontend/src/components/chat/{StopOutcomeBanner,QueueSection,ChatView}.tsx`;
the tests listed above; `CHANGELOG.md`.
