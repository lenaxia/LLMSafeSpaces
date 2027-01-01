# NNNN — merge queue prerequisite: merge_group on every required workflow

Owner decision 2026-12-31: `main` merges through a GitHub merge queue.
Before this change, each merge made the other approved PRs stale, the
merge watcher merged main into them, and each one re-ran full CI three or
four times. The queue runs CI once per PR, on main + the PRs ahead of it.
The prerequisite is that every required check reports on the
`merge_group` event. No workflow did.

## Changes

- `docs/ci/required-checks.md` is the required set (CI, Security scan,
  Secrets Integration, E2E (PR), TLA model checking). Each workflow
  contributes ONE check, its `required` aggregator job
  (`hack/ci-required-gate.sh`: every needed job is success or skipped).
  The ruleset stays fixed when jobs come and go.
- Each of those workflows now has `merge_group: {types: [checks_requested]}`.
- `ci.yml`: every publish guard (`event_name != 'pull_request'`) now
  also excludes `merge_group`, so a queue commit never pushes images.
  The opencode/pi bump-fixture gates also run on merge groups.
- `security-scan.yml`: `gitleaks-history` stays off merge groups.
- `tla-model-checking.yml`: the workflow-level `paths` filter is now a
  job-level `changes` gate (`hack/ci-paths-changed.sh`). With the old
  filter, an untouched PR never got the check, and merge_group has no
  paths support.
- `tests/ghaworkflows/required_checks_test.go` checks each row of the
  doc table: merge_group trigger, no workflow-level paths filter, a
  correctly named `if: always()` aggregator that needs every
  non-advisory job, no `github.event.pull_request.*` outside
  PR-restricted jobs, and no publish guard that is true on a merge group.
  It also executes both hack scripts.

## Not in the required set (still PR-gated by the orchestrator)

PR Review (its verdict is the required approval), Posture Gate, Envtest,
Migration safety, Workspace lifecycle, pi e2e (path-filtered lanes whose
trigger shapes are pinned elsewhere; converting them like TLA is a
follow-up), the mutation threshold ratchet, and the /shared spike.

## Direct pushes to main

`worklog-renumber.yml` pushes its numbering commit straight to main with
`GITHUB_TOKEN`. Under a ruleset with required checks or a merge queue,
that push is rejected unless the actor bypasses the ruleset. This is the
one bypass the ruleset needs (see the PR body).
