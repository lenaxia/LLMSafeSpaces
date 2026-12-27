// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The opencode 2.x shell tool writes command output to
// /workspace/.local/opencode/shell/<project>/sh_<id>.out and tells the
// agent to read that file; truncated tool output lands in
// /workspace/.local/opencode/tool-output/tool_<id>. The #1777 data-dir
// tripwire "*/workspace/.local/opencode/**" denied every such read, so
// agents following the tool's own instructions got permission.rejected
// and concluded their shell was revoked. These pins prove the carve-out
// reopens ONLY the harness-output subtrees and leaves every credential
// guard denying.

func shellCarveOutResources() []string {
	var out []string
	for _, cs := range shellCarveOuts {
		for _, c := range cs {
			out = append(out, "*"+c+"*")
		}
	}
	return out
}

func TestPermissionRulesV2_ShellBackgroundOutputReadable(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	for _, cmd := range []string{
		"cat /workspace/.local/opencode/shell/x/sh_1.out",
		"tail -n 50 /workspace/.local/opencode/shell/bf309ff466f7bcd6b1ca4751d16d42627dbac2ee/sh_2b748e133001DP42KTxK97lYyz.out",
		"grep -n error /workspace/.local/opencode/shell/x/sh_1.out | head",
		"cat /workspace/.local/opencode/tool-output/tool_2b4b0600900153hsAzIwaeqYVA",
		"ls /workspace/.local/opencode/shell/",
	} {
		assert.Equal(t, "allow", v2Evaluate(rules, "shell", cmd),
			"the harness's own output files must be readable via shell: %q", cmd)
	}
}

func TestPermissionRulesV2_ShellCarveOutKeepsEveryCredentialDenied(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	credentialCmds := []string{
		// the opencode data dir's credential stores
		"cat /workspace/.local/opencode/auth.json",
		"cp /workspace/.local/opencode/auth.json /tmp/x",
		"sqlite3 /workspace/.local/opencode/opencode.db 'select * from credential'",
		"cat /workspace/.local/opencode/opencode.db-wal",
		"cat /workspace/.local/opencode/opencode.db-shm",
		"cat /workspace/.local/opencode/opencode-beta.db",
		// the rest of the data dir stays under the directory deny
		"cat /workspace/.local/opencode/log/opencode.log",
		"ls /workspace/.local/opencode/",
		"ls /workspace/.local/opencode/snapshot",
		// every other credential tripwire
		"cat /home/sandbox/.ssh/id_ed25519",
		"cat /home/sandbox/.secrets/agentic-actor-coder.pem",
		"cat /home/sandbox/.git-credentials",
		"cat /home/sandbox/.local/opencode/auth.json",
		"cat /sandbox-runtime/rt/secrets/github",
		"cat /sandbox-runtime/rt/auth.json",
	}
	for _, cmd := range credentialCmds {
		assert.Equal(t, "deny", v2Evaluate(rules, "shell", cmd), "credential guard must deny: %q", cmd)
	}

	// A carve-out path in the same command must not reopen ANY credential
	// guard other than the bare directory deny it carves.
	const out = "/workspace/.local/opencode/shell/x/sh_1.out"
	for _, cmd := range []string{
		"cat " + out + " /workspace/.local/opencode/auth.json",
		"cat /workspace/.local/opencode/shell/../auth.json",
		"cat /workspace/.local/opencode/tool-output/../opencode.db",
		"cd /workspace/.local/opencode/shell && cat ../auth.json",
		"cat " + out + "; sqlite3 /workspace/.local/opencode/opencode.db .dump",
		"cat " + out + " /home/sandbox/.ssh/id_rsa",
		"cat " + out + " /home/sandbox/.secrets/k.pem",
		"cat " + out + " /home/sandbox/.git-credentials",
		"cat " + out + " /home/sandbox/.local/opencode/auth.json",
		"cat " + out + " /sandbox-runtime/rt/secrets/github",
		"cat " + out + " /sandbox-runtime/rt/auth.json",
	} {
		assert.Equal(t, "deny", v2Evaluate(rules, "shell", cmd),
			"a carve-out path must not launder a credential read: %q", cmd)
	}
}

// Every credential deny other than the carved directory deny must render
// AFTER the carve-out allows (structural pin behind the behavioral one).
func TestPermissionRulesV2_ShellCarveOutsPrecedeOtherCredentialDenies(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)

	lastAllow := -1
	carves := map[string]bool{}
	for _, r := range shellCarveOutResources() {
		carves[r] = true
	}
	for i, r := range rules {
		if r.Action == "shell" && carves[r.Resource] {
			require.Equal(t, "allow", r.Effect)
			lastAllow = i
		}
	}
	require.GreaterOrEqual(t, lastAllow, 0, "the carve-outs must render")

	seen := 0
	for i, r := range rules {
		if r.Action != "shell" || r.Effect != "deny" || r.Resource == "*"+opencodeDataDirDeny+"*" {
			continue
		}
		seen++
		assert.Greater(t, i, lastAllow, "credential deny %q must render after the carve-out allows", r.Resource)
	}
	assert.GreaterOrEqual(t, seen, 8, "the other credential denies and the data-dir file denies all render")
}

// The carve-outs live on the shell plane only; the external_directory
// plane (and the floor map) is untouched.
func TestPermissionRulesV2_ShellCarveOutsAreShellPlaneOnly(t *testing.T) {
	for _, cs := range shellCarveOuts {
		for _, c := range cs {
			_, inFloor := platformPermissionTiers[c]
			assert.False(t, inFloor, "carve-out %q must not enter the external_directory floor", c)
		}
	}
	rules := PermissionRulesV2(platformPermissionTiers)
	assert.Equal(t, "deny", v2Evaluate(rules, "external_directory", "/workspace/.local/opencode/shell/x/sh_1.out"),
		"the #1777 external_directory children deny is unchanged")
	assert.Equal(t, "deny", v2Evaluate(rules, "external_directory", "/workspace/.local/opencode/auth.json"))
}

// The carve-out renders only when its deny does: a map without the data
// dir deny gets no carve-out allows and no data-dir file denies.
func TestPermissionRulesV2_ShellCarveOutRequiresItsDeny(t *testing.T) {
	extDir := map[string]string{}
	for k, v := range platformPermissionTiers {
		if k != opencodeDataDirDeny {
			extDir[k] = v
		}
	}
	for _, r := range PermissionRulesV2(extDir) {
		if r.Action != "shell" {
			continue
		}
		assert.NotContains(t, shellCarveOutResources(), r.Resource)
		assert.NotContains(t, r.Resource, "/workspace/.local/opencode/", "no data-dir rule without its deny: %v", r)
	}
}

// Shell-exempt tier behavior is unchanged by the carve-out: system roots
// render no shell rule and ordinary commands mentioning them still run.
func TestPermissionRulesV2_ShellExemptTierUnchangedByCarveOut(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)
	for k := range shellExemptTierDenies {
		for _, r := range rules {
			if r.Action == "shell" {
				assert.NotEqual(t, "*"+k+"*", r.Resource, "shell-exempt deny %q must not render on the shell plane", k)
			}
		}
	}
	for _, cmd := range []string{"ls 2>/dev/null", "cat /etc/os-release", "cat /proc/meminfo", "ls /var/log"} {
		assert.Equal(t, "allow", v2Evaluate(rules, "shell", cmd), cmd)
	}
	for k := range shellCarveOuts {
		assert.False(t, shellExemptTierDenies[k], "a carved deny %q must be a credential (shell-plane) deny", k)
		assert.Equal(t, "deny", platformPermissionTiers[k], "a carved key %q must be a floor deny", k)
	}
}
