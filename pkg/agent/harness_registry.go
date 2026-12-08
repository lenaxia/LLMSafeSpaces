// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// harness_registry.go — the ONE harness vocabulary registry (#2222
// gap 3, issue #2222: "the harness enum is duplicated across 6+ sites
// including two CRD yaml copies").
//
// Before this file the harness vocabulary was spelled independently
// at every consumer — pkg/agent's AgentType constants,
// pkg/apis/llmsafespaces/v1's HarnessType constants, the kubebuilder
// enum marker on WorkspaceSpec.Harness, BOTH CRD yaml copies
// (helm/crds/ + deploy/flux/crds/), the API's knownHarness/
// EnabledHarnesses (which hardcoded pi), and pkg/board's presence
// vocabulary — so a third harness meant hand-editing ~19 existing
// files, each edit a silent-drift opportunity.
//
// This list is the single declarative source. Every consumer derives
// from it:
//
//   - pkg/apis/llmsafespaces/v1 derives its HarnessType constants
//     from these AgentType values (a compile-time identity, no
//     second spelling);
//   - repolint's harness-enum drift check (pkg/repolint/
//     harness_enum_drift.go) verifies the kubebuilder marker and both
//     CRD yaml enums against THIS registry, and `make
//     sync-harness-enum` regenerates them from it — the CRD schema
//     generates from the registry;
//   - the API's harness binding validates and enumerates against
//     KnownHarnesses (the pi hardcode is gone);
//   - pkg/board's presence vocabulary validates rows against
//     IsKnownHarness;
//   - agentd's harness resolution fails closed with the typed
//     UnknownHarnessError on any value this registry does not carry
//     (#2222 gap 1).
//
// The vocabulary list is deliberately STATIC (a package-level slice,
// not a runtime-registered map): the CRD schema, the presence
// vocabulary, and the bind-time validation are build-time facts that
// must hold in every process — controller, API server, agentd —
// whether or not that process registered the harness's runtime
// arms. The RUNTIME seams (AgentRuntime, Adapter factories, the
// agentd boot arms) stay separately registered per process via
// Register/RegisterAdapter and the selection points; this registry
// is the vocabulary they are all keyed on.
//
// Adding the third harness (#2222's acceptance walkthrough): one
// entry here, the new harness's package under pkg/agent/, and its
// registration lines at the selection points — no other file's
// harness vocabulary is touched, because no other file SPELLS one.

// HarnessSpec is one entry in the harness vocabulary registry.
type HarnessSpec struct {
	// Type is the harness identity — the value spec.harness, the
	// AGENTD_HARNESS env, and agent.AgentType all carry.
	Type AgentType
	// Description is the one-line summary error messages and
	// diagnostics render for the harness.
	Description string
}

// harnessRegistry is the ONE harness vocabulary (see the file header).
// Order is the canonical order consumers surface (the picker's offer
// list, error messages); opencode leads because it is the default
// harness.
var harnessRegistry = []HarnessSpec{
	{
		Type:        AgentTypeOpenCode,
		Description: "opencode serve, HTTP+SSE (the default harness)",
	},
	{
		Type:        AgentTypePi,
		Description: "earendil-works/pi, RPC mode (the second harness)",
	},
}

// KnownHarnesses returns the harness vocabulary in registry order.
// Callers must treat the slice as read-only.
func KnownHarnesses() []HarnessSpec {
	out := make([]HarnessSpec, len(harnessRegistry))
	copy(out, harnessRegistry)
	return out
}

// HarnessTypeNames returns the vocabulary's harness names in registry
// order — the ONE rendering source for error messages ("known:
// opencode, pi"), the enabled-set, and generated schemas.
func HarnessTypeNames() []string {
	out := make([]string, 0, len(harnessRegistry))
	for _, h := range harnessRegistry {
		out = append(out, string(h.Type))
	}
	return out
}

// IsKnownHarness reports whether t is in the harness vocabulary
// registry. The mixed-fleet "" encoding is NOT a member: "" is the
// ABSENT value (dispatch sites map it to the default harness before
// any vocabulary question); a "" reaching a vocabulary check is an
// empty selection, never a harness.
//
// Hot-path safe: an RLock-free scan over the static slice (the
// registry is immutable after init).
func IsKnownHarness(t AgentType) bool {
	for _, h := range harnessRegistry {
		if h.Type == t {
			return true
		}
	}
	return false
}
