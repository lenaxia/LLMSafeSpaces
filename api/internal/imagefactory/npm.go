// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package imagefactory

// npm.go is the ONE seam that knows the npm lockfile format and the npm
// CLI (README-LLM.md Rule 12: contain the external dependency). Nothing
// else in the factory parses package-lock.json or spells an npm flag:
// ValidateResolved calls validateNpmLock, RenderDockerfile calls
// renderNpmBlock / renderNpmSmoke, and that is the whole surface.
//
// Why a lockfile type at all (tsk-sober-tanker-mines): a `mise` value like
// `npm:mcp-remote@0.19.0` pins only the top-level version — every
// transitive dependency floats on its semver range at build time, and mise
// runs the package's install scripts. A `file` extension can drop the
// lockfile on disk but cannot run the install. A type=npm Value IS the
// package-lock.json (v3), so the build installs with `npm ci`, which
// refuses any tarball whose sha512 differs from the lockfile — the top
// package and every transitive one are integrity-pinned by construction.
//
// The validator below is the containment gate: the lockfile must describe
// exactly one exact-version, registry-sourced, sha512-pinned top-level
// package, with no install scripts, no os/cpu restriction (factory images
// are always linux/amd64 + linux/arm64), no bundled/linked/git entries.
// Anything else is rejected before it can reach a Dockerfile.
//
// Node dependency: an npm extension runs on the BASE image's node, not on
// a catalog node-* extension. Every bookworm base installs node@lts as a
// FATAL-on-failure step on both arches and pins it in
// /etc/mise/config.toml (runtimes/base/Dockerfile; asserted by
// TestNpmExtension_BaseShipsNode), so there is no supported selection
// without node — the catalog's existing dependency mechanism,
// supportedBases, is what scopes the entry to bases that ship it, and
// ResolveSelection rejects any other base. A selected node-20/node-22
// does not change which node the wrapper execs (it resolves the base's
// pinned node to an absolute path at build time), and a PVC-installed
// node can never shadow it at runtime. The package's `engines` floor is
// enforced by `npm ci --engine-strict`, so a base whose node is too old
// fails the build rather than producing a broken image.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	// npmInstallRoot is the fixed root-owned parent of every npm
	// extension's install prefix (/opt/llmsafespaces/<package>).
	npmInstallRoot = "/opt/llmsafespaces"
	// npmBinDir holds the stable per-bin wrappers.
	npmBinDir = "/usr/local/bin"
	// npmRegistry is the only registry a lockfile entry may resolve from.
	npmRegistry = "https://registry.npmjs.org/"
	// baseMiseDataDir is the base image's SYSTEM mise data dir; the base
	// pins its node in /etc/mise/config.toml (runtimes/base/Dockerfile).
	baseMiseDataDir = "/usr/local/share/mise"
)

var (
	// npmNameRe: unscoped npm package / bin names only. Scoped packages
	// are rejected until a catalog entry needs one (the name becomes a
	// path segment of the install prefix and the wrapper path).
	npmNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	// npmExactVersionRe: an exact semver, no range operators.
	npmExactVersionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	// npmIntegrityRe: exactly one sha512 SRI digest (64 bytes → 88 b64
	// chars). sha1 and multi-hash strings are rejected.
	npmIntegrityRe = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
	// npmBinTargetRe: a relative path inside the package.
	npmBinTargetRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

// npmLockfile is the subset of package-lock.json v3 the validator reads.
// Unknown fields are ignored for parsing but forbidden fields are checked
// via the raw map (see npmForbiddenKeys).
type npmLockfile struct {
	Name            string                    `json:"name"`
	Version         string                    `json:"version"`
	LockfileVersion int                       `json:"lockfileVersion"`
	Packages        map[string]npmLockPackage `json:"packages"`
}

type npmLockPackage struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Resolved             string            `json:"resolved"`
	Integrity            string            `json:"integrity"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	Bin                  map[string]string `json:"bin"`
}

// npmForbiddenKeys are per-package lockfile fields whose presence means
// the entry is not a plain, arch-neutral, integrity-pinned registry
// tarball. Each is rejected with its reason.
var npmForbiddenKeys = map[string]string{
	"hasInstallScript":     "install scripts are never run (--ignore-scripts) so the package would be broken",
	"os":                   "os-restricted packages are not arch/os-neutral",
	"cpu":                  "cpu-restricted packages are not arch-neutral (images are always amd64+arm64)",
	"link":                 "linked (workspace/file:) packages bypass the registry and integrity pin",
	"inBundle":             "bundled dependencies carry no integrity of their own",
	"optional":             "optional dependencies make the installed tree platform-dependent",
	"dev":                  "dev dependencies do not belong in an image install",
	"devOptional":          "dev dependencies do not belong in an image install",
	"bundleDependencies":   "bundled dependencies carry no integrity of their own",
	"bundledDependencies":  "bundled dependencies carry no integrity of their own",
	"optionalDependencies": "optional dependencies make the installed tree platform-dependent",
}

// npmInstall is the validated, render-ready projection of an npm lockfile.
type npmInstall struct {
	RootName  string
	RootVer   string
	Package   string            // the single top-level dependency
	Version   string            // its exact version
	Integrity string            // its sha512 SRI
	Bins      map[string]string // bin name → relative target inside the package
	Count     int               // number of locked packages (excluding the root)
	Lockfile  string            // the verbatim lockfile (the build input)
}

// Prefix is the fixed root-owned install prefix.
func (n npmInstall) Prefix() string { return npmInstallRoot + "/" + n.Package }

// PackageJSON is the deterministic package.json `npm ci` needs alongside
// the lockfile — synthesized from the lockfile root so the two can never
// disagree.
func (n npmInstall) PackageJSON() string {
	// Hand-rendered (not json.Marshal of a map) for a stable key order.
	pkg, _ := json.Marshal(n.Package)
	ver, _ := json.Marshal(n.Version)
	name, _ := json.Marshal(n.RootName)
	rootVer, _ := json.Marshal(n.RootVer)
	return fmt.Sprintf("{\n  \"name\": %s,\n  \"version\": %s,\n  \"private\": true,\n  \"dependencies\": {\n    %s: %s\n  }\n}\n",
		name, rootVer, pkg, ver)
}

// validateNpmLock parses and validates a type=npm Value. Pure.
func validateNpmLock(value string) (npmInstall, error) {
	var lock npmLockfile
	if err := json.Unmarshal([]byte(value), &lock); err != nil {
		return npmInstall{}, fmt.Errorf("npm: value must be a package-lock.json: %w", err)
	}
	var raw struct {
		Packages map[string]map[string]json.RawMessage `json:"packages"`
	}
	if err := json.Unmarshal([]byte(value), &raw); err != nil {
		return npmInstall{}, fmt.Errorf("npm: value must be a package-lock.json: %w", err)
	}
	if lock.LockfileVersion != 3 {
		return npmInstall{}, fmt.Errorf("npm: lockfileVersion must be 3, got %d", lock.LockfileVersion)
	}
	root, ok := lock.Packages[""]
	if !ok {
		return npmInstall{}, fmt.Errorf("npm: lockfile has no root package entry")
	}
	if !npmNameRe.MatchString(root.Name) {
		return npmInstall{}, fmt.Errorf("npm: root name %q is not a valid unscoped package name", root.Name)
	}
	if !npmExactVersionRe.MatchString(root.Version) {
		return npmInstall{}, fmt.Errorf("npm: root version %q must be an exact semver", root.Version)
	}
	if len(root.DevDependencies)+len(root.OptionalDependencies)+len(root.PeerDependencies) > 0 {
		return npmInstall{}, fmt.Errorf("npm: root may declare only dependencies (no dev/optional/peer)")
	}
	if len(root.Dependencies) != 1 {
		return npmInstall{}, fmt.Errorf("npm: root must depend on exactly one package, got %d", len(root.Dependencies))
	}
	var pkgName, pkgVer string
	for k, v := range root.Dependencies {
		pkgName, pkgVer = k, v
	}
	if !npmNameRe.MatchString(pkgName) {
		return npmInstall{}, fmt.Errorf("npm: package %q is not a valid unscoped package name", pkgName)
	}
	if !npmExactVersionRe.MatchString(pkgVer) {
		return npmInstall{}, fmt.Errorf("npm: package %q must be pinned to an exact version, got %q", pkgName, pkgVer)
	}

	count := 0
	keys := make([]string, 0, len(lock.Packages))
	for k := range lock.Packages {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key == "" {
			continue
		}
		p := lock.Packages[key]
		if !strings.HasPrefix(key, "node_modules/") || containsTraversal(key) {
			return npmInstall{}, fmt.Errorf("npm: package entry %q is outside node_modules", key)
		}
		for field, why := range npmForbiddenKeys {
			if _, has := raw.Packages[key][field]; has {
				return npmInstall{}, fmt.Errorf("npm: %s: field %q not allowed: %s", key, field, why)
			}
		}
		if !npmExactVersionRe.MatchString(p.Version) {
			return npmInstall{}, fmt.Errorf("npm: %s: version %q is not an exact semver", key, p.Version)
		}
		if !strings.HasPrefix(p.Resolved, npmRegistry) || !strings.HasSuffix(p.Resolved, ".tgz") {
			return npmInstall{}, fmt.Errorf("npm: %s: resolved %q must be a %s tarball", key, p.Resolved, npmRegistry)
		}
		if !npmIntegrityRe.MatchString(p.Integrity) {
			return npmInstall{}, fmt.Errorf("npm: %s: integrity must be a single sha512 digest, got %q", key, p.Integrity)
		}
		count++
	}

	top, ok := lock.Packages["node_modules/"+pkgName]
	if !ok {
		return npmInstall{}, fmt.Errorf("npm: lockfile does not lock top-level package %q", pkgName)
	}
	if top.Version != pkgVer {
		return npmInstall{}, fmt.Errorf("npm: %s locked at %q, root requires %q", pkgName, top.Version, pkgVer)
	}
	if _, ok := top.Bin[pkgName]; !ok {
		return npmInstall{}, fmt.Errorf("npm: %s must provide a bin named %q (the wrapper + smoke target)", pkgName, pkgName)
	}
	for name, target := range top.Bin {
		if !npmNameRe.MatchString(name) {
			return npmInstall{}, fmt.Errorf("npm: %s: bin name %q invalid", pkgName, name)
		}
		if strings.HasPrefix(target, "/") || containsTraversal(target) || !npmBinTargetRe.MatchString(target) {
			return npmInstall{}, fmt.Errorf("npm: %s: bin %q target %q must be a relative path inside the package", pkgName, name, target)
		}
	}

	return npmInstall{
		RootName:  root.Name,
		RootVer:   root.Version,
		Package:   pkgName,
		Version:   pkgVer,
		Integrity: top.Integrity,
		Bins:      top.Bin,
		Count:     count,
		Lockfile:  value,
	}, nil
}

// sortedNpmInstalls returns the validated installs of every npm entry,
// ordered by package name (map-iteration independent). The caller has
// already run ValidateResolved, so a parse error here is unreachable.
func sortedNpmInstalls(rv ResolvedValues) []npmInstall {
	var out []npmInstall
	for _, v := range rv {
		if v.Type != ExtensionTypeNpm {
			continue
		}
		n, err := validateNpmLock(v.Value)
		if err != nil {
			continue
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Package < out[j].Package })
	return out
}

// validateNpmSet rejects npm entries that would collide in one image: two
// entries for the same package (e.g. two versions selected together) share
// the install prefix, and two packages exposing the same bin would race for
// the same /usr/local/bin wrapper. Either is a broken image, so it is a
// validation error, not a last-writer-wins render.
func validateNpmSet(rv ResolvedValues) error {
	ids := make([]string, 0, len(rv))
	for id, v := range rv {
		if v.Type == ExtensionTypeNpm {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	pkgOwner := map[string]string{}
	binOwner := map[string]string{}
	for _, id := range ids {
		n, err := validateNpmLock(rv[id].Value)
		if err != nil {
			return fmt.Errorf("resolved_values[%q]: %w", id, err)
		}
		if other, dup := pkgOwner[n.Package]; dup {
			return fmt.Errorf("resolved_values[%q]: npm package %q is also installed by %q (one version per image)", id, n.Package, other)
		}
		pkgOwner[n.Package] = id
		for bin := range n.Bins {
			if other, dup := binOwner[bin]; dup {
				return fmt.Errorf("resolved_values[%q]: npm bin %q is also provided by %q", id, bin, other)
			}
			binOwner[bin] = id
		}
	}
	return nil
}

// renderNpmBlock emits, per npm extension, ONE root RUN that:
//   - resolves the BASE image's node (the system mise data dir + the
//     node pinned in /etc/mise/config.toml) to an absolute path — the
//     dependency is on the base's node, never a catalog node-* extension
//     or a user's PVC/project mise config;
//   - writes the lockfile + synthesized package.json into the fixed
//     prefix and runs `npm ci --ignore-scripts --engine-strict` (every
//     tarball sha512-checked against the lockfile; engines enforce the
//     node floor, so a too-old base node fails the build);
//   - runs `npm audit signatures` (non-zero on a missing or invalid
//     registry signature → the build fails);
//   - asserts the installed top-level version, makes the prefix
//     root-owned/read-only, and writes /usr/local/bin/<bin> wrappers that
//     exec the absolute node path (refusing to overwrite an existing
//     /usr/local/bin entry, so an npm bin can never shadow a base tool).
func renderNpmBlock(b *strings.Builder, rv ResolvedValues) {
	for _, n := range sortedNpmInstalls(rv) {
		prefix := n.Prefix()
		fmt.Fprintf(b, "# npm: %s@%s integrity=%s (%d locked packages, every one sha512-pinned)\n",
			n.Package, n.Version, n.Integrity, n.Count)
		b.WriteString("RUN set -eux; \\\n")
		fmt.Fprintf(b, "    node_dir=\"$(MISE_DATA_DIR=%s mise where node)\"; \\\n", baseMiseDataDir)
		// Two statements, not `a && b`: set -e ignores a failure on the
		// left of && — the check must abort the RUN.
		b.WriteString("    test -x \"$node_dir/bin/node\"; test -x \"$node_dir/bin/npm\"; \\\n")
		b.WriteString("    export PATH=\"$node_dir/bin:$PATH\" npm_config_cache=/tmp/npm-cache npm_config_update_notifier=false; \\\n")
		fmt.Fprintf(b, "    mkdir -p '%s'; \\\n", prefix)
		fmt.Fprintf(b, "    printf %%s '%s' | base64 -d > '%s/package.json'; \\\n",
			base64.StdEncoding.EncodeToString([]byte(n.PackageJSON())), prefix)
		fmt.Fprintf(b, "    printf %%s '%s' | base64 -d > '%s/package-lock.json'; \\\n",
			base64.StdEncoding.EncodeToString([]byte(n.Lockfile)), prefix)
		fmt.Fprintf(b, "    cd '%s'; \\\n", prefix)
		fmt.Fprintf(b, "    npm ci --ignore-scripts --omit=dev --omit=optional --engine-strict --no-audit --no-fund --registry=%s; \\\n", npmRegistry)
		fmt.Fprintf(b, "    npm audit signatures --registry=%s; \\\n", npmRegistry)
		fmt.Fprintf(b, "    test \"$(node -p 'require(\"./node_modules/%s/package.json\").version')\" = '%s'; \\\n", n.Package, n.Version)
		b.WriteString("    rm -rf /tmp/npm-cache; \\\n")
		fmt.Fprintf(b, "    chown -R root:root '%s'; chmod -R go-w '%s'; \\\n", prefix, prefix)
		bins := make([]string, 0, len(n.Bins))
		for name := range n.Bins {
			bins = append(bins, name)
		}
		sort.Strings(bins)
		for _, name := range bins {
			wrapper := npmBinDir + "/" + name
			target := prefix + "/node_modules/" + n.Package + "/" + n.Bins[name]
			fmt.Fprintf(b, "    test ! -e '%s'; \\\n", wrapper)
			fmt.Fprintf(b, "    printf '#!/bin/sh\\nexec \"%%s\" \"%%s\" \"$@\"\\n' \"$node_dir/bin/node\" '%s' > '%s'; \\\n", target, wrapper)
			fmt.Fprintf(b, "    chmod 0755 '%s'; \\\n", wrapper)
		}
		b.WriteString("    true\n\n")
	}
}

// renderNpmSmoke emits the post-install verification, rendered AFTER
// `USER sandbox`: the primary bin's `--help` must succeed as the runtime
// user with no network (a dangling wrapper, unreadable prefix, or a node
// that cannot load the entrypoint fails the build here, not in a pod).
func renderNpmSmoke(b *strings.Builder, rv ResolvedValues) {
	for _, n := range sortedNpmInstalls(rv) {
		fmt.Fprintf(b, "RUN --network=none timeout 60 %s/%s --help\n", npmBinDir, n.Package)
	}
}
