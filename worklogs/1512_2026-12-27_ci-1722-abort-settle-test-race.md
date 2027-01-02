# Worklog: TestIntegration1722 flaked on the freeze-pin lane — two test-side races, not a #2547 regression

**Date:** 2026-12-27
**Session:** Board task `tsk-shaded-wardrobe-hovers`. The "Origin plugin freeze pin" CI job failed `TestIntegration1722_AbortedLongToolSettlesBusy` on PR #2549 (approved). #2547 was suspected.
**Status:** Complete

---

## Objective

Find out whether main fails the test, which commit caused it, and whether it is a stale expectation, a regression, or a flake. Then fix it.

---

## Findings

### It is not #2547, #2545, #2544 or #2550

- The #2549 failing run (job 161012840787, 07:11Z) tested merge commit `3e3f44f` = PR head + **`b5b082f14`**. That base is before #2545, #2547 and #2550 merged. #2547 only touches the V2 translation, and this leg runs the **V1 1.18.35** binary.
- #2547's own PR run hit the same failure and passed on re-run, before it merged.
- PRs based after #2547/#2550 pass the leg: #2550, #2551, #2552, #2554.
- Locally, on main `d44f4b69b` (includes #2544/#2545/#2547/#2550) with the V1 1.18.35 binary: 1/1 run plus 15/15 runs passed, and 12/12 more passed under CPU stress with GOMAXPROCS=2.

### CI history of the leg (183 freeze-pin jobs, 2026-12-24 → 2026-12-27)

The #1722 step failed in 4 jobs. All four were on 2026-12-27, and their merge bases are spread across main:

| Job | Merge base | Failure |
|---|---|---|
| 160904719318 (01:41Z) | `f19eac6fc` | `the published settle must carry the evidence status`: expected 2 (IDLE), got 3 (BUSY) |
| 160950433890 (03:58Z) | `4e1a7aae9` | same |
| 160981247071 (05:33Z) | `27fb9e4c4` | `the projection-side heal` BusyCleared 0, then `derived busy must converge` |
| 161012840787 (07:11Z) | `b5b082f14` | same |

Over the same window about 42 jobs on later bases passed. This is an intermittent failure (**flake**), not a regression from one commit. The CI history cannot tell whether a commit made it more likely or whether runner load changed. The two races below explain both failure signatures.

### Root cause: two races in the test itself

Wire capture (proxy-logged /event frames, 1.18.35): the test aborts about 20ms after the authority sees busy, before the tool starts. After the abort the proxy still forwards `session.updated`, `session.diff` and two `message.updated` frames. Only the error and idle frames are dropped.

1. **Mode A, BusyCleared:0.** The post-abort user `message.updated` translates to `MESSAGE_START`, which marks the session busy with a new seq. The test's gate is the proxy's drop count, which is not the authority's ingest. When the tracker lags, that frame is folded after the pass has stamped `seqAtEvidence`. `clearBusyFromEvidence` then refuses, correctly, because the busy mark is newer than the evidence (the reconcile r2-1 gate). The test runs one pass only, so nothing ever clears it.
   **Reproduced deterministically:** a 150ms synchronous lag on that frame's ingest gives exactly the CI output: `BusyCleared:0 … the projection-side heal`, then `Condition never satisfied … derived busy must converge`.
2. **Mode B, expected IDLE got BUSY.** The test drained `settled` in one non-blocking pass as soon as `authority.State()` showed busy. The turn's own BUSY `SESSION_STATUS` publication can still be travelling through the stream fanout and the forwarding goroutine at that point. It lands after the drain, and PIN 1 reads it as "the settle".
   **Reproduced deterministically:** a 300ms lag on BUSY frames in the forwarder gives exactly `expected: 2 actual: 3 … the published settle must carry the evidence status`.

The product behaves correctly. The freshness gate is design intent, and production's watchdog runs again 15s later.

## Fix (test-only)

- **Ingest barrier:** the proxy counts the frames it forwards, and the tracker hook counts the frames it has folded. Before `Reconcile`, the test waits until folded ≥ forwarded. The single-pass assertion `ReconcileStats{BusyCleared:1}` is unchanged.
- **PIN 1:** the racy drain is removed. PIN 1 now skips BUSY frames and waits up to 5s for the IDLE settle. If the settle never publishes, the test still fails (the original #1722 RED).
- The `settled` buffer goes from 4 to 64 so the forwarder never blocks on the un-drained BUSY frames.

## Verification

- The fixed test passes with **both** lag injections active (3/3).
- The **original** test fails with each injection, with the CI signature quoted above.
- The fixed test fails when `clearBusyFromEvidence` is changed back to the pre-#1722 silent mutation (no publication), so the RED property is kept.
- 10/10 clean runs pass, and `go vet -tags=integration ./cmd/workspace-agentd/` is clean.
