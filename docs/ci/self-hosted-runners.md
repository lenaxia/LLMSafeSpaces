# Self-hosted CI runners: runner model, trust boundary, rollback

CI can run its heavy jobs on a self-hosted runner scale set (`llmsafespaces-ci`)
on a separate, CI-only EKS cluster (built in `llmsafespaces-aws-cdk` /
`llmsafespaces-ops-prod`). This page covers how a job ends up on that runner,
who can put it there, and how to switch back.

## Runner model

| Job class | `runs-on` | Examples |
|---|---|---|
| **Heavy** (self-hosted-eligible) | `${{ needs.runner.outputs.label }}` | ci.yml `test`, `test-full`, `board-generation-suite`; the kind/e2e legs (e2e-nightly, e2e-attachments, us2-kind, s5-overlay, flake-nightly, envtest); Posture gate; Workspace lifecycle; pi e2e; TLA; Secrets Integration |
| **Heavy, hosted carve-out** | `${{ matrix.profile == 'netlag' && 'ubuntu-24.04' \|\| needs.runner.outputs.label }}` | flake-nightly `legs`: the netlag cells run `tc netem` on lo (needs CAP_NET_ADMIN, which the runner pods lack) so they stay GitHub-hosted |
| **Pinned self-hosted** | a literal self-hosted label, gated `if: needs.runner.outputs.trusted == 'true'` | ci-runner-canary (`llmsafespaces-ci`); `lenaxia-dind-runner` lanes (shared-folder-spike, US-70 pool, dind smoke) |
| **Publishing** | a literal GitHub-hosted label (or a matrix of them), always | image build/push and manifest merges, release.yml (all jobs), base-image, image-build, publish-relay-binaries, docs deploy, signing, SBOM, chart, SDK publishes |
| **Everything else** | a literal GitHub-hosted label | lint, change detection, review/AI callers, bump bots, trackers |

Each workflow that has a heavy job calls the reusable runner-selection
workflow as its `runner` job:

```yaml
jobs:
  runner:
    uses: ./.github/workflows/ci-runner.yml
  test:
    needs: [runner, changes]
    runs-on: ${{ needs.runner.outputs.label }}
```

`ci-runner.yml` runs one small GitHub-hosted job that runs
`hack/ci-trusted-actor.sh` and returns two outputs:

- `label`: the repo variable `vars.CI_RUNNER` when the run is trusted and the
  variable is set, and `ubuntu-24.04` (GitHub-hosted) in every other case;
- `trusted`: `true` / `false`.

`vars.CI_RUNNER` is read in exactly one place, `ci-runner.yml`.

### Runner image

The `llmsafespaces-ci` runners use `ghcr.io/lenaxia/llmsafespaces-ci-runner`,
built from `.github/ci-runner-image/Dockerfile` by `ci-runner-image.yml`
(GitHub-hosted, amd64 only) and pinned by digest in llmsafespaces-ops-prod
`ci-cluster/apps/arc-runners/helm-release.yaml`. It is `actions-runner` plus
the ubuntu-24.04 hosted tools that heavy jobs call without installing them
(kubectl, make/gcc/g++, psql, redis-cli, node/npm, yq, docker compose, helm,
kind, buf, protoc, shellcheck, and the usual CLI utilities). Go, Java and
Python still come from the `setup-*` actions. The bare `actions-runner`
image lacks these, so jobs failed only on self-hosted runners.

A heavy job that starts using a new preinstalled tool must either install
it in a step or add it to the Dockerfile **and** the toolset check in
`ci-runner-canary.yml`, then move the digest pin in ops-prod.

## Trust boundary

**The trusted-actor allowlist** lives in one place, the `TRUSTED_ACTORS` array in
`hack/ci-trusted-actor.sh`:

- `lenaxia` (the owner)
- `agentic-actor-coder[bot]` (the agentic-actor bot that authors PRs)
- `ai-workflows-propagation[bot]` (the ai-workflows pin-bump PRs)
- `renovate[bot]`
- `github-actions[bot]` (the bump and renumber workflows)

**A run is trusted when:**

| Event | Rule |
|---|---|
| `pull_request` | the PR head repo is this repo, **and** the PR author is allowlisted, **and** the actor is allowlisted, **and** on a re-run the triggering actor is allowlisted too |
| `push`, `merge_group`, `workflow_dispatch` | the actor and the triggering actor are allowlisted |
| `schedule` | always trusted, because it runs default-branch code and takes no PR input |
| anything else (`pull_request_target`, `issue_comment`, `workflow_run`, …) | never trusted |

An untrusted run is **not skipped**. Its heavy jobs run on GitHub-hosted
`ubuntu-24.04`. The pinned self-hosted jobs are skipped instead, because they
have no hosted equivalent.

**Guarantees that `tests/ghaworkflows/self_hosted_runners_test.go` checks on
every workflow:**

1. Every job that can land on a self-hosted runner is either a heavy job that
   takes `runs-on` from `needs.runner.outputs.label`, or a pinned job whose `if:`
   leads with `needs.runner.outputs.trusted == 'true' && …`. Both kinds must
   list `runner` in `needs`. The set of heavy jobs is pinned exactly.
2. No self-hosted-eligible job is in a `pull_request_target` workflow.
3. No publishing job can select a self-hosted runner. A job counts as
   publishing if any of these is true:
   - it is in a publishing workflow;
   - it holds write on `contents`, `packages`, `id-token`, `attestations`,
     `pages` or `deployments`;
   - it uses a login, release, publish or signing action.
4. Self-hosted-eligible jobs hold no write grants.
5. Every workflow declares a read-only top-level `permissions:` block. Job-level
   write grants are allowlisted per workflow, scope by scope.
6. Every third-party `uses:` is pinned to a full commit SHA with a `# vX.Y`
   comment. First-party `./` refs are exempt. So is `lenaxia/ai-workflows@vX.Y.Z`:
   it is the owner's repo, and its propagation bot rewrites those refs to the
   new tag on every release.
7. The allowlist and the script's decisions are pinned by a table of cases
   (fork PRs, untrusted authors, pushers and re-runs, `pull_request_target`,
   unset or malformed variable).

**Limits of the in-repo guard.** On `pull_request` events, GitHub runs the
PR's own copy of the workflow files and the script. Someone who can get a run
started could edit both. So the in-repo guard mainly stops an ordinary PR
(one that changes code but not CI) from running on the self-hosted runners.
The hard boundary is enforced outside the repo:

- the repo interaction limit is `collaborators_only`, renewed monthly by the
  orchestrator;
- workflow runs on fork PRs need approval for all external contributors, so a
  maintainer reviews the diff, including any workflow edits, before anything
  runs;
- the scale set is registered to this repository only and runs with no cloud
  credentials (no IMDS or Pod Identity; `ci-runner-canary.yml` checks this);
- self-hosted jobs get a read-only `GITHUB_TOKEN` and no publishing
  credentials.

## Switching and rollback

- **Move heavy jobs to self-hosted:** set the repository variable
  `CI_RUNNER=llmsafespaces-ci` (Settings → Secrets and variables → Actions →
  Variables, or `gh variable set CI_RUNNER --body llmsafespaces-ci`).
- **Roll back right away:** delete the variable (`gh variable delete CI_RUNNER`)
  or set it to `ubuntu-24.04`. The next run is back on GitHub-hosted runners.
  No code change is needed. Runs already queued on the old label finish (or
  can be cancelled) on the runners they were given.
- A value that is not a single runner label (for example a JSON array) is
  ignored, with a warning, and the job falls back to `ubuntu-24.04`.

## Token permissions

Every workflow's top-level `permissions:` block is read-only (`contents:
read`). Write grants are set on the job that needs them, such as:

- the review or coverage comment (`pull-requests: write`);
- the worklog renumber push (`contents: write`);
- image pushes (`packages: write`);
- releases (`contents: write`);
- keyless signing (`id-token: write`).

Because of this, the repository's default workflow token can be set to
read-only (Settings → Actions → General → Workflow permissions) without
breaking any workflow.
