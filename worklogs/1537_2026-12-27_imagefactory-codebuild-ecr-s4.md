# Worklog: Image factory S4 — the codebuild-ecr provider

**Date:** 2026-12-27
**Session:** Image-factory design §8 story S4: the `codebuild-ecr` provider (CodeBuild batch build + ECR, poll completion, IRSA only) behind `ImageFactoryProvider`, its fake-AWS conformance run, the status/error mapping tests, and the owner-run live test.
**Status:** Complete (the live criterion is written and documented for the owner's run against the S6 stack; see "Live test")

---

## Objective

Implement S4 as written in the approved image-factory design (`01-design.md`
§3, §5, §7, §8 S4; out-of-repo, see `spec/tla/README.md` "Design source").
Acceptance criteria:

1. `providertest.Run` passes with fake AWS clients, including Strict
   duplicate dispatch (one `StartBuildBatch` per BuildID),
   registry-unavailable versus not-found, and the timeout → `StopBuildBatch`
   path.
2. Unit tests map every `buildBatchStatus` and failed-phase combination to
   Phase/Class per §5.6, and every AWS error code in §5.6 to the taxonomy.
3. The live test (`imagefactory_live`) builds a 2-extension config to an ECR
   index with both platforms. It also forces an arm64-only failure that ends
   `failed` with the arm64 log tail and no final tag, and it resolves the
   §5.4/§5.10 spike items. It is run once by the owner against the S6 stack.

Binding owner rulings: the ECR path has zero GitHub dependency; every image
is a linux/amd64 + linux/arm64 index, verified by the core; provider-specific
code stays behind `ImageFactoryProvider` (README-LLM Rule 12).

---

## Work Completed

### `provider/codebuildecr` (new)

- `contract.go`: the CDK buildspec contract constants (env names, `IMAGE_DIGEST`,
  `staging-`, task ids, task → platform). `contract_test.go` mirrors the
  literal `CONTRACT` list from llmsafespaces-aws-cdk
  `test/image-factory.test.ts` (S6, aws-cdk#30).
- `config.go`: the strict decoder (case-insensitive keys, unknown keys
  rejected, YAML number shapes for `maxInFlight`) and validation. The ECR
  URI must be in the configured region; the registry id and repository name
  are derived from it.
- `clients.go`: one narrow interface per AWS service, exactly the
  ImageFactoryApiRole action set. The real clients come from the provider's
  own `aws.Config` (default chain = IRSA, optional `roleArn` AssumeRole).
  No network I/O at construction.
- `provider.go`: Dispatch (deterministic context zip → S3
  `contexts/<BuildID>-<fp16>.zip` → `StartBuildBatch` with only the S3 source
  and the three contract variables, `idempotencyToken=BuildID`), Strict
  conflict detection, Cancel (`StopBuildBatch`), ImageTarget, PullRef
  (digest-pinned), Probe, Capabilities (Poll 20s, Strict, 2 retries,
  AdoptExisting, 1 MiB, 150m).
- `status.go`: the §5.6 mapping as pure functions (`batchVerdict`,
  `taskVerdict`, `failedTask`) plus Status, which reads the merge digest on
  success and the failed task's phase and log tail on failure.
- `ecr.go`: ResolveImage through the ECR API (DescribeImages → BatchGetImage
  index → BatchGetImage children). Not-found and unavailable stay separate;
  `arm64/v8` is normalized.
- `errors.go`: `classifyAWS`, the taxonomy mapping.
- `README.md`: the behavior and status tables, Helm values, the CDK contract,
  the immutable-tag runbook (`BatchDeleteImage`), the live-test procedure and
  the spike table.

### Wiring

- `provider/all/all.go`: +1 line. `provider/README.md`: +1 row.
- `app/imagefactory_provider_chart_test.go`: the unknown-provider message now
  lists `codebuild-ecr, github-runner`, exactly the design §3.6 example. A new
  test renders the S9 HelmRelease shape through the chart and Viper and checks
  that it selects codebuild-ecr.
- `design/0046`: the one-line cross-reference to the poller departure, as
  the owner decision record asks.
- `go.mod`: added `service/codebuild`, `service/ecr`, `service/s3` and
  `service/cloudwatchlogs`; `service/sts` and `smithy-go` became direct.
  Resolving them raised `aws-sdk-go-v2` core from v1.42.1 to v1.51.2 and
  smithy-go from v1.27.3 to v1.32.0. `go build ./...` is clean, and the
  existing AWS users (`pkg/secrets` KMS, `pkg/email` SES,
  `controller/internal/relay` EC2, `api/internal/app`) pass their tests.

---

## Decisions and assumptions (with what validated each)

- **S3 key `contexts/<BuildID>-<fingerprint16>.zip`.** The design writes
  `contexts/<BuildID>.zip`. The fingerprint was added so that a conflicting
  re-dispatch from another process cannot overwrite the context of a batch
  that has not downloaded its source yet. The IAM conditions (`<bucket>/contexts/*`
  for PutObject and `codebuild:source.location`) still match. Validated by
  `TestDispatch_StrictIdempotency/changed_parameters_in_another_process…`.
- **Strict in-process.** A repeated Dispatch within 10 minutes returns the
  remembered batch without calling AWS, and changed parameters return
  ErrConflict with no call. Across processes this relies on CodeBuild's
  5-minute idempotency token (the API reference, design §3.4).
- **BuildRef = batch id (`<project>:<uuid>`), not the ARN.**
  `BatchGetBuildBatches` and `StopBuildBatch` take ids (SDK input fields
  `Ids`/`Id`).
- **The merge failure class is always `infra`, and only an arch task failing
  in `BUILD` is `build`** (design §5.4 failure table). Recorded caveat: an
  ECR push failure inside an arch task's BUILD phase is indistinguishable and
  is filed as `build`.
- **A transient task read on a FAILED batch is retried, not degraded.** This
  keeps a selection failure from being misfiled as infra; any other read
  failure degrades to the batch class. Liveness is bounded by the 150m
  deadline.
- **`arm64/v8` → `arm64`.** The suite requires the exact `linux/arm64` key,
  and containerd's platform normalization treats them as equal.
- **`maxInFlight` is accepted but not enforced by the core (gap).**
  `Capabilities` has no field for it, and §3.10.6 makes extending the
  interface its own story. It is recorded in the provider README as a known
  gap.

---

## Tests Run

- `go test ./api/internal/imagefactory/...` passes: `codebuildecr` (full
  `providertest.Run` matrix; only the two push-only cases skip by
  capability), plus `provider`, `all` (the conformance-gap test now covers
  codebuild-ecr), `fake`, `githubrunner`, `buildsvc` and `contracttest`.
- `go test ./pkg/secrets/... ./pkg/email/... ./controller/internal/relay/... ./api/internal/app/`
  passes after the SDK bump.
- `go build ./...` is clean. `golangci-lint run` on `provider/...` and `app`
  (default tags, and `--build-tags imagefactory_live`) reports 0 issues.
- Mutation checks: treating merge-BUILD as `build` fails 8 `status_test.go`
  assertions, and dropping the idempotency token fails `TestDispatch_StartBuildBatchShape` and three `TestDispatch_StrictIdempotency` subtests.

---

## Live test

`codebuildecr_live_test.go` (`//go:build imagefactory_live`) was compiled,
vetted and linted, and it skips without its environment. It was **not run**
here: this workspace's AWS identity is a Bedrock-invoke role with no
CodeBuild or ECR permission (`BatchGetProjects` / `DescribeRepositories`
returned AccessDenied). It is for the owner to run against the deployed S6
stack. The procedure and the spike table are in `codebuildecr/README.md`.
Explicitly left for that run: buildx/jq/bash in the curated images,
batch-group identifiers, env override propagation, the `source.location`
format (positive and negative), and the fast-fail sibling stop. Not resolved
by the test at all: `docker login` in an unprivileged merge, which needs a
CDK buildspec change; the merge task stays privileged.

---

## Next Steps

- Owner: deploy S6/S8 and run the live test, then record its `SPIKE` lines
  in the PR.
- Follow-up story: core enforcement of `maxInFlight` (a Capabilities field
  plus a `buildsvc.Start` check).

---

## Files Modified

- `api/internal/imagefactory/provider/codebuildecr/*` (new)
- `api/internal/imagefactory/provider/all/all.go`, `provider/README.md`
- `api/internal/app/imagefactory_provider_chart_test.go`
- `design/0046_2026-08-01_image-factory.md`
- `go.mod`, `go.sum`
