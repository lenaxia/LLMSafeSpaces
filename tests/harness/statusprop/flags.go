// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package statusprop

import (
	"fmt"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// flags.go — the §1.3 capability-flag declarations the suite reads.
//
// The contract (§1.3) declares the flags at the ONE registry's
// HarnessSpec entry; that field's landing is the suite-lane wiring's
// (tsk-ivory-musket-generates — §7's non-goals: "this document
// specifies the vocabulary, not the field"). Until the field lands,
// the declarations live HERE as the registry rows' data, keyed by the
// registry's harness ids and resolved ONLY through the registry
// (flagsFor iterates agent.KnownHarnesses): a third harness with no
// declared row fails LOUD at resolution — declaring its flags is the
// third-harness rule's compliance step, never a silent default.
//
// The VALUES are the contract's registry rows verbatim (§1.3) plus the
// fleet.* draft rows (the 2026-12-18 pi-fleet incident family, the
// coordinator's draft — /tmp/opencode/rev2-draft-rows.md). They are
// DATA the driver reads to decide which arms exist for a handle —
// never per-harness assertions. When the HarnessSpec declaration field
// lands, this table becomes a read of that field and this file's table
// is deleted (the guard test below keeps the ids honest meanwhile).

// Flag names — the contract's flag vocabulary (the ONLY per-harness
// vocabulary the framework admits, §7).
const (
	FlagWitnessSettle         = "witness.settle"
	FlagWitnessTranscriptTail = "witness.transcript_tail"
	FlagResumeEvidence        = "resume.evidence"
	FlagProcessModel          = "process.model"
	FlagFleetRelease          = "fleet.release"
	FlagDeliveryAsyncQueue    = "delivery.async_queue"
)

// FleetReleaseWitness is the fleet.release binding (B10/B11/B12's
// drain shape): what releases a released/archived/deposed session's
// runtime footprint, and whether a per-session runtime exists to
// drain AT ALL (DrainsRuntime=false marks the bounded-by-construction
// shape — the drain-observed arms are skipped loudly, naming the flag
// and the documented no-op, never faked).
type FleetReleaseWitness struct {
	// Value is the binding's declared value.
	Value string
	// DrainsRuntime reports whether the harness's release verb releases
	// a per-session runtime footprint (pi: the supervisor drain;
	// opencode: the documented no-op — sessions are records, not
	// processes).
	DrainsRuntime bool
	// Citation is the documented absence/shape citation a skip renders.
	Citation string
}

// FlagSet is one harness's declared §1.3 bindings — the registry row
// as data.
type FlagSet struct {
	// Harness is the registry id the row belongs to.
	Harness agent.AgentType
	// WitnessSettle is the witness.settle binding — the settle evidence
	// B1/B3's arms read (the ONLY idle-transition proof).
	WitnessSettle string
	// WitnessTranscriptTail is the witness.transcript_tail binding —
	// the durable turn evidence a restart re-drives from (B7).
	WitnessTranscriptTail string
	// ResumeEvidence is the resume.evidence binding — the mid-turn
	// interruption classifier (B7's restart edge).
	ResumeEvidence string
	// ProcessModel is the process.model binding — what survives the
	// chain (B4); for B3 it shapes the restore edge's re-attach story.
	ProcessModel string
	// FleetRelease is the fleet.release binding (the drain shape).
	FleetRelease FleetReleaseWitness
	// DeliveryAsyncQueueOff marks the delivery.async_queue OFF arm
	// (opencode's dead V2 route, #755/#1959 — documented absent). OFF
	// means the async arm is skipped loudly with the citation; this
	// suite drives Send (the synchronous/admitted path) only.
	DeliveryAsyncQueueOff bool
	// AsyncQueueCitation is the OFF citation.
	AsyncQueueCitation string
}

// flagRegistry is the §1.3 registry rows as data (see the file header
// for why the table lives here and what retires it).
var flagRegistry = map[agent.AgentType]FlagSet{
	agent.AgentTypeOpenCode: {
		Harness:               agent.AgentTypeOpenCode,
		WitnessSettle:         "sync_response",  // the V1 synchronous response / session.updated SSE
		WitnessTranscriptTail: "SQLite records", // sessions are records; they survive the process
		ResumeEvidence:        "wire_unknown",   // finish-unknown-no-error → the single re-prompt
		ProcessModel:          "multi_session_server",
		FleetRelease: FleetReleaseWitness{
			Value:         "no_runtime_footprint",
			DrainsRuntime: false,
			Citation:      "sessions are records, not processes; Release is the documented no-op — ONE bounded process by construction, the leak class is per-session attach, which this policy cannot produce",
		},
		DeliveryAsyncQueueOff: true,
		AsyncQueueCitation:    "the V2 queue route is DEAD on the 1.18.x floor (#755, CLOSED SEV1; #1959 its root cause) — every call 404s",
	},
	agent.AgentTypePi: {
		Harness:               agent.AgentTypePi,
		WitnessSettle:         "agent_settled", // the async event; the transcript tail as durable witness
		WitnessTranscriptTail: ".jsonl",        // the durable transcript tail
		ResumeEvidence:        "jsonl_tail",    // the durable-tail classifier (pkg/agent/pi/turntail.go)
		ProcessModel:          "child_per_session",
		FleetRelease: FleetReleaseWitness{
			Value:         "supervisor_drain",
			DrainsRuntime: true,
			Citation:      "the graceful ladder over the owning supervisor's policy; release is NEVER destructive (#1627: the transcript survives, re-attach on demand)",
		},
	},
}

// flagsFor resolves one harness's declared flags THROUGH the registry:
// an id the registry does not carry fails loud (#2222 gap 1 — an
// unknown harness never defaults), and a registry id with no declared
// row fails loud (the third harness must declare its flags — §1.3).
func flagsFor(h agent.AgentType) (FlagSet, error) {
	if !agent.IsKnownHarness(h) {
		return FlagSet{}, fmt.Errorf("statusprop: unknown harness %q — the ONE registry carries: %v (#2222 gap 1: an unknown harness never defaults)", h, agent.HarnessTypeNames())
	}
	row, ok := flagRegistry[h]
	if !ok {
		return FlagSet{}, fmt.Errorf("statusprop: harness %q is registered but declares NO capability flags — a harness complies by declaring its §1.3 flags (the third-harness rule); refusing to guess", h)
	}
	return row, nil
}

// registeredFlaggedHarnesses enumerates the ONE registry's harnesses
// (registry order) with their declared flags — the driver's handle
// list. A resolution failure is a loud error, never a skipped harness.
func registeredFlaggedHarnesses() ([]FlagSet, error) {
	specs := agent.KnownHarnesses()
	out := make([]FlagSet, 0, len(specs))
	for _, spec := range specs {
		row, err := flagsFor(spec.Type)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}
