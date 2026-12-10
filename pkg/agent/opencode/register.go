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
// The factory returns the SHARED dispatching adapter, NOT a wrapped
// AdapterV1 — the 0.44.36 incident (#2276): this factory wrapped the
// base in NewAdapterV1, whose GetHistory/GetHistoryPage/
// VerifyDelivery overrides hardwired the V1 store (the #1314 split's
// "read the same store you write to" invariant, frozen at the 1.x
// generation). The 2.4.5 port landed its generation dispatch on the
// shared Adapter — dead code in production: every 2.x pod's history
// read rode the deleted V1 route into the SPA HTML catch-all and
// 502'd. The invariant the split protects is generation-RELATIVE (on
// a 2.x pod the write path IS the 2.x prompt route and the 2.x store
// is the store it writes to), and the adapter the registry hands out
// is constructed ONCE per harness type and cached across a MIXED
// fleet (1.18.35 and 2.4.5 pods side by side) — a construction-time
// V1 choice cannot be per-pod. The dispatch is: per call, resolve →
// probe → the pod's own generation. The V1 arm of that dispatch is
// byte-identical to the wrapper's wire (LEG 3), so 1.x pins are
// unchanged.
//
// AdapterV1/AdapterV2 remain for callers that genuinely know their
// store a priori; the registry is not one (the pin gate's registry
// row pins this — pin_gate_test.go).
func RegisterAdapter() {
	agent.RegisterAdapter(agent.AgentTypeOpenCode, func(deps agent.AdapterFactoryDeps) (agent.Adapter, error) {
		return NewAdapter(
			PasswordResolver(deps.PasswordResolver),
			deps.PodResolver,
			deps.Logger,
		), nil
	})
}
