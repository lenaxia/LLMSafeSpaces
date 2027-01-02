# Worklog: two-replica cron claim PG test (coverage audit S11)

**Date:** 2026-12-28
**Session:** Board task `tsk-quixotic-outpost-rambles` (coverage audit S11, gap 10).
**Status:** Complete

## Objective

Every API replica runs a cron Scheduler with no leader election. Only `ClaimDueCronTriggers`' `FOR UPDATE SKIP LOCKED` keeps a due slot from firing on two replicas (TLA+ `TriggerFiring` `AtMostOncePerSlot` / `NEG_NoRowLock`). No test exercised two replicas against a real database.

## Work Completed

- `api/internal/workflows/cron_two_replica_integration_test.go`, `TestIntegration_CronClaim_TwoReplicasAtMostOncePerSlot`:
  - Setup: two real `Scheduler`s, each on its own pgx pool (separate PG sessions), behind a start barrier. They race one due cron → workflow trigger for 100 slots.
  - Per slot it asserts exactly one new `trigger_fires` row and exactly one in-flight run. The fire-row count is what catches a double claim, because the single-in-flight index would otherwise turn the second fire into a skipped `already_running` row.
  - After the 100 slots it asserts 100 runs in total.
- `secrets-integration.yml`: a new step runs `TestIntegration_*` in `./api/internal/workflows/`. `hack/secrets-integration-paths.sh` now treats `api/internal/workflows/` as a static prefix, and a gate decision case was added.

## Tests Run

- Local PG 16: PASS in 0.69s with `-race`.
- Revert demonstration: with `FOR UPDATE SKIP LOCKED` removed from `ClaimDueCronTriggers`, the test failed at iteration 0 on 3 of 3 runs (`got 2` fire rows). The CI red run is linked on the PR.
