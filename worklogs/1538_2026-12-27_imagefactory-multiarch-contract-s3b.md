# Worklog: Image factory S3b — enforce the multi-arch contract in the core, for every provider

**Date:** 2026-12-27
**Session:** Image-factory design §8 story S3b (owner-mandated behavior change): the core verifies every "succeeded" against the registry index (linux/amd64 + linux/arm64), every dispatch asks for both platforms, the admin platform config cannot drop one, and github-runner gets a 45m deadline.
**Status:** Complete

---

## Objective

Implement S3b as written in the approved image-factory design (`01-design.md`
§3.5 step 2, §3.11, §4, §8 S3b; out-of-repo, see `spec/tla/README.md`
"Design source"). Acceptance criteria:

1. A github-runner callback `succeeded` for a tag whose ghcr index lacks
   arm64 leaves the build `failed`/`infra`, `image_ref` NULL, and no
   known_failure row. The same holds through the poll path with the fake
   provider.
2. `PUT` platform config `["linux/amd64"]` → 422. Dispatch payload
   `architectures` is `linux/amd64,linux/arm64` even when the stored config
   says otherwise (golden test).
3. A registry outage during verify leaves the row `dispatched` with
   `verify_pending_since` set. It succeeds on a later reconciler tick once
   the registry returns, and times out at 45m if it never does.

---

## Work Completed

### `buildsvc` — the verify gate (`verify.go`, `apply.go`, `reconciler.go`)

- `apply` on `PhaseSucceeded` is now the model's guarded
  `Observe(succeeded)`: `MarkBuildVerifyPending` (status `dispatched` AND
  `verify_pending_since IS NULL`; it also schedules `next_poll_at`), then an
  immediate `verify`.
- `verify` = the model's `Verify`: `ResolveImage` + `provider.VerifyMultiArch`.
  - Complete index → `PullRef(target, img)`, registry digest recorded
    (a differing runner digest is only logged).
  - `ErrIncompleteImage` / `ErrImageNotFound` → `failed`/`infra` with a fixed
    explanation (`ExplanationIncompleteImage` / `ExplanationImageMissing`):
    no known_failure row, no LLM, no review flag, never retried.
  - Anything else (`ErrRegistryUnavailable`) defers; the row stays verifying.
- A row already verifying accepts no further observation (snapshot check,
  plus `TransitionBuildFailed` is SQL-guarded on `verify_pending_since IS
  NULL`, so a verifying row can never gain a known_failure row).
- Reconciler: deadline first (Cancel + `timed_out`, which bounds a
  never-ending verification), then a pending verification is re-verified
  (no `Status` call), else poll as before.
- `Start` always dispatches `provider.Platforms()`; `StartRequest` lost its
  `Architectures` field, and the create handler no longer reads the stored
  platform config.
- Store interface: `TransitionStore` now includes `ClassedFailureStore` and
  the new `VerifyStore` (the success path needs both), so a store that
  cannot record the gate's outcomes does not compile.

### Provider seam / providers

- `provider.Platforms()` (fresh copy of the internal contract list) and
  `provider.MissingRequiredPlatforms` (the one superset check). The fake,
  github-runner and the suite core use `Platforms()` so mutating the
  exported `RequiredPlatforms` cannot narrow a dispatch.
- `provider.New`'s capability check already existed (S1).
- github-runner: `MaxBuildDuration = 45m`; `ResolveImage` (GET index +
  parse + child HEADs, from S3) is now on the success path. Docs updated.

### DB

- `MarkBuildVerifyPending` (guarded UPDATE); `TransitionBuildFailed` gains
  `AND verify_pending_since IS NULL`. No migration: 000071 already added
  `verify_pending_since`.

### Handlers / API

- `SetPlatformConfig`: 422 `{error, required}` unless the list ⊇
  `RequiredPlatforms`; nothing stored. OpenAPI documents the 422.

### Tests

- `buildsvc/verify_test.go`: push and poll incomplete-index matrix (amd64
  only, arm64 only, plain manifest, missing arm64 child, nothing pushed);
  registry digest authoritative; outage → pending → later tick (push and
  poll); outage forever → `timed_out` at exactly 45m; failure observation
  while verifying ignored; cancel while verifying never publishes.
  Mutation-checked: dropping `VerifyMultiArch` or the reconciler's verify
  retry fails them.
- `contracttest/` (new, test-only package): buildsvc + the REAL
  github-runner over HTTP against a scripted GitHub + ghcr. Golden
  workflow_dispatch body (`architectures: linux/amd64,linux/arm64`);
  amd64-only ghcr index → `failed`/`infra`; ghcr outage → pending → later
  tick; ghcr never returns → `timed_out` at 45m.
- `handlers/imagefactory_multiarch_test.go`: PUT 422 matrix + superset OK;
  an amd64-only stored config still dispatches both; callback with an
  amd64-only / plain-manifest index → `failed`/`infra`, explainer never
  called; registry outage → 204 + verify pending.
- `buildsvc/race_integration_test.go` (`-tags integration`, real
  PostgreSQL): the verify mark's guard, the claim query picking a pending
  verification up, recovery, the deadline, `image_ref` NULL in the schema.
- Race tests: the success observation now contends at
  `MarkBuildVerifyPending`; contradictory observers may also end
  `failed`/`infra` (push said success, nothing in the registry).
- The handler test double gained a scriptable registry (unscripted: an
  honest runner pushed the full index), so the pre-existing handler tests
  pass unchanged.

---

## Tests Run

- `go test ./api/internal/imagefactory/...`: green; `-race` on buildsvc and
  contracttest: green.
- `go test ./api/internal/handlers/ -run 'IF_|ImageFactory|Imagefactory|Admin_|E2E|Callback'`: green.
- `go test -tags integration ./api/internal/imagefactory/buildsvc/ ./api/internal/services/database/` against a local PostgreSQL 16: green.
- `golangci-lint run` on the touched packages (also `--build-tags integration`): 0 issues. `make openapi-validate`: valid.
- Live read (throwaway test, not committed): the ghcr resolver on
  `ghcr.io/lenaxia/llmsafespaces-images/ws:s-b96de2735207234d-2026.08.0`
  returns an OCI index with linux/amd64 + linux/arm64 (two `unknown/unknown`
  attestations excluded) and `VerifyMultiArch` passes; an absent tag is
  `ErrImageNotFound`.

---

## [verify] resolved: binfmt on GitHub-hosted runners (design §4, §9)

Run 38974512854 of `llmsafespaces-images` (2026-10-16, `ubuntu-latest`,
`--platform linux/amd64,linux/arm64`, no `setup-qemu-action`): the buildx
builder reported `Platforms: linux/amd64, linux/amd64/v2, linux/amd64/v3,
linux/386`, so the runner host registers **no** arm64 binfmt handler. The
arm64 `RUN` steps still ran (`go version go1.24.13 linux/arm64`) and the
pushed tag is a two-platform index, because the `docker-container`
driver's `moby/buildkit` image carries its own QEMU emulators. That is an
implementation detail of BuildKit, not a runner guarantee, so the companion
PR adds `docker/setup-qemu-action` before buildx regardless (design §4
follow-up (d)).

---

## Next Steps

- Companion PR in `llmsafespaces-images` (github-runner track only):
  `setup-qemu-action` + `architectures` default `linux/amd64,linux/arm64`.
- S4 (`codebuild-ecr`) builds on this gate.

---

## Files Modified

- `api/internal/imagefactory/buildsvc/{verify.go,apply.go,reconciler.go,service.go,start.go,doc.go}` + tests
- `api/internal/imagefactory/contracttest/*` (new, tests only)
- `api/internal/imagefactory/provider/{multiarch.go,multiarch_test.go}`, `fake/fake.go`, `providertest/core.go`
- `api/internal/imagefactory/provider/githubrunner/{provider.go,ghcr.go,README.md}` + tests
- `api/internal/services/database/imagefactory{,_test}.go`
- `api/internal/handlers/imagefactory_{admin,callback,create}.go` + tests
- `api/internal/app/app.go` (comment)
- `sdks/openapi.yaml`, `spec/tla/README.md`
