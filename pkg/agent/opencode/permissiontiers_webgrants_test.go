// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	agentapi "github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The #2464 web-access grants in the 2.x permission render — the
// owner-reported "web search and web fetch seem to be DISABLED by
// default" on opencode 2.4.5+. The mechanism, verified first-hand on
// the pinned binary (v2.5.1, the 2.4.5 line's successor; the shapes are
// the 2.x permission engine's, unchanged across the line):
//
//   - the websearch tool's execute OPENS with a permission assert
//     carrying the tool name as the action — {action:"websearch",
//     resources:[query],save:["*"]} (binary strings: the
//     opencode.tool.websearch plugin's `s.assert({action:q0,...})`
//     with `var q0="websearch"`); the webfetch tool likewise asserts
//     {action:"webfetch",resources:[url]}.
//   - the 2.x matcher resolves every assert with findLast over the
//     rules whose action pattern matches the asserted action AND whose
//     resource pattern matches the resource; NO match falls back to
//     {effect:"ask"} — the default ask is IN the binary's resolver
//     (`...??{action:n,resource:"*",effect:"ask"}`), not a config
//     default the render could lean on.
//   - the platform render (PermissionRulesV2) covered only
//     external_directory + shell actions, so every websearch/webfetch
//     assert fell to the default ask — a headless pod has no one to
//     answer, the call stalls forever, and the tools APPEAR disabled.
//
// The fix: two allow rules appended after the shell rules, the exact
// shapes upstream itself uses for web access (the binary's built-in
// subagent ruleset carries {action:"webfetch",resource:"*",effect:
// "allow"} and {action:"websearch",resource:"*",effect:"allow"}
// verbatim; the legacy permission map's schema enumerates websearch/
// webfetch as plain ask/allow/deny keys — the in-tree capture
// testdata/opencode-config.schema.json PermissionConfig). BORN-RED per
// #2416: every pin below reddened against the pre-grant render.
//
// The matcher model below is ported VERBATIM from the pinned binary's
// bundled resolver (the same discipline as tierEvaluate's 1.18.15
// port): rule action + resource are both glob patterns (* → .*, ?
// → ., metachars escaped, anchored), the verdict is findLast in
// rule-list order, no match → ask. It is the load-bearing pin: if a
// harness bump changes any leg, these tests fail before production
// drifts.

// v2ActionMatches reports whether a rule's ACTION pattern matches an
// asserted action name (the binary's Rt: GS(action, rule.action) —
// the action field is itself a pattern; a grant with a concrete action
// name matches only that action).
func v2ActionMatches(action, pattern string) bool {
	return v2Glob(action, pattern)
}

// v2Glob is the binary's GS: backslashes normalize, metachars escape,
// '*' → '.*', '?' → '.', anchored both ends.
func v2Glob(resource, pattern string) bool {
	p := strings.ReplaceAll(pattern, "\\", "/")
	p = regexp.QuoteMeta(p)
	p = strings.ReplaceAll(p, `\*`, `.*`)
	p = strings.ReplaceAll(p, `\?`, `.`)
	return regexp.MustCompile(`^` + p + `$`).MatchString(strings.ReplaceAll(resource, "\\", "/"))
}

// v2RuleMatches is the binary's Rt: the rule fires when its action
// pattern matches the asserted action and its resource pattern
// matches the resource.
func v2RuleMatches(rule PermissionRuleV2, action, resource string) bool {
	return v2ActionMatches(action, rule.Action) && v2Glob(resource, rule.Resource)
}

// v2Evaluate is the binary's Qq/Sn rules resolver: findLast over the
// matching rules in list order; NO match → {effect:"ask"} — the
// default ask the render cannot lean on.
func v2Evaluate(rules []PermissionRuleV2, action, resource string) string {
	var last *PermissionRuleV2
	for i := range rules {
		if v2RuleMatches(rules[i], action, resource) {
			last = &rules[i]
		}
	}
	if last == nil {
		return "ask"
	}
	return last.Effect
}

// preGrantRender is the PRE-#2464 render shape (external_directory +
// shell rules only) — the exact bytes the writer shipped before the
// grants, used to pin (a) the defect mechanism (the grantless shape
// asks) and (b) the floor parity (the grants changed nothing else).
func preGrantRender(extDir map[string]string) []PermissionRuleV2 {
	keys := make([]string, 0, len(extDir))
	for k := range extDir {
		keys = append(keys, k)
	}
	sortStrings(keys)
	rules := make([]PermissionRuleV2, 0, 2*len(keys))
	for _, k := range keys {
		rules = append(rules, PermissionRuleV2{Action: "external_directory", Resource: k, Effect: extDir[k]})
	}
	for _, k := range keys {
		rules = append(rules, PermissionRuleV2{Action: "shell", Resource: "*" + k + "*", Effect: extDir[k]})
	}
	return rules
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// TestPermissionRulesV2_WebGrantsRender is the born-red pin: the 2.x
// render carries BOTH web-access grants ({action:"websearch",resource:
// "*"} + {action:"webfetch",resource:"*"}, effect allow) — without them
// 2.x's default ask gates every call and the tools appear disabled on
// a headless pod (#2464, the owner report). The grants must land AFTER
// the shell rules: appended last, they are the findLast winner for
// their actions — and their action patterns match nothing else, so
// append order cannot disturb the floor's precedence.
func TestPermissionRulesV2_WebGrantsRender(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	idx := map[string]int{} // action → index of its grant rule
	for i, r := range rules {
		if r.Resource == "*" && r.Effect == "allow" {
			idx[r.Action] = i
		}
	}
	require.Contains(t, idx, "websearch", "the websearch grant must render — without it 2.x's default ask gates every search call (#2464)")
	require.Contains(t, idx, "webfetch", "the webfetch grant must render — without it 2.x's default ask gates every fetch call (#2464)")

	lastShell := -1
	for i, r := range rules {
		if r.Action == "shell" {
			lastShell = i
		}
	}
	require.GreaterOrEqual(t, lastShell, 0, "the shell rules must still render")
	assert.Greater(t, idx["websearch"], lastShell,
		"the websearch grant must land after the shell rules (append order = precedence order)")
	assert.Greater(t, idx["webfetch"], lastShell,
		"the webfetch grant must land after the shell rules (append order = precedence order)")
	assert.Equal(t, idx["websearch"], len(rules)-2,
		"the grants render as the final two rules (the documented append-last contract)")
	assert.Equal(t, idx["webfetch"], len(rules)-1,
		"webfetch is the last grant (render order: websearch, then webfetch)")
}

// TestPermissionRulesV2_WebGrantsUnblockWebActions ports the binary's
// resolver over the render: the grantless shape asks for every
// websearch/webfetch assert (the defect — the stall that reads as
// "disabled"); the granted shape allows. The floor's own verdicts are
// unchanged — same map, same order, same effects.
func TestPermissionRulesV2_WebGrantsUnblockWebActions(t *testing.T) {
	render := PermissionRulesV2(platformPermissionTiers)
	pre := preGrantRender(platformPermissionTiers)

	// The defect (the grantless shape — the pre-fix render): ask, the
	// headless stall (#2464's "disabled"). Pinned so the mechanism
	// cannot silently return if the grants are ever dropped.
	assert.Equal(t, "ask", v2Evaluate(pre, "websearch", "opencode permission model"),
		"the PRE-grant render asks for a websearch assert — 2.x's default ask, the #2464 defect mechanism")
	assert.Equal(t, "ask", v2Evaluate(pre, "webfetch", "https://example.com/doc"),
		"the PRE-grant render asks for a webfetch assert — same defect")

	// The fix: the granted render allows both tools, for any resource.
	assert.Equal(t, "allow", v2Evaluate(render, "websearch", "opencode permission model"),
		"the granted render ALLOWS a websearch assert (the binary's own grant shape)")
	assert.Equal(t, "allow", v2Evaluate(render, "webfetch", "https://example.com/doc"),
		"the granted render ALLOWS a webfetch assert (the binary's own grant shape)")

	// The floor is untouched: every external_directory and shell
	// verdict is byte-identical between the pre-grant and granted
	// renders — the grants added rules, changed nothing.
	for _, r := range pre {
		assert.Contains(t, render, r, "pre-existing rule %v must survive the grants verbatim", r)
	}
}

// TestPermissionRulesV2_WebGrantsDoNotWeakenTheFloor is the
// credential-plane parity pin: the grants' action patterns match ONLY
// websearch/webfetch asserts (the matcher pattern-matches the rule's
// action against the asserted action), so no grant can re-open the
// external_directory deny tier or flip a shell verdict — every floor
// verdict under the ported 2.x resolver is identical with and without
// the grants.
func TestPermissionRulesV2_WebGrantsDoNotWeakenTheFloor(t *testing.T) {
	render := PermissionRulesV2(platformPermissionTiers)
	pre := preGrantRender(platformPermissionTiers)

	// The deny tier's verdicts hold through the granted render — every
	// credential-plane probe from the precedence matrix (the 2.x
	// action/resource shape: external_directory asserts carry the path
	// as the resource).
	for _, tc := range []struct{ path, want string }{
		{"/etc/passwd", "deny"},
		{"/proc/self/status", "deny"},
		{"/home/sandbox/.ssh/id_ed25519", "deny"},
		{"/home/sandbox/.secrets/github", "deny"},
		{"/home/sandbox/.git-credentials/store", "deny"},
		{"/sandbox-runtime/rt/secrets/github", "deny"},
		{"/sandbox-runtime/rt/auth.json", "deny"},
		{"/workspace/.local/opencode/auth.json", "deny"},
		{"/workspace/.local/opencode/opencode.db", "deny"},
		{"/tmp/build-dir/x", "allow"},
		{"/workspace/src/main.go", "allow"},
		{"/home/sandbox/projects/foo", "allow"},
	} {
		got := v2Evaluate(render, "external_directory", tc.path)
		assert.Equal(t, tc.want, got, "external_directory verdict for %s must be unchanged by the grants", tc.path)
		assert.Equal(t, v2Evaluate(pre, "external_directory", tc.path), got,
			"granted vs pre-grant verdict parity for %s", tc.path)
	}

	// The grants cannot leak across the action namespace: a grant rule
	// never matches an external_directory, shell, or read assert.
	for _, grant := range webAccessGrantActionsV2 {
		rule := PermissionRuleV2{Action: grant, Resource: "*", Effect: "allow"}
		assert.False(t, v2RuleMatches(rule, "external_directory", "/etc/passwd"),
			"the %s grant must never match an external_directory assert", grant)
		assert.False(t, v2RuleMatches(rule, "shell", "cat /etc/passwd"),
			"the %s grant must never match a shell assert", grant)
		assert.False(t, v2RuleMatches(rule, "read", "/etc/passwd"),
			"the %s grant must never match a read assert", grant)
	}
}

// TestConfigWriter_RendersWebAccessGrants walks the full writer path:
// the rendered agent-config's `permissions` array carries the grants
// AND the credential-plane deny tier — the two planes ship in the one
// artifact, neither weakening the other.
func TestConfigWriter_RendersWebAccessGrants(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-config.json")
	w := NewConfigWriter(path)

	_, err := w.Apply(agentapi.AgentConfigInput{})
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Permissions []PermissionRuleV2 `json:"permissions"`
	}
	require.NoError(t, json.Unmarshal(data, &cfg))
	require.NotEmpty(t, cfg.Permissions, "the 2.x permissions array must render")

	has := func(action, resource, effect string) bool {
		for _, r := range cfg.Permissions {
			if r.Action == action && r.Resource == resource && r.Effect == effect {
				return true
			}
		}
		return false
	}
	assert.True(t, has("websearch", "*", "allow"),
		"#2464: the rendered config's rules carry the websearch grant — born-red absent pre-fix")
	assert.True(t, has("webfetch", "*", "allow"),
		"#2464: the rendered config's rules carry the webfetch grant — born-red absent pre-fix")

	// The credential-plane floor renders alongside, unchanged.
	assert.True(t, has("external_directory", "/etc/*", "deny"), "the /etc deny rides the same array")
	assert.True(t, has("external_directory", "/workspace/.local/opencode/*", "deny"),
		"#1777: the auth-store children deny rides the same array")
	assert.True(t, has("shell", "*/home/sandbox/.ssh*", "deny"),
		"the bash-typed credential tripwire rides the same array")

	// Grants last: after every shell rule (the documented append order).
	lastShell := -1
	webIdx := map[string]int{}
	for i, r := range cfg.Permissions {
		if r.Action == "shell" {
			lastShell = i
		}
		if r.Resource == "*" && r.Effect == "allow" {
			webIdx[r.Action] = i
		}
	}
	assert.Greater(t, webIdx["websearch"], lastShell)
	assert.Greater(t, webIdx["webfetch"], lastShell)
}
