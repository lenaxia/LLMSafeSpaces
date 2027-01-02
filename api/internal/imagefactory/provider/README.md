# Image factory providers (`provider/`)

This is the image factory's provider seam. Everything specific to one build
backend or registry (GitHub Actions + ghcr, CodeBuild + ECR) lives in
exactly one sub-package that implements `ImageFactoryProvider`. The core,
the handlers and the controller know only this package. The package doc
(`doc.go`) has the full contract.

| Path | What |
|---|---|
| `provider.go`, `errors.go` | The interface, its types, and the error taxonomy (`*Error`, where `errors.Is` matches the Kind sentinel) |
| `registry.go` | `Register` (from a provider's `init`), `New` (startup selection + validation), `Names` |
| `multiarch.go` | The multi-arch contract: `RequiredPlatforms` and `VerifyMultiArch`. Every image is a linux/amd64 + linux/arm64 index, checked by the core |
| `dependency_test.go` | Enforces the import rule: no `handlers`/`database`/`server`/`app`, and no provider importing another |
| `providertest/` | The shared conformance suite, `Run(t, Harness)`. Its cases are named after the TLA+ traces (`spec/tla/README.md`) |
| `fake/` | The reference in-memory provider, in poll and push shapes. Test-only, never registered |
| `all/` | One blank import per provider. Only `app.go` imports it |
| `githubrunner/` | Provider `github-runner`: GitHub Actions `workflow_dispatch` + ghcr, push completion (design §4). See its `README.md` |
| `codebuildecr/` | Provider `codebuild-ecr`: AWS CodeBuild batch build (native amd64 + arm64, then merge) + ECR, poll completion, IRSA only, no GitHub dependency (design §5). See its `README.md` |

## Adding a provider

Follow the checklist in `doc.go`. In short: create a `provider/<name>/`
package, `Register` it in `init`, add `<name>_conformance_test.go` calling
`providertest.Run`, then add one line to `all/all.go`. The multi-arch cases
cannot be skipped.
