# Worklog: One turn-outcome taxonomy, end to end (design 0081 §3B)

**Date:** 2026-12-27
**Session:** Design 0081 PR-2. Every failed turn now carries one code from a closed vocabulary through every layer, and the translation layers stop dropping the fields that carry the outcome.
**Status:** Complete for the translation and render layers. The `aborted_system` and `interrupted_awaiting_input` codes are **stamped** by agentd's interrupt/restart ledger in PR-4. This PR defines them, carries them, and renders them.

---

## Objective

"Turn failed: generation produced no content (empty assistant turn)" had become the label for any outcome whose real record was lost. On 2026-12-26 it covered a client abort (PR-1's incident) and a credential failure (#2534). The goals:
- define the full set of terminal outcomes;
- carry them without loss;
- label a turn empty only when the provider actually returned nothing;
- show each outcome with its own recovery action.

---

## Work Completed

### The vocabulary (`pkg/session/turnfailure.go`, `TurnOutcomeCodes`)

| Code | When it applies |
|---|---|
| `provider_error` | A provider error was observed (its verbatim reason rides) |
| `empty_completion` | **New**, split from `provider_error`: zero parts, no error record, no abort |
| `aborted` | A user stop (unchanged) |
| `aborted_system` | **New**: the platform cut the turn. Only agentd stamps it (PR-4) |
| `interrupted_awaiting_input` | **New**: the turn ended with its question still unanswered (PR-4) |

A completed turn carries no error. `AttachTurnFailure` now marks the silent zero-part shape `empty_completion`, and a shape with an observed verbatim reason `provider_error`.

### Shared fixture

`pkg/session/testdata/turn_outcomes.json` holds each code with its label and recovery hint. It's read by:
- the Go pin (`TestTurnOutcomeCodes_MatchSharedFixture`);
- the frontend pin (`src/lib/turnOutcome.test.ts`).

A code added on one side only turns the other side red.

### Field-loss audit, with what it found and fixed

- **`V2Message.error`:** PR-1, which this PR builds on.
- **The v2 idle record's `error`.** A "failed" idle record on 2.5.1 carries the provider's reason, for example `provider.auth: Missing auth credential: value`. The fold dropped it, so the zero-part step read `empty_completion`. `applyV2IdleOutcome` now takes the idle record's error. A zero-part step becomes `provider_error` with the verbatim reason, and a partial step gets the verbatim reason instead of the canonical partial text. Both the history fold (`translateV2History`) and the live send seam (`awaitTurnEndV2` → `v2TurnResult.idleError`) carry it.
- **The v2 tool state's `error`.** A failed or interrupted tool's reason ("Command interrupted by the user", "Tool execution interrupted") was dropped. It now goes to `session.ToolState.Error`, which the frontend already renders as `toolError`.
- **The mechanism:** `TestV2StoreWire_EveryKeyModeledOrDocumentedDrop` walks a sanitized key-shape capture of the live 2.5.1 store against the V2 structs. Every record and part type from a 932-message session is in the capture. The test fails on any key that is neither modeled nor in `v2DocumentedDrops`, which lists each documented drop with its reason. I verified it fails with `[message.error part.state.error]` when those fields are unmodeled.

### Frontend

- **`src/lib/turnOutcome.ts` is the one outcome table**, with a label and a recovery hint per code. An unknown code renders as "Turn failed" with no hint.
- **`MessageBubble`'s `TurnFailureMarker`** renders the table's label and its hint (`data-testid="turn-failure-hint"`), and carries `data-outcome`. "Turn aborted" becomes "Stopped", and the empty completion reads "The model returned no content".
- **`transformHistory`'s last-line zero-part marker** is now `empty_completion`.

---

## Key Decisions

- **The codes stay strings on the existing `Error{code,message}` envelope. There is no proto change.** agentd → ABI (`abiv1.Error`) → API (`proxy_sessions_act.go`) → the frontend already carry `code` verbatim at every hop. The loss was in the translations, not the envelope.
- **Who aborted is not inferred in translation.** A v2 `aborted` record stays `aborted` until agentd's ledger (PR-4) restamps platform cuts as `aborted_system`.
- **The breaker is unaffected.** `board_generation_breaker` keys on per-turn part counts and error text, not on the code.
- **The session-level `ERROR` event** (`ChatPage` `EventType.ERROR` → `sessionErrorText`) is a session notice, not a turn outcome. It's left as-is.

---

## Blockers

None.

---

## Tests Run

- **Review round 1** (CHANGES_REQUESTED, all three fixed):
  - the branch carried cherry-pick residue of #2540 (a duplicate CHANGELOG `[0.44.78]` block and a duplicate worklog). I rebuilt it as one commit on main, so this PR touches no CHANGELOG;
  - the live send-seam carry of the idle error had no test. `TestAdapterSendV2_IdleErrorRidesTheSend` now drives `Adapter.Send` → `awaitTurnEndV2`, and it fails when the capture is removed.

- **New:**
  - `pkg/session/turnoutcome_test.go`: the fixture pin and the classifier table;
  - `v2_message_error_test.go`: the idle reason on empty and partial steps;
  - `v2_decode_completeness_test.go`: the key audit and the tool error;
  - `frontend/src/lib/turnOutcome.test.ts`;
  - the `MessageBubble` per-outcome render table.
- **Updated pins:** opencode V1/V2 and pi zero-part pins, `pkg/session` pins, and the `sendsettle` integration pins now expect `empty_completion` exactly where nothing was observed.
- `go test -short -race` over `pkg/session`, `pkg/agent/...`, `tests/harness/...`, `api/internal/handlers`, `cmd/workspace-agentd/sessionstate`: see the PR.
- `npx vitest run`: 3052/3052 pass. `npx tsc --noEmit` and eslint are clean.

---

## Next Steps

- **PR-3:** the server-authoritative interrupt precondition.
- **PR-4:** the agentd interrupt/restart ledger that stamps `aborted_system` and `interrupted_awaiting_input`, plus durable asks and the lost-input reaper.
- **V1 decode-completeness capture:** the same audit for `ocMessage`/`ocPart` against a 1.18.x fixture.

---

## Files Modified

- `pkg/session/turnfailure.go`, `pkg/session/turnfailure_test.go`, `pkg/session/turnoutcome_test.go` (new), `pkg/session/testdata/turn_outcomes.json` (new)
- `pkg/agent/opencode/client_v2.go`, `translate.go`, `loopback_v2.go`, `adapter_v2.go`
- `pkg/agent/opencode/v2_message_error_test.go`, `v2_decode_completeness_test.go` (new), `testdata/v2_store_keyset_2_5_1.json` (new), `turnfailure_pins_test.go`
- `pkg/agent/pi/turnfailure_pins_test.go`
- `tests/harness/sendsettle/realfail_stubrelay_test.go`, `suite_test.go`
- `frontend/src/lib/turnOutcome.ts` (new), `turnOutcome.test.ts` (new)
- `frontend/src/components/chat/MessageBubble.tsx`, `MessageBubble.turnFailure.test.tsx`
- `frontend/src/api/messages.ts`, `messages.test.ts`, `messages.2385.test.ts`
- `worklogs/NNNN_2026-12-27_turn-outcome-taxonomy.md`
