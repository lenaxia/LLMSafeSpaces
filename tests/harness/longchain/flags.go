// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package longchain

// flags.go — the §1.3 capability-flag bindings the suite reads (contract
// §0.3 rule 3: the suite reads the DECLARED witness, never a harness
// guess).
//
// The values below are sourced VERBATIM from the contract §1.3 registry
// (every row verified in-tree at rev-2 landing; the §3 matrix's B4 row).
// The HarnessSpec declaration field that will carry them in the ONE
// registry is itself pending the suite-lane wiring (the contract's own
// note: "the field's landing is part of the suite-lane wiring
// (tsk-ivory-musket-generates), not a runtime change this document
// makes" — and pkg/agent is outside this suite's write scope), so the
// table lives here keyed on the registry's own vocabulary
// (agent.KnownHarnesses / agent.IsKnownHarness) until that field lands:
// when it does, DeclaredFlags reads it from the registry and this file's
// table is deleted. A handle the registry does not carry — or a registry
// entry with no binding — fails typed (ErrUnknownHarness): a difference
// not in the registry is a defect (contract §1.3, governance rule 7).

import (
	"fmt"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// The §1.3 process.model values (the B4 endurance arms' bindings).
const (
	// ProcessModelChildPerSession — pi: one child process per live
	// session; the recycle/release re-attach is the bounded edge the
	// suite drives.
	ProcessModelChildPerSession = "child_per_session"
	// ProcessModelMultiSessionServer — opencode: ONE multi-session
	// server process; single-process endurance (memory bounded, no
	// event-loop starvation false-fires).
	ProcessModelMultiSessionServer = "multi_session_server"
)

// HarnessFlags is the §1.3 binding set B4's arms read for one harness.
type HarnessFlags struct {
	// ProcessModel is the §1.3 `process.model` binding — what survives
	// the chain, and therefore which endurance arm the suite drives.
	ProcessModel string
	// SettleWitness is the §1.3 `witness.settle` binding — the only
	// idle-transition proof (B1/B3's arms read it; recorded in the
	// dumps so every artifact names the witness it was asserted
	// against).
	SettleWitness string
}

// DeclaredFlags returns the §1.3 bindings for the handle. Unknown
// handles fail typed BEFORE any turn drives.
func DeclaredFlags(handle agent.AgentType) (HarnessFlags, error) {
	if !agent.IsKnownHarness(handle) {
		return HarnessFlags{}, fmt.Errorf("%w: %q (known: %s)",
			ErrUnknownHarness, handle, strings.Join(agent.HarnessTypeNames(), ", "))
	}
	switch handle {
	case agent.AgentTypePi:
		return HarnessFlags{
			ProcessModel:  ProcessModelChildPerSession,
			SettleWitness: "agent_settled",
		}, nil
	case agent.AgentTypeOpenCode:
		return HarnessFlags{
			ProcessModel:  ProcessModelMultiSessionServer,
			SettleWitness: "sync_response",
		}, nil
	default:
		// The registry carries the name but this suite has no §1.3
		// binding for it: a difference not in the registry is a
		// defect — fail loud, never guess (governance rule 7).
		return HarnessFlags{}, fmt.Errorf("%w: harness %q is in the registry but carries no §1.3 binding — land the registry row before driving it (governance rule 7)",
			ErrUnknownHarness, handle)
	}
}
