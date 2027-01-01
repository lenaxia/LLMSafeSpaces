# NNNN — CI: runner image with hosted-toolset parity

Owner flipped `CI_RUNNER=llmsafespaces-ci` at 21:52 PT on 2026-12-31. The
first self-hosted jobs failed only there: Workspace lifecycle (K1–K4) exited in
36 s with `missing required binary: kubectl`, and Secrets Integration failed the
same way. The runner container was the bare
`ghcr.io/actions/actions-runner:2.339.1`, which has git, curl, jq, python3,
docker, sudo and unzip but none of kubectl, make, gcc, psql, node, yq, docker
compose, helm, kind, xz, zip and friends that the hosted ubuntu-24.04 image
ships. The owner rolled back by deleting the variable.

## What changed

- `.github/ci-runner-image/Dockerfile`: `actions-runner:2.339.1` (digest-pinned)
  plus the tools the 14 heavy jobs (and the scripts they call) use without an
  install step. Inventory by walking each heavy job's `run:` blocks and the
  `scripts/`, `hack/`, `spec/` and `test/` scripts they invoke.
  - apt packages resolve against `snapshot.ubuntu.com` at a fixed date, so a
    rebuild gets the same versions.
  - Downloaded binaries (kubectl, yq, docker compose, node, helm, kind, buf,
    protoc) are checked against pinned sha256s. Versions match the hosted image
    (20261129) except kubectl, which matches the clusters' 1.35 minor, and
    protoc, which the hosted image does not ship.
  - A final `RUN` fails the build if any required tool is missing.
  - Go, Java and Python stay with the `setup-*` actions.
- `.github/workflows/ci-runner-image.yml`: GitHub-hosted, amd64 only (the
  ci-runners NodePool is amd64), `packages: write` on the one job, SBOM and
  max-mode provenance, tags `<runner>-<sha12>` and `sha-<sha>`.
- `ci-runner-canary.yml`: new toolset check step (same list as the Dockerfile).
  Mirrored into llmsafespaces-ops-prod `ci-cluster/canary/`.
- `docs/ci/self-hosted-runners.md`: runner image section.

## Follow-up

- ops-prod PR pins the built digest in `ci-cluster/apps/arc-runners/helm-release.yaml`.
- Proof before re-flipping: canary (security checks + toolset) and the failed
  jobs (Workspace lifecycle, Posture Gate, a `make` job, the race test) on
  `llmsafespaces-ci`.
