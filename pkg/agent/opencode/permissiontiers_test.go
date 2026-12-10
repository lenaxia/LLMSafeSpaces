// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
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
		{"/home/sandbox/.config/opencode/x", "allow", "#1759 root allow covers .config"},
		{"/workspace", "allow", "#1759: the workspace PVC mount root default-allow (bare key)"},
		{"/workspace/src/main.go", "allow", "#1759: the workspace PVC root read-write by default"},
		{"/sys/fs/cgroup/memory.current", "allow", "cgroup carve-out beats the /sys deny (alphabetical: '*' < 'f')"},
		{"/sys/fs/cgroup", "allow", "BARE cgroup dir: the wildcardless allow key (r4 finding 2 — without it the /sys deny matches the bare path)"},
		{"/sys", "ask", "BARE /sys matches no rule (^/sys/.*$ needs the slash) — ambient; children stay denied"},
		{"/sys/kernel/xxx", "deny", "rest of /sys stays denied"},
		{"/opencode/plugins/llmsafespaces-origin", "allow", "pre-allow the ro artifact mount (the plugin directory since the 2.4.5 pin)"},
		{"/home/sandbox/.ssh", "deny", "credential name — MODEL verdict; live, the bare key never fires a deny and the children glob is what bites (residual 3a)"},
		{"/home/sandbox/.ssh/id_ed25519", "deny", "child typed through the name"},
		{"/home/sandbox/.git-credentials", "deny", "credential name"},
		{"/home/sandbox/.secrets", "deny", "credential name"},
		{"/home/sandbox/.local/opencode/auth.json", "deny", "credential name — sorts after the /home/sandbox/* root allow (#1759; the pre-#1759 .local pre-allow was superseded and removed)"},
		{"/home/sandbox/projects/foo", "allow", "#1759: the home PVC root is default-allow — was the pre-#1759 ambient-ask carve"},
		{"/home/sandbox", "allow", "BARE home dir default-allow (#1759; the wildcardless key still shields the bare path from the /home/* deny — pinned r0)"},
		{"/home", "ask", "BARE /home parent matches NO rule (^/home/.*$ needs the slash) — ambient; children under other users still deny"},
		{"/home/otheruser/x", "deny", "/home parent deny"},
		{"/etc/passwd", "deny", "deny /etc"},
		{"/proc/self/status", "deny", "deny /proc"},
		{"/dev/shm/x", "deny", "deny /dev"},
		{"/sandbox-runtime/rt/secrets", "deny", "resolved target (canonical read-tool matching)"},
		{"/sandbox-runtime/rt/secrets/github", "deny", "resolved target children"},
		{"/sandbox-runtime/rt/auth.json", "deny", "resolved auth store"},
		{"/sandbox-runtime/rt/ssh/id_ed25519", "ask", "DELIBERATE: name-ask only — git/ssh tooling reads out-of-band, ungated"},
		{"/sandbox-runtime/rt/git-credentials", "ask", "DELIBERATE: same class as rt/ssh"},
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
	} {
		v, ok := platformPermissionTiers[key]
		assert.True(t, ok, "#1759: tier key %q must exist (PVC mount point default-allow)", key)
		assert.Equal(t, "allow", v, "%q must be allow, got %q", key, v)
	}
	// The deny set under the roots — every one must survive #1759.
	for _, key := range []string{
		"/home/sandbox/.ssh", "/home/sandbox/.ssh/*",
		"/home/sandbox/.secrets", "/home/sandbox/.secrets/*",
		"/home/sandbox/.git-credentials", "/home/sandbox/.git-credentials/*",
		"/home/sandbox/.local/opencode/auth.json",
		"/sandbox-runtime/rt/auth.json",
		"/sandbox-runtime/rt/secrets", "/sandbox-runtime/rt/secrets/*",
		"/proc/*", "/sys/*", "/run/*", "/etc/*", "/dev/*", "/root/*", "/var/*",
		"/home/*",
	} {
		assert.Equal(t, "deny", platformPermissionTiers[key], "#1759 must not weaken the deny for %q", key)
	}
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
		{"/home/sandbox/.ssh", "/home/sandbox/*"},
		{"/home/sandbox/.local/opencode/auth.json", "/home/sandbox/*"},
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
