# Worklog: secrets-integration runs the keyrewrap CAS race pins and shows the rotate-kek L2 pin by name

**Date:** 2026-12-28
**Session:** Board task `tsk-fuzzy-henna-drills` (coverage audit S9, gap 8; `test-audit/01-matrix.md` §3.2-13, §7.1b L2).
**Status:** Complete

---

## Objective

The keyrewrap store suite (`api/internal/services/keyrewrap/pg_integration_test.go`) is `-tags=integration`, and no CI lane selected it. Its CAS race pins (`TestCompareAndSwapWrappedDEK_ConcurrentRaceExactlyOneWins`, `…_StaleExpectedLoses`) had therefore never run. Finding L2 (an API credential write during `rotate-kek` is lost) needed a PG test whose result is visible in CI logs, and that test had to be shown red on the defect.

## Work Completed

- `secrets-integration.yml` has a new verbose step: `go test -race -tags=integration -count=1 -v ./api/internal/services/keyrewrap/...`.
- The rotate-kek/migrate-kek step is now `-v`, so `TestIntegration_Rotate_ConcurrentCredentialUpdateNotLost` (the L2 pin from #2583) is visible by name.
- `hack/secrets-integration-paths.sh` adds `api/internal/services/keyrewrap/` to the static prefixes. It also accepts `database/sql/…` subpackages in rule 2, which fixes drift already present on main (`admin_workspace_defaults_test.go` imports `database/sql/driver`).
- `tests/ghaworkflows/secrets_integration_paths_test.go` pins:
  - the keyrewrap path decision;
  - that the keyrewrap and rotate-kek steps both keep `-tags=integration` and `-count=1 -v`.

## Key Decisions

- These are separate verbose steps rather than `-v` on the whole lane, so the CAS and L2 pins show by name and the rest of the log stays quiet. This follows the S10 MCP-suite pattern.
- L2 was already fixed by #2583, and its PG pin existed but was not shown by name. To show the pin actually reproduces the defect, the CAS predicate was reverted on a throwaway PR (#2646, never merged).

## Blockers

None in this diff. The `Lint`, `govulncheck` and `Test (-short)` jobs are red on main for an unrelated reason: a compile break in `controller/internal/workspace/ttl_board_gate.go` that #2634 fixes.

## Tests Run

- `go test -count=1 -run SecretsIntegration ./tests/ghaworkflows/` passes. With `-v` dropped from the keyrewrap step it fails with "no verbose -tags=integration step runs the keyrewrap suite".
- secrets-integration run 52231646231, job 161534227472 (head `e2427ea23`). These pins PASS:
  - `TestCompareAndSwapWrappedDEK_ConcurrentRaceExactlyOneWins`
  - `TestCompareAndSwapWrappedDEK_StaleExpectedLoses`
  - `TestServiceHeal_RetainedWrapRoundTrip`
  - `TestDeleteExpiredRetainedWraps_RealRows`
  - `TestIntegration_Rotate_ConcurrentCredentialUpdateNotLost`
- Revert demo #2646 (CAS predicate removed from `cmd/rotate-kek/store.go`): red. secrets-integration run [52241234103](https://github.com/lenaxia/LLMSafeSpaces/actions/runs/52241234103), job 161557338848: `--- FAIL: TestIntegration_Rotate_ConcurrentCredentialUpdateNotLost` with `expected: "sk-fresh"`, `actual: "sk-stale"`, which is the L2 lost update. `TestPgRotationStore_UpdateRotationRow` also fails because the CAS-miss assertion got nil. On this branch, with the CAS in place, both PASS, so the pin reproduces L2 on the defect and refutes it on main.

## Next Steps

- Close #2646.

## Files Modified

- `.github/workflows/secrets-integration.yml`
- `hack/secrets-integration-paths.sh`
- `tests/ghaworkflows/secrets_integration_paths_test.go`
- `CHANGELOG.md`
- this worklog
