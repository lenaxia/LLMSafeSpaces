// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ssereconnect

// handle.go — the harness handle: the ONE registry's id (pkg/agent/
// harness_registry.go) plus the §1.3 capability-flag bindings this
// suite reads. The suite is harness-blind — the handle NEVER carries an
// assertion, only declarations:
//
//   - the id is READ from the registry (agent.KnownHarnesses()); a
//     harness that registers tomorrow is driven by this suite
//     automatically (contract §0.3 rule 4 — zero framework changes);
//   - the flag bindings mirror the contract's §1.3 registry (witness.
//     settle and delivery.async_queue are the two entries B6 reads);
//     the mirror pin (ssereconnect_fake_test.go) goes red if the
//     mirror drifts from the registry or a harness appears without a
//     binding — a difference not in the registry is a defect
//     (governance rule 7).
//
// Flag-off arms skip LOUDLY naming the flag and citing the documented
// absence (contract §1.3 semantics; §5 rule 5).

import (
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// Flag names — the contract §1.3 vocabulary, spelled once.
const (
	flagWitnessSettle      = "witness.settle"
	flagDeliveryAsyncQueue = "delivery.async_queue"
)

// witness.settle bindings (the contract §1.3 registry row: "both
// present — a binding, not an absence").
const (
	witnessSettleSyncResponse = "sync_response" // opencode: the V1 synchronous response / session.updated SSE
	witnessSettleAgentSettled = "agent_settled" // pi: the async settle event (the transcript tail as durable witness)
)

// delivery.async_queue bindings (the contract §1.3 registry row).
const (
	asyncQueueNA  = "n/a" // pi delivers through the bridge's admission path
	asyncQueueOff = "OFF" // opencode: the V2 queue route is DEAD on the 1.18.x floor (#755, CLOSED SEV1; #1959 its root cause)
)

// Handle is one registered harness's suite handle.
type Handle struct {
	// ID is the registered harness identity (agent.AgentType; a value
	// of agent.KnownHarnesses() — the ONE registry).
	ID agent.AgentType

	// WitnessSettle is the §1.3 witness.settle binding: the settle
	// evidence B6's busy-truth arms read (the ONLY idle-transition
	// proof).
	WitnessSettle string

	// DeliveryAsyncQueue is the §1.3 delivery.async_queue binding; "OFF"
	// arms are skipped loudly naming the flag (see AsyncQueueOff).
	DeliveryAsyncQueue string

	// SettleWitnessPrecedesIdle records the witness's SHAPE (not a
	// capability difference): pi's agent_settled arrives as its own
	// async record BEFORE the idle declaration; opencode's synchronous
	// response carries the settle itself. The scripted harness's settle
	// emission and the phantom-busy windows read this — the ASSERTIONS
	// stay identical for both.
	SettleWitnessPrecedesIdle bool
}

// RegistryHandles returns every registered harness's handle in registry
// order — the suite's matrix rows. The ids are read from the ONE
// registry (agent.KnownHarnesses); the bindings are the §1.3 mirror.
func RegistryHandles() []Handle {
	var out []Handle
	for _, spec := range agent.KnownHarnesses() {
		out = append(out, handleFor(spec.Type))
	}
	return out
}

// handleFor returns the §1.3 binding set for one registered harness id.
// An unknown id panics LOUD: a registry entry without a §1.3 row is a
// contract defect (governance rule 7) — never a silently-untested arm.
func handleFor(id agent.AgentType) Handle {
	switch id {
	case agent.AgentTypeOpenCode:
		return Handle{
			ID:                        id,
			WitnessSettle:             witnessSettleSyncResponse,
			DeliveryAsyncQueue:        asyncQueueOff,
			SettleWitnessPrecedesIdle: false,
		}
	case agent.AgentTypePi:
		return Handle{
			ID:                        id,
			WitnessSettle:             witnessSettleAgentSettled,
			DeliveryAsyncQueue:        asyncQueueNA,
			SettleWitnessPrecedesIdle: true,
		}
	default:
		panic(fmt.Sprintf("ssereconnect: harness %q is registered in the ONE registry but carries no §1.3 binding row — "+
			"file the gap and land the registry row (governance rule 7); the suite never drives an undeclared harness", id))
	}
}

// AsyncQueueOff reports whether the handle's delivery.async_queue flag
// is OFF (the SendAsync arm is documented absent — every suite reaching
// that arm emits a loud typed skip naming the flag).
func (h Handle) AsyncQueueOff() bool {
	return h.DeliveryAsyncQueue == asyncQueueOff
}

// AsyncQueueSkipReason renders the flag-off arm's loud typed skip: it
// names the flag, cites the documented absence, and states the rule
// (flag OFF = skipped AND documented — never silently untested, never a
// fake arm).
func (h Handle) AsyncQueueSkipReason(leg string) string {
	if !h.AsyncQueueOff() {
		return ""
	}
	return fmt.Sprintf(
		"SKIP (typed, loud): the %s arm rides %s, which is OFF for harness %q — "+
			"the V2 queue route is DEAD on the opencode 1.18.x floor (#755, the CLOSED SEV1; #1959 its root cause); "+
			"flag OFF = the arm is skipped AND the absence documented (contract §1.3) — never a fake arm",
		leg, flagDeliveryAsyncQueue, h.ID)
}

// WitnessDescribe renders the settle-witness binding for diagnostics
// (the assertion failure messages name the binding the window read).
func (h Handle) WitnessDescribe() string {
	return fmt.Sprintf("witness.settle=%s (harness %q)", h.WitnessSettle, h.ID)
}
