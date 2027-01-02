# Worklog: Runner image with hosted-toolset parity for llmsafespaces-ci

**Date:** 2027-01-01
**Session:** The first self-hosted CI runs failed only on llmsafespaces-ci; build a runner image with the hosted tools
**Status:** In Progress

---

## Objective

Make the heavy jobs pass on the self-hosted `llmsafespaces-ci` runners. The
owner set `CI_RUNNER=llmsafespaces-ci` at 21:52 PT on 2026-12-31 and deleted it
again at about 22:25 PT after the first runs failed.

---

## Work Completed

### Root cause of the first self-hosted failures

The runner container was the bare `ghcr.io/actions/actions-runner:2.339.1`. It
has git, curl, jq, python3, docker, sudo and unzip, but none of the other tools
the hosted ubuntu-24.04 image ships. The self-hosted failures (11 failed jobs,
22:03–22:25 PT) were all missing tools:

- Workspace lifecycle (K1–K4): `missing required binary: kubectl`.
- Secrets Integration: `psql: command not found` (exit 127).
- Envtest, Test (-short), Test (full suite, race detector):
  `go: -race requires cgo`. With no gcc on PATH, Go turns cgo off.

Scale-up, DinD, kind, the zot and Athens caches, and the NetworkPolicy all
worked. None of the failures were caused by them.

### Runner image

- `.github/ci-runner-image/Dockerfile`: `actions-runner:2.339.1`
  (digest-pinned), still the non-root `runner` user, plus every tool the 14
  heavy jobs and the `scripts/`, `hack/`, `spec/` and `test/` scripts they call
  use without an install step.
  - apt resolves against a fixed `snapshot.ubuntu.com` date.
  - kubectl, yq, docker compose, node, helm, kind, buf and protoc downloads are
    checked against pinned sha256s. The versions match the hosted image
    (20261129), except kubectl (v1.35.12, the clusters' minor) and protoc (not
    on the hosted image).
  - A final `RUN` fails the build if any required tool is missing.
  - Go, Java and Python stay with the `setup-*` actions.
- `.github/workflows/ci-runner-image.yml`: runs on `ubuntu-24.04`, amd64 only
  (the ci-runners NodePool is amd64), `packages: write` on the one job, SBOM
  and max-mode provenance. It pushes `ghcr.io/lenaxia/llmsafespaces-ci-runner`.
- `ci-runner-canary.yml`: a toolset check step with the same list as the
  Dockerfile. It's mirrored into llmsafespaces-ops-prod `ci-cluster/canary/`.
- `tests/ghaworkflows/ci_runner_image_test.go`:
  - pins the two toolset lists as identical;
  - requires the base to be digest-pinned and the image to end as `USER runner`;
  - requires every `*_VERSION` ARG to have a `*_SHA256`;
  - requires the image workflow to be hosted and amd64 only.

---

## Key Decisions

- The image is built on GitHub-hosted runners and pushed to ghcr, not ECR.
  Publishing stays hosted, no AWS resources are added, and ghcr is already
  reachable from the runners.
- amd64 only, matching the NodePool (`kubernetes.io/arch In [amd64]`).
- The apt snapshot is used instead of per-package version pins, so a rebuild
  is reproducible without pins breaking when the live archive drops old
  versions.

---

## Blockers

None. The ops-prod digest pin follows the first image build on main.

---

## Tests Run

- `docker build` of the Dockerfile locally: passed in 51 s, image 2.17 GB.
  Every tool resolved, and `id` shows uid 1001 `runner` with sudo, the same as
  the base image.
- `go test ./tests/ghaworkflows/`: couldn't run locally because the build
  host's container had no Go module proxy, so the PR's CI runs it.

---

## Next Steps

1. After merge, `ci-runner-image.yml` pushes the image. Check that an
   anonymous pull works; if the new ghcr package is private, the owner makes it
   public.
2. The ops-prod PR pins the digest in
   `ci-cluster/apps/arc-runners/helm-release.yaml` (runner and
   init-dind-externals) and mirrors the canary.
3. Proof: run the canary, then the failed jobs (Workspace lifecycle, Posture
   Gate, `make openapi-validate` in Test (-short), the race test) on
   llmsafespaces-ci. Then the owner re-sets `CI_RUNNER`.

---

## Files Modified

- `.github/ci-runner-image/Dockerfile` (new)
- `.github/workflows/ci-runner-image.yml` (new)
- `.github/workflows/ci-runner-canary.yml`
- `tests/ghaworkflows/ci_runner_image_test.go` (new)
- `tests/ghaworkflows/self_hosted_runners_test.go`
- `docs/ci/self-hosted-runners.md`
- `CHANGELOG.md`
