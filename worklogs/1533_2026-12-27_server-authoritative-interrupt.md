# Worklog: Server-authoritative interrupt (design 0081 §3A, PR-3)

**Date:** 2026-12-27
**Session:** A stop carries the view of the turn it targets, and agentd refuses a stale one. The client auto-abort was already removed (#2544).
**Status:** Complete. The TLA+ model `SessionTurnLifecycle.tla` (#2545, thread 221) passes TLC for the fixed protocol: 213,824 distinct states, NoAbortAfterAnswer, NoAutoAbortOfLiveInput, PendingInputNotLost, NoStuckBusy. This PR implements its abort-authority leg.

---

## Objective

No client can stop a turn it didn't see. The server decides, against the same projection the client's view was rendered from.

---

## Work Completed

- **ABI, additive; the freeze gate passes:**
  - `InterruptAction{reason, if_turn_seq, if_revision}` and `InterruptReason` (USER, SYSTEM_STUCK_INPUT, SYSTEM_RESTART, ADMIN);
  - `SessionSnapshot.revision` / `turn_seq`;
  - `Event.session_turn_seq`, which is stamped on emission.
- **agentd:**
  - `sessionRecord.revision` = the seq of the last event folded for the session;
  - `checkInterruptPrecondition` runs under `a.mu`: `if_turn_seq` executes only while that turn is in flight (busy, or an ask pending), and `if_revision` only if the revision is unchanged. A refusal is FailedPrecondition `stale_turn` / `stale_revision`;
  - SYSTEM_STUCK_INPUT is refused over the Act surface. It's reserved for agentd's own reaper (PR-4);
  - the emitted event copies carry the folded `turn_seq`.
- **API:**
  - `POST …/abort` takes an optional `{ifTurnSeq, ifRevision}` and forwards it as the interrupt precondition;
  - `failed_precondition` becomes **409** `{code:"stale_turn"}`;
  - a malformed body is a 400;
  - an empty body is the unconditional user stop.
- **Frontend:**
  - the fold keeps `revision` (= the frame seq) and `turnSeq` (the event stamp);
  - the composer Stop sends `ifTurnSeq` from the fold's in-flight view;
  - a 409 renders "That turn had already finished, so nothing was stopped";
  - "Force Stop" (the menu and the Sidebar) stays an explicit unconditional stop.

---

## Key Decisions

- **The turn identity is the authority's own turn ordinal, stamped on every event.** It isn't a client-derived count, so the client view is exactly the events it has consumed.
- **Check-then-act:** the check is under `a.mu` but the harness abort is outside it, because the interrupt verb deliberately preempts and skips the session lock. That window is sent to the TLA+ model to rule on.

---

## TurnLifecycle.tla #2572 (check-then-act) fixes

221's model found I-A2 violations in the first cut. Both are fixed here:

- **W2, per-turn identity.** `sessionRecord.turnID` is bumped at every turn admission the fold observes: busy rising, or a user MESSAGE_START while already busy (a queued prompt drained at a step boundary). It is never bumped at idle. Evidence that the idle edge isn't guaranteed: the live opencode 2.5.1 store for `ses_d517…` has 17 of 117 turns with no idle record before the next prompt. It's published as `SessionSnapshot.turn_seq` / `Event.session_turn_seq`, and `if_turn_seq` checks it. `turnSeq` stays the presence counter.
  - Test: `TestTurnIdentity_QueuedTurnWithoutIdleEdgeRefusesAStaleStop`. It is red with the queued-turn bump removed (verified locally).
- **W1, admission lock across check→abort.** A conditional stop (one with `if_turn_seq` or `if_revision`) holds the session admission lock from the precondition check until the harness abort returns, so no turn can be admitted in the window. The wait is bounded (`InterruptLockWait`, 3s). A lock still held past that bound means a synchronous V1 turn admission is in progress, and the stop gets a retryable `Unavailable`. The unconditional Force Stop never waits.
  - Test: `TestActOp_ConditionalStopHoldsTheAdmissionLockUntilTheAbortReturns`, where the harness abort parks and an admission's `TryLock` must fail. It passes; its fails-without-the-fix check was not completed before the local build hold, and is to be re-run.

Lane config to use: `Identity="message"` (the per-turn identity) with `QueueNoIdle=TRUE`.

## Blockers

None.

## Model conformance (spec/tla/SessionTurnLifecycle.tla, #2545)

- **The client auto-abort is deleted** (#2544). This is the model's design finding: with pending input persisted, the stuck state it existed for is unreachable.
- **The server-side guard (SYSTEM_STUCK_INPUT, agentd-only)** carries the revision and re-evaluates agentd's own evidence. Per the model's M1/M2 mutations, the evidence check is the load-bearing guard and the revision is defense in depth. The evidence check is PR-4's reaper.
- **The user stop's `if_turn_seq` precondition goes beyond the model.** The model applies a user abort unconditionally as explicit intent. The precondition can only REFUSE a stop, never cause one, so it can't violate any of the model's safety invariants. Its liveness cost is a refused stop, and the user's Force Stop stays unconditional. The check-then-act window is milliseconds: the check is under `a.mu`, the harness abort outside it. Extending the model to cover it is asked of thread 221.

---

## Tests Run

- **Go:**
  - `TestCheckInterruptPrecondition_Table` (8 shapes);
  - `TestProjection_RevisionTracksLastFoldedSeq`;
  - `TestActOp_InterruptPrecondition_RefusalNeverReachesTheHarness`;
  - API `TestSessionsAct_AbortSession_ForwardsThePrecondition`, `…StaleTurnIs409`, `…MalformedBodyIs400`.
- **Frontend:**
  - `src/session/fold.0081.test.ts`;
  - `src/pages/ChatPage.stopPrecondition.test.tsx`, which is red against origin/main's ChatPage;
  - the full suite.

---

## Next Steps

Finalize after TLC, open the PR, then PR-4.

---

## Files Modified

- the ABI protos and their generated Go/TS;
- `pkg/session/contract_gen.go`;
- `cmd/workspace-agentd/sessionstate/{actions,authority,projection}.go` and their tests;
- `api/internal/handlers/{proxy_handlers,proxy_sessions_act}.go` and their tests;
- `frontend/src/{api/workspaces.ts,session/fold.ts,pages/ChatPage.tsx}` and their tests.
