# Worklog: TLA+ — BoardSweepConcurrency (coverage audit S1, part 2 of 2)

**Date:** 2026-12-28
**Session:** Story tsk-rich-carousel-reprints (coverage audit `01-matrix.md` §8 S1, §7.2 M1)
**Status:** Complete (PR #2661 open; the orchestrator merges on approval). Part 1 is #2656 (the SprintBoard negatives).

---

## Objective

`SprintBoard.tla` treats a reconciler sweep as one atomic `Tick`, so the #2535 outage was invisible to it: the board sweep's nudge fan-out deadlocked the shared pgxpool (fixed by #2537). Goal: a resource model of one sweep against one pool, with the #2537 defenses as constants and lane-enforced negatives.

## Work Completed

- `spec/tla/BoardSweepConcurrency.tla`. Processes: the sweep (`rc1Reclaims`), `Fanout` nudge deliveries (`stampLadderNudgeTx`), and one API request. Defense constants: `NudgeThreaded`, `BeltThreaded`, `AcquireTimeout`.
- Checks: `PoolConservation`, `NoHoldAndWait` (safety); `SweepTerminates`, `EverySweepCompletes`, `ApiRouteServed` (liveness).
- `MC_BoardSweepConcurrency` and `MC_BoardSweepConcurrency_NoTimeout`: 149,008 distinct states each, both rows in `models.tsv`.
- `NEG_NestedAcquire` → `EverySweepCompletes`; `NEG_NoAcquireTimeout` → `ApiRouteServed`; `NEG_BusyBeltInSweepTx` → `SweepTerminates`.
- README: a new section maps each constant and check to its Go file:line.

## Evidence

The lane is green on the PR head (run 52266175284). Both MC configs pass within bounds, and every NEG fails on exactly its pinned property.

## Deviations (also in the README)

- The NEG configs turn deadlock checking off, so the wedge surfaces as a named liveness violation.
- `NEG_NoAcquireTimeout` removes two defenses, because the timeout alone is not load-bearing.
- The API is modeled as a one-shot request under WF. A looping route under WF gave a spurious lasso, and SF ran out of TLC's 4g heap.

## Not done

The Go mirrors and the chaos battery belong to story S2.
