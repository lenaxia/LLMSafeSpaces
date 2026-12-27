# Nightly red tracker (coverage audit S4, AC-3)

Task: tsk-scenic-whistle-mines (coverage audit `01-matrix.md` §8 S4, gap 3).

## Problem

`e2e-nightly.yml` failed 40 of 40 scheduled runs from 2026-11-17 to
2026-12-26 and had not been green since 2026-08-27.
`us2-kind-integration.yml` was red over the same window. A failing
scheduled run produced only a red badge, and nobody filed an issue for
four months.

## Change

- `hack/nightly-red-tracker.sh RESULT` keeps one tracking issue per lane,
  keyed by label:
  - red with no open tracker: ensure the label, then open the issue with
    the run URL, failed jobs and steps, and streak 1.
  - red with an open tracker: comment with the streak count. No
    duplicate issue is opened.
  - green with an open tracker: comment, then close the issue.
  - cancelled, skipped, or green with no tracker: no-op.
  - If the step listing fails (permissions or an API blip), the issue is
    still filed with a fallback line.
- A `track-red` job is added to `e2e-nightly.yml` and
  `us2-kind-integration.yml`. It sets `needs` to the lane job and runs
  with `always()`. It runs only on scheduled runs or on dispatches from
  `main`, so branch dispatches never touch the tracker. Its permissions
  are `issues: write` and `actions: read`, with `contents: read` for the
  sparse checkout.

## Verification

- `tests/ghaworkflows/nightly_red_tracker_test.go` runs the script
  against a fake `gh` that records calls. It covers the open, update
  (streak 5 = opening body + 3 prior reds + this run), close, no-op, and
  step-listing-failure paths. It also pins the workflow wiring for both
  lanes (always(), the schedule fence, the grants, and the
  `needs.<job>.result` argument).
- The step-listing jq was checked against the real 2026-12-26 nightly
  run (51969946761). Output: `- **Full system E2E (kind cluster)**: Run
  e2e test suite, Run secret-delivery e2e rows (...)`.
