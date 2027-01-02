# Home ARC: routing, pins and the -home runner image

Date: 2027-01-02. Design: the home-ARC (no-DinD) design rev 2/3, §1-§3, §5.

## What changed

- `hack/ci-trusted-actor.sh`: `merge_group` dropped from the trusted events;
  new `runs-on-small` render; `sync` keeps each line's large/small variant.
- Routing: large set = ci `test`, `test-full`. Small set = ci `changes`,
  envtest, tla `changes` and `tlc`, flake-nightly `legs` (netlag/cpuquota
  carve-out kept). The 9 formerly routable Docker jobs and
  secrets-integration `changes` are `ubuntu-24.04` literals. The US-70 pool
  and shared-folder-spike leave the retired `lenaxia-dind-runner` for hosted;
  `lenaxia-dind-smoke.yml` is deleted.
- `test-root-seams`: the sudo protected-symlinks step, hosted, in `required`.
- helm/promtool installs: `command -v` guarded, `~/.local/bin`, no sudo.
- Pins: `TestSelfHosted_DockerJobsNeverRoutable` (+ mutation),
  `TestSelfHosted_PredicateExcludesMergeGroup`,
  `TestSelfHosted_HomeJobsNeedNoRoot`,
  `TestSelfHosted_HeavyGoPackagesNeedNoDocker`; the trust table's
  `merge_group` rows flip to hosted; the small expression has its own truth
  table; the evaluator learns `format()`.
- The runner Dockerfile gets a `home` stage on top of `base`, and
  `ci-runner-image.yml` builds both targets in its one job (triggers
  unchanged). A separate Dockerfile FROM an ARG would fail
  `TestDockerfiles_BaseImagesDigestPinned` (#1330).

## Not in this PR

- The ci-runner-canary still targets the AWS `llmsafespaces-ci` set: moving
  it to `llmsafespaces-home` would route a job to the new label before the
  owner's go.
- `local-services` (Postgres/Redis without `services:`), the envtest cache
  path and opencode via `gh release download`: the follow-up PR.

## Review round 1 (head 8026094a1, CHANGES_REQUESTED)

- **spike-fork-pr-unguarded:** the trusted-predicate `if:` is back on
  shared-folder-spike (the `pull_request` trigger stays for the maintainer's
  PRs). New pin `TestSelfHosted_LongHostedJobsGuardUntrustedPRs`: any
  pull_request-triggered job over 180m, plus the explicit list
  (shared-folder-spike), must carry exactly the shared guard. The 60-180m PR
  lanes keep their unguarded, pre-existing behaviour.
- **rollback-sentinel-small-label:** `runs-on-small` now has
  `!startsWith(vars.CI_RUNNER, 'ubuntu-')`, so `CI_RUNNER=ubuntu-24.04` (or any
  hosted label) resolves the small set to `ubuntu-24.04`. `smallLabel` no
  longer blesses `<hosted>-small`. New trust rows cover rollback on push,
  schedule and ubuntu-latest. `TestSelfHosted_RollbackSentinelHostedOnBothSets`
  checks both sets directly, without smallLabel, and reddens the unguarded
  expression. The evaluator learns `startsWith`.
- Merged origin/main (#2784 CI cost filters, #2758, #2828, #2832, #2661 ...):
  the tla `tlc` `if:` takes main's job-level gate; `test-root-seams` gates on
  the `code` filter like test-full, and is added to `ciGoSuite` and the
  workflow-costs gated-jobs and inventory tables. The `Required:` aggregators
  stay hosted literals.
