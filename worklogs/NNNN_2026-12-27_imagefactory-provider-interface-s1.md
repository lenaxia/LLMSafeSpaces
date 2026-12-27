# Worklog: Image factory S1 — provider interface, registry, conformance suite

**Date:** 2026-12-27
**Session:** Image-factory design §8 story S1: the `ImageFactoryProvider` seam, its registry and error taxonomy, the multi-arch contract, the shared conformance suite, and the reference fake provider.
**Status:** Complete

---

## Objective

Land `api/internal/imagefactory/provider/…` per the approved image-factory
provider design (`01-design.md`, §3 + §8 S1; out-of-repo, see
`spec/tla/README.md` "Design source"): the interface every build
provider implements, `Register`/`New`/`Names`, the §3.3 taxonomy,
`RequiredPlatforms` + `VerifyMultiArch` (owner ruling 2026-12-27: every
factory image is a linux/amd64 + linux/arm64 index, verified by the core),
`providertest.Run` with every §3.9 case named after its S0 TLA+ trace, the
`fake` reference provider, and an empty `provider/all`.

---

## Work Completed

### `provider/` (the seam)

- `provider.go`: interface, request/handle/observation/capability types,
  `DefaultTag`, `TruncateLogTail` (keeps the last 8 KiB on a rune boundary).
- `errors.go`: `*Error{Kind, Op, Provider, Err}`; `errors.Is` matches the
  Kind sentinel; 12 taxonomy kinds + `ErrUnknownProvider`.
- `registry.go`: `Register` panics on duplicate/invalid name, nil factory,
  empty SecretEnv entry. `New` returns `ErrUnknownProvider` with
  `imageFactory.provider "x" is not a registered provider (registered: …)`;
  filters `Deps.Getenv` to `Meta.SecretEnv`; wraps factory errors as
  `ErrConfig`; closes and rejects a built provider whose name, completion
  mode, poll interval, retries/idempotency or architectures are incoherent —
  including the §3.11 "a one-arch provider cannot boot" check.
- `multiarch.go`: `VerifyMultiArch` — index media type, every required
  platform (a variant key satisfies its os/arch), child present (empty
  digest = missing child), attestation entries ignored. The check uses a
  private copy of the platform pair so mutating the exported slice cannot
  weaken it.
- `dependency_test.go`: `go list -deps` rule — nothing under `provider/`
  (production or test binaries) reaches `handlers`, `services/database`,
  `server` or `app`; no provider imports another. The checker has its own
  detection table, and a temporary `database` import into `fake` was
  confirmed to fail the live test.

### `provider/providertest` (the suite)

- `Run(t, Harness)` runs 19 cases, gated by `Capabilities()`; the
  multi-arch cases never skip. Case names match the S0 README mapping
  (`TestTrace_HappyPath`, …), pinned by `TestCaseNames_MatchTLAReadme`.
- Cases that need the core drive an in-memory **reference core** (`core.go`)
  that implements the model's core actions with the model's guards
  (guarded observe/terminal writes, the verify gate, deadline + Cancel,
  dispatch-before-commit, Strict retries with the same BuildID, restart
  from persisted columns). `buildsvc` lands in S2.

### `provider/fake` (reference provider)

- Two shapes via config: `poll` (Strict, BuildRef per build — codebuild-ecr
  shape) and `push` (OutcomeOnly, empty BuildRef, bearer-token callback —
  github-runner shape). Strict decoding (unknown keys → `ErrConfig`), token
  from its one `SecretEnv`.
- Four conformance variants pass (poll+deadline, poll no deadline,
  push+45m, push no deadline), so every case passes in at least one shape.
- Meta-test: three lying variants (claim both arches, build only amd64 /
  only arm64; poll and push) run the suite in a child process; each FAILS
  `TestTrace_OneArchSuccessRejected/provider_build_is_multi-arch` while the
  unrelated cases still pass; an honest control child passes.

### `provider/all`

- Empty import list; `TestEveryRegisteredProviderHasConformanceTest`
  (with a non-vacuity test) for when S3/S4 add providers.

---

## Key Decisions

- **Suite drives a reference core, not `buildsvc`.** `buildsvc` is S2. The
  reference core follows `spec/tla/ImageBuildLifecycle.tla`; S2 should make
  `buildsvc` pass the same cases (or the suite drive `buildsvc`) and delete
  the duplicate.
- **`FakeBackend` is keyed by BuildID, not BuildRef** (design §3.9 sketch
  used refs). github-runner's Ref is empty, so refs cannot address its
  builds; every provider hands the BuildID to its backend. Extra scripting
  methods the §3.9 cases need: `CompleteWithAttestations`,
  `PushMissingChild`, `Stops`; `Callback(buildID, token)` returns the
  backend's own request because only the provider knows its wire format.
- **`Harness` carries `Meta`, `Factory`, `Config`, `RequiredConfig`, `Env`**
  besides the constructors, for the Config / Isolation / no-secrets cases.
- **Missing child = empty digest in `ResolvedImage.Platforms`**, so
  `VerifyMultiArch` (not each provider) names it.
- **`New`'s capability check lands here, not in S3b.** It is §3.11's
  registration rule and S1 owns `New`; no provider is registered yet, so
  this does not change any behavior.
- **`ErrUnknownProvider` is not an `ErrConfig`.** Both are fatal at boot;
  keeping them separate lets the caller tell a typo from a bad subtree.
- The cancel wire value of `Phase`/`FailureClass` is `"canceled"` (US): the
  design text used the British spelling, but `make pre-commit-fix` runs
  `misspell -w -locale US` over every .go file (string literals included)
  and CI fails if it mutates the tree. No row stores the value yet (the
  `failure_class` column lands in S2), so S2 adopts the US form.

---

## Blockers

None.

---

## Tests Run

- `GOCACHE=/workspace/.cache/go-build go test -race -count=1 -timeout 300s ./api/internal/imagefactory/...`
  passes (provider, provider/all, provider/fake, provider/providertest, and
  the existing imagefactory package). `-count=2` also passes.
- Coverage-mode run as CI does it (`-race -short -coverprofile -coverpkg=./api/internal/imagefactory/...`)
  passes, including the meta-test child processes.
- `golangci-lint run ./api/internal/imagefactory/provider/...` reports 0
  issues. `go vet` and `goimports -l` are clean. `misspell -w -locale US`
  on a copy of the tree mutates nothing (the CI pre-commit-fix smoke step).
- Negative check: a temporary `import _ ".../services/database"` in `fake`
  failed `TestDependencyRule`, then was removed.

---

## Next Steps

- **S2 (`buildsvc` + migration 000071):** make `buildsvc` pass the
  `providertest` cases. Either drive the suite through `buildsvc`, or prove
  that `buildsvc`'s transitions match `providertest/core.go` and delete the
  reference core. Use `"canceled"` for `failure_class`.
- **S3 (github-runner):** add `provider/githubrunner` with a
  `FakeBackend` keyed by BuildID (its Ref is empty), plus one line in
  `provider/all/all.go`. `TestEveryRegisteredProviderHasConformanceTest`
  then requires `githubrunner_conformance_test.go`.
- **S4 (codebuild-ecr):** the fake's `poll`/Strict shape is the reference.

---

## Files Modified

- `api/internal/imagefactory/provider/{README.md,doc.go,provider.go,errors.go,registry.go,multiarch.go}`
- `api/internal/imagefactory/provider/{provider_test.go,registry_test.go,multiarch_test.go,dependency_test.go}`
- `api/internal/imagefactory/provider/providertest/{providertest.go,core.go,cases.go,providertest_test.go}`
- `api/internal/imagefactory/provider/fake/{config.go,backend.go,fake.go,fake_test.go,fake_conformance_test.go}`
- `api/internal/imagefactory/provider/all/{all.go,all_test.go}`
- `worklogs/NNNN_2026-12-27_imagefactory-provider-interface-s1.md`
