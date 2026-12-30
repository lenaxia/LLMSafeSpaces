# Worklog: The V1→2.x generation flip re-runs the boot credential sweep

**Date:** 2026-12-27
**Session:** A follow-up to #2540 (the boot credential sweep) and #2550 (the generation re-verify).
**Status:** Complete

---

## Objective

#2540's boot sweep deletes stale empty-key credentials from opencode's DB, but only once agentd's 2.x latch resolves, within a 90s bound. A pod that mis-latched V1 (workspace `e845e1d1`, 2026-12-26) skipped it: the sweep gave up `NotV2`, so only the 1.x auth.json was scrubbed. #2550's re-verify flips the latch to 2.x later, after the sweep's bound has expired, so a stale row survived the flip.

---

## Work Completed

- `reverifyServerGenerationWhileV1` now reports whether it flipped.
- `resolveServerGeneration(ctx, client, lg, onFlip)` runs `onFlip` once on a V1→2.x flip.
- `main` and `sidecar_mode` pass `startBootCredentialSweep(...)` as `onFlip`, so a fresh sweep runs against the now-2.x latch. It sweeps immediately, because its `isV2` gate reads the flipped latch.
- A clean 2.x boot never flips, so it never runs a second sweep.

---

## Key Decisions

The flip is a hook rather than a longer sweep bound, which would hold a boot goroutine for the pod's lifetime.

---

## Blockers

None.

---

## Tests Run

- `TestResolveServerGeneration_FlipToV2RunsTheCredentialSweep`: the sweep runs exactly once and only after the latch reads 2.x. It's red with the hook neutralized.
- `TestResolveServerGeneration_V2FromBootDoesNotRerunTheSweep`.
- The generation and boot-sweep pins pass with `-race -count=2`. golangci-lint, fmt and imports are clean.

---

## Next Steps

None.

---

## Files Modified

- `cmd/workspace-agentd/server_generation.go`, `main.go`, `sidecar_mode.go`, `server_generation_test.go`
- `worklogs/1515_2026-12-27_credential-sweep-on-generation-flip.md`
