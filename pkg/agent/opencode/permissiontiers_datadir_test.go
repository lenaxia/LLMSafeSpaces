// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPermissionRulesV2ForDataDir_IdentityAtThePodDir: at the pod's data
// dir the rebase is the production render itself (byte-for-byte), with or
// without a trailing slash.
func TestPermissionRulesV2ForDataDir_IdentityAtThePodDir(t *testing.T) {
	want := PermissionRulesV2(platformPermissionTiers)
	assert.Equal(t, want, permissionRulesV2ForDataDir(platformPermissionTiers, opencodeDataDir))
	assert.Equal(t, want, permissionRulesV2ForDataDir(platformPermissionTiers, opencodeDataDir+"/"))
}

// TestPermissionRulesV2ForDataDir_RebasesOnlyDataDirRules: off-pod, every
// rule naming a path under the pod data dir is rebased, every other rule
// is untouched, and the order is preserved — the live legs run the
// production rule set, moved, never a different one.
func TestPermissionRulesV2ForDataDir_RebasesOnlyDataDirRules(t *testing.T) {
	const alt = "/tmp/runner-root/.local/opencode"
	prod := PermissionRulesV2(platformPermissionTiers)
	got := permissionRulesV2ForDataDir(platformPermissionTiers, alt)
	require.Len(t, got, len(prod))
	rebased := 0
	for i := range prod {
		assert.Equal(t, prod[i].Action, got[i].Action, "rule %d action", i)
		assert.Equal(t, prod[i].Effect, got[i].Effect, "rule %d effect", i)
		if strings.Contains(prod[i].Resource, opencodeDataDir+"/") {
			rebased++
			assert.Equal(t, strings.ReplaceAll(prod[i].Resource, opencodeDataDir+"/", alt+"/"), got[i].Resource, "rule %d", i)
			assert.NotContains(t, got[i].Resource, opencodeDataDir+"/", "rule %d still names the pod dir", i)
		} else {
			assert.Equal(t, prod[i].Resource, got[i].Resource, "rule %d must be untouched", i)
		}
	}
	// The #1777 external_directory deny, the shell deny, the two
	// carve-outs and the two credential re-denies.
	assert.GreaterOrEqual(t, rebased, 6, "the data-dir rule family shrank — the live legs would exercise less than the floor")
	// The prod render is not mutated by a rebase.
	assert.Equal(t, PermissionRulesV2(platformPermissionTiers), prod)
}
