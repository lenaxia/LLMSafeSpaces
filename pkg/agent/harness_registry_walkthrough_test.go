// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// harness_registry_walkthrough_test.go — the #2222 acceptance
// walkthrough, at the registry layer: the third harness lands as ONE
// entry in pkg/agent's registry and the vocabulary functions serve it
// — no other file's harness spelling is consulted, because no other
// file spells one (the CRD yaml enum, the kubebuilder marker, the
// presence vocabulary, and the enabled-set all DERIVE from this
// registry; repolint's harness-enum guard fails the PR that forgets
// `make sync-harness-enum`).
//
// The sibling suites bracket the rest of the walkthrough:
//   - cmd/workspace-agentd/harness_failclosed_test.go pins the
//     BEFORE state (a value outside this registry gets the typed
//     fail-closed refusal everywhere — never an opencode-shaped
//     probe);
//   - api/internal/services/workspace/harness_registry_walkthrough_test.go
//     pins the enabled-set half (the offer list is registry-driven —
//     the pi hardcode is gone);
//   - the config-writer half is thirdharness_test.go (#2193).
//
// The registry is mutated in-package (append + deferred restore) —
// production never mutates it (the file's immutability contract);
// no test in this package runs parallel.

func TestThirdHarnessWalkthrough_RegistryEntryServesTheVocabulary(t *testing.T) {
	// THE walkthrough step: the third harness's package exists, and
	// its ONE registry entry is added (gustav stands in for it).
	harnessRegistry = append(harnessRegistry, HarnessSpec{
		Type:        AgentType("gustav"),
		Description: "the walkthrough's third harness",
	})
	defer func() {
		harnessRegistry = harnessRegistry[:len(harnessRegistry)-1]
	}()

	// The vocabulary functions serve it — no second spelling anywhere.
	assert.True(t, IsKnownHarness(AgentType("gustav")))
	assert.Equal(t, []string{"opencode", "pi", "gustav"}, HarnessTypeNames(),
		"the names render in registry order — the error-message and schema source")
	specs := KnownHarnesses()
	require.Len(t, specs, 3)
	assert.Equal(t, AgentType("gustav"), specs[2].Type)
	assert.Equal(t, "the walkthrough's third harness", specs[2].Description)

	// The mixed-fleet "" encoding stays outside the vocabulary: "" is
	// the ABSENT value (dispatch maps it to the default before any
	// vocabulary question), never a harness.
	assert.False(t, IsKnownHarness(""))
}

func TestThirdHarnessWalkthrough_UnregisteredValueIsFailClosed(t *testing.T) {
	// The BEFORE state — a harness value whose package and registry
	// entry do not exist yet: the vocabulary refuses it (and every
	// dispatch site turns that refusal into the typed
	// UnknownHarnessError, pinned in the agentd fail-closed suite).
	assert.False(t, IsKnownHarness(AgentType("gustav")))
	assert.NotContains(t, HarnessTypeNames(), "gustav")
}
