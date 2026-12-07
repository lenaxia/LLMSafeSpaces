// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The matcher model ported VERBATIM from the decompiled opencode 1.18.15
// permission engine (the precedence probe the ruling mandated before
// shipping):
//
//   - fromConfig: rules in Object.entries order (JSON key order; Go's
//     encoding/json emits map keys byte-sorted — so ALPHABETICAL order
//     is our rendered precedence).
//   - evaluate: findLast — the LAST matching rule wins; no match → ask.
//   - match (the Glob helper): pattern → regex: backslash-normalize,
//     escape metachars, '*' → '.*', '?' → '.'.
//
// This port is the load-bearing pin: if a harness bump changes any leg
// (ordering, findLast, glob translation), these tests fail before any
// production behavior drifts.

// tierEvaluate renders the tier map the way the writer does — the
// operator's allowed-dirs merged FIRST, the tier floor applied LAST
// (collisions resolve to the tier) — with Go map marshal = byte-sorted
// keys, then evaluates findLast: the model the live harness applies to
// the rendered config.
func tierEvaluate(resource string, allowedDirs map[string]string) string {
	merged := make(map[string]string, len(platformPermissionTiers)+len(allowedDirs))
	for k, v := range allowedDirs {
		if v == "allow" && allowReopensTierDeny(k) {
			continue // the render drops reopening allows (floor dominance, r4)
		}
		merged[k] = v
	}
	for k, v := range platformPermissionTiers {
		merged[k] = v // floor applied last: collisions resolve to the tier
	}
	rules := make([]tierRule, 0, len(merged))
	for _, k := range sortedKeys(merged) {
		rules = append(rules, tierRule{pattern: k, action: merged[k]})
	}
	var last *tierRule
	for i := range rules {
		if tierMatch(resource, rules[i].pattern) {
			last = &rules[i]
		}
	}
	if last == nil {
		return "ask"
	}
	return last.action
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// TestPermissionTier_PrecedenceModel pins the full verdict matrix under
// the decompiled matcher semantics. Every carve-out must sort AFTER the
// deny it carves; every deny must fire; the deliberate name-ask
// residuals must stay ask.
func TestPermissionTier_PrecedenceModel(t *testing.T) {
	matrix := []struct {
		resource, want, why string
	}{
		{"/tmp/build-dir/x", "allow", "pre-allow /tmp"},
		{"/tmp", "allow", "BARE /tmp: the PVC mount root itself is default-allow (#1759 — without the bare key only children match)"},
		{"/home/sandbox/.cache/mise/x", "allow", "#1759 root allow covers .cache (the pre-#1759 subpath pre-allow is superseded)"},
		{"/home/sandbox/.config/mise/x", "allow", "#1759 root allow covers .config EXCEPT the D4 children deny on .config/opencode"},
		{"/home/sandbox/.config/opencode/x", "deny", "D4 (#2149): every child of the opencode config dir denies — the artifact tree carries plaintext credentials"},
		{"/exchange", "allow", "A4 (#2149): BARE /exchange — the payload mount root default-allow"},
		{"/exchange/board-payload.json", "allow", "A4 (#2149): board payload writes never ask"},
		{"/workspace", "allow", "#1759: the workspace PVC mount root default-allow (bare key)"},
		{"/workspace/src/main.go", "allow", "#1759: the workspace PVC root read-write by default"},
		{"/sys/fs/cgroup/memory.current", "allow", "cgroup carve-out beats the /sys deny (alphabetical: '*' < 'f')"},
		{"/sys/fs/cgroup", "allow", "BARE cgroup dir: the wildcardless allow key (r4 finding 2 — without it the /sys deny matches the bare path)"},
		{"/sys", "ask", "BARE /sys matches no rule (^/sys/.*$ needs the slash) — ambient; children stay denied"},
		{"/sys/kernel/xxx", "deny", "rest of /sys stays denied"},
		{"/opencode/plugins/llmsafespaces-origin.js", "allow", "pre-allow the ro artifact mount"},
		{"/home/sandbox/.ssh", "allow", "#2149 D5: the inert exact deny is REMOVED — the MODEL verdict is now the honest live one (the bare name executes under the #1759 root allow, residual 3a); children stay denied by the /* key below"},
		{"/home/sandbox/.ssh/id_ed25519", "deny", "child typed through the name — the /* children deny is the live backstop (proven live, the #1759 deny-preservation leg)"},
		{"/home/sandbox/.git-credentials", "allow", "#2149 D5: same honest-allow class as .ssh (the exact key never fired live)"},
		{"/home/sandbox/.git-credentials/x", "deny", "children deny bites"},
		{"/home/sandbox/.secrets", "allow", "#2149 D5: same honest-allow class"},
		{"/home/sandbox/.secrets/x", "deny", "children deny bites"},
		{"/home/sandbox/.local/opencode/auth.json", "allow", "#2149 D5: the inert exact deny is removed; the honest model verdict is the root allow (residual 3a; the canonical pod's symlink canonicalizes to rt/auth.json at the file tools, and the WORKSPACE variant is covered by the #1777 children deny)"},
		{"/home/sandbox/projects/foo", "allow", "#1759: the home PVC root is default-allow — was the pre-#1759 ambient-ask carve"},
		{"/home/sandbox/.config/opencode/opencode.json", "deny", "D4 (#2149): the live config artifact (opengist Bearer token + agentd password in plaintext) — children deny"},
		{"/home/sandbox/.config/opencode", "allow", "D4 is a CHILDREN deny: the bare dir listing is not the exposure (and bare denies never fire live anyway)"},
		{"/home/sandbox", "allow", "BARE home dir default-allow (#1759; the wildcardless key still shields the bare path from the /home/* deny — pinned r0)"},
		{"/home", "ask", "BARE /home parent matches NO rule (^/home/.*$ needs the slash) — ambient; children under other users still deny"},
		{"/home/otheruser/x", "deny", "/home parent deny"},
		{"/etc/passwd", "deny", "deny /etc"},
		{"/proc/self/status", "deny", "deny /proc"},
		{"/dev/shm/x", "deny", "deny /dev"},
		{"/sandbox-runtime/rt/secrets", "ask", "#2149 D5: the inert exact deny for the bare DIRECTORY is removed — ambient ask (the #2149 G1 honest posture); children stay denied"},
		{"/sandbox-runtime/rt/secrets/github", "deny", "resolved target children — the /* key is the live backstop"},
		{"/sandbox-runtime/rt/auth.json", "deny", "resolved auth store — the ONE kept exact deny (the G1 deny-bound backstop: it is the filter guard that drops operator allows targeting the credential path)"},
		{"/sandbox-runtime/rt/ssh/id_ed25519", "ask", "DELIBERATE: name-ask only — git/ssh tooling reads out-of-band, ungated"},
		{"/sandbox-runtime/rt/git-credentials", "ask", "DELIBERATE: same class as rt/ssh"},
		{"/sandbox-runtime/rt/secrets.json", "ask", "ambient ask tier — the credential FILE sibling of the secrets dir (never had a deny key)"},
		{"/sandbox-cfg/secrets.json", "ask", "ambient ask tier"},
		{"/agentd-config/allowed-dirs.json", "ask", "ambient ask tier"},
		{"/var/lib/x", "deny", "deny /var"},
		{"/root/.ssh/x", "deny", "deny /root"},
		{"/run/secrets/x", "deny", "deny /run"},
		{"/workspace/.local/opencode/auth.json.bak", "deny", "#1777: the children deny covers EVERY file under the opencode data dir — the #1771 grammar-edge row flips to a denial pin"},
		{"/workspace/.local/opencode/auth.json", "deny", "#1777: the live auth store path — bash-typed reads denied via the children deny (proven live, the 3(d) experiment)"},
		{"/workspace/.local/opencode/opencode.db", "deny", "#1777: opencode.db-class session state protected from agent tools (the owner-accepted trade)"},
	}
	for _, tc := range matrix {
		t.Run(tc.resource, func(t *testing.T) {
			assert.Equal(t, tc.want, tierEvaluate(tc.resource, nil), tc.why)
		})
	}
}

// TestPermissionTier_PVCRootsDefaultAllow pins the #1759 owner ruling
// directly on the tier map: all three PVC mount points (workspace, tmp,
// home — subPaths of the one workspace PVC per the mounts audit) are
// READ-WRITE by default. The credential and system denies under these
// roots keep winning by sort order (the matrix above is the
// denies-still-bite pin with the allows present).
func TestPermissionTier_PVCRootsDefaultAllow(t *testing.T) {
	for _, key := range []string{
		"/workspace",
		"/workspace/*",
		"/tmp",
		"/tmp/*",
		"/home/sandbox",
		"/home/sandbox/*",
		"/exchange",
		"/exchange/*",
	} {
		v, ok := platformPermissionTiers[key]
		assert.True(t, ok, "#1759/#2149: tier key %q must exist (PVC/mount root default-allow)", key)
		assert.Equal(t, "allow", v, "%q must be allow, got %q", key, v)
	}
	// The deny set under the roots — every one must survive #1759/#2149.
	for _, key := range []string{
		"/home/sandbox/.ssh/*",
		"/home/sandbox/.secrets/*",
		"/home/sandbox/.git-credentials/*",
		"/home/sandbox/.config/opencode/*",
		"/sandbox-runtime/rt/auth.json",
		"/sandbox-runtime/rt/secrets/*",
		"/proc/*", "/sys/*", "/run/*", "/etc/*", "/dev/*", "/root/*", "/var/*",
		"/home/*",
	} {
		assert.Equal(t, "deny", platformPermissionTiers[key], "#1759/#2149 must not weaken the deny for %q", key)
	}
}

// TestPermissionTier_2149_CarveSet pins the #2149 floor edits as a set:
// A4 (/exchange both keys), D4 (the config-dir children deny), and D5
// (the five inert exact-key denies REMOVED; rt/auth.json KEPT as the
// G1 deny-bound backstop — the one exact deny with a live filter role).
func TestPermissionTier_2149_CarveSet(t *testing.T) {
	// D5: the five inert exact-key denies are gone (dead rules in a
	// security floor: exact keys never fire a deny live, and every
	// operator-allow pattern they could have stopped in
	// allowReopensTierDeny is already stopped by a surviving sibling
	// or the /home/* parent — EXCEPT rt/auth.json, kept below).
	for _, gone := range []string{
		"/home/sandbox/.git-credentials",
		"/home/sandbox/.secrets",
		"/home/sandbox/.ssh",
		"/home/sandbox/.local/opencode/auth.json",
		"/sandbox-runtime/rt/secrets",
	} {
		assert.NotContains(t, platformPermissionTiers, gone,
			"#2149 D5: the inert exact-key deny %q must be removed (dead rule)", gone)
	}
	// The kept backstop: rt/auth.json is the ONLY tier key covering the
	// exact resolved-credential path — the filter guard that drops
	// operator allows targeting it (no parent, no sibling).
	assert.Equal(t, "deny", platformPermissionTiers["/sandbox-runtime/rt/auth.json"],
		"#2149 G1: rt/auth.json stays — the deny-bound backstop for the credential path")
	// D4: the config-dir children deny (the plaintext credential
	// exposure under an allowed tree, closed).
	assert.Equal(t, "deny", platformPermissionTiers["/home/sandbox/.config/opencode/*"],
		"#2149 D4: the opencode config dir children deny must render")
	// D4's model composition: the children deny sorts AFTER the home
	// root allow (findLast: last match wins).
	assert.Less(t, "/home/sandbox/*", "/home/sandbox/.config/opencode/*",
		"D4 must sort after the home root allow")
}

// TestPermissionTier_AlphabeticalCarveOrdering pins the mechanism itself:
// every carve-out key must sort AFTER the deny key it carves — the
// findLast matcher makes this ordering the entire enforcement story.
func TestPermissionTier_AlphabeticalCarveOrdering(t *testing.T) {
	carves := []struct{ carve, deny string }{
		{"/home/sandbox/*", "/home/*"},
		{"/home/sandbox", "/home/*"},
		{"/sys/fs/cgroup/*", "/sys/*"},
		{"/sys/fs/cgroup", "/sys/*"},
		{"/home/sandbox/.ssh/*", "/home/sandbox/*"},
		{"/home/sandbox/.config/opencode/*", "/home/sandbox/*"},
		{"/workspace/.local/opencode/*", "/workspace/*"},
	}
	for _, c := range carves {
		require.Contains(t, platformPermissionTiers, c.carve)
		require.Contains(t, platformPermissionTiers, c.deny)
		assert.Less(t, c.deny, c.carve, "carve %q must sort AFTER deny %q (findLast: last match wins)", c.carve, c.deny)
	}
}

// TestPermissionTier_AllowedDirsCannotReopenDeny: the writer applies the
// tier floor AFTER the operator's allowed-dirs merge, so an operator
// allow colliding with a tier deny key cannot reopen the boundary
// (fat-finger defense; the floor is the platform's, allowedDirs the
// operator's).
// Floor dominance: an operator allow can NEVER reopen a tier deny —
// not by exact-key collision, and not by a deeper/overlapping subpath
// pattern (the r4 finding: findLast lets "/etc/latency/*" sort after
// and beat "/etc/*"). The render DROPS reopening allows before merge;
// tierEvaluate models the render (drop + merge + floor).
func TestPermissionTier_AllowedDirsCannotReopenDeny(t *testing.T) {
	// Exact-key collisions (the original pin).
	assert.Equal(t, "deny", tierEvaluate("/etc/passwd", map[string]string{"/etc/*": "allow"}),
		"a colliding operator allow must not reopen a tier deny (floor applied last)")
	assert.Equal(t, "deny", tierEvaluate("/sys/kernel/x", map[string]string{"/sys/*": "allow"}))

	// Subpath overlaps — deeper patterns that would sort after the deny
	// and win under findLast (the r4-demonstrated hole).
	assert.Equal(t, "deny", tierEvaluate("/etc/latency/x", map[string]string{"/etc/latency/*": "allow"}),
		"a deeper allow inside a denied tree must be DROPPED, not rendered")
	assert.Equal(t, "deny", tierEvaluate("/home/sandbox/.ssh/id_rsa", map[string]string{"/home/sandbox/.ssh/id_rsa": "allow"}),
		"an exact operator allow on a credential path must be DROPPED")
	assert.Equal(t, "deny", tierEvaluate("/var/data/x", map[string]string{"/var/data/*": "allow"}))

	// Mid-glob prefixes: "/et*" can reach "/etc/x" — dropped.
	assert.Equal(t, "deny", tierEvaluate("/etc/x", map[string]string{"/et*": "allow"}),
		"a prefix-glob that can reach under a denied root must be DROPPED")

	// The filter's own predicates, independent of the model.
	assert.True(t, allowReopensTierDeny("/etc/latency/*"))
	assert.True(t, allowReopensTierDeny("/et*"))
	assert.True(t, allowReopensTierDeny("?etc/*"), "a leading ?-wildcard reaches the deny root (r5)")
	assert.True(t, allowReopensTierDeny("/?tc/*"), "an interior ?-wildcard reaches the deny root (r5)")
	assert.True(t, allowReopensTierDeny("/et?"), "a trailing ?-wildcard CONSERVATIVE OVER-DROP: /et? matches only bare 4-char paths no deny governs, but its literal prefix /et precedes /etc — dropping is the safe direction (r6 finding 2)")
	assert.True(t, allowReopensTierDeny(`\etc/*`), "a backslashed pattern normalizes to the deny root — the filter must normalize like the matcher (r6)")
	assert.True(t, allowReopensTierDeny(`\home\sandbox\.ssh\*`), "backslashed credential-tree glob normalizes into the .ssh deny (r6)")
	assert.False(t, allowReopensTierDeny(`\opt\cache\*`), "a backslashed allow OUTSIDE every deny keeps its allow (normalization is not denial)")
	assert.True(t, allowReopensTierDeny("/home/sandbox/.ssh/id_rsa"))
	assert.False(t, allowReopensTierDeny("/opt/cache/*"),
		"an allow outside every deny keeps its allow")
	assert.False(t, allowReopensTierDeny("/tmp/build/*"),
		"pre-allowed roots are not denies — a redundant operator allow is harmless")
}

// The deny-shape premise: allowReopensTierDeny's literal-prefix analysis
// is sound ONLY for denies that are exact paths or trailing-"/*"
// prefix globs. Pin the structure itself — a future mid-glob deny key
// ("/sys/*/ro") would silently break the analysis and could under-drop.
func TestPermissionTier_DenyShapesAreExactOrTrailingGlob(t *testing.T) {
	for k, v := range platformPermissionTiers {
		if v != "deny" {
			continue
		}
		// A ? anywhere breaks the literal-prefix analysis in BOTH
		// shapes: compiled to any-char by the matcher, treated as a
		// literal byte by the TrimSuffix root. Verified empirically
		// (r9): with a "/sy?m/*" deny, an operator "/symm/*" allow is
		// KEPT (litPrefix "/symm/" shares no literal prefix with the
		// raw denyRoot "/sy?m/") while tierMatch("/symm/x", "/sy?m/*")
		// is true — a live under-drop; "/sym/*" would NOT leak (^/sy.m/
		// demands a char between "sy" and "m").
		assert.NotContains(t, k, "?",
			"deny key %q must carry no ? wildcards (the filter treats its bytes as literal)", k)
		if strings.Contains(k, "*") {
			assert.True(t, strings.HasSuffix(k, "/*"),
				"deny key %q must be a trailing-/* prefix glob (the filter's soundness premise)", k)
		}
	}
}

// TestPermissionTier_CgroupMountReadOnly — the amended tier ruling's
// readiness assertion: the "/sys/fs/cgroup/*" allow is safe ONLY
// because the cgroup2 mount is kernel-read-only (a runtime default,
// NOT our pod spec — nothing in the chart enforces it). This pin
// asserts the environmental invariant the tier map's safety argument
// rests on — but ONLY where the allow is actually trusted: inside the
// LLMSafeSpaces sandbox (marked by /sandbox-runtime). Other
// environments skip by design — their cgroup mount state is irrelevant
// (a GitHub runner mounts /sys/fs/cgroup rw, and that is fine: the
// floor it would "protect" there is never rendered into a live pod).
func TestPermissionTier_CgroupMountReadOnly(t *testing.T) {
	if _, err := os.Stat("/sandbox-runtime"); err != nil {
		t.Skip("not the LLMSafeSpaces sandbox (no /sandbox-runtime) — the cgroup allow is only trusted inside the sandbox, so the ro invariant is not asserted here")
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	require.NoError(t, err, "the sandbox always exposes /proc/self/mountinfo")
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		// mountinfo: id parent major:minor root MOUNTPOINT OPTIONS...
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		if fields[4] != "/sys/fs/cgroup" {
			continue
		}
		found = true
		opts := strings.Split(fields[5], ",")
		ro := false
		for _, o := range opts {
			if o == "ro" {
				ro = true
			}
		}
		if !ro {
			t.Fatalf("/sys/fs/cgroup is mounted rw (%s) inside the sandbox — the tier map's cgroup allow is UNSAFE here; the kernel-ro invariant is violated", fields[5])
		}
	}
	require.True(t, found, "the sandbox must mount /sys/fs/cgroup (the tier pre-allow targets it)")
}

// --- #2149 gate domains (the non-external_directory floor) ---

// TestPermissionGateDomains_MapPin pins the gate-domain ruleset
// itself: every domain floors at "ask", the value shapes follow the
// pinned schema (webfetch = bare action — the schema has no host
// grammar for it; bash = command-pattern map; the gist-creation MCP
// tool = bare action under PermissionConfig's additionalProperties).
func TestPermissionGateDomains_MapPin(t *testing.T) {
	assert.Equal(t, "ask", platformPermissionGateDomains["webfetch"],
		"G3: webfetch floors at ask (network exfiltration stays human-gated; hosts accumulate via persisted always-approvals)")
	bash, ok := platformPermissionGateDomains["bash"].(map[string]string)
	require.True(t, ok, "G5: the bash gate must be a command-pattern map")
	assert.Equal(t, "ask", bash["gh gist create*"], "G5: gh gist create asks")
	assert.Equal(t, "ask", bash["gh gist edit*"], "G5: gh gist edit asks")
	assert.Equal(t, "ask", platformPermissionGateDomains["opengist_opengist-create_gist"],
		"G4: the opengist gist-creation MCP tool asks (exfil-of-content shape)")
	// Every gate value is "ask" — the gate is a floor, never a pin
	// (deny stays legal as stronger local policy, allow is never a
	// gate value).
	for domain, gate := range platformPermissionGateDomains {
		switch g := gate.(type) {
		case string:
			assert.Equal(t, "ask", g, "gate domain %q must floor at ask", domain)
		case map[string]string:
			for k, v := range g {
				assert.Equal(t, "ask", v, "gate rule %s/%s must floor at ask", domain, k)
			}
		default:
			t.Errorf("gate domain %q carries an unknown shape %T", domain, gate)
		}
	}
	// Deterministic iteration for the render.
	assert.Equal(t, []string{"bash", "opengist_opengist-create_gist", "webfetch"}, gateDomains())
}

// TestAllowWeakensGateRule pins the per-domain floor-dominance
// predicate (the allowReopensTierDeny analysis transposed to command
// gates).
func TestAllowWeakensGateRule(t *testing.T) {
	const gate = "gh gist create*"
	assert.True(t, allowWeakensGateRule("*", gate), "an allow-all reopens every gate rule")
	assert.True(t, allowWeakensGateRule("gh*", gate), "a prefix-reaching allow reopens the gate")
	assert.True(t, allowWeakensGateRule("gh gist create*", gate), "the gate key itself (seeded allow) reopens")
	assert.True(t, allowWeakensGateRule("gh gist create --public*", gate), "a deeper pattern under the gate prefix reopens")
	assert.True(t, allowWeakensGateRule("gh gist createx*", gate), "a longer literal prefix of the gate strings reopens (sorts after the gate key under findLast)")
	assert.False(t, allowWeakensGateRule("git push*", gate), "a disjoint command prefix keeps its allow")
	assert.False(t, allowWeakensGateRule("go test*", gate), "a disjoint command prefix keeps its allow")
	// Exact gate key (no wildcard) — the tierMatch branch.
	assert.True(t, allowWeakensGateRule("gh gist create", "gh gist create"), "an exact allow on an exact gate reopens")
	assert.False(t, allowWeakensGateRule("gh gist delete", "gh gist create"), "a different exact command does not reopen")
	// Backslash normalization (r6 discipline): the shared Glob helper
	// normalizes before compiling.
	assert.True(t, allowWeakensGateRule(`gh gist create\*`, gate), "a backslashed pattern normalizes to the gate root")
}

// TestRenderGateDomains pins the stamp semantics on the parsed
// permission map: re-stamp every call, allow-weakenings replaced,
// stronger local policy (deny) preserved, map entries merged with
// weakening allows dropped and non-weakening entries surviving.
func TestRenderGateDomains(t *testing.T) {
	// Fresh render: the gate renders into an empty permission object.
	perm := map[string]json.RawMessage{}
	require.NoError(t, renderGateDomains(perm))
	assert.Equal(t, `"ask"`, string(perm["webfetch"]))
	var bash map[string]string
	require.NoError(t, json.Unmarshal(perm["bash"], &bash))
	assert.Equal(t, "ask", bash["gh gist create*"])
	assert.Equal(t, "ask", bash["gh gist edit*"])
	assert.Equal(t, `"ask"`, string(perm["opengist_opengist-create_gist"]))

	// Seeded weakening (agent self-tamper): bare allow at webfetch is
	// replaced by the gate.
	perm = map[string]json.RawMessage{"webfetch": json.RawMessage(`"allow"`)}
	require.NoError(t, renderGateDomains(perm))
	assert.Equal(t, `"ask"`, string(perm["webfetch"]))

	// Seeded stronger policy: deny survives the stamp (the gate is a
	// floor, not a pin).
	perm = map[string]json.RawMessage{"webfetch": json.RawMessage(`"deny"`)}
	require.NoError(t, renderGateDomains(perm))
	assert.Equal(t, `"deny"`, string(perm["webfetch"]))

	// Seeded tampered shape (an object where the schema demands a bare
	// action): replaced by the gate.
	perm = map[string]json.RawMessage{"webfetch": json.RawMessage(`{"*":"allow"}`)}
	require.NoError(t, renderGateDomains(perm))
	assert.Equal(t, `"ask"`, string(perm["webfetch"]))

	// bash map merge: a weakening allow ("*") is dropped, the gate
	// keys stamp, a NON-weakening allow survives, a seeded deny at the
	// gate key survives.
	perm = map[string]json.RawMessage{"bash": json.RawMessage(`{"*":"allow","git push*":"allow","gh gist create*":"deny"}`)}
	require.NoError(t, renderGateDomains(perm))
	require.NoError(t, json.Unmarshal(perm["bash"], &bash))
	assert.NotContains(t, bash, "*", "the blanket bash allow-all is dropped — it reopens every gate rule")
	assert.Equal(t, "allow", bash["git push*"], "a non-weakening allow survives the merge")
	assert.Equal(t, "deny", bash["gh gist create*"], "a seeded DENY at the gate key survives (stronger local policy)")
	assert.Equal(t, "ask", bash["gh gist edit*"], "the unstamped gate key still floors")

	// bash bare-string seeds: allow-all replaced by the gate map;
	// ask/deny survive verbatim (they satisfy/exceed the floor).
	perm = map[string]json.RawMessage{"bash": json.RawMessage(`"allow"`)}
	require.NoError(t, renderGateDomains(perm))
	require.NoError(t, json.Unmarshal(perm["bash"], &bash))
	assert.Equal(t, "ask", bash["gh gist create*"], "a blanket bash allow-all is replaced by the gate map")
	perm = map[string]json.RawMessage{"bash": json.RawMessage(`"deny"`)}
	require.NoError(t, renderGateDomains(perm))
	assert.Equal(t, `"deny"`, string(perm["bash"]), "a blanket bash deny survives verbatim (exceeds the floor)")

	// Seeded tampered noise at a gate domain: replaced wholesale.
	perm = map[string]json.RawMessage{"bash": json.RawMessage(`[1,2,3]`)}
	require.NoError(t, renderGateDomains(perm))
	require.NoError(t, json.Unmarshal(perm["bash"], &bash))
	assert.Equal(t, "ask", bash["gh gist create*"])

	// Idempotency: rendering over the PRIOR render is a no-op.
	perm = map[string]json.RawMessage{}
	require.NoError(t, renderGateDomains(perm))
	first := map[string]string{}
	for k, v := range perm {
		first[k] = string(v)
	}
	require.NoError(t, renderGateDomains(perm))
	for k, v := range perm {
		assert.Equal(t, first[k], string(v), "gate render is idempotent at %q", k)
	}
}
