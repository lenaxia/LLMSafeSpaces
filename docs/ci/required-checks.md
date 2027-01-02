# Required checks and the merge queue

> **Status (2026-12-31): no merge queue.** `lenaxia/LLMSafeSpaces` is owned
> by a personal account, and GitHub offers merge queues only on
> organization-owned repositories. The `merge_group` triggers below are
> inert: nothing depends on them, and if a queue ever exists they run the
> full, unfiltered set. The `Required: <workflow>` aggregators are what
> matters today. Each is the one check per workflow that reports on every
> PR, including PRs whose path filters skip every heavy job
> ([workflow-costs.md](workflow-costs.md)).

`main` merges through a GitHub merge queue (squash). The queue builds a
temporary `gh-readonly-queue/main/pr-<n>-<sha>` commit (main + the PRs ahead
in the queue + this PR), fires the `merge_group` event (type
`checks_requested`) on it, and merges once every **required check** passes
on that commit. A required check that never reports stalls the queue until
its timeout, so every workflow below must trigger on `merge_group`.

## The required set

Each workflow contributes exactly **one** required check: its `required`
aggregator job. The aggregator `needs` every gating job in the workflow,
runs under `if: always()`, and fails unless each needed job concluded
`success` or `skipped` (`hack/ci-required-gate.sh`). The ruleset therefore
never changes when a workflow gains or loses a job. Update `needs` instead.
A path-gated lane that the change doesn't touch reports `skipped`, which
counts as passing.

`tests/ghaworkflows/required_checks_test.go` parses the table below and
checks the following:

- the workflow file exists and its `name:` matches;
- it triggers on `merge_group` with `types: [checks_requested]` and has no
  workflow-level `paths` / `paths-ignore` filter on `pull_request` (a
  required check has to report on every PR and every merge group; heavy
  jobs are path-filtered at job level instead, see
  [workflow-costs.md](workflow-costs.md));
- the required check is the `name:` of a `required` job with
  `if: always()` that runs `hack/ci-required-gate.sh`;
- that job `needs` every other job in the workflow except the advisory
  ones listed below;
- no job in a `merge_group` workflow reads `github.event.pull_request.*`
  unless its `if:` restricts it to `pull_request` events.

<!-- required-checks:begin -->
| Workflow | File | Required check | Advisory jobs (not gated) |
|---|---|---|---|
| CI | `.github/workflows/ci.yml` | `Required: CI` | `coverage-delta`, `sdk-canary`, `track-red` |
| Security scan | `.github/workflows/security-scan.yml` | `Required: Security scan` | |
| Secrets Integration | `.github/workflows/secrets-integration.yml` | `Required: Secrets Integration` | |
| E2E (PR) | `.github/workflows/e2e-pr.yml` | `Required: E2E (PR)` | |
| TLA model checking | `.github/workflows/tla-model-checking.yml` | `Required: TLA model checking` | |
<!-- required-checks:end -->

Why the advisory jobs aren't gated:

- `coverage-delta` only posts the coverage comment on a PR and doesn't
  run on `merge_group`. The 50% floor is enforced in `test`.
- `sdk-canary` is `continue-on-error` until its workspace scenarios are
  fixed. When it's made blocking, add it to CI's `required.needs`.

## The ruleset

`docs/ci/merge-queue-ruleset.json` is the exact ruleset payload.
`required_checks_test.go` pins its required contexts to the table. It's a separate ruleset
from "Main Branch Protection" (deletion + non-fast-forward, no bypass), so
the one bypass below doesn't weaken those two rules. An admin applies it
in one step:

```sh
gh api -X POST repos/lenaxia/LLMSafeSpaces/rulesets --input docs/ci/merge-queue-ruleset.json
```

- **Bypass: GitHub Actions (integration 15368), mode `always`.**
  `worklog-renumber.yml` pushes its numbering commit straight to `main`
  with `GITHUB_TOKEN`, and required status checks and the merge queue
  reject direct pushes. No other workflow pushes to `main`: releases push
  tags only, and the version bumps open PRs. If GitHub refuses the
  Actions app as a bypass actor, drop that entry. The renumber push then
  has to move to an App installation token, with that App as the bypass
  actor.
- **Required checks** are pinned to `integration_id` 15368 so that no
  other app can post a same-named status.
- **Pull request rule**: one approval (the AI review's APPROVED verdict),
  stale approvals dismissed on push, and squash as the only merge method.
- **Merge queue**: `SQUASH`, `ALLGREEN` (every entry's group must pass),
  up to 5 groups building at once, 1–5 PRs per merge (5 min wait), and a
  360 min check timeout. CI's wall-clock time under runner contention is
  measured in hours.

## What a merge group run does

- **Publishing never happens.** In CI, every image push, login, digest
  export and manifest merge is gated on
  `github.event_name != 'pull_request' && github.event_name != 'merge_group'`.
  `gitleaks-history` (push/schedule only) is gated the same way.
- **The full set runs.** Path filters (`hack/ci-filters.sh`,
  [workflow-costs.md](workflow-costs.md)) apply to `pull_request` events
  only. On a merge group, as on a push to main, every filter is true:
  both Go suites, every lane, and multi-arch image builds (which still
  don't publish).
- **PR-only work stays off it.** `coverage-delta` (the PR comment) keeps
  `if: github.event_name == 'pull_request'`. Nothing in a `merge_group`
  workflow reads `github.event.pull_request.*` (the payload has
  `github.event.merge_group.{head_sha,base_sha,head_ref,base_ref}`
  instead).
- **Concurrency.** Every group key includes `github.ref`, and each queue
  entry has its own `gh-readonly-queue/...` ref, so entries never cancel
  each other. `cancel-in-progress` stays PR-only.

## Workflows that are not in the required set

These still run on PRs, but they don't trigger on `merge_group` and the
ruleset doesn't require them. The orchestrator enqueues a PR
(`gh pr merge --auto --squash`) only when **every** check on the PR head is
green and the PR is approved, so they keep gating at PR time.

| Workflow | Why it isn't queue-required |
|---|---|
| PR Review | The AI review runs once per PR head. Its verdict is the approving review that the ruleset's pull-request rule requires. Re-reviewing a queue commit makes no sense. |
| Posture Gate (kind) | Path-filtered kind lane (`helm/**`, `controller/**`, `api/**`). Its trigger shape is pinned by `local/posture_gate_workflow_test.go`. Candidate follow-up: convert it to a job-level path gate like the TLA lane and add it here. |
| Envtest, Migration safety, Workspace lifecycle integration, pi e2e | Path-filtered lanes with pinned `paths:` triggers. Same follow-up: a job-level `changes` gate (a filter in `.github/ci-filters.txt`) plus a `required` aggregator. |
| Mutation testing (`threshold ratchet`) | Runs only on PRs that edit the thresholds. It compares against `origin/main` and has nothing to add on a queue commit. |
| `/shared` parked-PVC spike | A spike lane, not a gate. |

To add a workflow to the required set:

1. Drop its workflow-level `paths` filter in favour of a `changes` job
   and a filter in `.github/ci-filters.txt` (see `tla-model-checking.yml`).
2. Add `merge_group: {types: [checks_requested]}`.
3. Add a `required` aggregator.
4. Add a row to the table above.
5. Have an admin add the new check name to the ruleset.
