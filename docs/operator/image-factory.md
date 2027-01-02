# Image Factory Operations (Base Lifecycle)

Operator guide for managing the workspace-image base lifecycle: how base
publishes and default moves reach (and never silently change) user
configs. User-facing behavior: `docs/operator/agentd-delivery.md` is
unrelated; this page is about the image factory (design/0046).

## The model (ruling #29)

- Extension IDs are immutable catalog entries; **the base is the version
  axis for apt-track system packages** (ffmpeg on bookworm = 5.1, on
  trixie = 7.x — same ID, different bytes, by design).
- A config pins `(hash, base_name, base_version)` at save and launches
  that image **forever**. New base versions never touch existing configs.

## Publishing a base version

1. Add the row (admin API `POST /v1/admin/image-factory/bases` or the
   seed): name, version, image ref (digest preferred), `isDefault: false`.
2. Existing configs on that base name gain a `base 0.9.0 available`
   pill (computed on read: same-name, newer version). Nothing rebuilds.
3. Users refresh explicitly: prefill → review (same extensions, new
   base) → save → NEW config/hash/build. The original stays launchable.

## Moving the default base (e.g. bookworm → trixie)

**Moving the default is one call.**

1. Publish the new base's versions and their extension coverage first
   (see below).
2. POST-upsert the intended row with `isDefault: true`. Done.

A `POST /bases` upsert with `isDefault: true` clears every other default
in the same statement, and a partial unique index
(`uq_image_factory_bases_single_default`, migration 000025 — which
first dedups any pre-existing two-default state, keeping the highest
(name, version)) makes "at most one default" structural: enforced by
the database under every path, including concurrent admin upserts and
seed-after-delete restarts. Explicit `isDefault: false` upserts leave no
default (nothing auto-promotes).

**API restarts do not revert or duplicate runtime defaults.** The boot
seed applies its `isDefault` only to rows it INSERTs, and only when no
default exists (a NOT EXISTS guard, backed by the unique index). If an
operator deletes the default base row entirely, a restart re-seeds the
seed's base WITHOUT re-defaulting it while another default lives. Fresh
installs (empty catalog) still get the seed's default. (#936)
2. Configs on other base names gain the `new base: trixie` pill with
   the migration tooltip (package versions follow the Debian suite).
3. **Before flipping the default**, verify extension coverage: the pill
   offers a refresh to the new base, and save validates every selected
   extension's `supportedBases`. With a catalog where extensions only
   list the old base, every migration refresh fails validation —
   publish `supportedBases` updates for the new base first.
4. Old base versions stay in the catalog (configs pin them). Retiring a
   base name entirely removes the pill for its configs (nothing to
   suggest) but never blocks launching existing Ready configs.

## What users see

| Event | Settings pill | Launch picker | Action |
|---|---|---|---|
| New version of their base | `base 0.9.0 available` | ↻ | Refresh → review → save new config |
| Default base moved | `new base: trixie` | ↻ | Same; banner adds the Debian-suite caveat |
| Nothing new | (none) | (none) | — |

Launching a stale config is always allowed — the frozen image is valid;
staleness is information, never a lockout.

## Failure modes

- **Refresh save 409**: duplicate scoped name. The API returns 409
  naming the colliding config (#936); the form surfaces it directly.
  The prefill avoids the common cases by de-conflicting the suggested
  name against existing configs (`name (base version)`, with numeric
  suffix on repeat refreshes). On the fresh-dispatch path the GH run has
  already fired but its ID is not yet known (workflow_dispatch returns
  none), so the run cannot be cancelled — it is a bounded orphan: it
  finishes, its callback 404s against the missing build row, and nothing
  retries.
- **Refresh save 422 per-extension**: an extension in the selection is
  unsupported on the target base, or was retired after the config was
  saved. Both surface in the form before save ("Not available on …");
  retired extensions are auto-dropped from the prefill with an info
  toast (a fully-retired selection aborts the refresh).
- **Pill absent after a publish**: check the config is `ready` (pills
  are Ready-only) and the bases table actually lists the new version.

## Provider `codebuild-ecr`: two required settings

The AWS provider (CodeBuild + ECR; full reference in
`api/internal/imagefactory/provider/codebuildecr/README.md`) needs two
settings outside `imageFactory.providers.codebuild-ecr`. Prod first ran it
without either.

```yaml
imageFactory:
  provider: codebuild-ecr
  providers:
    codebuild-ecr:
      region: "${AWS_REGION}"
      projectName: "${IMAGE_FACTORY_PROJECT_NAME}"
      repository: "${IMAGE_FACTORY_ECR_REPO_URI}"
      contextBucket: "${IMAGE_FACTORY_CONTEXT_BUCKET}"
serviceAccount:
  api:
    annotations:
      eks.amazonaws.com/role-arn: "${IMAGE_FACTORY_API_ROLE_ARN}"   # 1. required
# 2. webhooks.allowedImageRegistries: the chart adds the ECR entry itself
```

1. **IRSA on the API ServiceAccount.** Every AWS call is signed with the
   API pod's web identity. Without `eks.amazonaws.com/role-arn`, every call
   fails (the admin health panel's probe shows `unauthorized`). The render
   fails when the annotation is missing and the chart creates the
   ServiceAccount. With `serviceAccount.api.create: false`, annotate your
   own ServiceAccount.
2. **An allowlist entry for the ECR repository.** Built images launch as
   `<repository>:<tag>@<digest>`, and the workspace webhook refuses explicit
   images whose registry prefix is not listed. The chart appends the
   repository's parent path (`<acct>.dkr.ecr.<region>.amazonaws.com/llmsafespaces/`
   for `…/llmsafespaces/ws`) to `webhooks.allowedImageRegistries`, unless
   it is already listed. You don't have to add it yourself.
   Confirm it on the controller:
   `kubectl -n <ns> get deploy <release>-controller -o yaml | grep allowed-image-registries`.
