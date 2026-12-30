# Worklog: Decode the v2 message error record (abort and provider failures were labeled "empty assistant turn")

**Date:** 2026-12-27
**Session:** Design 0081 PR-1, the first slice of the outcome taxonomy. The opencode 2.x store's assistant `error` record was dropped in translation.
**Status:** Complete

---

## Objective

Stop the 2.x translation from discarding an assistant message's own failure record. Before this change:
- every aborted empty step rendered as "Turn failed: generation produced no content (empty assistant turn)";
- every provider failure lost its verbatim reason, and the provider-429 policy couldn't classify it.

---

## Work Completed

### Live evidence (workspace `091fa3f6`, session `ses_d517bb4a7ffexaedDHQhrp0AJ3`, opencode 2.5.1)

- `GET /api/session/:id/message` served `{"type":"assistant","content":[],"finish":"error","error":{"type":"aborted","message":"Step interrupted"}}` for the step the client aborted at 2026-12-26 20:49:06 PT. The user saw "Turn failed: generation produced no content (empty assistant turn)".
- Earlier the same day the same store served `error:{"type":"provider.auth","message":"Missing auth credential: value"}` on the empty-credential failures (the #2534 incident). That reason was also replaced with the canonical zero-part text.

### Root cause

`V2Message` (`pkg/agent/opencode/client_v2.go`) didn't model `error`, so `translateV2Message` never saw it. The zero-part repair (`session.AttachTurnFailure`) then marked every empty step as `provider_error` with the canonical "empty assistant turn" reason. Comments in `translate.go` and `provider429_pins_test.go` said "the V2 store wire carries no error text", and that assumption was wrong for 2.5.1.

### The change

- `V2Message.Error *V2MessageError` with fields `{type, message}`.
- `translateV2MessageError`:
  - `type:"aborted"` maps to `session.ErrCodeAborted` with the harness's message (default "turn aborted");
  - any other type maps to `provider_error` with the message verbatim (the type is used when the message is blank);
  - an absent or empty record maps to nil.
- `translateV2Message` attaches the record **before** the partial-stream and zero-part repairs. Both repairs already refuse to overwrite an existing error, so a recorded failure is never relabeled.
- The stale "no error text on the V2 wire" comments are corrected.

---

## Key Decisions

- **Aborts aren't split into user vs system here.** Only agentd's interrupt ledger knows who aborted, so that split is PR-2's (design 0081 §3B). This slice maps every v2 abort to the existing `aborted` code, which the frontend already renders as "Turn aborted".
- **v2 provider failures now reach the existing provider-429 retry** (`agent.SendWith429Retry`). This is parity with V1, which always classified the message error. A V2 turn with no record stays single-attempt, and that existing pin is unchanged.

---

## Blockers

None.

---

## Tests Run

- **New:** `pkg/agent/opencode/v2_message_error_test.go`, covering the live wire shapes:
  - an aborted zero-part step becomes `aborted` (not the zero-part reason);
  - an aborted step with parts keeps its parts and the abort marker (not the partial reason);
  - a provider error rides verbatim;
  - no record keeps the canonical zero-part failure;
  - a table of edge shapes.
- **New:** `TestAdapterSendV2_Provider429RecordRetries`. A v2 429 record retries after the instructed 300s and lands normally.
- **Born-red:** with the attach line neutralized, the 3 translation pins and the 429 pin fail. They pass with the fix.
- `go test -short -race ./pkg/agent/opencode/... ./pkg/session/... ./cmd/workspace-agentd/sessionstate/... ./cmd/workspace-agentd/faultmatrix/...`: all pass.
- `./cmd/workspace-agentd/`: one load flake on a busy dev box (`TestPiBridgeDedupe_GenerationBumpResetsTheLedger`, a pi bridge test unrelated to this change). It passes with `-count=3` in isolation.
- `go vet` and `gofmt -l` are clean.

---

## Next Steps

- PR-2: the full `TurnOutcome` taxonomy (design 0081 §3B), with decode-completeness tests on every harness wire struct.

---

## Files Modified

- `pkg/agent/opencode/client_v2.go`
- `pkg/agent/opencode/translate.go`
- `pkg/agent/opencode/v2_message_error_test.go` (new)
- `pkg/agent/opencode/provider429_pins_test.go`
- `worklogs/1504_2026-12-27_v2-message-error-record.md`
