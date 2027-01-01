# Worklog: KeyRotation.tla, a model of KEK rotation, keyrewrap CAS and retained wraps, with three lane-enforced negatives

**Date:** 2026-12-28
**Session:** Board task `tsk-fuzzy-henna-drills` (coverage audit S9, gap 8; `test-audit/01-matrix.md` §7.2 M4).
**Status:** Complete

---

## Objective

The KEK rotation protocol had no model, and its known defect shapes had no counterexample. These are the concurrent keyrewrap heals, the rotate-kek blind re-wrap (finding L2, fixed in #2583) and destroying the old KEK before every row is re-wrapped. The goal was a model with lane-enforced must-fail configs, so that deleting a guard reddens the lane.

## Work Completed

- `spec/tla/KeyRotation.tla` models these actors:
  - the live API (`ApiWrite`);
  - the operator runbook (`OpenWindow` = step 3, `DestroyOld` = steps 6/7 with step 5's guard);
  - rotate-kek (`RotList` / `RotRewrap`, CAS on the listed ciphertext);
  - N keyrewrap instances (`RwList` / `RwCAS`, the warm-cache heal of a legacy-KEK row, with a W10 retained wrap);
  - the retention sweep (`Tick` / `Cleanup`).
- Invariants: `TypeOK`, `EveryDEKDecryptable`, `CASNoLostUpdate`, `NoLostUpdate`, `NoDestroyWhileReferenced`. Liveness: `RotationCompletes`, `RetainedWrapsExpire`.
- `MC_KeyRotation.cfg` (every defense on) has a row in `models.tsv`: 2,318 distinct, bound 3,000, prune allowance 100.
- `negatives.tsv` rows, each switching one defense off:
  - `NEG_DestroyBeforeRewrap` → `EveryDEKDecryptable`
  - `NEG_BlindWriteRewrap` → `CASNoLostUpdate`
  - `NEG_BlindRotateWrite` → `NoLostUpdate` (L2)
- The README section maps each check to its Go pin.

## Key Decisions

- A wrapped value is modeled as `[val, kek, nonce]`. AES-GCM's random nonce makes every ciphertext unique, so "CAS on the listed ciphertext" becomes record equality. This is the same argument #2583 makes for comparing ciphertext instead of a version column.
- Each defense is a boolean constant, so one module serves the MC config and all three NEG configs. The NEGs check only `TypeOK` plus the pinned property, so the reported violation is deterministic, which the lane contract requires.
- `CHECK_DEADLOCK FALSE`: the bounded run ends in a quiescent state (every row under k2, k1 destroyed, no retained wrap). That is the end of the bound, not a deadlock. The liveness properties check that this state is reached.

## Blockers

None. TLC was not run locally because pod memory was above the 12 GB gate. All evidence comes from the CI lane.

## Tests Run

- TLA lane run 52235004152 (head `fb5d64d47`): `MC_KeyRotation` explored 2,318 distinct states with 0 pruned and no violation. It failed only on the placeholder count, which the next commit fixes. Each NEG failed on its pinned property: `EveryDEKDecryptable`, `CASNoLostUpdate` and `NoLostUpdate`.

## Next Steps

- Triage the finding noted in the README: rotate-kek does not re-wrap `user_keys.wrapped_dek_previous`, and runbook step 5 checks only `key_version`.

## Files Modified

- `spec/tla/KeyRotation.tla`, `MC_KeyRotation.cfg`, `NEG_DestroyBeforeRewrap.cfg`, `NEG_BlindWriteRewrap.cfg`, `NEG_BlindRotateWrite.cfg` (new)
- `spec/tla/models.tsv`, `spec/tla/negatives.tsv`, `spec/tla/README.md`
- this worklog
