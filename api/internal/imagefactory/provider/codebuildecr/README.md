# Provider `codebuild-ecr`

Builds with AWS CodeBuild and pushes to Amazon ECR (image-factory design §5,
story S4). One **batch build** per image: native `linux/amd64` and
`linux/arm64` tasks run in parallel on their own fleets, then a `merge` task
writes the manifest list. Completion is learned by **polling**. This is the
EKS deployment's provider.

**Zero GitHub dependency** (owner ruling 1). Every API call is SigV4-signed by
the API pod's IRSA web identity. The build pushes with its own CodeBuild
service role. Nothing calls back into the API, and there is no GitHub App,
token, OIDC trust or Actions runner anywhere on this path. **No secrets**:
`Meta.SecretEnv` is empty and the provider reads no environment variables
through `Deps.Getenv`.

| Aspect | Behavior |
|---|---|
| Dispatch | Writes `s3://<contextBucket>/contexts/<BuildID>-<fingerprint16>.zip`. The zip holds only `Dockerfile` (deterministic, fixed mtime). Then `codebuild:StartBuildBatch` with `sourceTypeOverride=S3`, `sourceLocationOverride=<bucket>/contexts/…zip`, the three contract variables `BUILD_ID`, `IMAGE_REPO`, `IMAGE_TAG` (PLAINTEXT) and `idempotencyToken=<BuildID>`. Nothing else is overridden, and IAM denies every other override (§5.10). The batch **id** (`<project>:<uuid>`) is the `BuildRef`. |
| Idempotency | **Strict**. In one process a repeated Dispatch of a BuildID returns the remembered batch without another AWS call (memory kept 10 minutes). Across processes (an API restart inside CodeBuild's 5-minute token window) the `idempotencyToken` returns the same batch. The same BuildID with different parameters returns `ErrConflict` and makes no AWS call. The parameter fingerprint is part of the S3 key, so a conflicting re-dispatch from another process can never overwrite the context a running batch is about to download. CodeBuild also rejects the reused token. The core retries `ErrTransient` up to 2 times with the same BuildID. |
| Completion | Poll only (`PollInterval` 20s; the core backs off on `ErrTransient`). `Status` is `BatchGetBuildBatches([id])`, plus `BatchGetBuilds` for the merge task (success) or the failed task (failure), plus `logs:GetLogEvents` for the failure tail. `VerifyCallback` returns `ErrUnsupported`. |
| Status mapping | See the table below. |
| Digest | On success, the merge task's exported `IMAGE_DIGEST` is the observation's digest. It is a cross-check only: the core's `ResolveImage` reads ECR, and the registry is authoritative (§3.11). If the merge task cannot be read, the digest is left empty and the poll still succeeds. |
| Log tail | Covers the failed task: `GetLogEvents(startFromHead=false, limit=100)`, capped at 8 KiB from the end. It starts with a header naming the platform and phase (`linux/arm64 (task arm64) failed in phase BUILD (FAILED):`), so the LLM explainer says which arch failed. An unreadable log turns into a one-line note plus CodeBuild's phase messages; it never hides the terminal state. `logs_url` is the failed task's `logs.deepLink` (admin-only). |
| Cancel | `StopBuildBatch(id)`. This is also the path the core's deadline takes: timeout → `Cancel` → `StopBuildBatch`. `ResourceNotFoundException` and `InvalidInputException` (unknown, malformed or already complete) count as nil. An empty Ref makes no call. |
| Registry | Target `<repository>:<hash>-<baseVersion>`. `PullRef` pins the verified index: `<repository>:<tag>@<index digest>`. `ResolveImage` uses the ECR API, not the registry v2 API: `DescribeImages(tag)` gives the index digest and media type, `BatchGetImage(digest)` reads the index, and `BatchGetImage(child digests)` confirms each child exists. Attestation entries are excluded. `linux/arm64/v8` is normalized to `linux/arm64` the way containerd does it. A listed child that ECR lacks is recorded with an empty digest, so `VerifyMultiArch` rejects it. |
| Registry errors | `ImageNotFoundException` → `ErrImageNotFound`. **Anything else** (auth, throttling, `ServerException`, network, a missing repository) → `ErrRegistryUnavailable`, never "absent". |
| Capabilities | Poll / 20s, Strict, `DispatchRetries` 2, `AdoptExisting` (the immutable final tag can be adopted without a rebuild), `MaxContextBytes` 1 MiB, `MaxBuildDuration` 150m (a backstop longer than the project's 120-minute batch timeout), both `RequiredPlatforms`. |
| Probe | `sts:GetCallerIdentity` (the pod identity resolves) plus `codebuild:BatchGetProjects` (the project exists and is readable). A missing project → `ErrConfig`. The probe is non-fatal. |

### Status mapping (design §5.6)

| `buildBatchStatus` | Phase / class |
|---|---|
| `IN_PROGRESS` | running |
| `SUCCEEDED` | succeeded (then the core's verify gate) |
| `FAILED` | from the failed task, see below; `infra` if no task failed (e.g. `DOWNLOAD_BATCHSPEC`) |
| `FAULT` | failed / `infra` |
| `TIMED_OUT` | timed_out / `timeout` |
| `STOPPED` | canceled / `canceled` |
| anything else | unknown (non-terminal; polled again) |

**The failed task** is the group whose current build `FAILED`. If none did, it is one that `TIMED_OUT`, then `FAULT`. A tie goes by graph order (amd64, arm64, merge). Fast-fail `STOPPED` siblings are never picked. Its first non-succeeded phase decides the class:

| Failed task / phase | Class |
|---|---|
| `amd64` or `arm64` task failed in `BUILD` | `build`: the selection's fault (an apt package missing on one arch), so the explainer and known-failure run |
| task `TIMED_OUT`, or phase status `TIMED_OUT` | `timeout` (phase timed_out) |
| task `FAULT`, or phase status `FAULT` | `infra` |
| any other phase (`SUBMITTED`, `QUEUED`, `PROVISIONING`, `DOWNLOAD_SOURCE`, `INSTALL`, `PRE_BUILD` (ECR login), `POST_BUILD`, `UPLOAD_ARTIFACTS`, `FINALIZING`, `COMPLETED`) | `infra` |
| the `merge` task, any phase (both arches were already built) | `infra` |

Caveat: an ECR push failure inside an arch task's `BUILD` phase is filed as `build`, because the phase cannot tell it apart from a Dockerfile failure. The failure is retriable either way, and the explainer reads the log tail.

### Error taxonomy (design §3.3, §5.6)

| AWS error | Kind |
|---|---|
| `AccountLimitExceededException` | `ErrQuotaExceeded` |
| `ThrottlingException` (and the other throttle codes), 5xx / server fault, HTTP 429, network, canceled or expired context | `ErrTransient` |
| `AccessDenied(Exception)`, `UnrecognizedClientException`, `InvalidClientTokenId`, `ExpiredToken(Exception)`, STS `InvalidIdentityToken` (IRSA), `AccountSuspendedException`, `NoSuchBucket`, no credentials in the chain, HTTP 401/403 | `ErrUnauthorized` (a deploy defect: alert, never auto-retried) |
| `InvalidInputException`, `ValidationException`, other 4xx | `ErrInvalidRequest` |
| `ResourceNotFoundException` | Dispatch: `ErrUnauthorized` (the configured project is missing). Status: `ErrBuildNotFound` (3 in a row → `infra`). Cancel: nil |
| ECR `ImageNotFoundException` / anything else | `ErrImageNotFound` / `ErrRegistryUnavailable` |

## Helm values

```yaml
imageFactory:
  provider: codebuild-ecr
  providers:
    codebuild-ecr:
      region: "${AWS_REGION}"                          # required
      projectName: "${IMAGE_FACTORY_PROJECT_NAME}"     # required (llmsafespaces-imagefactory)
      repository: "${IMAGE_FACTORY_ECR_REPO_URI}"      # required: <acct>.dkr.ecr.<region>.amazonaws.com/llmsafespaces/ws, same region
      contextBucket: "${IMAGE_FACTORY_CONTEXT_BUCKET}" # required: bucket name only (no s3://, no path)
      logGroup: "${IMAGE_FACTORY_LOG_GROUP}"           # optional; when set, only task logs in this group are read
      maxInFlight: 10                                  # optional, default 10 (design §5.9; see "Known gaps")
      # roleArn: ""                                    # optional AssumeRole on top of IRSA (§3.7)
      # baseMirror:                                    # optional, story S7 (see "Base mirror")
      #   - upstream: ghcr.io/lenaxia/llmsafespaces/base
      #     mirror: "${IMAGE_FACTORY_BASE_MIRROR_REPO_URI}"
serviceAccount:
  api:
    annotations:
      eks.amazonaws.com/role-arn: "${IMAGE_FACTORY_API_ROLE_ARN}"      # REQUIRED (see below)
webhooks:
  allowedImageRegistries:                              # the chart adds the ECR entry itself (see below)
    - "ghcr.io/lenaxia/"
```

### Two required settings outside `providers.codebuild-ecr`

Prod first ran this provider without both of these (thread 149,
2027-01-01). The chart now enforces the first and derives the second.

1. **The API ServiceAccount's IRSA annotation**,
   `serviceAccount.api.annotations."eks.amazonaws.com/role-arn"`, set to the
   S6 API role (`IMAGE_FACTORY_API_ROLE_ARN`). Every AWS call is signed with
   the API pod's web identity. Without the annotation the pod has no
   credentials, every call fails `ErrUnauthorized`, and the probe reports
   it. **The render fails** if the provider is `codebuild-ecr`,
   `serviceAccount.api.create` is true and the annotation is missing or
   empty. With `create: false` you own the ServiceAccount, so the chart
   cannot check it. Annotate it yourself.
2. **A `webhooks.allowedImageRegistries` entry for the ECR repository.** A
   built image launches as `<repository>:<tag>@<digest>`, and the workspace
   (and RuntimeEnvironment) webhook refuses any explicit image whose prefix
   is not listed. **The chart adds the entry**: the repository's parent
   path, because the webhook matches prefixes on a `/` boundary. For
   `123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/ws` that is
   `123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/`. It is
   appended to your explicit list (or the chart default) unless it is
   already there (with or without the trailing `/`). A missing repository,
   or one that is not a private ECR URI (an unsubstituted `${…}` included),
   fails the render.

The `${IMAGE_FACTORY_*}` values come from the S8 `cluster-config` keys,
substituted by Flux. There is no `providerSecretEnv` entry and nothing goes
under `ghDispatcher`. A missing required key, an unknown key, a repository
in another region, or an unsubstituted `${…}` fails boot:
`codebuild-ecr: invalid config: …` (design §3.6, explicit provider).

## The contract with the CDK (`contract.go`)

The buildspec is CDK-owned and inline in the project
(`llmsafespaces-aws-cdk` `lib/image-factory-buildspec.ts`, story S6). The API
never sends one. The two repositories share one literal list:

- env names `BUILD_ID`, `IMAGE_REPO`, `IMAGE_TAG`;
- exported `IMAGE_DIGEST`;
- staging prefix `staging-`;
- platforms `linux/amd64`, `linux/arm64`;
- tasks `amd64`, `arm64`, `merge`;
- context prefix `contexts/`;
- optional env name `BASE_CONTEXT` (story S7; IAM allows it only on a stack
  deployed with `imageFactoryBaseMirrorEnabled`).

`contract_test.go` here mirrors `const CONTRACT` in the CDK's
`test/image-factory.test.ts`. Change both repositories together or neither.

## Base mirror (story S7, optional)

The ECR path's one remaining non-AWS availability dependency is the base
image's registry: the rendered Dockerfile says
`FROM ghcr.io/lenaxia/llmsafespaces/base:<tag>` (design §5.8). With
`baseMirror` set, a ghcr.io outage cannot fail a build, and **the
Dockerfile does not change**:

- The CDK stack (`imageFactoryBaseMirrorEnabled=true`) creates ECR
  `llmsafespaces/base` (immutable tags) and a copy project,
  `llmsafespaces-imagefactory-basemirror`, that runs every 6 hours. It reads
  the upstream tags anonymously (CalVer `YYYY.MM.x` by default) and copies
  each missing one with `docker buildx imagetools create`. That re-pushes the
  index unchanged, so the mirror tag has the **same index digest**; the job
  asserts it, along with both platforms. Digest-pinned bases therefore
  resolve from the mirror too.
- For a base the mapping covers, Dispatch adds one variable,
  `BASE_CONTEXT=<FROM ref>=docker-image://<mirror repo><same :tag/@digest>`.
  Nothing else changes: the context zip, its S3 key, the content address and
  the parameter fingerprint are the same bytes with or without the mirror
  (`TestDispatch_BaseMirrorLeavesTheDockerfileByteIdentical`).
- Each arch task passes it to `docker buildx build --build-context`. Buildx
  keys named contexts by
  `TrimSuffix(FamiliarString(ParseNormalizedNamed(name)), ":latest")`
  (`util/buildflags.ParseContextNames`). The Dockerfile frontend looks up each
  stage's base under the same normalization (`dockerui.(*Client).NamedContext`,
  called from `dockerfile2llb` before any registry resolve). The provider
  sends the base reference verbatim as the name, so the override always
  replaces exactly the rendered `FROM`
  (`TestBaseContext_MatchesTheRenderedFromLine`, which uses the same
  `distribution/reference` library).
- The buildspec accepts `BASE_CONTEXT` only for a reference inside
  `llmsafespaces/base` in `IMAGE_REPO`'s registry. Anything else fails the
  task. It uses the override only if that reference resolves to an index
  with the task's platform. On a **miss** (a new base the job has not copied
  yet, or a legacy `0.x` base outside the tag pattern) it logs
  `base mirror: miss …` and builds from upstream, exactly as without the
  mirror. The mirror never adds a failure mode.
- Rules: `upstream` is a registry-qualified repository with no tag or digest.
  `mirror` is a private ECR repository in the factory repository's own
  account and region, and is not the factory's output repository. Each
  `upstream` may appear only once. A list (not a map) is required, because
  Viper splits map keys on `.`. Anything else fails boot.
- Order of enabling: deploy the CDK side first. Setting `baseMirror` against
  a stack without the mirror makes IAM deny `BASE_CONTEXT`. Every dispatch
  then fails `ErrUnauthorized` (a deploy defect, alerted), never silently.

**Acceptance test (live).** Deploy with
`imageFactoryBaseMirrorTestProject=true`. That adds
`llmsafespaces-imagefactory-mirrortest`, the same project, roles and
restrictions, except that every build task first points `ghcr.io` and
`pkg-containers.githubusercontent.com` at `0.0.0.0`. buildkitd shares those
entries through host networking. The task then proves both hosts are
unreachable and **requires** a mirror hit. Start the copy project once, then
run `TestLive_BaseMirrorGhcrUnreachable` (below) with
`IMAGEFACTORY_LIVE_PROJECT=llmsafespaces-imagefactory-mirrortest` and
`IMAGEFACTORY_LIVE_BASE_MIRROR=<IMAGE_FACTORY_BASE_MIRROR_REPO_URI>`.

## Runbook: a wrong immutable final tag

Final tags are immutable (`IMMUTABLE_WITH_EXCLUSION`, only `staging-*`
mutable). Suppose a merge wrote a final tag and then failed its own check, or
an index lacks a platform. The core rejects the build (`ErrIncompleteImage`,
`failed`/`infra`), and every later build of the same content key fails too,
because `imagetools create` cannot overwrite the tag. Recovery is
admin-only. The API role has no delete permission, by design.

```sh
aws ecr batch-get-image --repository-name llmsafespaces/ws --image-ids imageTag=<s-…-tag> \
  --accepted-media-types application/vnd.oci.image.index.v1+json application/vnd.docker.distribution.manifest.list.v2+json \
  --query 'images[0].imageManifest' --output text | jq '.manifests[].platform'   # confirm what is wrong
aws ecr batch-delete-image --repository-name llmsafespaces/ws --image-ids imageTag=<s-…-tag>
```

Then save the config again. A retry is a new BuildID and rebuilds both
arches.

## Live test (`codebuildecr_live_test.go`, build tag `imagefactory_live`)

This test is never run in CI. It costs real build minutes (about $0.15–0.25
per build) and needs the deployed S6 stack. It runs the provider exactly as
`app.go` builds it (`provider.New`), polls at the provider's cadence, and
applies the core's own `VerifyMultiArch`.

```sh
# Values from `kubectl -n flux-system get cm cluster-config -o yaml` (S8 keys)
export IMAGEFACTORY_LIVE_REPOSITORY=<IMAGE_FACTORY_ECR_REPO_URI>
export IMAGEFACTORY_LIVE_BUCKET=<IMAGE_FACTORY_CONTEXT_BUCKET>
export IMAGEFACTORY_LIVE_ROLE_ARN=<IMAGE_FACTORY_API_ROLE_ARN>   # assume the API role, so its IAM Denys apply
# optional: IMAGEFACTORY_LIVE_REGION (us-west-2), _PROJECT (llmsafespaces-imagefactory),
#           _LOG_GROUP (/llmsafespaces/imagefactory), _TIMEOUT (60m per build)
go test -tags imagefactory_live -run TestLive -v -timeout 90m \
  ./api/internal/imagefactory/provider/codebuildecr/
```

To assume the API role from a workstation, its trust policy must allow your
principal. It trusts only the API ServiceAccount, so either run the test in
a pod using that ServiceAccount, or temporarily add your role to the trust
policy. Without `IMAGEFACTORY_LIVE_ROLE_ARN` the test uses your own
credentials, and `TestLive_IAMDenies` then checks your identity's policy
instead of the API role's.

| Test | Proves |
|---|---|
| `TestLive_Probe` | The identity resolves and the project is readable |
| `TestLive_TwoExtensionsBuildBothPlatforms` | A 2-extension catalog config (`poppler-utils` apt + `python-3.12` mise, rendered by the one renderer) builds to an ECR index with `linux/amd64` + `linux/arm64`, and `VerifyMultiArch` passes. The exported `IMAGE_DIGEST` equals the ECR index digest. The batch groups are exactly `amd64`/`arm64`/`merge`, all `SUCCEEDED` |
| `TestLive_ArmOnlyPackageFailsWithNoFinalTag` | Adding `libc6-i386` (an apt package Debian ships for amd64 only) fails the arm64 task in `BUILD`. The build ends `failed`/`build`, and the log tail starts `linux/arm64 (task arm64) failed in phase BUILD` and names the package. `merge` never starts. `ResolveImage` on the final tag returns `ErrImageNotFound` (nothing published) |
| `TestLive_IAMDenies` | `StartBuildBatch` is `AccessDenied` for a source outside `contexts/`, an extra env name (`ARCHS`), and buildspec, privileged or image overrides. Any request that gets through is stopped at once and fails the test |
| `TestLive_BaseMirrorGhcrUnreachable` (S7; needs the test project and `IMAGEFACTORY_LIVE_BASE_MIRROR`) | With `ghcr.io` DNS-denied in every task, a build of the default base succeeds through the mirror and `VerifyMultiArch` passes. Both arch logs show the deny proof and `base mirror: hit`. The rendered Dockerfile equals the no-mirror one |

Each successful build leaves one `s-live…` final tag plus its two children in
the repository. Final tags are never expired (§5.7d), so delete them with
`batch-delete-image` if wanted. Staging tags expire after 3 days.

### Spike items ([verify], design §5.4, §5.10, §9) and how the live run resolves them

| Item | Resolved by |
|---|---|
| Curated images ship docker with the buildx plugin (else the merge falls back to `docker manifest`) | `TwoExtensions…` succeeding: both arch tasks run `docker buildx build`, and merge runs `docker buildx imagetools` |
| `jq` is available (the merge task's contract check) | `TwoExtensions…` succeeding (merge runs on the x86_64 image) |
| `env.shell: bash` is honored in batch build-graph tasks | `TwoExtensions…` succeeding proves the bash constructs run (`set -o pipefail`, `${PLATFORM#linux/}`). It cannot tell `shell: bash` apart from a `/bin/sh` that happens to be bash; check the task log's shell line if that distinction matters |
| `environmentVariablesOverride` reaches every build-graph task | `TwoExtensions…`: both arch tasks pushed `staging-$BUILD_ID-<arch>` (or merge could not find them) and merge wrote the final tag `IMAGE_TAG` (or `ResolveImage` of the target would be not-found) |
| `BuildGroups` identifiers equal the graph identifiers (the failure classification keys on them) | Both build tests log `SPIKE batch groups` and assert `amd64`/`arm64`/`merge` |
| `codebuild:source.location` value format for S3 (`bucket/key` vs ARN) | Positive: dispatches with `<bucket>/contexts/…zip` are not denied. Negative: `TestLive_IAMDenies` "source outside contexts/". S6 allows both spellings in the Deny |
| `fast-fail: true` stops the sibling task and `merge` is skipped | `ArmOnly…` logs `SPIKE fast-fail` with the group statuses: amd64 `STOPPED` and merge never started. If amd64 finished first (`SUCCEEDED`), the run is inconclusive for the stop; rerun it |
| `docker login` in the merge task works without privileged mode | **Not resolved by this test.** It needs a buildspec change in the CDK. The merge task stays privileged in the meantime (S6) |

## Known gaps

- **`maxInFlight` is accepted and validated, but the core does not enforce it
  yet.** `provider.Capabilities` has no in-flight field, and design §3.10.6
  says extending the interface is its own story. `(*Provider).MaxInFlight()`
  exposes the value for that story. Until then, the CodeBuild concurrency
  quota (the queued timeout of 60m) and `buildBatchConfig.restrictions` are
  the limits.
