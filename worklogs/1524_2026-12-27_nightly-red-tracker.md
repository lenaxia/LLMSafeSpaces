# Worklog: Nightly red tracker (coverage audit S4, AC-3)

**Date:** 2026-12-27
**Session:** tsk-scenic-whistle-mines: make a red scheduled kind lane file or update a tracking issue
**Status:** Complete

---

## Objective

Stop scheduled lanes from staying red without anyone noticing.
`e2e-nightly.yml` failed 40 of 40 scheduled runs from 2026-11-17 to
2026-12-26 and had not been green since 2026-08-27.
`us2-kind-integration.yml` was red over the same window. No issue was
ever filed (`test-audit/01-matrix.md` §2.4).

---

## Work Completed

### The tracker script
`hack/nightly-red-tracker.sh RESULT` keeps one tracking issue per lane,
keyed by label:
- red with no open tracker: ensure the label, then open an issue with the
  run URL, the failed jobs and steps, and streak 1.
- red with an open tracker: comment on the oldest open tracker with the
  streak. No duplicate issue is opened.
- green with an open tracker: comment, then close.
- cancelled, skipped, or green with no tracker: no-op.
- A failed step listing or comments read degrades gracefully, and the
  update still happens. A failed tracker lookup fails the job, so a
  failure there is visible rather than silent.

### Wiring
A `track-red` job is added to `e2e-nightly.yml` (label `e2e-nightly-red`)
and `us2-kind-integration.yml` (label `us2-kind-red`):
- `needs` points at the lane job, and the job runs with `always()`.
- It runs only on `schedule`, or on dispatches from `main`.
- Job-scoped permissions: `issues: write`, `actions: read`,
  `contents: read`.

### Review round 1
- **nightly-red-tracker-jq-mappings:** the fake `gh` now honors `--jq`. It
  pipes realistic gh JSON through the real `jq` with the script's own
  expression, so all three mappings run for real (tracker lookup, streak
  count, failed-step listing). New tests:
  - `TestNightlyRedTracker_RealJqOverRealisticState`: three open trackers
    resolve to the oldest, #41. The streak counts only this lane's
    marker+❌ comments (4 → 6), ignoring greens, human noise and another
    lane's marker. The step listing names only the failed steps.
  - `TestNightlyRedTracker_IssueViewFailureStillUpdates`: the streak
    degrades to 2 and the comment is still posted.
  - `TestNightlyRedTracker_IssueListFailureIsLoud`: the job exits
    non-zero.
- **worklog-format:** this entry is now on the README-LLM template.

---

## Key Decisions

- **One issue per red streak, closed on the first green.** A later red
  opens a fresh issue, so each streak has its own history. An issue that
  stays open forever trains people to ignore it.
- **Fenced to schedule and main dispatch.** Verification dispatches on
  branches (which this story uses heavily) must never open or close the
  main lane's tracker.
- **Lookup failure is loud and fails the job; enrichment failures
  degrade.** A failed tracker lookup is exactly the "silently files
  nothing" class this script exists to prevent.

---

## Blockers

None.

---

## Tests Run

- `go test -run NightlyRed ./tests/ghaworkflows/`: 9/9 PASS.
- Revert demonstration (local, restored afterwards): I dropped `sort_by`
  from the lookup and the `❌` filter from the streak.
  `TestNightlyRedTracker_RealJqOverRealisticState` went red: it updated
  #58 instead of #41, with streak 2.
- The step-listing jq was checked against the real red run 51969946761.

---

## Next Steps

After merge, the first scheduled red of `e2e-nightly` should open
`e2e-nightly-red`. Confirm the issue appears with the failed steps. Then
confirm that the first green run after #2521 closes it.

---

## Files Modified

- `hack/nightly-red-tracker.sh` (new)
- `tests/ghaworkflows/nightly_red_tracker_test.go` (new)
- `.github/workflows/e2e-nightly.yml`
- `.github/workflows/us2-kind-integration.yml`
- `CHANGELOG.md`
- `worklogs/1524_2026-12-27_nightly-red-tracker.md` (new)
