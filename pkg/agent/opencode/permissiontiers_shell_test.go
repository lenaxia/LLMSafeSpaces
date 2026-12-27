// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	agentapi "github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Shell is allowed by default on the 2.x render. The pre-fix render
// turned every external_directory key into a substring shell rule
// ("*<path>*"), so the system-directory denies matched any command that
// merely MENTIONED the path: `2>/dev/null` and `curl -o /dev/null` hit
// "*/dev/**", `/usr/local/etc/...` hit "*/etc/**", and every command was
// denied outright. The shell plane now opens with a catch-all allow and
// keeps only the credential-path tripwires.

func TestPermissionRulesV2_ShellAllowedByDefault(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	for _, cmd := range []string{
		"echo hello",
		"go test -timeout 120s ./pkg/agent/opencode/",
		"ls missing 2>/dev/null",
		"curl -s -o /dev/null -w '%{http_code}' https://example.com",
		"git log -1 --format=%s 2>/dev/null",
		"cat /etc/os-release",
		"ls /usr/local/etc/mise",
		"ls /var/log",
		"cat /sys/fs/cgroup/memory.current",
		"gh run view https://github.com/o/r/actions/run/1",
		"cat /home/sandbox/.config/gh/hosts.yml",
		"ls /workspace/.local/share/mise/shims",
		"ls /opt/tools",
	} {
		assert.Equal(t, "allow", v2Evaluate(rules, "shell", cmd),
			"shell must be allowed by default: %q", cmd)
	}
}

func TestPermissionRulesV2_ShellCatchAllRendersFirst(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	first := -1
	for i, r := range rules {
		if r.Action == "shell" {
			first = i
			break
		}
	}
	require.GreaterOrEqual(t, first, 0, "the shell rules must render")
	assert.Equal(t, PermissionRuleV2{Action: "shell", Resource: "*", Effect: "allow"}, rules[first],
		"the first shell rule is the catch-all allow; later credential denies override it (last match wins)")
}

func TestPermissionRulesV2_ShellCredentialTripwiresHold(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	for _, cmd := range []string{
		"cat /home/sandbox/.ssh/id_ed25519",
		"ls /home/sandbox/.ssh",
		"cat /home/sandbox/.secrets/agentic-actor-coder.pem",
		"cat /home/sandbox/.git-credentials",
		"cat /home/sandbox/.local/opencode/auth.json",
		"cat /sandbox-runtime/rt/secrets/github",
		"cat /sandbox-runtime/rt/auth.json",
		"cat /workspace/.local/opencode/auth.json",
		"sqlite3 /workspace/.local/opencode/opencode.db .tables",
		"ls /tmp 2>/dev/null; cat /home/sandbox/.ssh/id_rsa",
	} {
		assert.Equal(t, "deny", v2Evaluate(rules, "shell", cmd),
			"the credential tripwire must still deny: %q", cmd)
	}
}

func TestShellExemptTierDenies_AreFloorSystemRootDenies(t *testing.T) {
	for k := range shellExemptTierDenies {
		assert.Equal(t, "deny", platformPermissionTiers[k],
			"every shell-exempt entry must be a floor deny (%q)", k)
	}
	for _, cred := range []string{
		"/home/sandbox/.ssh/*", "/home/sandbox/.secrets/*", "/home/sandbox/.git-credentials/*",
		"/home/sandbox/.local/opencode/auth.json", "/sandbox-runtime/rt/secrets/*",
		"/sandbox-runtime/rt/auth.json", "/workspace/.local/opencode/*",
	} {
		assert.False(t, shellExemptTierDenies[cred], "credential deny %q must stay on the shell plane", cred)
	}
}

func TestPermissionRulesV2_ShellRendersNoSystemDirDenies(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	for _, r := range rules {
		if r.Action != "shell" {
			continue
		}
		for _, sys := range []string{"/dev/", "/etc/", "/home/", "/proc/", "/root/", "/run/", "/sys/", "/var/"} {
			assert.NotEqual(t, "*"+sys+"**", r.Resource,
				"the system-directory deny %q must not render as a substring shell rule", sys)
		}
		if r.Resource != "*" && r.Effect != "deny" {
			assert.Contains(t, shellCarveOutResources(), r.Resource,
				"beyond the catch-all, shell allows are the harness-output carve-outs only (got %v)", r)
		}
	}
}

func TestPermissionRulesV2_ShellIgnoresOperatorAllows(t *testing.T) {
	extDir := map[string]string{"/data/*": "allow", "/opt/cache/*": "allow"}
	for k, v := range platformPermissionTiers {
		extDir[k] = v
	}
	rules := PermissionRulesV2(extDir)

	assert.Equal(t, "allow", v2Evaluate(rules, "shell", "ls /data/x 2>/dev/null"))
	assert.Equal(t, "allow", v2Evaluate(rules, "shell", "du -sh /opt/cache"))
	for _, r := range rules {
		if r.Action == "shell" {
			assert.NotContains(t, []string{"*/data/**", "*/opt/cache/**"}, r.Resource,
				"operator allows are redundant on the shell plane under the catch-all")
		}
	}
	assert.Equal(t, "allow", v2Evaluate(rules, "external_directory", "/data/x"),
		"operator allows still govern the external_directory plane")
}

func TestPermissionRulesV2_ExternalDirectoryPlaneUnchanged(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	var got []PermissionRuleV2
	for _, r := range rules {
		if r.Action == "external_directory" {
			got = append(got, r)
		}
	}
	require.Len(t, got, len(platformPermissionTiers),
		"every floor entry still renders exactly once on the external_directory plane")
	for _, r := range got {
		assert.Equal(t, platformPermissionTiers[r.Resource], r.Effect, "floor entry %q", r.Resource)
	}
	for _, tc := range []struct{ path, want string }{
		{"/etc/passwd", "deny"},
		{"/proc/self/environ", "deny"},
		{"/home/other/x", "deny"},
		{"/home/sandbox/.ssh/id_ed25519", "deny"},
		{"/workspace/src/main.go", "allow"},
	} {
		assert.Equal(t, tc.want, v2Evaluate(rules, "external_directory", tc.path), tc.path)
	}
}

func TestConfigWriter_RendersShellAllowedByDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-config.json")
	_, err := NewConfigWriter(path).Apply(agentapi.AgentConfigInput{})
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Permissions []PermissionRuleV2 `json:"permissions"`
	}
	require.NoError(t, json.Unmarshal(data, &cfg))

	assert.Equal(t, "allow", v2Evaluate(cfg.Permissions, "shell", "ls 2>/dev/null"),
		"the delivered agent-config allows ordinary shell commands")
	assert.Equal(t, "allow", v2Evaluate(cfg.Permissions, "shell", "cat /etc/os-release"))
	assert.Equal(t, "deny", v2Evaluate(cfg.Permissions, "shell", "cat /home/sandbox/.secrets/key.pem"),
		"the delivered agent-config keeps the credential tripwires")
}
