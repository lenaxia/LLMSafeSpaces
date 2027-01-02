# Worklog: Image factory S3 — `github-runner` provider (verbatim move) + generic provider config/chart

**Date:** 2026-12-27
**Session:** Image-factory design §8 story S3: move today's GitHub Actions build path behind `ImageFactoryProvider` as the registered provider `github-runner`, select providers from config at startup, and pass provider config through the chart.
**Status:** Complete

---

## Objective

Implement S3 as written in the approved image-factory design (`01-design.md`
§3.6, §3.7, §4, §8 S3; out-of-repo, see `spec/tla/README.md` "Design
source"). Acceptance criteria:

1. A golden test shows the `workflow_dispatch` JSON body and headers are
   byte-identical to today's for a fixed request.
2. `providertest.Run` passes for `github-runner` (OutcomeOnly, Push).
3. Chart tests: legacy-only values render the same ConfigMap and env as
   before; `provider: github-runner` + `providers` renders the passthrough;
   an unknown provider name makes the API fail to boot with the
   "registered:" message.

---

## Work Completed

### `provider/githubrunner` (new; moved code)

- `dispatch.go` ← `handlers/imagefactory_dispatcher.go`. The App JWT →
  installation-token flow, the eight inputs, the headers and the error text
  are unchanged. Two mechanical changes: the API base URL and the clock are
  per-instance fields (they were package globals and `time.Now`), and
  unexpected statuses are a `statusError` whose text is the same
  `unexpected status %d: %s` but which carries the status and headers so
  the error can be classified.
- `ghcr.go` ← `imagefactory/registry.go` (`HTTPManifestResolver`). The token
  flow and Accept list are unchanged. The manifest read is now a GET that
  parses the index platforms and HEADs each child, with errors classified
  (tag 404 → `ErrImageNotFound`; token refusal, 5xx, network →
  `ErrRegistryUnavailable`). The conformance suite needs this (its
  happy-path and multi-arch cases go through the core's verify gate).
  Nothing on the production success path calls it in S3; S3b wires it.
- `provider.go`: the S2 transitional adapter (`handlers/imagefactory_legacy_provider.go`),
  made real. It has today's capabilities, Ref `"0"`, the callback
  authentication and body, and `<imageRepo>:<hash>-<baseVersion>`. It adds
  GitHub error classification, an optional `failureClass` in the callback,
  `TruncateLogTail`, and `Probe` (an installation-token mint).
- `config.go`: a strict decoder (case-insensitive, unknown keys rejected).
  `owner`, `repo` and `workflowId` are required. Defaults are `ref` main,
  `imageRepo` today's ghcr repository and `apiBaseURL` api.github.com
  (https only). The App credentials are read through `Deps.Getenv` only.
- Registered in `provider/all/all.go` (+1 line).
- Tests: `golden_test.go` + `testdata/`, `githubrunner_conformance_test.go`
  + `fakegithub_test.go` (one TLS server playing the GitHub API and ghcr;
  the provider talks to it over real HTTP), `provider_test.go`,
  `dispatch_test.go` (moved), `ghcr_test.go`.

### Core / wiring

- `config.go`: `ImageFactory.Provider`, `ImageFactory.Providers
  map[string]map[string]any`. `GHDispatcher.AppID/PrivateKey` and their env
  overrides are removed (the provider reads the env vars itself, §3.7).
- `app/imagefactory_provider.go` + `app.go`: provider selection runs right
  after `validateMasterSecret` and before any infrastructure.
  - An explicit provider that is unregistered or has an invalid config is
    fatal.
  - With the provider unset, the legacy keys are synthesized into
    github-runner. If that fails (no App credentials), builds are disabled
    and boot continues.
  - `Probe` runs once in `Run`, for explicit selections only.
- Handlers: `SetProvider` replaces `SetDispatcher`, and
  `SetBuildStore(bs, callbackURL)` no longer takes the image repository.
  `BuildService()` returns nil when there is no provider. A callback with
  no provider gets a 503. Handlers import no concrete provider. The handler
  tests keep their assertions through a test double
  (`imagefactory_testprovider_test.go`).
- `providertest`: `TestTrace_RestartMidBuild` and
  `TestTrace_HangThenDeadline` compare the backend stops against a baseline
  direct Cancel. Before, they assumed "non-empty Ref ⇒ the backend is
  stopped". That assumption is false for github-runner's `"0"` (no run id).
  Behavior for the fake is unchanged.
- `provider/dependency_test.go`: handlers, buildsvc, the workspace service
  and the controller must not depend on a concrete provider.

### Chart

- `configmap-api.yaml`: `provider` and `providers` (toYaml passthrough),
  each rendered only when set, so legacy renders are unchanged.
- `api-deployment.yaml`: `imageFactory.providerSecretEnv` as a
  `[{name, secretName, key}]` list of secretKeyRef env entries.
- `values.yaml`: new keys and docs. The stale "apiToken / PAT" comment is
  fixed (it is a GitHub App).

---

## Tests Run

- `go test ./api/internal/imagefactory/...`: green (the github-runner
  conformance matrix, the golden test, and the fake meta-tests).
- `go test ./api/internal/handlers/ -run "IF_|E2E|ImageFactory|Callback|Scope|Route"`: green.
- `go test ./api/internal/app/ -run "ImageFactoryChart|TestApp_New|ImageFactory"`: green (needs helm).
- `go test ./helm/ -run ImageFactory`: green.
- `go test ./api/internal/config/`: green.
- Full `helm template` diff against 9051c978a with default and legacy
  values: identical except for the per-render random Secret values.

---

## Next Steps

- S3b: put `ResolveImage` behind the core verify gate, always send
  `RequiredPlatforms`, and set `MaxBuildDuration: 45m`.

---

## Files Modified

- `api/internal/imagefactory/provider/githubrunner/*` (new / moved)
- `api/internal/imagefactory/provider/{all/all.go,dependency_test.go,README.md}`
- `api/internal/imagefactory/provider/providertest/cases.go`
- `api/internal/imagefactory/registry{,_test}.go` (moved)
- `api/internal/handlers/imagefactory{,_create,_callback}.go`, handler tests
- `api/internal/config/config.go`
- `api/internal/app/{app.go,imagefactory_provider.go,imagefactory_provider_chart_test.go}`
- `helm/{values.yaml,templates/configmap-api.yaml,templates/api-deployment.yaml,imagefactory_provider_chart_test.go}`
