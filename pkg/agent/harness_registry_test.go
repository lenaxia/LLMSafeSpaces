// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// harness_registry_test.go — the production registry pins: the
// vocabulary the platform ships today, its canonical order
// (opencode first — the default harness), and the mixed-fleet ""
// encoding's non-membership.
func TestHarnessRegistry_ProductionVocabulary(t *testing.T) {
	assert.Equal(t, []string{"opencode", "pi"}, HarnessTypeNames(),
		"the shipped vocabulary, canonical order (the default leads)")
	assert.True(t, IsKnownHarness(AgentTypeOpenCode))
	assert.True(t, IsKnownHarness(AgentTypePi))
	assert.False(t, IsKnownHarness(AgentType("claude-code")),
		"a value outside the registry is unknown — every dispatch site fails closed on it")
	assert.False(t, IsKnownHarness(""),
		"the mixed-fleet '' encoding is the ABSENT value, not a harness")

	specs := KnownHarnesses()
	require.Len(t, specs, 2)
	for _, s := range specs {
		assert.NotEmpty(t, s.Description, "every registry entry carries its one-line summary")
	}
}
