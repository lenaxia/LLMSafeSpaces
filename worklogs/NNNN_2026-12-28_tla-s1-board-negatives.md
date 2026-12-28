# Worklog: TLA+ — lane-enforced SprintBoard negatives (coverage audit S1, part 1 of 2)

**Date:** 2026-12-28
**Session:** Story tsk-rich-carousel-reprints (coverage audit `01-matrix.md` §8 S1, gap 1)
**Status:** Complete (PR #2656 open; the orchestrator merges on approval). Part 2 is #2661 (`BoardSweepConcurrency`).

---

## Objective

Four SprintBoard defenses (README M1b, M2, M6) had only been shown born-red on scratch copies of the model, so nothing in CI stopped them regressing. Goal: turn each one into a lane-enforced counterexample regression (`negatives.tsv`) that must keep failing on exactly its pinned property.

## Work Completed

- `SprintBoard.tla`: new constants `SessionActivityVeto`, `FreshClaimToken`, `SlotGate`, `ResumeReap`. Each one leaves the model unchanged when `TRUE`: the MC still has 193,089 distinct states and `models.tsv` is untouched.
- `NEG_LapseOverridesBusy` → `NoWedgeWhileWorking`; `NEG_NoClaimToken` → `ClaimExclusivity`; `NEG_NoSlotCheck` → `NoClaimWhenFull`; `NEG_NoResumeReconcile` → `ResumeUnstarves`.
- `NoWedgeWhileWorking` moved its quantifier inside the box, because TLC does not name an action property whose quantifier sits outside it, and the lane matches violations by name.
- README: the section "Counterexample regressions (SprintBoard)" maps each constant and invariant to its Go file:line.

## Evidence

- Lane green with every NEG passing as pinned: run 52256056076 (PR head), re-confirmed on the rebased head (run 52266127529).
- `~working[s]` guard revert: throwaway branch `demo/tla-s1-revert-working-guard`, run 52256277057. It is red: `MC_SprintBoard` rc 13, `NoWedgeWhileWorking`.
- NEG teeth: throwaway branch `demo/tla-s1-neg-teeth`, run 52256280361. It is red with `COUNTEREXAMPLE REGRESSION LOST`.

## Deviations

The audit wrote "Tick guard `Cleared(s) == Lapsed(s)`". Removing the guard from `Tick` alone violates `ActiveClaimNeverTaken` (`Tick` never moves a stage), so the flag removes the veto at both `Cleared` and `Wedge`. That matches the single production rewrite at `session_activity.go:208`.

## Not done

The Go mirrors of each NEG belong to story S2.
