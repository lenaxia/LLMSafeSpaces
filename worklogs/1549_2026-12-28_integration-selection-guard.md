# Worklog: CI guard for never-selected integration/envtest tests, and tier-1 in CI

**Date:** 2026-12-28
**Session:** Board task `tsk-candid-cliff-stencils` (coverage audit S6, gap 5; `test-audit/01-matrix.md` §2.3).
**Status:** Complete (PR open)

## Objective
Files behind `//go:build integration` or `//go:build envtest` are invisible to the `go test ./...` lanes. The audit (`raw/orphans.py`) found 47 integration and 8 envtest tests that no workflow selected. It also found that no workflow called `make harness-behavior-tier1`, although `tests/harness/README.md` says it runs on every PR. Goal: give those tests a lane, and fail CI when a tagged test has none.

## Work Completed
- `tests/ghaworkflows/integration_selection_test.go`: a Go port of `raw/orphans.py`, run by the `test` jobs.
  - Reads every workflow with yaml.v3, skips jobs and steps with `if: false`, and follows `make <target>` through the Makefile, including prerequisites.
  - Evaluates each test file's build constraint against the invocation's `-tags` (go/build/constraint). A `!integration` file therefore does not count, and a `-tags envtest` step does not select an integration file.
  - Splits `-run` and `-skip` like `go test` (`testing/match.go` `splitRegexp`): alternatives on top-level `|`, levels on `/`. So `TestBoardSuite/(A|B)` selects only suite methods A and B of the suite that `TestBoardSuite` runs.
  - Honours `-skip` (review r1): a test whose name `-skip` matches in full is not selected by that invocation, and a skipped suite runner unselects all of its methods. A partial `-skip` match (`TestX/Sub` against top-level `TestX`) skips only subtests, so the test still counts, as in `go test`.
  - `unselectedAllowlist`: tests that cannot run in CI, each with a reason. They are the AWS driver, two child-process entry points and the pi real-binary pin (#2667). A stale entry fails the test.
  - `pendingSelection`: tests whose selector is in an open PR (#2638 keyrewrap, #2663 envtest, #2666 real-binary legs). A stale entry only logs, so the PRs can merge in any order.
  - `TestIntegrationSelection_FixtureOrphanIsReported`: a fixture repo under `testdata/integration_selection`. Its four orphans are an orphan integration test, a suite method outside `-run`, an envtest selected only by an `if: false` job, and a file with the wrong tag set. The fixture also has a skip-only lane (`pkg/d`): a test and a suite method that the lane's `-skip` removes. The guard must report exactly those six.
- `ci.yml` job `harness-behavior-tier1`: `make harness-behavior-tier1 GOTEST="go test -v"`, with a postgres service so the questioncallback leg runs instead of skipping.
- `secrets-integration.yml`: `TestIntegrationBoardManagerMoveStageBulk|TestIntegrationBoardCreateProjectCreatorModelRestArm` is added to the manager-semantics step. A new verbose step runs `./api/migrations/` (the populated up/down pins for 000052, 000055 and 000058).
- `envtest.yml`: a new step for `TestEnvtestAgentdSidecar|TestEnvtestUS4B|TestEnvtestBuildCache`.

## Key Decisions
- Tests are matched by name and build constraint, not by running `go test -list`. That keeps the guard fast enough for the `-short` lane.
- Pending entries log rather than fail when stale. If they failed, the PRs would be forced to merge in order; the allowlist itself stays strict.

## Blockers
None.

## Tests Run
- `go test ./tests/ghaworkflows/ -run TestIntegrationSelection -v`, counted on the final tree. On head (rebased on `0cb02921e`): 914 tagged, 873 selected, 41 unselected; all 41 are exempted (4 allowlisted, 37 pending), so 0 net. The review measured base `ba392275a`: 55 unselected (913 − 858), 14 net of the exemptions. Those 14 are the tests this PR selects.
- `go test -tags integration -v ./tests/harness/sendsettle/ ./tests/harness/metaaction/`: PASS.
- `-skip` fix (r1): with `inv.Skip = val` removed locally, `TestIntegrationSelection_FixtureOrphanIsReported` fails (the `pkg/d` pair is reported as selected) and `TestIntegrationSelection_ParseGoTest` fails. With it restored, all six `TestIntegrationSelection_*` tests pass. On the real tree the counts are unchanged (914 / 873 / 4 / 37): the one live `-skip` (`secrets-integration.yml:153`) has a dedicated `-run` step for the suite it skips.
- Red demo: throwaway PR #2669 adds an unselected integration test, and the guard fails on it.

## Next Steps
Drop the `pendingSelection` entries once #2638, #2663 and #2666 merge.

## Files Modified
- `.github/workflows/ci.yml`, `.github/workflows/envtest.yml`, `.github/workflows/secrets-integration.yml`
- `CHANGELOG.md`
- `tests/ghaworkflows/integration_selection_test.go`, `tests/ghaworkflows/testdata/integration_selection/**`
- `worklogs/1549_2026-12-28_integration-selection-guard.md`
