# Worklog: trigger gate scripts send directly; disabledReason (parts B+C)

Task `tsk-junior-henna-wounds`, 2026-12-30. PR #2728, stacked on #2726 (the
workspace orchestrator pointer).

## Decisions

1. **`send` is valid only with `proceed: false`.** `proceed: true` with
   `send` is an invalid gate return and fails closed, so it is never
   ambiguous whether the LLM turn also runs.
2. **Delivery rides the board's platform→session V1 path**
   (`deliverBoardTextV1` with the fast-fail window): a busy target queues
   the message, and the trigger runs no agent node.
3. **Resolution is scoped to the trigger's workspace**: the session index,
   tombstones and the orchestrator pointer, after the existing fire-time
   ownership backstop. `role:orchestrator` reads the pointer at delivery.
4. **Permanent vs temporary.**
   - Permanent: a tombstoned session; a short name or name that never
     resolves; an unindexed raw id the harness reports gone; a delivery-time
     not-found; a gone workspace. The fire fails and the trigger is disabled
     at once with `disabledReason`.
   - Temporary: `orchestrator_pending`, `destination_unresolved`,
     `delivery_failed`, `gate_send_unavailable`. The trigger stays enabled,
     and these still count toward the existing breaker.
   - `role:orchestrator` never disables a trigger.
5. **The delivery-time not-found is disambiguated by the typed by-id probe.**
   opencode 1.x's V1 prompt route deliberately doesn't type its 404 (a
   prompt 404 can mean something else), while `GetSession` is typed on every
   harness arm. An untyped delivery error, followed by a probe answering
   Gone, is permanent.
6. **The breaker's own auto-disable records `consecutive_failures`**, and
   re-enabling a trigger clears the reason (migration 000078).

## Validation

- The parser rules.
- 16 engine scenarios, each asserting zero agent-node dispatches.
- The app seams, including the real directory adapter against Postgres.
- The REST `disabledReason`, and the store's persist and clear against
  Postgres.
- The TriggersPage badge.
- The gate-docs drift test, with the two doc copies kept byte-identical.
