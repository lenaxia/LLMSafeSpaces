// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package imagefactory

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"gopkg.in/yaml.v3"
)

// The owner-pinned target (tsk-sober-tanker-mines): exact version and
// top-level integrity of the k8s MCP stdio bridge.
const (
	mcpRemoteID        = "mcp-remote-0.19.0"
	mcpRemoteVersion   = "0.19.0"
	mcpRemoteIntegrity = "sha512-AUXj8NK0hNhpJRICZaWaHl6O7pbg7TnwMJi3viQuZAlKdmXfsfCgtJWhO+uHzmFcydOTBX8ltkI0G2VfulOZaw=="
	mcpRemoteLockPath  = "npm/mcp-remote-0.19.0/package-lock.json"
)

func mcpRemoteLock(t *testing.T) string {
	t.Helper()
	raw, err := seedContent.ReadFile(mcpRemoteLockPath)
	if err != nil {
		t.Fatalf("read embedded lockfile: %v", err)
	}
	return string(raw)
}

func seedExtension(t *testing.T, id string) SeedExtensionEntry {
	t.Helper()
	seed, err := parseSeed(seedFile, seedContent)
	if err != nil {
		t.Fatalf("parseSeed: %v", err)
	}
	for _, e := range seed.Extensions {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("seed has no extension %q", id)
	return SeedExtensionEntry{}
}

// mutateLock applies f to the decoded real lockfile and re-encodes it, so
// every malformed variant differs from the shipped one in exactly one way.
func mutateLock(t *testing.T, f func(lock map[string]any, pkgs map[string]map[string]any)) string {
	t.Helper()
	var lock map[string]any
	if err := json.Unmarshal([]byte(mcpRemoteLock(t)), &lock); err != nil {
		t.Fatal(err)
	}
	pkgs := map[string]map[string]any{}
	for k, v := range lock["packages"].(map[string]any) {
		pkgs[k] = v.(map[string]any)
	}
	f(lock, pkgs)
	out := map[string]any{}
	for k, v := range pkgs {
		out[k] = v
	}
	lock["packages"] = out
	b, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ── Catalog / seed ────────────────────────────────────────────────────

func TestSeed_McpRemoteEntryAccepted(t *testing.T) {
	t.Parallel()
	e := seedExtension(t, mcpRemoteID)
	if e.Type != ExtensionTypeNpm {
		t.Fatalf("type = %q, want npm", e.Type)
	}
	if e.FileSpec != nil {
		t.Errorf("npm entry must not carry a fileSpec")
	}
	if len(e.SupportedBases) != 1 || e.SupportedBases[0] != "bookworm" {
		t.Errorf("supportedBases = %v, want [bookworm] (the base whose node it runs on)", e.SupportedBases)
	}
	if e.Value != mcpRemoteLock(t) {
		t.Errorf("seed Value must be the embedded lockfile verbatim")
	}
	n, err := validateNpmLock(e.Value)
	if err != nil {
		t.Fatalf("validateNpmLock: %v", err)
	}
	if n.Package != "mcp-remote" || n.Version != mcpRemoteVersion {
		t.Errorf("locked %s@%s, want mcp-remote@%s", n.Package, n.Version, mcpRemoteVersion)
	}
	if n.Integrity != mcpRemoteIntegrity {
		t.Errorf("top-level integrity = %s, want the owner-pinned %s", n.Integrity, mcpRemoteIntegrity)
	}
	if n.Bins["mcp-remote"] != "dist/proxy.js" {
		t.Errorf("bin mcp-remote = %q, want dist/proxy.js", n.Bins["mcp-remote"])
	}
	// The real LoadSeed path (what boot runs) resolves it the same way.
	seed, err := LoadSeed()
	if err != nil {
		t.Fatalf("LoadSeed: %v", err)
	}
	found := false
	for _, s := range seed.Extensions {
		if s.ID == mcpRemoteID {
			found = s.Value == e.Value && s.ValueFile == ""
		}
	}
	if !found {
		t.Errorf("LoadSeed must resolve %s's valueFile into Value", mcpRemoteID)
	}
}

// Every locked package — not just the top level — is a sha512-pinned
// registry tarball with no install script and no os/cpu restriction:
// the tree is identical (pure JS) on linux/amd64 and linux/arm64.
func TestSeed_McpRemoteEveryTransitiveIntegrityPinnedAndArchNeutral(t *testing.T) {
	t.Parallel()
	var lock struct {
		Packages map[string]map[string]any `json:"packages"`
	}
	if err := json.Unmarshal([]byte(mcpRemoteLock(t)), &lock); err != nil {
		t.Fatal(err)
	}
	n := 0
	for key, p := range lock.Packages {
		if key == "" {
			continue
		}
		n++
		integ, _ := p["integrity"].(string)
		if !npmIntegrityRe.MatchString(integ) {
			t.Errorf("%s: integrity %q is not a single sha512", key, integ)
		}
		res, _ := p["resolved"].(string)
		if !strings.HasPrefix(res, npmRegistry) {
			t.Errorf("%s: resolved %q not on %s", key, res, npmRegistry)
		}
		for _, f := range []string{"os", "cpu", "hasInstallScript", "optional", "libc", "gypfile"} {
			if _, has := p[f]; has {
				t.Errorf("%s: carries %q (arch/os-specific or native build)", key, f)
			}
		}
	}
	if n != 13 {
		t.Errorf("locked %d packages, want 13 (bump? update npm/README.md + this count)", n)
	}
}

// Immutability (design/0046 #7): the ID, the content dir and the locked
// version agree, so an in-place lockfile bump (e.g. an approved Renovate
// PR) fails here instead of silently diverging fresh vs existing clusters.
func TestSeed_NpmEntriesPinnedToTheirID(t *testing.T) {
	t.Parallel()
	var raw SeedCatalogData
	if err := yaml.Unmarshal(seedFile, &raw); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range raw.Extensions {
		if e.Type != ExtensionTypeNpm {
			continue
		}
		seen++
		if e.Value != "" || e.ValueFile == "" {
			t.Errorf("%s: npm entries ship their lockfile via valueFile, not inline value", e.ID)
			continue
		}
		raw, err := seedContent.ReadFile(e.ValueFile)
		if err != nil {
			t.Fatalf("%s: %v", e.ID, err)
		}
		n, err := validateNpmLock(string(raw))
		if err != nil {
			t.Fatalf("%s: %v", e.ID, err)
		}
		want := n.Package + "-" + n.Version
		if e.ID != want {
			t.Errorf("id %q != locked %q: a bump is a NEW entry (npm/README.md)", e.ID, want)
		}
		if e.ValueFile != "npm/"+want+"/package-lock.json" {
			t.Errorf("%s: valueFile %q, want npm/%s/package-lock.json", e.ID, e.ValueFile, want)
		}
	}
	if seen == 0 {
		t.Fatal("no npm entries in the seed")
	}
}

// The checked-in package.json (what `npm install --package-lock-only`
// regenerates from) is byte-identical to the one the renderer synthesizes.
func TestSeed_NpmPackageJSONMatchesSynthesized(t *testing.T) {
	t.Parallel()
	n, err := validateNpmLock(mcpRemoteLock(t))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := seedContent.ReadFile("npm/mcp-remote-0.19.0/package.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != n.PackageJSON() {
		t.Errorf("package.json drift:\nchecked-in:\n%s\nsynthesized:\n%s", raw, n.PackageJSON())
	}
}

func TestParseSeed_ValueFileRules(t *testing.T) {
	t.Parallel()
	lock := mcpRemoteLock(t)
	content := fstest.MapFS{
		"npm/ok/package-lock.json":  {Data: []byte(lock)},
		"npm/bad/package-lock.json": {Data: []byte(strings.Replace(lock, mcpRemoteIntegrity, "sha1-deadbeef", 1))},
	}
	entry := func(extra string) []byte {
		return []byte("extensions:\n  - id: mcp-remote-0.19.0\n    type: npm\n" + extra + "    supportedBases: [bookworm]\n")
	}
	if _, err := parseSeed(entry("    valueFile: npm/ok/package-lock.json\n"), content); err != nil {
		t.Fatalf("valid valueFile rejected: %v", err)
	}
	cases := map[string]string{
		"value and valueFile":   "    value: x\n    valueFile: npm/ok/package-lock.json\n",
		"traversal":             "    valueFile: npm/../npm/ok/package-lock.json\n",
		"absolute":              "    valueFile: /etc/passwd\n",
		"missing file":          "    valueFile: npm/nope/package-lock.json\n",
		"malformed lockfile":    "    valueFile: npm/bad/package-lock.json\n",
		"inline floating value": "    value: '{\"lockfileVersion\":3,\"packages\":{\"\":{\"name\":\"x\",\"version\":\"0.0.0\",\"dependencies\":{\"mcp-remote\":\"latest\"}}}}'\n",
	}
	for name, extra := range cases {
		if _, err := parseSeed(entry(extra), content); err == nil {
			t.Errorf("%s: parseSeed accepted a malformed npm entry", name)
		}
	}
}

// ── Node dependency ──────────────────────────────────────────────────

// The npm entry depends on the BASE image's node. This pins the base side
// of that contract: runtimes/base/Dockerfile (the bookworm base) installs
// node@lts in the FATAL-on-failure loop (both arches) and pins it in
// /etc/mise/config.toml, which `mise where node` reads at factory build.
func TestNpmExtension_BaseShipsNode(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../runtimes/base/Dockerfile")
	if err != nil {
		t.Fatalf("read base Dockerfile: %v", err)
	}
	df := string(raw)
	fatalLoop := ""
	for _, line := range strings.Split(df, "\n") {
		if strings.Contains(line, "for tool in") && strings.Contains(line, "node@") {
			fatalLoop = line
		}
	}
	if !strings.Contains(fatalLoop, "node@lts") {
		t.Errorf("base must install node@lts in its required tool loop; got %q", fatalLoop)
	}
	if !strings.Contains(df, "FATAL: failed to install $tool") {
		t.Errorf("base's node install must be fatal on failure")
	}
	if !strings.Contains(df, `node = "lts"`) || !strings.Contains(df, "> /etc/mise/config.toml") {
		t.Errorf("base must pin node in /etc/mise/config.toml")
	}
	// Every npm entry is scoped to bases built from that Dockerfile.
	seed, err := parseSeed(seedFile, seedContent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range seed.Extensions {
		if e.Type != ExtensionTypeNpm {
			continue
		}
		for _, b := range e.SupportedBases {
			if b != "bookworm" {
				t.Errorf("%s: supportedBases %q — only bookworm (runtimes/base) is known to ship node", e.ID, b)
			}
		}
	}
}

// The dependency is enforced through supportedBases: a base that is not
// known to ship node is rejected at selection time, and a selection on
// bookworm needs no node-* extension.
func TestResolveSelection_McpRemoteNodeDependency(t *testing.T) {
	t.Parallel()
	ext := seedExtension(t, mcpRemoteID).ToExtension()
	exts := map[string]Extension{mcpRemoteID: ext}
	rv, err := ResolveSelection(Selection{mcpRemoteID}, exts, "bookworm")
	if err != nil {
		t.Fatalf("bookworm (ships node) rejected: %v", err)
	}
	if rv[mcpRemoteID].Type != ExtensionTypeNpm || rv[mcpRemoteID].Value != ext.Value {
		t.Errorf("resolved value not frozen from the catalog row")
	}
	if _, err := ResolveSelection(Selection{mcpRemoteID}, exts, "trixie"); err == nil {
		t.Error("a base not declared to ship node must be rejected")
	}
}

// ── Render ───────────────────────────────────────────────────────────

func TestRenderDockerfile_McpRemote_ExactPinnedSteps(t *testing.T) {
	t.Parallel()
	lock := mcpRemoteLock(t)
	rv := ResolvedValues{mcpRemoteID: {Type: ExtensionTypeNpm, Value: lock}}
	out, err := RenderDockerfile(rv, sampleBase())
	if err != nil {
		t.Fatalf("RenderDockerfile: %v", err)
	}
	pkgJSON := "{\n  \"name\": \"llmsafespaces-mcp-remote\",\n  \"version\": \"0.0.0\",\n  \"private\": true,\n  \"dependencies\": {\n    \"mcp-remote\": \"0.19.0\"\n  }\n}\n"
	b64 := base64.StdEncoding.EncodeToString
	want := "USER root\n\n" +
		"# npm: mcp-remote@0.19.0 integrity=" + mcpRemoteIntegrity + " (13 locked packages, every one sha512-pinned)\n" +
		"RUN set -eux; \\\n" +
		"    node_dir=\"$(MISE_DATA_DIR=/usr/local/share/mise mise where node)\"; \\\n" +
		"    test -x \"$node_dir/bin/node\"; test -x \"$node_dir/bin/npm\"; \\\n" +
		"    export PATH=\"$node_dir/bin:$PATH\" npm_config_cache=/tmp/npm-cache npm_config_update_notifier=false; \\\n" +
		"    mkdir -p '/opt/llmsafespaces/mcp-remote'; \\\n" +
		"    printf %s '" + b64([]byte(pkgJSON)) + "' | base64 -d > '/opt/llmsafespaces/mcp-remote/package.json'; \\\n" +
		"    printf %s '" + b64([]byte(lock)) + "' | base64 -d > '/opt/llmsafespaces/mcp-remote/package-lock.json'; \\\n" +
		"    cd '/opt/llmsafespaces/mcp-remote'; \\\n" +
		"    npm ci --ignore-scripts --omit=dev --omit=optional --engine-strict --no-audit --no-fund --registry=https://registry.npmjs.org/; \\\n" +
		"    npm audit signatures --registry=https://registry.npmjs.org/; \\\n" +
		"    test \"$(node -p 'require(\"./node_modules/mcp-remote/package.json\").version')\" = '0.19.0'; \\\n" +
		"    rm -rf /tmp/npm-cache; \\\n" +
		"    chown -R root:root '/opt/llmsafespaces/mcp-remote'; chmod -R go-w '/opt/llmsafespaces/mcp-remote'; \\\n" +
		"    test ! -e '/usr/local/bin/mcp-remote'; \\\n" +
		"    printf '#!/bin/sh\\nexec \"%s\" \"%s\" \"$@\"\\n' \"$node_dir/bin/node\" '/opt/llmsafespaces/mcp-remote/node_modules/mcp-remote/dist/proxy.js' > '/usr/local/bin/mcp-remote'; \\\n" +
		"    chmod 0755 '/usr/local/bin/mcp-remote'; \\\n" +
		"    test ! -e '/usr/local/bin/mcp-remote-client'; \\\n" +
		"    printf '#!/bin/sh\\nexec \"%s\" \"%s\" \"$@\"\\n' \"$node_dir/bin/node\" '/opt/llmsafespaces/mcp-remote/node_modules/mcp-remote/dist/client.js' > '/usr/local/bin/mcp-remote-client'; \\\n" +
		"    chmod 0755 '/usr/local/bin/mcp-remote-client'; \\\n" +
		"    true\n\n" +
		"USER sandbox\n" +
		"RUN --network=none timeout 60 /usr/local/bin/mcp-remote --help\n" +
		"WORKDIR /workspace\n"
	mustContain(t, out, want)
	mustEndWith(t, out, "WORKDIR /workspace")

	// The embedded lockfile decodes back to exactly the shipped bytes.
	if !strings.Contains(out, b64([]byte(lock))) {
		t.Fatal("rendered lockfile is not the shipped lockfile")
	}
	// No path in the render that would let npm skip the pins.
	for _, bad := range []string{"npm install", "npx", "--no-package-lock", "npm i "} {
		if strings.Contains(out, bad) {
			t.Errorf("render contains %q — npm extensions install only via `npm ci` from the lockfile", bad)
		}
	}
}

func TestRenderDockerfile_NpmComposesWithOtherTypes(t *testing.T) {
	t.Parallel()
	rv := ResolvedValues{
		mcpRemoteID: {Type: ExtensionTypeNpm, Value: mcpRemoteLock(t)},
		"node-22":   {Type: ExtensionTypeMise, Value: "node@22"},
		"ffmpeg":    {Type: ExtensionTypeApt, Value: "ffmpeg"},
	}
	out, err := RenderDockerfile(rv, sampleBase())
	if err != nil {
		t.Fatal(err)
	}
	apt := strings.Index(out, "apt-get install")
	mise := strings.Index(out, "mise install --system")
	npm := strings.Index(out, "npm ci ")
	user := strings.Index(out, "USER sandbox")
	smoke := strings.Index(out, "RUN --network=none")
	if apt >= mise || mise >= npm || npm >= user || user >= smoke {
		t.Errorf("block order apt<mise<npm<USER sandbox<smoke violated: %d %d %d %d %d", apt, mise, npm, user, smoke)
	}
	// A selected node-22 must not change which node the wrapper execs.
	mustContain(t, out, "mise where node)")
	again, _ := RenderDockerfile(rv, sampleBase())
	if again != out {
		t.Error("render must be deterministic")
	}
}

func TestValidateResolved_NpmMalformedVariantsRejected(t *testing.T) {
	t.Parallel()
	top := "node_modules/mcp-remote"
	cases := map[string]func(l map[string]any, p map[string]map[string]any){
		"lockfile v2": func(l map[string]any, _ map[string]map[string]any) { l["lockfileVersion"] = 2 },
		"range on top-level": func(_ map[string]any, p map[string]map[string]any) {
			p[""]["dependencies"] = map[string]any{"mcp-remote": "^0.19.0"}
		},
		"two top-level deps": func(_ map[string]any, p map[string]map[string]any) {
			p[""]["dependencies"] = map[string]any{"mcp-remote": "0.19.0", "undici": "7.30.5"}
		},
		"root devDependencies": func(_ map[string]any, p map[string]map[string]any) {
			p[""]["devDependencies"] = map[string]any{"undici": "7.30.5"}
		},
		"top-level version mismatch": func(_ map[string]any, p map[string]map[string]any) { p[top]["version"] = "0.20.0" },
		"transitive missing integrity": func(_ map[string]any, p map[string]map[string]any) {
			delete(p["node_modules/undici"], "integrity")
		},
		"transitive sha1 integrity": func(_ map[string]any, p map[string]map[string]any) {
			p["node_modules/open"]["integrity"] = "sha1-2jmj7l5rSw0yVb/vlWAYkK/YBwk="
		},
		"multi-hash integrity": func(_ map[string]any, p map[string]map[string]any) {
			p[top]["integrity"] = mcpRemoteIntegrity + " sha1-2jmj7l5rSw0yVb/vlWAYkK/YBwk="
		},
		"git resolved": func(_ map[string]any, p map[string]map[string]any) {
			p["node_modules/open"]["resolved"] = "git+ssh://git@github.com/sindresorhus/open.git#abc"
		},
		"non-registry tarball": func(_ map[string]any, p map[string]map[string]any) {
			p["node_modules/open"]["resolved"] = "https://evil.example/open-10.2.0.tgz"
		},
		"install script": func(_ map[string]any, p map[string]map[string]any) {
			p["node_modules/undici"]["hasInstallScript"] = true
		},
		"cpu restricted": func(_ map[string]any, p map[string]map[string]any) {
			p["node_modules/undici"]["cpu"] = []any{"x64"}
		},
		"os restricted": func(_ map[string]any, p map[string]map[string]any) {
			p["node_modules/undici"]["os"] = []any{"linux"}
		},
		"optional dep": func(_ map[string]any, p map[string]map[string]any) { p["node_modules/is-wsl"]["optional"] = true },
		"linked package": func(_ map[string]any, p map[string]map[string]any) {
			p["node_modules/evil"] = map[string]any{"resolved": "../evil", "link": true}
		},
		"entry outside node_modules": func(_ map[string]any, p map[string]map[string]any) {
			p["../evil"] = map[string]any{"version": "1.0.0", "resolved": npmRegistry + "e/-/e-1.0.0.tgz", "integrity": mcpRemoteIntegrity}
		},
		"scoped/unsafe package name": func(_ map[string]any, p map[string]map[string]any) {
			p[""]["dependencies"] = map[string]any{"@evil/x'; rm -rf /": "0.19.0"}
		},
		"bin target traversal": func(_ map[string]any, p map[string]map[string]any) {
			p[top]["bin"] = map[string]any{"mcp-remote": "../../../etc/passwd"}
		},
		"bin target shell metachar": func(_ map[string]any, p map[string]map[string]any) {
			p[top]["bin"] = map[string]any{"mcp-remote": "dist/proxy.js'; id; '"}
		},
		"no bin named after package": func(_ map[string]any, p map[string]map[string]any) {
			p[top]["bin"] = map[string]any{"other": "dist/proxy.js"}
		},
	}
	for name, f := range cases {
		lock := mutateLock(t, f)
		rv := ResolvedValues{mcpRemoteID: {Type: ExtensionTypeNpm, Value: lock}}
		if err := ValidateResolved(rv); err == nil {
			t.Errorf("%s: ValidateResolved accepted a malformed lockfile", name)
		}
		if _, err := RenderDockerfile(rv, sampleBase()); err == nil {
			t.Errorf("%s: RenderDockerfile rendered a malformed lockfile", name)
		}
	}
	// Control: the unmutated round-trip is accepted (the mutations above
	// are what is rejected, not the re-encoding).
	ok := mutateLock(t, func(map[string]any, map[string]map[string]any) {})
	if err := ValidateResolved(ResolvedValues{mcpRemoteID: {Type: ExtensionTypeNpm, Value: ok}}); err != nil {
		t.Fatalf("control lockfile rejected: %v", err)
	}
	// Non-lockfile values and a stray file_spec.
	for name, v := range map[string]ResolvedValue{
		"mise-style value": {Type: ExtensionTypeNpm, Value: "npm:mcp-remote@0.19.0"},
		"file_spec on npm": {Type: ExtensionTypeNpm, Value: mcpRemoteLock(t), FileSpec: &FileSpec{Path: "/etc/x"}},
	} {
		if err := ValidateResolved(ResolvedValues{mcpRemoteID: v}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidateResolved_NpmCollisionsRejected(t *testing.T) {
	t.Parallel()
	lock := mcpRemoteLock(t)
	// Same package twice (e.g. two versions selected together) — same prefix.
	rv := ResolvedValues{
		mcpRemoteID:         {Type: ExtensionTypeNpm, Value: lock},
		"mcp-remote-copy-x": {Type: ExtensionTypeNpm, Value: lock},
	}
	if err := ValidateResolved(rv); err == nil || !strings.Contains(err.Error(), "one version per image") {
		t.Errorf("duplicate package not rejected: %v", err)
	}
}
