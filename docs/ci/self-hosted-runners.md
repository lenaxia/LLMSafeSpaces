# Self-hosted CI runners: runner model, trust boundary, rollback

CI can run its heavy jobs on a self-hosted runner scale set (`llmsafespaces-ci`)
on a separate, CI-only EKS cluster (built in `llmsafespaces-aws-cdk` /
`llmsafespaces-ops-prod`). This page covers how a job ends up on that runner,
who can put it there, and how to switch back.

## Runner model

| Job class | `runs-on` | Examples |
|---|---|---|
| **Heavy** (self-hosted-eligible) | the shared trusted expression (below) | ci.yml `test`, `test-full`, `board-generation-suite` and their `changes` prerequisite; secrets-integration `changes`; tla-model-checking `changes`; the kind/e2e legs (e2e-nightly, e2e-attachments, us2-kind, s5-overlay, flake-nightly, envtest); Posture gate; Workspace lifecycle; pi e2e; TLA; Secrets Integration |
| **Heavy, hosted carve-out** | `(matrix.profile == 'netlag' \|\| matrix.profile == 'cpuquota') && 'ubuntu-24.04' \|\| ` + the shared trusted expression | flake-nightly `legs`: netlag runs `tc netem` on lo (needs CAP_NET_ADMIN) and cpuquota writes the cgroup tree (read-only in the runner pods), so both stay GitHub-hosted; gomaxprocs1 follows the switch |
| **Pinned self-hosted** | a literal self-hosted label, gated `if:` on the shared trusted predicate | ci-runner-canary (`llmsafespaces-ci`); `lenaxia-dind-runner` lanes (shared-folder-spike, US-70 pool, dind smoke) |
| **Publishing** | a literal GitHub-hosted label (or a matrix of them), always | image build/push and manifest merges, release.yml (all jobs), base-image, image-build, publish-relay-binaries, docs deploy, signing, SBOM, chart, SDK publishes |
| **Everything else** | a literal GitHub-hosted label | lint, change detection, review/AI callers, bump bots, trackers |

There is no runner-selection job. Each heavy job decides its runner itself,
in `runs-on`, with one shared expression:

```yaml
    runs-on: ${{ (<trusted>) && vars.CI_RUNNER || 'ubuntu-24.04' }}
```

and each pinned self-hosted job gates on the same predicate:

```yaml
    if: ${{ <trusted> }}
```

`<trusted>` is the trust rule below, written as a GitHub expression with the
allowlist inlined as `fromJSON('[...]')`. It is long, so nobody types it:
`hack/ci-trusted-actor.sh` renders it from the allowlist and the workflows
carry verbatim copies.

- `hack/ci-trusted-actor.sh runs-on` / `if` prints the current expressions.
- `hack/ci-trusted-actor.sh sync` rewrites every copy in `.github/workflows`
  (the `runs-on:` lines that read `vars.CI_RUNNER`, and the `if:` lines that
  test `github.triggering_actor`), keeping any hosted carve-out prefix.
- `hack/ci-trusted-actor.sh check` exits non-zero if any copy has drifted.

The result is `vars.CI_RUNNER` when the run is trusted and the variable is set,
and `ubuntu-24.04` (GitHub-hosted) in every other case. An unset or empty
variable is falsy, so it falls through to the hosted label.
`vars.CI_RUNNER` appears only inside copies of this expression.

**Why no selector job.** #2786 first did this in a reusable `ci-runner.yml`
job (`runner / Select runner`) that every heavy job `needs:`. That job ran
GitHub-hosted, once per workflow, so each PR still spent about six hosted
jobs just choosing runners, against the account's cap of about 20
concurrent hosted jobs. Every heavy job also waited behind the hosted backlog
for it. Evaluating the rule in `runs-on` costs no job and no wait.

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
`hack/ci-trusted-actor.sh`. To change it, edit the array, run
`hack/ci-trusted-actor.sh sync`, and update the pin in the test. The list:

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

The trust boundary lives in each job's `runs-on` (and the pinned jobs' `if:`),
so no other job's output can widen it. Logins compare case-insensitively, like
all GitHub expression string comparisons. GitHub logins are case-insensitive
too, so `Lenaxia` is the same account as `lenaxia`.

An untrusted run is **not skipped**. Its heavy jobs run on GitHub-hosted
`ubuntu-24.04`. The pinned self-hosted jobs are skipped instead, because they
have no hosted equivalent.

**Guarantees that `tests/ghaworkflows/self_hosted_runners_test.go` checks on
every workflow:**

1. Every job that can land on a self-hosted runner is either a heavy job whose
   `runs-on` is exactly the shared expression, or a pinned job whose `if:` is
   exactly the shared predicate, both as rendered by the script. The set of
   heavy jobs is pinned exactly. No workflow has a selector job
   (`ci-runner.yml` is gone) and nothing reads `needs.runner`.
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
7. The allowlist is pinned. The expression text the workflows carry is run
   through a small GitHub-expression evaluator (`gha_expr_test.go`) against a
   truth table: fork PRs, untrusted authors, pushers and re-runs, push to main,
   `merge_group`, `schedule`, `pull_request_target`, and an unset or empty
   variable. A mutation test checks that dropping any one clause of the
   predicate turns at least one row red.

**Limits of the in-repo guard.** On `pull_request` events, GitHub runs the
PR's own copy of the workflow files, including the expression. Someone who can
get a run started could edit it. So the in-repo guard mainly stops an ordinary PR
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
- The variable is used verbatim as one label. A value that is not a real
  runner label (for example a JSON array, which #2786's script used to reject)
  does not widen trust, because untrusted runs never read it. But trusted jobs
  then wait for a runner that does not exist until the variable is fixed or
  deleted.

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

### Shared egress IP: GitHub API rate limits are shared

The self-hosted runners leave the cluster through two shared NAT IPs.
GitHub's unauthenticated API limit (60 requests/hour) is per IP, so every
unauthenticated call from every runner draws on the same small quota.
`mise install` in `runtimes/base/Dockerfile` calls the GitHub API (release
lookup, attestation verification); kind lanes failed in "Build and load
images" with `403 Forbidden: API rate limit exceeded`. Every CI build of a
mise Dockerfile now passes the job's read-only `GITHUB_TOKEN` as the
BuildKit secret `github_token` (`docker build --secret
id=github_token,env=GITHUB_TOKEN`, or build-push-action `secrets:`). The
mise step mounts it as `GITHUB_TOKEN` for that step only: never an
ARG/ENV, never in a layer. Without the secret (forks, local builds) the
build is unauthenticated, as before. Any new tool that calls the GitHub API
from a self-hosted job should authenticate the same way.
`tests/ghaworkflows/mise_github_token_test.go` and
`local/runtime_dockerfiles_test.go` pin both sides.

### No hosted prerequisites

A heavy job that `needs` a GitHub-hosted job is not even created until
that job gets a hosted slot. After #2787 removed the selector job, ci.yml's
and secrets-integration.yml's `changes` jobs still ran hosted and held
their heavy jobs back 20–46 minutes on 2027-01-01. Both now take the
shared trusted expression. `TestSelfHosted_HeavyJobsNeedNoHostedJob` fails
when any heavy job needs a job on a hosted label.
