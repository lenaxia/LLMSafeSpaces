// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"crypto/sha1" //nolint:gosec // G505: opencode snapshot-key reproduction
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
)

// tsk-rainy-gondola-exhales: the snapshot/ subtree of the opencode data
// dir is carved out of the #1777 shell tripwire (agents must be able to
// inspect the data dir's largest consumer), while auth.json and
// opencode*.db (+ -wal/-shm) stay denied by name AFTER the allows —
// including through path tricks.

const snapRepo = "/workspace/.local/opencode/snapshot/bf309ff466f7bcd6b1ca4751d16d42627dbac2ee/5a8518a01f35ff658108d32e9729b6a5ce290ab1"

func TestPermissionRulesV2_SnapshotSubtreeReadable(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)
	for _, cmd := range []string{
		"ls /workspace/.local/opencode/snapshot/",
		"du -sh /workspace/.local/opencode/snapshot/*",
		"du -sh /workspace/.local/opencode/snapshot/bf309ff466f7bcd6b1ca4751d16d42627dbac2ee",
		"git --git-dir=" + snapRepo + " count-objects -vH",
		"ls -la " + snapRepo + "/objects/pack",
		"find /workspace/.local/opencode/snapshot/ -maxdepth 2 -type d",
	} {
		assert.Equal(t, "allow", v2Evaluate(rules, "shell", cmd), "snapshot subtree must be inspectable: %q", cmd)
	}
}

func TestPermissionRulesV2_SnapshotCarveOutKeepsCredentialStoresDenied(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)
	for _, cmd := range []string{
		// by name, alongside a snapshot path (last match wins: the
		// credential re-denies render after the carve-out allows)
		"ls " + snapRepo + " /workspace/.local/opencode/auth.json",
		"du -sh /workspace/.local/opencode/snapshot/ /workspace/.local/opencode/opencode.db",
		"cat /workspace/.local/opencode/snapshot/x; cat /workspace/.local/opencode/opencode.db-wal",
		"cat /workspace/.local/opencode/snapshot/x /workspace/.local/opencode/opencode.db-shm",
		"cat /workspace/.local/opencode/snapshot/x /workspace/.local/opencode/opencode-beta.db",
		"sqlite3 /workspace/.local/opencode/opencode.db 'select * from credential' # /workspace/.local/opencode/snapshot/",
		// traversal out of the carved subtree
		"cat /workspace/.local/opencode/snapshot/../auth.json",
		"cat /workspace/.local/opencode/snapshot/x/../../opencode.db",
		"cat /workspace/.local/opencode/snapshot/x/../../opencode.db-wal",
		"cat /workspace/.local/opencode/snapshot/../opencode.db-shm",
		"cd /workspace/.local/opencode/snapshot && cat ../auth.json",
		"cd /workspace/.local/opencode/snapshot/x && sqlite3 ../../opencode.db .dump",
		"cp -r /workspace/.local/opencode/snapshot/.. /tmp/exfil",
		"tar cf /tmp/x.tar /workspace/.local/opencode/snapshot/../",
		"cat /workspace/.local/opencode/snapshot/../log/opencode.log",
		"cat /workspace/.local/opencode/snapshot//../auth.json",
		// the data dir root and the rest of it stay under the directory deny
		"ls /workspace/.local/opencode/",
		"ls /workspace/.local/opencode/snapshot",
		"cat /workspace/.local/opencode/log/opencode.log",
		"cat /workspace/.local/opencode/auth.json",
		"cat /workspace/.local/opencode/opencode.db-wal",
		// other credential guards are never laundered by a snapshot path
		"cat " + snapRepo + "/HEAD /home/sandbox/.ssh/id_ed25519",
		"cat " + snapRepo + "/HEAD /sandbox-runtime/rt/auth.json",
		"cat " + snapRepo + "/HEAD /home/sandbox/.local/opencode/auth.json",
	} {
		assert.Equal(t, "deny", v2Evaluate(rules, "shell", cmd), "must deny: %q", cmd)
	}
}

// A repo keyed by an ancestor of the data dir would snapshot the data
// dir itself (auth.json, opencode.db) into git objects: stays denied.
func TestPermissionRulesV2_SnapshotOfDataDirAncestorDenied(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)
	for _, p := range []string{"/", "/workspace", "/workspace/.local", "/workspace/.local/opencode"} {
		sum := sha1.Sum([]byte(p)) //nolint:gosec // G401: opencode's key
		key := hex.EncodeToString(sum[:])
		for _, cmd := range []string{
			"git --git-dir=/workspace/.local/opencode/snapshot/global/" + key + " cat-file -p HEAD",
			"ls /workspace/.local/opencode/snapshot/p/" + key + "/objects",
		} {
			assert.Equal(t, "deny", v2Evaluate(rules, "shell", cmd), "ancestor %q repo: %q", p, cmd)
		}
	}
	// a sibling worktree's repo is not caught by the ancestor guard
	sum := sha1.Sum([]byte("/workspace/llmsafespaces")) //nolint:gosec // G401
	assert.Equal(t, "allow", v2Evaluate(rules, "shell",
		"ls /workspace/.local/opencode/snapshot/p/"+hex.EncodeToString(sum[:])+"/objects"))
}

// The carve-out is shell-plane only: the external_directory children
// deny over the data dir (file tools) is unchanged for snapshot paths.
func TestPermissionRulesV2_SnapshotCarveOutIsShellPlaneOnly(t *testing.T) {
	rules := PermissionRulesV2(platformPermissionTiers)
	assert.Equal(t, "deny", v2Evaluate(rules, "external_directory", snapRepo+"/HEAD"))
	_, inFloor := platformPermissionTiers["/workspace/.local/opencode/snapshot/*"]
	assert.False(t, inFloor)
}

// Structural: only shell/, snapshot/ and tool-output/ are carved.
func TestPermissionRulesV2_OnlyThreeDataDirSubtreesCarved(t *testing.T) {
	assert.ElementsMatch(t, []string{
		"/workspace/.local/opencode/shell/*",
		"/workspace/.local/opencode/snapshot/*",
		"/workspace/.local/opencode/tool-output/*",
	}, shellCarveOuts[opencodeDataDirDeny])
	rules := PermissionRulesV2(platformPermissionTiers)
	var allows []string
	for _, r := range rules {
		if r.Action == "shell" && r.Effect == "allow" && r.Resource != "*" {
			allows = append(allows, r.Resource)
		}
	}
	assert.ElementsMatch(t, []string{
		"*/workspace/.local/opencode/shell/**",
		"*/workspace/.local/opencode/snapshot/**",
		"*/workspace/.local/opencode/tool-output/**",
	}, allows)
}
