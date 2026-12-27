# Worklog: nightly flake lane for the real-binary legs — -count=5 under GOMAXPROCS=1 and a CPU quota, per-test failure rates, flaky-test issues

**Date:** 2026-12-27
**Session:** Board task `tsk-bronze-cyclone-triumphs` (coverage audit S10, gap 9; `test-audit/01-matrix.md` §4 row "TestIntegration1722 flake #2566", §5 gap 9).
**Status:** Complete (pending the CI evidence linked from the PR)

---

## Objective

The real-binary legs of `ci.yml`'s `origin-plugin-pin` run once per PR on a 4-vCPU runner. `TestIntegration1722` failed 4 of 183 freeze-pin jobs because of two test-side races (#2566). Nothing tracked per-test failure rates, so the first signal was a red merge gate on an unrelated PR.

## Design

- **`.github/workflows/flake-nightly.yml`** runs nightly at 03:41 UTC, on `workflow_dispatch` (inputs `count`, `quota_pct`), and on PRs that touch its own files.
  - The matrix is 7 legs × 2 profiles. The legs are every Go `go test -tags=integration -run … ./pkg` step of `origin-plugin-pin`.
  - LEG 5 (a shell contract script) and the #2480 Playwright cell are out of scope.
- **`hack/flake-leg.sh`** runs the precompiled test binary (`go test -c`, built unthrottled) through `go tool test2json` with `-test.count=$COUNT`, in the package directory.
  - `gomaxprocs1`: `GOMAXPROCS=1`.
  - `cpuquota`: `GOMAXPROCS=1`, plus a cgroup v2 `cpu.max` of QUOTA_PCT% (default 50%) of one CPU. The quota covers the test and its opencode child. The subshell moves itself into the cgroup, and `cpu.stat` (`nr_throttled`, `throttled_usec`) is recorded as evidence that the throttle took effect.
  - The stream goes to `results.jsonl`, and a readable copy goes to the job log (jq).
- **`pkg/flakereport` + `cmd/flakereport`** (Go decides, bash gathers).
  - Parses each cell's stream and tallies pass/fail/skip per test per cell.
  - A package failure with no failing test counts as `(package)`, a test still in flight at EOF counts as a failed execution, and a cell with no stream counts as `(leg).<id>`. A dead leg is never a silent zero.
  - Merges tonight with up to 13 earlier scheduled nights (their `flake-summary` artifacts, 90-day retention) into a 14-night window.
  - A test is flaky when its window failure rate is **strictly above 1%** and it has at least one failure.
  - Writes `flake-report.md` (to the run summary and the artifact), `flake-report.json`, `flake-summary.json` (the next nights' history) and `flaky.tsv` with issue bodies.
- **`hack/flake-issues.sh`** opens one `flaky-test` issue per flaky leaf test, titled `Flaky test: <pkg>.<Test>`. If an open issue with that exact title exists, it comments on it instead. It does not auto-close (a quiet fortnight is not a fix). Pull-request and branch-dispatch runs are DRY_RUN.

## Why 1% over a window

With `-count=5` × 2 profiles, one night gives 10 executions per test, so any single failure is 10% or more. The window makes the rate meaningful for tests that fail rarely: 14 nights give about 140 executions, so 1% is about 1.4 failures. Tonight's tallies are shown next to the window figures.

## Verification

- `pkg/flakereport` unit tests: `-count` tallies, the subtest/parent leaf rule, no double count of a package fail, in-flight-at-EOF, the strict threshold (1/100 is not flaky), history-only failures staying flaky, the markdown and issue body, and an output round-trip.
- `tests/ghaworkflows/flake_nightly_test.go`:
  - the matrix covers every `origin-plugin-pin` Go leg (checked by deleting one leg locally → red);
  - wiring: schedule, `report` `if: always()`, issues:write, DRY_RUN fencing;
  - `flake-leg.sh` executed against a fake test binary (GOMAXPROCS=1, `-test.count`, cwd, stream contents);
  - `flake-issues.sh` against the fake gh (create, exact-title update, fuzzy-title non-match, dry run, empty).
- CI evidence (linked from the PR):
  - this PR's own run (all 14 cells on current main);
  - a throwaway PR that reverts `abort_busy_clear_1722_integration_test.go` to its pre-#2566 version. That run is red, and its report flags the 1722 test above the threshold.
