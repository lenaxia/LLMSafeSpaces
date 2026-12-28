# Provider `github-runner`

Builds on a GitHub-hosted Actions runner and pushes to ghcr. This is the
image factory's original build path, moved behind `ImageFactoryProvider`
unchanged (image-factory design §4, story S3), then given the
owner-mandated multi-arch contract on purpose (story S3b): core index
verification on every `succeeded` callback, every dispatch asks for
`linux/amd64,linux/arm64` whatever the platform config says, and a 45m
deadline. It is **not** part of the ECR path, which has no GitHub
dependency.

The workflow side (`llmsafespaces-images/.github/workflows/image-build.yml`)
must build both platforms: it runs `docker/setup-qemu-action` before buildx
(arm64 `RUN` steps on an amd64 runner), and its `architectures` input
defaults to both. A runner that pushes one arch now fails honestly
(`failed`/`infra`) instead of shipping an amd64-only image.

| Aspect | Behavior |
|---|---|
| Dispatch | `POST /repos/{owner}/{repo}/actions/workflows/{workflowId}/dispatches` with today's eight inputs (`build_id`, `callback_url`, `callback_token`, `hash`, `base_name`, `base_version`, `architectures`, `dockerfile`). The request is pinned byte for byte by `golden_test.go` (`testdata/`). Authentication: a GitHub App JWT exchanged for an installation token, cached 50 minutes. `workflow_dispatch` returns no run id, so the `BuildRef` is `"0"` (mirrored into `gh_run_id`, as before). |
| Completion | Push only. The workflow POSTs `${callback_url}/builds/${build_id}/callback` with `Authorization: Bearer <callback_token>` and `{status, digest, failureReason}`; the token is compared in constant time. An optional `failureClass` (`build` default, or `infra`) is accepted; today's workflow sends none, so every failure is class `build`. `Status` returns `ErrUnsupported`. |
| Capabilities | `OutcomeOnly`, no Dispatch retries, a 45m core deadline (`MaxBuildDuration`, story S3b: push-only needs one — `NEG_PushNoDeadline`), no adopt-existing, both `RequiredPlatforms`. |
| Cancel | `POST …/actions/runs/{id}/cancel` for a positive run id; `"0"`, empty or non-numeric refs make no call. |
| Registry | Target `<imageRepo>:<hash>-<baseVersion>`; `PullRef` is that tag reference. `ResolveImage` GETs the tag's manifest from ghcr with an anonymous pull token, parses the index platforms (attestations excluded) and HEADs each child. Since S3b it is on the success path: a `succeeded` callback only moves the build to `verifying`; the core's verify gate reads the index and requires linux/amd64 + linux/arm64 (else `failed`/`infra`, `image_ref` NULL). A ghcr outage leaves the build verifying; the reconciler retries until the 45m deadline. |
| Errors | 401, 404 and other 403s → `ErrUnauthorized`; 403/429 with `X-RateLimit-Remaining: 0` → `ErrQuotaExceeded`; secondary rate limits (`Retry-After` or a "rate limit" message), 5xx and network → `ErrTransient`; 422 → `ErrInvalidRequest`. Registry: a 404 on the tag → `ErrImageNotFound`, anything else → `ErrRegistryUnavailable`. |
| Probe | Mints an installation token (credentials, installation and API reachability). |

## Helm values

Explicit selection:

```yaml
imageFactory:
  provider: github-runner
  providers:
    github-runner:
      owner: lenaxia                  # required
      repo: llmsafespaces-images      # required
      workflowId: image-build.yml     # required
      ref: main                       # default "main"
      imageRepo: ghcr.io/lenaxia/llmsafespaces-images/ws   # default; must equal the workflow's IMAGE_NAME
      callbackURL: ""                 # optional; overrides imageFactory.callbackURL
      apiBaseURL: ""                  # optional; default https://api.github.com (https only)
  providerSecretEnv:
    - {name: LLMSAFESPACES_IMAGE_FACTORY_APP_ID, secretName: if-gh-app, key: app-id}
    - {name: LLMSAFESPACES_IMAGE_FACTORY_APP_PRIVATE_KEY, secretName: if-gh-app, key: app-private-key}
```

`ghDispatcher.appCredentials.secretName` sets the same two env vars and
works in both modes. Unknown keys, a missing required key or missing
credentials fail boot (`github-runner: invalid config: …`).

**Legacy** (`provider` unset): `imageRepo`, `callbackURL` and `ghDispatcher.*`
configure this provider exactly as before. Without the App credentials, or
with an incomplete legacy config, image builds are disabled (`POST /configs`
returns 503) and boot continues.

## Secrets (`Meta.SecretEnv`)

- `LLMSAFESPACES_IMAGE_FACTORY_APP_ID`
- `LLMSAFESPACES_IMAGE_FACTORY_APP_PRIVATE_KEY` (PEM)

The App needs **Actions: write** on `owner/repo`.
