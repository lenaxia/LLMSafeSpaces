# Worklog: Image factory S7 — ECR base mirror via buildx named-context override

**Date:** 2026-12-28
**Session:** Image-factory design §8 story S7 (optional, recommended): mirror the factory base image into ECR and let the `codebuild-ecr` provider resolve the unchanged `FROM` line from the mirror. This removes ghcr.io from the build path's availability dependencies without touching the Dockerfile.
**Status:** In Progress. The code, unit tests, CDK tests and the stubbed-shell tests are complete. Criterion 1 still needs one live run against a stack deployed with the test project.

---

## Objective

Story S7 in the approved design (`01-design.md` §5.8, §8; out-of-repo):

- *Scope:* a base mirror CodeBuild project (CDK), plus a provider `baseMirror` mapping that uses the buildx named-context override, so the Dockerfile stays unchanged.
- *Criteria:*
  1. A build with ghcr unreachable (simulated by a DNS deny in the test project) still succeeds.
  2. The rendered Dockerfile is byte-identical with and without the mirror.

These owner rulings bind the story:

- The ECR path has zero GitHub dependency. The copy job reads ghcr anonymously and holds no credential of any kind.
- Every image is a two-platform index. The mirror job asserts both platforms, and the core verify gate is untouched.
- AWS code stays inside `provider/codebuildecr` (Rule 12).

## Work Completed

### Platform (`provider/codebuildecr`, stacked on S4 #2617)

- `mirror.go` adds `baseMirror: [{upstream, mirror}]`. It is a list because Viper splits map keys on `.`, so a registry host cannot be a key. Validation is strict:
  - `upstream` is registry-qualified, with no tag or digest;
  - `mirror` is private ECR in the factory repository's own account and region, and is not the output repository;
  - no duplicates and no unknown keys.
- `baseContext(baseRef)` returns `<baseRef>=docker-image://<mirror><same :tag/@digest>`. It returns nothing for a base the mapping does not cover, and nothing for a bare reference.
- `provider.go`: Dispatch adds `BASE_CONTEXT` after the three contract variables when the mapping covers the base. The context zip, S3 key and fingerprint do not change.
- `contract.go`: `EnvBaseContext` and `OptionalEnvNames`, mirrored in `contract_test.go` against the CDK list.
- Tests (`mirror_test.go`):
  - config valid and invalid cases;
  - the `baseContext` table;
  - **byte identity**: the same request, with and without the mirror, uploads an identical context object (same key, same zip bytes, same Dockerfile), and only `BASE_CONTEXT` differs. Both a tag-pinned and a digest-pinned base are covered;
  - an uncovered base sends only the three variables;
  - a provider configured with `baseMirror` against a stack without the mirror gets `ErrUnauthorized`, which is IAM denying `BASE_CONTEXT`.
- `TestBaseContext_MatchesTheRenderedFromLine` covers the [verify] item. It renders through the real renderer and applies buildx's own key normalization through `distribution/reference`.
- `app/imagefactory_provider_chart_test.go`: the list survives chart and Viper, and a foreign mirror fails boot.
- Live test `TestLive_BaseMirrorGhcrUnreachable` (`imagefactory_live`) runs against the S7 test project.

### CDK (llmsafespaces-aws-cdk, `feat/image-factory-base-mirror-s7`)

- `imageFactoryBaseMirrorEnabled` (default false) creates:
  - ECR `llmsafespaces/base` (IMMUTABLE, scan-on-push, only untagged images expire);
  - the copy project `llmsafespaces-imagefactory-basemirror` (SMALL), on a 6-hourly EventBridge schedule, with its own role that can push only to the mirror;
  - `PullBaseMirror` on the build role;
  - `BASE_CONTEXT` added to the API role's `OnlyContractEnvNames`;
  - the cluster-config key `IMAGE_FACTORY_BASE_MIRROR_REPO_URI`.
- With the mirror off, the factory buildspec is byte-identical to the pre-S7 one. A test pins its sha256, and the flag-off stage snapshot is unchanged.
- `imageFactoryBaseMirrorTestProject` adds `llmsafespaces-imagefactory-mirrortest`: the same roles, restrictions and buildspec, except that each arch task first writes `0.0.0.0 ghcr.io` and `0.0.0.0 pkg-containers.githubusercontent.com` to `/etc/hosts` and runs buildkitd with `--driver-opt network=host`, so buildkitd sees the same hosts file. The task proves both hosts are unreachable and requires a mirror hit.
- The buildspec scripts were executed under bash with stubbed `docker`, `aws`, `curl` and `uname` and the real `jq`. The cases run:
  - hit, miss, and a miss on an arch the mirror lacks;
  - no `BASE_CONTEXT` (build command identical to pre-S7);
  - `BASE_CONTEXT` outside the mirror (rejected);
  - in the test project: deny written, mirror required, and a leaky deny caught;
  - copy job: only missing CalVer tags copied, a digest mismatch and a missing arch fail the job, and nothing new means no copy.

## Assumptions and how each was validated

| Assumption | Validation |
|---|---|
| `--build-context NAME=docker-image://REF` replaces `FROM NAME` before any registry resolve | moby/buildkit `frontend/dockerfile/dockerfile2llb/convert.go` calls `dctx.namedContext(d.stage.BaseName, …)` before resolving the image config. `frontend/dockerui/context.go` `NamedContext` normalizes with `ParseNormalizedNamed` → `FamiliarString` → TrimSuffix `:latest`. buildx `util/buildflags/context.go` `ParseContextNames` applies the same normalization. Read at master on 2026-12-28. |
| The verbatim base ref is a valid context name for tag- and digest-pinned bases | `TestBaseContext_MatchesTheRenderedFromLine` (distribution/reference v0.6.0, already in go.sum) |
| `imagetools create` with one index source re-pushes it unchanged, so the mirror keeps the same digest | buildx `util/imagetools/create.go`: with one index or list source and no annotations it returns the source descriptor as-is. The copy job also asserts digest equality at runtime. |
| The ghcr base is an OCI index with linux/amd64 and linux/arm64 plus attestations | Anonymous GET of `ghcr.io/lenaxia/llmsafespaces/base:2026.09.0` on 2026-12-28 |
| CalVer tags are the only current bases (`2026.08.0`, `2026.09.0`); the 88 legacy `x.y.z` tags are not mirrored by default | Anonymous tag listing on 2026-12-28 (1,591 tags) |
| Host-network buildkitd reads the CodeBuild container's `/etc/hosts` | Docker copies the host's `/etc/hosts` into host-network containers. **Not yet observed in CodeBuild.** The test-project task itself fails if ghcr stays reachable from the task, and the live test checks for the deny line. |
| The rendered Dockerfile has no `# syntax=` line, so no frontend image is pulled | `dockerfile.go`: `RenderDockerfile` writes the schematic comment, then `FROM` |

## Not done / open

- Criterion 1 has not been run live. This workspace's AWS identity is a Bedrock-invoke role, and the CodeBuild and ECR calls return AccessDenied. The procedure is in `codebuildecr/README.md` § "Base mirror": deploy with both flags, start the copy project once, run `TestLive_BaseMirrorGhcrUnreachable`.
- Buildx's own `moby/buildkit` image still comes from Docker Hub when the builder is created. That is not ghcr and was outside S7's scope, but it is noted as the next availability dependency.
