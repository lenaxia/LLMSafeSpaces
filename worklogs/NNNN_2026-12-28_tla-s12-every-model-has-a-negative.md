# Worklog: TLA+ — every model has a lane-enforced negative (coverage audit S12)

**Date:** 2026-12-28
**Session:** Story tsk-symbolic-finch-covers (coverage audit `01-matrix.md` §8 S12, §7.2 M6)
**Status:** Complete (PR open; the orchestrator merges on approval).

---

## Objective

Three configs that encode known-bad protocols were hand-run outside the lane: `Buggy_SessionTurnLifecycle.cfg`, `Design_TurnLifecycle.cfg` and `PR3_TurnLifecycle.cfg`. SessionPropagation, GenerationBreaker and FailureAccounting had no must-fail config at all, because their born-red mutations were only ever run on scratch copies. The goal was to give every model in `models.tsv` at least one `negatives.tsv` row, so that a weakened guard reddens the lane.

## Work Completed

- The three hand-run configs are deleted and split into **13 NEG configs**, one pinned property each (`TypeOK` plus that property), with the same constants:
  - `NEG_BuggyTurn_{NoAbortAfterAnswer,NoAutoAbortOfLiveInput,LabelFidelity,OutcomeMatchesCause,PendingInputNotLost,NoStuckBusy}` (SessionTurnLifecycle, `Protocol = "buggy"`)
  - `NEG_Design0081_{NoDoubleResume,RecoveredInputProgress,AskBecomesAnswerable,NoStuckBusy}` (TurnLifecycle, `as_designed`)
  - `NEG_PR3_{NoStaleUserAbort,SysActsOnCheckedState,NoDoubleResume}` (TurnLifecycle, PR-3 as built)
- Seven new defense constants, each `TRUE` in its `MC_` cfg, so the MC state spaces are unchanged (56,613 / 8,244 / 304 distinct; `models.tsv` is untouched). The README's born-red mutations became committed NEGs:
  - SessionPropagation `KeyedDedupe` (MutK): `NEG_NoKeyedDedupe` → `ExactlyOnceWithinGeneration`. `BumpResetsLedger` (MutG): `NEG_BumpKeepsLedger` → `PostBumpRedriveDelivers`.
  - GenerationBreaker `SilentEmptyArm` (M1): `NEG_NoSilentEmptyArm` → `NoUnclassifiedTurn`. `BreakerArm` (M0): `NEG_NoBreakerArm` → `NoSilentOverflow`.
  - FailureAccounting `EpisodeGate` (M0): `NEG_NoEpisodeGate` → `AccountingSanity`. `HonestVerdict` (M1): `NEG_AbsentIsDeath` → `NoVerdictFromUnknown`. `BackoffCap`: `NEG_NoBackoffCap` → `CooldownBounded`.
- New static pin `TestNegativesTSV_EveryModelHasANegative` (`spec/tla/lane_script_test.go`): every module a `models.tsv` row checks must have at least one `negatives.tsv` row.
- README: the NEG table has rows for all 20 new configs. The model summary table, the run block, the CI-lane bullets and the per-model sections no longer call these configs "outside the lane".

## Deviations from the audit's wording

- **FailureAccounting.** Three NEGs, not one. The audit's "no cooldown cap → `CooldownBounded`" is `BackoffCap = FALSE` (`NEG_NoBackoffCap`). It lists only `CooldownBounded`, because `TypeOK` also bounds `cooldownUntil` and would be reported first. TLC does check invariants on a successor that the `CONSTRAINT` excludes; a one-variable probe module confirmed it before relying on it. The model's own born-red M0 (`AccountingSanity`, the storm's 6-vs-3 rows) and M1 (`NoVerdictFromUnknown`) carry the storm's two disciplines, so they are pinned too.
- **SessionPropagation.** The audit proposed "drop the generation bump → `ExactlyOnceWithinGeneration`". Without a bump, `RedriveStale` (which needs `gen < generation`) never fires, so no key re-lands, and that mutation is not a clean pin. The README's MutK (re-admitting the duplicate instead of no-op'ing it) violates exactly `ExactlyOnceWithinGeneration`. MutG (the bump keeps the ledger) is added as a second NEG on `PostBumpRedriveDelivers`.
- **`NEG_NoSilentEmptyArm`** fails in the initial state, on `NoUnclassifiedTurn`'s classifier-totality conjunct. That conjunct is the static half of the property, and this is the trace the README's M1 row already recorded.
- The lane script is unchanged. The "every model has a NEG" rule is a Go pin on the real tables, not a `run-tlc-lane.sh` check: in the script it would have forced a NEG into every synthetic tree in `lane_script_test.go`. `go test ./...` (ci.yml) runs the pin.

## Evidence

See the PR description: local TLC for every NEG (each fails with exactly its pinned property), the MC counts unchanged, the PR's lane run, and a throwaway-branch run showing that a NEG which stops failing reddens the lane.
