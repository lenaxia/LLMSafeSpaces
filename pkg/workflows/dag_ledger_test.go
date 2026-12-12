// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// Ledger item 7a regression: the unreachable_node validation code could
// never fire — after the cycle gate (step 4, early return) and the
// dangling-edge gate (step 3, early return), every node's backward chain
// of incoming edges must terminate at an in-degree-0 node, i.e. a start;
// bfsReachable seeds from ALL starts, so every node is reachable. A node
// with no incoming edge is a start and trips multiple_starts first.
// The dead check was REMOVED (see the PR); these pins keep the proof
// honest so nobody re-adds it without re-proving reachability:
//
//   - the historical "orphan" shape answers exactly multiple_starts
//     (naming both starts — the orphan IS one), never an unreachable code;
//   - the removed code is gone from the emitted vocabulary;
//   - the provable invariant in action: one start, no cycles → clean.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateSpec_Ledger7a_OrphanIsAStartNeverUnreachable(t *testing.T) {
	spec := simpleSpec(
		[]SpecNode{
			{ID: "start", Type: "script", Data: mustJSON(t, `{"language":"python","handler":"x"}`)},
			{ID: "orphan", Type: "script", Data: mustJSON(t, `{"language":"python","handler":"x"}`)},
		},
	)
	errs := ValidateSpec(spec, nil, DefaultsBlock{})
	require.Len(t, errs, 1, "the orphan shape answers exactly one error: it is a second start, not an unreachable node")
	assert.Equal(t, "multiple_starts", errs[0].Code)
	assert.Contains(t, errs[0].Detail, "start, orphan",
		"the multiple-starts message names both starts — the orphan itself")
}

func TestValidateSpec_Ledger7a_SingleStartAcyclicIsAlwaysClean(t *testing.T) {
	// The invariant the removed check relied on: with exactly one start
	// and no cycles, every node is provably reachable — a deep chain
	// validates clean.
	spec := simpleSpec(
		[]SpecNode{
			{ID: "a", Type: "script", Data: mustJSON(t, `{"language":"python","handler":"x"}`)},
			{ID: "b", Type: "script", Data: mustJSON(t, `{"language":"python","handler":"x"}`)},
			{ID: "c", Type: "http", Data: mustJSON(t, `{"url":"https://example.invalid"}`)},
			{ID: "d", Type: "script", Data: mustJSON(t, `{"language":"python","handler":"x"}`)},
		},
		SpecEdge{Source: "a", Target: "b"},
		SpecEdge{Source: "b", Target: "c"},
		SpecEdge{Source: "c", Target: "d"},
		SpecEdge{Source: "b", Target: "d"},
	)
	errs := ValidateSpec(spec, nil, DefaultsBlock{})
	assert.Empty(t, errs, "one start + no cycles ⇒ every node reachable ⇒ no unreachable errors")
}

func TestValidateSpec_Ledger7a_UnreachableCodeRemovedFromVocabulary(t *testing.T) {
	// The removed code must stay gone: no validation path emits it, and
	// the proof above is why. Pin both emission surfaces.
	spec := simpleSpec(
		[]SpecNode{
			{ID: "start", Type: "script", Data: mustJSON(t, `{"language":"python","handler":"x"}`)},
			{ID: "isolated", Type: "script", Data: mustJSON(t, `{"language":"python","handler":"x"}`)},
			{ID: "extra", Type: "script", Data: mustJSON(t, `{"language":"python","handler":"x"}`)},
		},
	)
	for _, e := range ValidateSpec(spec, nil, DefaultsBlock{}) {
		assert.NotEqual(t, "unreachable_node", e.Code,
			"the unreachable_node code was removed as dead code — see the ledger 7a proof")
	}
}
