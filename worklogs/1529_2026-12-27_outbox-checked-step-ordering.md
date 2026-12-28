# Worklog: outbox two-step moves checked, not just ordered (audit L6)

**Date:** 2026-12-27
**Session:** Triage of coverage-audit latent defect L6 (`test-audit/01-matrix.md` §7.1b) — verify the prose ordering claim, reproduce what fails, fix.
**Status:** Complete

---

## Objective

L6: "the outbox's crash-ordering claim ('worst case DUPLICATE, never LOSS')
is argued only in prose." Verify each step against the code; reproduce any
violation; minimal fix.

---

## Work Completed

### Verification (code read, `api/internal/services/outbox/outbox.go`)

Process-crash ordering — HOLDS (refuted as a crash defect):
- Accept `:430-474`: push (`acceptScript`) before the dedupe marker; crash
  between → no marker → a retry pushes again (duplicate, collapsed at render).
- Stage-out `:748-750`: RPUSH staging before LREM main.
- Restore `:918-930`: reinsert main before LREM staging.
- Recover `:993-1022`: LRANGE (no pop) + ID dedupe, then DEL.
- `claimDelivered` `:640-660`: atomic Lua over both lists.

Step-FAILURE ordering — BROKEN (confirmed): the copy steps' results were
discarded, so "copy fails, remove succeeds" (a Valkey blip between two
commands; a write rejected under memory pressure while deletes pass) lost the
entry with no crash:
- `:749-750` stage-out: entry in neither list for the whole send (up to
  `DeliveryTimeout`) — a crash then is loss.
- `:922-929` restore: entry gone outright after a failed send.
- `:1017-1020` Recover: LPUSH fails, DEL staging succeeds — loss.
- (`LINSERT` with a missing pivot returns -1 without error — same shape.)

### Reproduction (red)

`outbox_step_failure_test.go`: a go-redis hook fails one command before it
reaches miniredis.
- `TestOutbox_StageOutCopyFailure_NeverLoses`: staging RPUSH fails → during the
  send the entry is in neither list.
- `TestOutbox_RestoreCopyFailure_NeverLoses`: main reinsert fails → entry gone.
- `TestOutbox_RecoverRequeueFailure_NeverLoses`: requeue LPUSH fails → gone.

### Fix (green)

- Stage-out: staging RPUSH error → return (entry stays pending in main).
- Restore: reinsert error (or LINSERT ≤ 0) → keep the staged copy (visible to
  `List`; `Recover` requeues it as verifying).
- Recover: any requeue error → skip the DEL; the next pass dedupes by ID.
- Package doc states the failure-ordering rule and points at the pins.

### Review round 0 (request-changes) — addressed

- `linsert-pivot-check-unpinned`: `TestOutbox_RestorePivotMissing_KeepsStaged`
  — a hook deletes the LINSERT pivot (separate client) just before the LINSERT,
  so Redis answers -1 with no error; asserts the staged copy survives. Verified
  it FAILS with the `n <= 0` guard disabled.
- `restore-failure-unsurfaced`: new counter
  `llmsafespaces_outbox_step_failures_total{step}` (stage_out / restore /
  recover), incremented on every abandoned move; each injected-failure pin
  asserts its increment.

---

## Key Decisions

- **No new retry loop.** Keeping the copy where it is restores the
  duplicate-not-loss direction; recovery already exists (boot `Recover`), so a
  restore failure delays the entry until the next boot rather than adding a
  mid-run recovery path whose lock/TTL interplay would need its own review.
- Remove-step errors stay unchecked on purpose: a failed remove leaves the
  entry in both lists, which is the documented duplicate direction.

---

## Blockers

None.

---

## Tests Run

- Red (pre-fix `outbox.go`): the three pins FAIL (`Should be true`).
- Green: `go test -race -count=1 ./api/internal/services/outbox/` → ok.

---

## Next Steps

- M7 Outbox TLA+ story: model step failure (not only crash) between the copy
  and remove; `NEG_MarkerBeforePush` → `NoLossOfAccepted`.

---

## Files Modified

- `api/internal/services/outbox/outbox.go`
- `api/internal/services/outbox/outbox_step_failure_test.go` (new)
- `CHANGELOG.md`
- `worklogs/1529_2026-12-27_outbox-checked-step-ordering.md` (new)
