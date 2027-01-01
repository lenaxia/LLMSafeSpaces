# Worklog: a re-drive between an abort's restart and its re-queue no longer duplicates

**Date:** 2026-12-31
**Session:** tsk-savvy-leopard-supports — `TestPiAbort_ChildRestartBetweenDrainAndRequeue` (from #2745) flaked on #2709
**Status:** Complete

---

## Objective

Make `TestPiAbort_ChildRestartBetweenDrainAndRequeue` deterministic without weakening it. A child
restart between an abort's drain and its re-queue must still re-queue every message, in order,
exactly once. If the flake is a product race, fix the product.

---

## Work Completed

### What the failure was

CI run 52913172412 (attempt 2, `Test (-short, with coverage)`): expected
`[Continue status third]`, got `[Continue status status third]`. That is a duplicate delivery, so
the exactly-once contract was broken. The test has no sleep and the fake child is synchronised. The
test lives in `cmd/workspace-agentd`, not `pkg/agent/pi`.

### Root cause (product race, pi bridge)

1. The abort's first `clear_queue` drains the keyed messages, and `trackDrainAndRestore` records
   them in `b.drained`.
2. The fake child exits after `abort` (`suicide-after-abort`). The next attach is generation N+1,
   and `dedupeLedgerFor` gives it an empty ledger.
3. `Requeue` sends keyless `follow_up`s. The bridge re-admitted each drained key into the N+1 ledger
   only after that follow_up's response came back.
4. The delivery ledger's held re-drive runs on its own backoff (50–200 ms in the test). A keyed
   re-drive arriving after step 2 and before its key's restore went through
   `claimDrainedForReprompt` (declined: still inside the grace) and then `admitText` on the empty
   N+1 ledger (new). It was forwarded, and the message was queued twice.

There was a second gap: the restore removed the drained entry and re-admitted the key in two
separate lock sections. A re-drive between the two saw neither.

### Fix

- `drainedAwaitingRequeue` (`pi_bridge_dedupe.go`, used in `handleSessionRPC`): a keyed re-drive of
  a drained, not-yet-restored key gets a deduped `"queued"` no-op in any generation, and the row
  stays held. Past `bridgeDrainedRestoreGrace`, `claimDrainedForReprompt` still releases it to a
  re-prompt, so nothing can be lost.
- The restore re-admits the key and removes the drained entry inside one `b.mu` section (lock order
  `b.mu` → ledger `mu`; no path takes them the other way round).
- Behaviour change: in a pause-mode hold whose child restarts, the re-drive used to re-prompt at once.
  It now waits for the grace, like a drain in the same generation, and the RESUME re-queue that
  follows is swallowed (`swallowRepromptedRequeue`) instead of becoming a second copy.

### Tests

- `TestPiBridgeDedupe_RedriveBetweenRestartAndRequeueDedupes`: re-drives before, between and after
  the re-queued follow_ups in the new generation; none reach the child. Fails on main.
- `TestPiBridgeDedupe_RedriveAtRestoreUnlockDedupes`: the test-only `bridgeRestoreUnlockedHook`
  runs a keyed re-drive right after the restore releases `b.mu`. It must dedupe as `"queued"`.
  Verified to fail when the admit is moved back after the unlock.
- `TestPiBridgeDedupe_HeldDrainRePromptsInANewGeneration` is updated for the behaviour change.
- `TestPiAbort_ChildRestartBetweenDrainAndRequeue` is unchanged. With the fix it passed 200/200 under
  `-race` (4 concurrent processes × 50). Unfixed main passed 166/166 locally before the run was cut
  off: the window is rare on this box. The deterministic pins carry the proof.

---

## Notes

- `TestPiRefreshEnv_AppliesDeltaToChildEnv` fails locally on main too (an env-dependent manifest
  hash). It is unrelated to this change.
