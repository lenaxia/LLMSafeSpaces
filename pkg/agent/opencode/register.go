// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import agent "github.com/lenaxia/llmsafespaces/pkg/agent"

// Register installs the opencode AgentRuntime (credentials seam).
func Register() {
	agent.Register(agent.AgentTypeOpenCode, &OpenCodeAgent{})
}

// RegisterAdapter installs the opencode Adapter factory (S5
// harness-selection plumbing): the registry-driven construction the
// API wiring routes per-workspace harness selection through.
//
// The factory returns the SHARED dispatching adapter, never a
// store-pinned wrapper — the 0.44.36 incident (#2276): this factory
// once wrapped the base in a V1 wrapper (since deleted) whose history
// and delivery-verify overrides hardwired the V1 store (the #1314 split's
// "read the same store you write to" invariant, frozen at the 1.x
// generation). The 2.4.5 port landed its 2.x arms on the shared
// Adapter — dead code in production: every 2.x pod's history read rode
// the deleted V1 route into the SPA HTML catch-all and 502'd. On a 2.x
// pod the write path IS the 2.x prompt route and the 2.x store is the
// store it writes to; with 1.x support removed
// (tsk-daring-council-greets) every call resolves → probes (refusing a
// 1.x server) → takes the 2.x arm.
//
// The pin gate's registry row pins this (pin_gate_test.go).
func RegisterAdapter() {
	agent.RegisterAdapter(agent.AgentTypeOpenCode, func(deps agent.AdapterFactoryDeps) (agent.Adapter, error) {
		return NewAdapter(
			PasswordResolver(deps.PasswordResolver),
			deps.PodResolver,
			deps.Logger,
		), nil
	})
}
