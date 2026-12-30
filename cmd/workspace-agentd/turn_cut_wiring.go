// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// turn_cut_wiring.go — the package-main seams of the in-flight turn
// record (sessionstate/turncut.go, tsk-vanilla-brochure-reviews).

import (
	"sync/atomic"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
)

// userStopWitness records a Stop that reaches the harness outside the
// authority's Act surface (the MCP abort_session tool calls the harness
// directly). Installed once at wiring; nil until then (a no-op).
var userStopWitness atomic.Pointer[func(sessionID string)]

func setUserStopWitness(fn func(sessionID string)) {
	if fn == nil {
		userStopWitness.Store(nil)
		return
	}
	userStopWitness.Store(&fn)
}

func witnessUserStop(sessionID string) {
	if fn := userStopWitness.Load(); fn != nil && sessionID != "" {
		(*fn)(sessionID)
	}
}

// turnCutJournalOf adapts a possibly-nil authority to the supervisors'
// journal field (a nil *Authority must not become a non-nil interface).
func turnCutJournalOf(a *sessionstate.Authority) turnCutJournal {
	if a == nil {
		return nil
	}
	return a
}
