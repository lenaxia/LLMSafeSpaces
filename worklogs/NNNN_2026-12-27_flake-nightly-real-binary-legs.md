# Worklog: nightly flake lane for the real-binary legs — -count=5 under GOMAXPROCS=1 and a CPU quota, per-test failure rates, flaky-test issues

**Date:** 2026-12-27
**Session:** Board task `tsk-bronze-cyclone-triumphs` (coverage audit S10, gap 9; `test-audit/01-matrix.md` §4 row "TestIntegration1722 flake #2566", §5 gap 9).
**Status:** Complete

---

## Objective

The real-binary legs of `ci.yml`'s `origin-plugin-pin` run once per PR on a 4-vCPU runner. `TestIntegration1722` failed 4 of 183 freeze-pin jobs because of two test-side races (#2566). Nothing tracked per-test failure rates, so the first signal was a red merge gate on an unrelated PR.

## Work Completed

- **`.github/workflows/flake-nightly.yml`** runs nightly at 03:41 UTC, on `workflow_dispatch` (inputs `count`, `quota_pct`), and on PRs that touch its own files.
  - The matrix is 9 legs × 3 profiles = 27 cells. The legs are every Go `go test -tags=integration -run … ./pkg` step of `origin-plugin-pin`.
  - LEG 5 (a shell contract script) and the #2480 Playwright cell are out of scope.
- **`hack/flake-leg.sh`** runs the precompiled test binary (`go test -c`, built unthrottled) through `go tool test2json` with `-test.count=$COUNT` and `GOMAXPROCS=1`, in the package directory. Profiles:
  - `gomaxprocs1`: `GOMAXPROCS=1` alone.
  - `cpuquota`: adds a cgroup v2 `cpu.max` of QUOTA_PCT% (default 50%) of one CPU on the test, its opencode child and **one busy loop**. The step fails if `nr_throttled` stays 0.
  - `netlag`: adds `tc netem` on `lo`, LAG_MS ± LAG_MS/2 (default 100ms).
  - The stream goes to `results.jsonl`, and a readable copy goes to the job log (jq).

## Key Decisions

### Calibration: the revert test drove the profile design

All runs below are on throwaway PR #2602, against the pre-#2566 `abort_busy_clear_1722_integration_test.go`, with `-count=5` per cell unless stated.

| Profile | Result | Note |
|---|---|---|
| `gomaxprocs1` | 0/5 failed (twice) | |
| `cpuquota` v1, 50% quota, no busy loop | 0/5 | **The cgroup move had silently failed.** `echo $BASHPID \| sudo tee` takes the pid of the pipeline's subshell: "No such process", `usage_usec 0`. The move is now read before the pipe and verified via `/proc/self/cgroup`. |
| `cpuquota` v2, quota only | 0/5 | Moved correctly, but these legs are mostly idle, so a 50% quota never throttles. Hence the in-group busy loop. |
| `cpuquota` v3, quota + 1 in-group busy loop | **1/5**, `nr_throttled 1685` | |
| CPU contention, 2×nproc busy loops, test at nice 0 / 5 / 10 | 0/10 each | |
| CPU contention, test at nice 15 / 19 | 10/10 and 5/5 failed | **Wrong failure:** "opencode did not become healthy within 30s" (starved boot). Not a profile. |
| `netlag` 10ms / 30ms | 0/5 each | |
| `netlag` 100ms | **5/5** | |

- Every reproduction carries the CI signature of #2566 Mode B: `expected: 2 actual: 3 … the published settle must carry the evidence status`.
- Mode A (`BusyCleared:0`) did not appear under any profile. The worklog-1512 injection for Mode A is a 150ms synchronous lag on one specific frame's ingest. Nothing outside the test reproduces that skew so precisely.
- **`pkg/flakereport` + `cmd/flakereport`** (Go decides, bash gathers).
  - Parses each cell's stream and tallies pass/fail/skip per test per cell.
  - A package failure with no failing test counts as `(package)`, a test still in flight at EOF counts as a failed execution, and a cell with no stream counts as `(leg).<id>`. A dead leg is never a silent zero.
  - Merges tonight with up to 13 earlier scheduled nights (their `flake-summary` artifacts, 90-day retention) into a 14-night window.
  - A test is flaky when its window failure rate is **strictly above 1%** and it has at least one failure.
  - Writes `flake-report.md` (to the run summary and the artifact), `flake-report.json`, `flake-summary.json` (the next nights' history) and `flaky.tsv` with issue bodies.
- **`hack/flake-issues.sh`** opens one `flaky-test` issue per flaky leaf test, titled `Flaky test: <pkg>.<Test>`. If an open issue with that exact title exists, it comments on it instead. It does not auto-close (a quiet fortnight is not a fix). Pull-request and branch-dispatch runs are DRY_RUN.

### Why 1% over a window

With `-count=5` × 3 profiles, one night gives 15 executions per test, so any single failure is 10% or more. The window makes the rate meaningful for tests that fail rarely: 14 nights give about 210 executions, so 1% is about 2 failures. Tonight's tallies are shown next to the window figures.

### PR runs gate on harness integrity only (orchestrator decision A)

The first full run of this PR (run 52182047509, head 955509653; 21 cells, at 7 legs before the `mcp-tools-reach-model` and `ocstorage-gc` legs landed) found two suites that fail under `netlag`. Both are filed as #2621.

| Cell | Failed | Failure |
|---|---|---|
| `origin-e2e/netlag` | 61/65 | `require.NotEmpty(toolResults)` read once, right after `SessionSend` |
| `origin-plugin/netlag` | 6/15 | stub `send_message` never called within 30s |

The other 19 of those 21 cells were green. Under "a red cell is the flake signal", the detector would have blocked its own landing on the flakes it exists to find. So `TEST_FAILURES_GATE` was added to `hack/flake-leg.sh`, and the workflow sets it to `0` on `pull_request` only.

- **A harness-integrity failure always exits 2, under either gate.** It is recorded in `harness-error` in the cell's artifact. The cases are:
  - the cgroup move failed;
  - `nr_throttled` stayed 0;
  - no netem `delay` qdisc on `lo`;
  - the stream has no test verdict (dead, empty, crashed at startup, or a `-run` matching nothing).
- **A test failure** exits with the binary's status when gated. When report-only, it exits 0 with a `::warning`. The stream keeps the fail verdict, so the report job still tallies it.
- **Scheduled and dispatched runs** keep the gate on and file issues as before.

### Other decisions

- Go decides, bash gathers (the runwatchdog pattern). All counting lives in `pkg/flakereport`, and the scripts only run the binary and call `gh`.
- A cell that tested nothing tallies as a failure of `(leg).<id>`: no stream, an empty stream, or no test verdict (review round 0). It never shows up as a zero.
- `max-parallel: 6` keeps the 27 cells from taking every runner away from PR CI.
- Issues are filed for leaf tests only, deduplicated on the exact title, and never auto-closed.

## Blockers

None. Mode A of #2566 could not be reproduced by any profile without editing the test; see above.

## Tests Run

- `go test ./pkg/flakereport/` passes. It covers:
  - `-count` tallies and the leaf rule;
  - no double count of a package failure;
  - in-flight at EOF, and empty or verdict-less streams;
  - the strict threshold, and history-only failures;
  - markdown, the issue body, and output round-trip.
- `go test -run Flake ./tests/ghaworkflows/` passes. It covers:
  - the drift guard (deleting a leg locally turns it red);
  - the wiring;
  - `flake-leg.sh` against a fake test binary;
  - `flake-issues.sh` against the fake gh.
- **Revert test (AC1).** Final run 52176079839 on throwaway PR #2602, nightly configuration, pre-#2566 test: `netlag` failed 5/5 with `expected: 2 actual: 3 … the published settle must carry the evidence status`. `cpuquota` passed 5/5 (`nr_throttled 1224`; an earlier calibration run failed 1/5). `gomaxprocs1` passed 5/5. The run is red.
- **Report and issue (AC2).** The report job of that run published `5/15 33.3% **yes**` for `TestIntegration1722_AbortedLongToolSettlesBusy`, and its `flaky.tsv` lists the test (DRY_RUN on a PR).
  - Running `hack/flake-issues.sh` live on that artifact opened #2606 (label `flaky-test`). A second run commented on #2606 instead of opening a duplicate.
  - #2606 was then closed as a demonstration.
- **Control.** This PR's first full run (52182047509) executed all 21 cells of the then 7-leg matrix with the fixed #1722 test: 19 green, plus the two #2621 cells above. The matrix is now 9 legs × 3 profiles = 27 cells.
- `go test -run Flake ./tests/ghaworkflows/` also covers the gate.
  - `TestFlakeLeg_ReportOnlyGateStillCapturesFailures` checks that report-only exits 0, emits a warning, and keeps the fail verdict in the stream.
  - `TestFlakeLeg_DeadLegIsAHarnessFailureUnderEitherGate` checks three dead-leg shapes × both gates → exit 2.
  - The wiring test pins `TEST_FAILURES_GATE` to `pull_request`.
  - Both new tests fail against the previous `flake-leg.sh`.

## Next Steps

- After merge, watch the first scheduled nights for noise under `netlag`/`cpuquota` in the other legs, and tune `LAG_MS`/`QUOTA_PCT` if a profile flags a test for a reason that is not a race.
- Close throwaway PR #2602.

## Files Modified

- `.github/workflows/flake-nightly.yml` (new)
- `hack/flake-leg.sh`, `hack/flake-issues.sh` (new)
- `pkg/flakereport/{flakereport.go,io.go,flakereport_test.go}` (new)
- `cmd/flakereport/main.go` (new)
- `tests/ghaworkflows/flake_nightly_test.go` (new)
- `CHANGELOG.md`
- this worklog
