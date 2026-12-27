# NNNN — feat(imagefactory): `npm` extension type + integrity-pinned mcp-remote 0.19.0

Task: tsk-sober-tanker-mines. Owner ruling 2026-12-27: the k8s MCP stdio
bridge (`mcp-remote`) goes into the **image-factory catalog**, not the base
image. `runtimes/base/Dockerfile` is untouched. Context:
`/workspace/k8s-mcp/01-design.md` §6.

## Objective

Add a catalog extension `mcp-remote-0.19.0` whose rendered install:

- pins `mcp-remote@0.19.0` at `sha512-AUXj8NK0…OZaw==` and every transitive
  dependency by sha512,
- runs with `--ignore-scripts`,
- fails the build unless `npm audit signatures` passes.

The install lands in a fixed root-owned prefix with a stable
`/usr/local/bin/mcp-remote`. The change stays in the catalog and
Dockerfile-render layer. Nothing touches provider or dispatch code
(tsk-elder-flatboat-rushes owns that).

## §1 Install-method choice

| Option | Verdict |
|---|---|
| (a) `type: mise`, `npm:mcp-remote@0.19.0` | **Rejected.** mise's npm backend pins only the top-level version. Transitive dependencies float on their semver ranges at build time (`undici ^7.30.1`, `open ^10.1.0`, …). mise runs the package's install scripts, and there is no `npm audit signatures` step. |
| (c) `type: file` | **Rejected.** It can write a lockfile to disk but cannot run an install. Making it do so would need a `run` step, which design/0046 #5 removed on purpose as an injection vector. |
| (b) new `type: npm`, value = `package-lock.json` | **Chosen.** `npm ci` refuses any tarball whose sha512 differs from the lockfile, so every package is pinned by construction. The lockfile is real, regenerable factory content. The renderer controls the flags, so `--ignore-scripts`, `--engine-strict` and `npm audit signatures` are not optional. |

Rule 12 containment: `api/internal/imagefactory/npm.go` is the only file
that knows the lockfile format or an npm flag. `ValidateResolved` calls
`validateNpmLock`/`validateNpmSet`, and `RenderDockerfile` calls
`renderNpmBlock`/`renderNpmSmoke`.

The validator rejects any lockfile that:

- is not lockfileVersion 3,
- does not have exactly one exact-version top-level dependency,
- has a root with dev, optional or peer dependencies,
- has an entry that is not a sha512-pinned `registry.npmjs.org` `.tgz`,
- has an entry carrying `hasInstallScript`, `os`, `cpu`, `optional`, `dev`, `link` or bundled dependencies,
- has an entry outside `node_modules/`,
- has a top-level package name that is not an unscoped `[a-z0-9._-]` name,
- has a bin target that is not a relative path inside the package,
- has no bin named after the package.

It also rejects two npm entries for the same package or the same bin in
one selection.

The same validator runs at seed load (boot fails on a bad entry), at
admin publish (422), and on every render.

## §2 Changes

- `types.go`: `ExtensionTypeNpm`.
- `npm.go`: the validator and the renderer.
- `resolved_values.go`: npm validation in `ValidateResolved`.
- `dockerfile.go`: npm block after apt/mise/file, then the smoke step after `USER sandbox`.
- `seed.go`: `valueFile:` loads `Value` from embedded `npm/` content. It is exclusive with `value`, must be a clean relative path, and always resolves from the embedded FS. The seed now validates every extension at load.
- `catalog.seed.yaml`: the `mcp-remote-0.19.0` entry.
- `npm/mcp-remote-0.19.0/{package.json,package-lock.json}`, plus `npm/README.md` with the bump procedure and provenance checks.
- `handlers/imagefactory_admin.go`: accepts `npm` and validates npm entries through `ValidateResolved`.
- Migration `000070_image_factory_npm_extension_type`, mirrored to `helm/migrations`: the type CHECK admits `npm`. Down deletes npm rows, then restores the CHECK. No foreign key references the table.
- Frontend: `"npm"` in the `Extension.type` union and a "Tools" picker group. The value, a whole lockfile, is not displayed.
- `renovate.json`: the last packageRule sets `dependencyDashboardApproval` for `api/internal/imagefactory/npm/**`. An in-place bump breaks catalog immutability (design/0046 #7), and `TestSeed_NpmEntriesPinnedToTheirID` fails on it by design.

Rendered install (exact snippet pinned by
`TestRenderDockerfile_McpRemote_ExactPinnedSteps`):

```
RUN set -eux; \
    node_dir="$(MISE_DATA_DIR=/usr/local/share/mise mise where node)"; \
    test -x "$node_dir/bin/node"; test -x "$node_dir/bin/npm"; \
    export PATH="$node_dir/bin:$PATH" npm_config_cache=/tmp/npm-cache npm_config_update_notifier=false; \
    mkdir -p '/opt/llmsafespaces/mcp-remote'; \
    printf %s '<b64 package.json>' | base64 -d > '/opt/llmsafespaces/mcp-remote/package.json'; \
    printf %s '<b64 lockfile>' | base64 -d > '/opt/llmsafespaces/mcp-remote/package-lock.json'; \
    cd '/opt/llmsafespaces/mcp-remote'; \
    npm ci --ignore-scripts --omit=dev --omit=optional --engine-strict --no-audit --no-fund --registry=https://registry.npmjs.org/; \
    npm audit signatures --registry=https://registry.npmjs.org/; \
    test "$(node -p '…version')" = '0.19.0'; \
    rm -rf /tmp/npm-cache; chown -R root:root …; chmod -R go-w …; \
    test ! -e '/usr/local/bin/mcp-remote'; printf '#!/bin/sh\nexec "%s" "%s" "$@"\n' "$node_dir/bin/node" '…/dist/proxy.js' > '/usr/local/bin/mcp-remote'; chmod 0755 …; \
    (same for mcp-remote-client) \
    true
USER sandbox
RUN --network=none timeout 60 /usr/local/bin/mcp-remote --help
```

The node checks are two statements, not `test -x a && test -x b`: `set -e`
ignores a failure on the left of `&&`, so the combined form would not abort
the RUN.

## §3 Assumptions and how each was validated

1. **The lockfile is what npm produces for `mcp-remote@0.19.0`.** Regenerated
   from the committed `package.json` with npm 11.19.0
   (`npm install --package-lock-only --ignore-scripts`). The result was
   byte-identical to the committed lockfile. Top-level integrity matches
   `npm view mcp-remote@0.19.0 dist.integrity`.
2. **Provenance.** `npm view`: maintainer `punkpeye <frank@glama.ai>`,
   `_npmUser` "GitHub Actions <npm-oidc-no-reply@github.com>" (trusted
   publishing), repository `github.com/punkpeye/mcp-remote`. The registry
   attestations endpoint returns npm publish v0.1 and SLSA provenance v1.
   `npm audit signatures` reported "13 packages have verified registry
   signatures; 2 packages have verified attestations".
3. **No arch-specific dependencies (amd64 and arm64).** All 13 locked
   entries lack `os`, `cpu`, `hasInstallScript` and `optional`. The installed
   tree has no `*.node` and no `binding.gyp`. `undici` is pure JS. The test
   `TestSeed_McpRemoteEveryTransitiveIntegrityPinnedAndArchNeutral` checks
   this, and the validator forbids those fields for any future entry.
4. **Node dependency.** The extension runs on the base image's node, not a
   `node-*` extension. `runtimes/base/Dockerfile` installs `node@lts` in its
   FATAL-on-failure loop (both arches) and writes `node = "lts"` to
   `/etc/mise/config.toml`. `TestNpmExtension_BaseShipsNode` pins that. In
   this workspace (bookworm base, arm64):
   `MISE_DATA_DIR=/usr/local/share/mise mise where node` →
   `/usr/local/share/mise/installs/node/24.20.0`. The catalog's only
   dependency mechanism today is `supportedBases`: the entry is
   `[bookworm]`, and `ResolveSelection` rejects any other base
   (`TestResolveSelection_McpRemoteNodeDependency`). The catalog has no
   extension-to-extension dependency field, and none is needed: every
   bookworm image already ships node. The engines floor (undici
   `>=20.18.1`) is enforced by `--engine-strict`.
5. **The rendered RUN works.** The rendered block was extracted and run with
   `sh` on this arm64 workspace. Only the prefix and bin dir were relocated
   to `/tmp`, and `chown` was dropped because I am not root. Result: npm ci
   added 13 packages, audit signatures passed, the version check passed, the
   wrapper was written, and `mcp-remote --help` printed usage with exit 0.
   **Negative case:** the same script with one transitive integrity altered
   exited 1 with `npm error code EINTEGRITY`, and no wrapper was written.
6. **`--help` is offline-safe.** In 0.19.0, `parseCommandLineArgs`
   (`dist/chunk-HGHKRQL2.js:40055-40060`) writes the usage and calls
   `process.exit(0)` before any I/O.
7. **Not verified here:** a real `docker buildx` multi-arch build of the
   rendered Dockerfile. There is no Docker daemon in this workspace, and the
   factory is not operational on the EKS deployment yet. `RUN
   --network=none` is stable syntax in BuildKit's built-in Dockerfile
   frontend, which `image-build.yml` uses via `docker/setup-buildx-action@v4`.
   This is unverified by an actual build. The first real factory build of a
   config that includes this extension is the end-to-end check.

## §4 Tests

- `api/internal/imagefactory/npm_test.go`:
  - the seed accepts the entry, with the exact integrity and bins;
  - every transitive integrity is pinned and the tree is arch-neutral;
  - ID, directory and version are pinned together (immutability);
  - `package.json` is byte-equal to the synthesized one;
  - `valueFile` rules (both value and valueFile, traversal, absolute path, missing file, malformed lockfile, floating inline value);
  - the base ships node, and the supportedBases dependency holds;
  - the exact rendered steps;
  - block order and determinism with apt and mise in the selection;
  - 20 malformed lockfile variants rejected by both `ValidateResolved` and `RenderDockerfile`, plus a passing unmutated control;
  - duplicate-package collision.
- `handlers/imagefactory_admin_test.go`: a malformed npm publish returns 422; the seed lockfile publishes with 201.
- `database/imagefactory_integration_test.go` (integration tag): the npm row round-trips byte-for-byte through the 000070 CHECK, and `run` is still refused.
- Frontend: `WorkspaceImagesTab.grouping.test.tsx` checks that npm entries show under "Tools" and the lockfile is not dumped.

## §5 Follow-ups

- Once the factory is operational on EKS, build a config that includes
  `mcp-remote-0.19.0` for both arches. Then run step 0 of k8s-mcp design
  §6.3: `command -v mcp-remote`, then `mcp-remote --version` = `0.19.0`.
- Updated `/workspace/k8s-mcp/01-design.md` §6. It sits outside the repo, so
  the change is not part of this PR. The registration is now
  `command: "mcp-remote"`, and the bridge comes from a factory-built image.
