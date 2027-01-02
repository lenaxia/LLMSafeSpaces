# Image-factory npm content (`type: npm` extensions)

Each `<package>-<version>/` directory is the build input for one
`type: npm` catalog entry in `../catalog.seed.yaml` (`valueFile:`). It holds:

- `package-lock.json`: the extension's `Value`. `npm ci` installs exactly
  this tree and rejects any tarball whose sha512 differs from the lockfile.
- `package.json`: the one-dependency manifest npm needs to regenerate the
  lockfile. The renderer synthesizes the same bytes from the lockfile root,
  and `TestSeed_NpmPackageJSONMatchesSynthesized` keeps them identical.

The validator (`../npm.go`, `validateNpmLock`) rejects a lockfile that is
not v3, that has more than one top-level dependency or a non-exact version,
or that contains an entry that is not a sha512-pinned
`registry.npmjs.org` tarball. It also rejects any entry with
`hasInstallScript`, `os`, `cpu`, `optional`, `dev`, `link`, or bundled
dependencies. Factory images are always built for linux/amd64 and
linux/arm64, so an arch-restricted or native-build dependency is a
validation error.

## Current entries

| ID | Package | Integrity (top level) | Locked packages | Locked on |
|---|---|---|---|---|
| `mcp-remote-0.19.0` | `mcp-remote@0.19.0` | `sha512-AUXj8NK0hNhpJRICZaWaHl6O7pbg7TnwMJi3viQuZAlKdmXfsfCgtJWhO+uHzmFcydOTBX8ltkI0G2VfulOZaw==` | 13 (all pure JS, no install scripts, no os/cpu) | 2026-12-27 |

`mcp-remote` provenance at lock time: maintainer `punkpeye <frank@glama.ai>`,
published by `GitHub Actions <npm-oidc-no-reply@github.com>` (trusted
publishing) from `github.com/punkpeye/mcp-remote`, with npm publish and SLSA
v1 provenance attestations. `npm audit signatures` reported 13/13 verified
registry signatures and 2 verified attestations.

## Bump procedure (new version = new entry; never edit a published one)

Catalog extensions are immutable once published (design/0046 #7). The seed
never rewrites an existing row, so an in-place lockfile edit would reach
fresh clusters but not existing ones.
`TestSeed_NpmEntriesPinnedToTheirID` fails if the ID, the directory, and the
locked version disagree.

1. **Vet the release before pinning it.** Wait at least a few days after
   publish; do not pin a release that is less than a day old.
   ```bash
   V=0.20.0
   npm view mcp-remote@$V dist.integrity maintainers _npmUser repository.url time --json
   curl -s https://registry.npmjs.org/-/npm/v1/attestations/mcp-remote@$V | jq -r '.attestations[].predicateType'
   ```
   Expect the same maintainer set, `_npmUser` = GitHub Actions (trusted
   publishing), the same repository, and a `https://slsa.dev/provenance/v1`
   attestation. If any of these changed, stop and escalate; do not bump.
   Read the release diff (`npm diff --diff=mcp-remote@<old> --diff=mcp-remote@$V`),
   and check that the CLI flags used by the k8s MCP registration still
   exist (`--transport http-only`, `--allow-http`, `--no-oauth`, `--header`,
   `--help`).
2. **Create the new content dir and regenerate the lockfile:**
   ```bash
   cd api/internal/imagefactory/npm
   cp -r mcp-remote-<old> mcp-remote-$V && cd mcp-remote-$V
   sed -i "s/\"mcp-remote\": \"[^\"]*\"/\"mcp-remote\": \"$V\"/" package.json
   rm package-lock.json
   npm install --package-lock-only --ignore-scripts --no-audit --no-fund
   ```
3. **Re-check every locked package:**
   ```bash
   jq -r '.packages | to_entries[] | select(.key!="") | "\(.key) \(.value.version) os=\(.value.os) cpu=\(.value.cpu) scripts=\(.value.hasInstallScript)"' package-lock.json
   npm ci --ignore-scripts && npm audit signatures && node node_modules/mcp-remote/dist/proxy.js --help; rm -rf node_modules
   ```
   Review any package that is new compared to the previous lockfile: who
   publishes it, and why it is needed.
4. **Catalog:** add a new `mcp-remote-$V` entry with
   `valueFile: npm/mcp-remote-$V/package-lock.json`. Keep the old entry and
   retire it through the admin API once the new one is built and verified.
   Update the table above.
5. `go test ./api/internal/imagefactory/...` must pass. The validator and
   the render tests run against the real embedded lockfile.

Renovate (`renovate.json`, rule "image-factory npm content") only lists
new versions on the Dependency Dashboard and never opens a PR by itself. An
approved Renovate PR edits the lockfile in place, and the pinning test fails
on it by design. Use the PR as the signal to run the procedure above.
