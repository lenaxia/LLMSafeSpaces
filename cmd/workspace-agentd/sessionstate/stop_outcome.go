// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"time"

	"go.uber.org/zap"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// stop_outcome.go — every stop is counted by what it did, and a stop
// that killed the harness process clears the session's live state here
// (tsk-ember-pelican-supports).
//
// Outcomes (the agentd_stop_requests_total{outcome} label):
//
//   - applied: the harness aborted the turn;
//   - escalated_kill: the harness process did not complete the abort
//     within the bound (or the stop was forced) and was killed;
//   - latched: a user stop raced a turn admission at the lock and was
//     latched (the admitted turn is aborted as it goes live);
//   - refused: a non-user (or revision-conditioned) stop could not take
//     the admission lock in time and was refused as retryable;
//   - stale: the turn the stop named had already ended;
//   - failed: the harness abort returned an error.
//
// A latched stop is counted when it latches, and its fired abort is
// counted again by what that abort did.
const (
	StopOutcomeApplied       = "applied"
	StopOutcomeEscalatedKill = "escalated_kill"
	StopOutcomeLatched       = "latched"
	StopOutcomeRefused       = "refused"
	StopOutcomeStale         = "stale"
	StopOutcomeFailed        = "failed"
)

// countStop bumps one stop outcome.
func (a *Authority) countStop(outcome string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopOutcomes == nil {
		a.stopOutcomes = map[string]int64{}
	}
	a.stopOutcomes[outcome]++
}

// noteStopAtLock logs a stop that could not take the admission lock
// within W1's bound (the 2026-12-31 9e2704ef trace: eight Stops refused
// in 3.02 s each were visible only as client 502s).
func (a *Authority) noteStopAtLock(sessionID string, ia *abiv1.InterruptAction, waited time.Duration, outcome string) {
	a.logger.Warn("sessionstate: stop could not take the admission lock — a turn is being admitted",
		zap.String("session", sessionID),
		zap.String("reason", ia.GetReason().String()),
		zap.Duration("lockWait", waited),
		zap.String("outcome", outcome))
}

// noteInterruptResult counts an executed interrupt and, when the
// harness process was killed, clears the session's live state.
func (a *Authority) noteInterruptResult(sessionID string, res *abiv1.ActionResult) {
	if res.GetInterrupt().GetOutcome() != abiv1.InterruptOutcome_INTERRUPT_OUTCOME_KILLED {
		a.countStop(StopOutcomeApplied)
		return
	}
	a.countStop(StopOutcomeEscalatedKill)
	a.settleKilledTurn(sessionID)
}

// settleKilledTurn ends the projection's in-flight turn for a session
// whose harness process was killed. The harness's own settle (the pi
// bridge folds an aborted agent_settled at the kill) normally gets here
// first through the event pump; this is the publication for a pump that
// was not subscribed. It is an ordered publication (seq-assigned,
// fanned out), the same shape as the reconcile's busy clear, and it
// never emits a board turn-end (a synthetic settle has no due-marking
// authority).
func (a *Authority) settleKilledTurn(sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[sessionID]
	if !ok || (!rec.busy && rec.inFly == nil) {
		return
	}
	a.applyLocked(&abiv1.Event{
		SessionId: sessionID,
		Type:      abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:    abiv1.SessionStatus_SESSION_STATUS_IDLE,
	})
	a.logger.Info("sessionstate: the stopped turn's harness process was killed — the session is idle",
		zap.String("session", sessionID))
}

// StopOutcomes snapshots the cumulative stop counts by outcome.
func (a *Authority) StopOutcomes() map[string]int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]int64, len(a.stopOutcomes))
	for k, v := range a.stopOutcomes {
		out[k] = v
	}
	return out
}
