# Worklog: RunDetailPage load-failure states, OrgBillingTab and DAG editor tests (coverage audit S11)

**Date:** 2026-12-28
**Session:** Board task `tsk-quixotic-outpost-rambles` (coverage audit S11, gap 10; AC3 frontend part).
**Status:** Complete

## Objective

`RunDetailPage`, `OrgBillingTab`, `DAGCanvas`, `NodeEditPanel` and `WorkflowNode` had no tests (`test-audit/01-matrix.md` §3.2-16/19). AC3 asks for load-failure coverage on `RunDetailPage` and `OrgBillingTab`.

## Work Completed

- **Fix, `RunDetailPage`:** the page had no error state at all.
  - A failed run fetch (500, or 404 for a deleted run) left it on a spinner forever. It now shows "Could not load this run." with the cause, Back and Retry.
  - A failed node-runs fetch read as "No node runs recorded.". It now shows "Could not load node runs: <cause>" with Retry.
  - A refused cancel was silently dropped, for example the 409 the cancel API returns once the run went terminal (audit L1, #2587). It now shows "Cancel failed: <cause>" and refreshes the run (`onSettled`, previously `onSuccess`), so the stale Cancel button goes away.
- Tests:
  - `RunDetailPage.test.tsx` (6): happy path, run load failure + retry, 404, node load failure + retry, refused cancel, failed-run envelope.
  - `OrgBillingTab.test.tsx` (10): plan/status/members, every subscription badge, portal redirect, portal load failure (409, no billing account) with retry, non-Error rejection fallback, the loading state.
  - `NodeEditPanel.test.tsx` (9): merges each edit with the node's data (script, max attempts, HTTP headers, condition branches, agent session and schema), deletes, and renders nothing when no node is selected.
  - `DAGCanvas.test.tsx` (4): renders `WorkflowNode`s with labels and subtitles; toolbar add, panel edit and delete each sync the serialized spec, and a delete drops the node's edges too.

## Tests Run

- `vitest run` on the 4 files: 31/31 pass.
- Two tests pin the keep-stale-data half of the guards. A failed background refetch of a loaded run, or of its node runs, keeps the data on screen (review round 0). Collapsing either guard to a bare `isError` fails both tests (checked locally).
- Revert demonstration: on main's `RunDetailPage.tsx`, 4 of 6 page tests fail (the load-failure, node-failure and refused-cancel cases time out waiting for the error UI).
- `eslint` on the changed files: clean.

## Noted, not changed

- `flowToSpec` deletes `data.label`, so a label edited in the panel is not saved with the spec. This is not pinned either way here.
