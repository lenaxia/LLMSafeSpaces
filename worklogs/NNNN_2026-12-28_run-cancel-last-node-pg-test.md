# Worklog: cancel during the last node, real reconciler + PG (coverage audit S11, finding L1)

**Date:** 2026-12-28
**Session:** Board task `tsk-quixotic-outpost-rambles` (coverage audit S11, gap 10; AC2 second half).
**Status:** Complete

## Objective

#2587 pins L1 at the store level, with two consecutive writes. S11 AC2 asks for a PG test that cancels *during the last node*, driving the real reconciler loop, and checks that the run stays `canceled`.

## Work Completed

- `api/internal/workflows/run_cancel_last_node_integration_test.go`, `TestIntegration_RunCanceledDuringLastNode_StaysCanceled`:
  - The real `Reconciler.executeRun` runs a two-node run against the real `wf.Store`.
  - The agentd stub parks the `end` node. While it is parked, the test commits the cancel API's write (`UpdateWorkflowRunStatus(canceled)`) from outside the reconciler, then releases the node.
  - It runs in two variants: the last node succeeds, and the last node fails.
  - It asserts that the run stays `canceled` with no output and `error_code = canceled`, that the fire row is neither `delivered` nor `failed`, and that the trigger's breaker (threshold 1) is neither charged nor tripped.
- Stacked on #2587. The test runs in CI through the `TestIntegration_*` step that #2654 adds.

## Tests Run

- Local PG 16, `-race`: both subtests PASS.
- Revert demonstration: with #2587's guard line (`AND status NOT IN (...terminal)`) dropped from `UpdateWorkflowRunStatus`, both subtests FAIL. The success variant gives `expected canceled, actual succeeded`, the run gets an output, and the fire is mirrored `delivered`. The failure variant gives `expected canceled, actual failed`.
