# Worklog: account cron ticks claimed but never fired (audit L3)

**Date:** 2026-12-27
**Session:** Triage of coverage-audit latent defect L3 (`test-audit/01-matrix.md` §7.1b) — reproduce, then fix.
**Status:** Complete

---

## Objective

Confirm or refute L3: "a cron claim commits `next_fire_at` before firing, so a
crash between the two loses the tick with no fire row."

---

## Work Completed

### Confirmation (code read)

- `pkg/workflows/store.go:1011-1048` `ClaimDueCronTriggers`: SELECT … FOR
  UPDATE SKIP LOCKED, UPDATE `last_fired_at = now, next_fire_at = next`,
  COMMIT — no fire row.
- `api/internal/workflows/engine.go:877-893` `tick` → `fireTrigger` writes the
  fire row AFTER the commit, in separate statements.
- Loss windows: replica stop between commit and the fire write; the transient
  `GetWorkflow` error path (`engine.go:940-942`, returns with no row by
  design — "not the trigger's problem", but also not recorded); a failed
  routine `CreateTriggerFire` (`engine.go:1067-1070`).
- Design promise broken: epic-64 edge case 12 — ticks the platform did not
  fire are "skipped but logged" so a user can tell "trigger broken" from
  "platform was down".

### Reproduction (red)

`pkg/workflows/cron_tick_accounting_test.go` (StoreIntegrationSuite, PG):
claim at t1, no fire written (the replica stops), claim again at t1+1s →
pre-fix the trigger has 0 fire rows.

### Fix (green)

In the claim transaction, before advancing, insert a `skipped` fire row for
each claimed trigger whose PREVIOUS tick (`last_fired_at`) left no row:
`fired_at = last_fired_at`, `completed_at = now`, action_result
`{"reason":"tick_not_fired",…}`, action type by target. "Left no row" = the
trigger's newest fire by `fired_at` (index `idx_trigger_fires_trigger`, LIMIT
1) has `COALESCE(completed_at, fired_at) < last_fired_at`.

---

## Key Decisions

- **Account, don't re-fire.** At-most-once is the existing cron policy (missed
  ticks are skipped, not caught up — edge case 12); the defect is the missing
  audit row, so the fix writes it. Re-firing would turn a crash into a late,
  possibly duplicate run.
- **Check at the next claim, not with a time-based sweep.** The next claim
  happens ≥ one schedule interval later, long after the previous tick's fire
  write (ms after its claim) — no grace-period race with an in-flight fire,
  and no separate loop. Trade-off: a trigger disabled right after a lost tick
  is never claimed again, so that one tick stays unaccounted.
- **Why the newest row is the right witness.** Every scheduler fire row has
  `fired_at` = its claim time, except the missed-tick skip, whose `fired_at` is
  the scheduled time (computed after the previous claim, so still newer than
  the previous tick's row) and whose `completed_at` is the claim time.
  `TestCronTick_FiredTicksAreNotDoubleAccounted` pins both shapes.
- Skipped, not failed: no auto-disable accounting (a platform failure).

---

## Blockers

None.

---

## Tests Run

- Red: `go test -run 'TestStoreIntegrationSuite/TestCronTick' ./pkg/workflows/`
  on the pre-fix store → FAIL `"[]" should have 1 item(s)`.
- Green: `go test -count=1 ./pkg/workflows/` (local PG 16) → ok, incl. the
  existing `TestClaimDueCronTriggers*`; `go test ./api/internal/workflows/` → ok.

---

## Next Steps

- M5 TriggerFiring TLA+ story: `NEG_FireAfterCommit` → `CronTickAccounted`.

---

## Files Modified

- `pkg/workflows/store.go`
- `pkg/workflows/cron_tick_accounting_test.go` (new)
- `CHANGELOG.md`
- `worklogs/NNNN_2026-12-27_cron-tick-accounted.md` (new)
