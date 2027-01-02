// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"time"

	"connectrpc.com/connect"
	"go.uber.org/zap"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// stop_intent.go — the user's Stop, remembered (tsk-spatial-coach-picnics).
//
// The 2026-12-30 incident (workspace 9e2704ef, a pi session): the owner
// pressed Stop while a turn was being admitted. W1's bounded admission-
// lock wait expired and the stop was refused as retryable (502, "a turn
// is being admitted for this session; retry the stop"). Four seconds
// later the pi auto-resume supervisor classified the session's tail as
// an infra loss and started a turn that ran for 2 h 45 min. Nothing
// remembered that the user had asked the session to stop.
//
// Two records per session, both in memory (a restart forgets them; the
// windows are minutes, and on pi a stop that DID land leaves its durable
// abort marker on the tail, which the resume classifier already honors):
//
//   - the LATCH: a user Stop that cannot take the admission lock in time
//     is accepted instead of refused. If the turn it named is live it is
//     aborted at once; otherwise the next turn to go live on the session
//     (the one being admitted) is aborted as soon as the harness reports
//     it busy. The latch is one-shot (it aborts one turn), expires after
//     StopIntentLatchWindow, and clears on the next new send.
//   - the RECENT STOP: every user Stop (latched, executed or refused as
//     stale) stamps the session. Auto-resume (both harnesses' supervisors)
//     asks UserStopHold before re-prompting and stands down while a latch
//     is pending or within UserStopResumeWindow of the stop. A new send
//     clears it: the user re-engaged, and a later infra loss of THAT turn
//     is resumable again.
//
// A "new send" is a Deliver whose entry the ledger has never seen (a
// retry or re-arm of an entry from before the stop does not count) or an
// Act send. agentd cannot tell an owner's message from a board message
// on the delivery wire; both are new input to the session, and either
// re-engages it.

// Stop-intent windows (vars so tests can shorten them).
var (
	// StopIntentLatchWindow bounds how long a latched stop waits for the
	// admitted turn to go live. It covers a slow admission (attach, the
	// idempotence read, a provider-429 wait) without letting a stale
	// latch abort a turn the user starts much later.
	StopIntentLatchWindow = 5 * time.Minute
	// UserStopResumeWindow is how long after a user Stop auto-resume
	// stays off for the session (it matches ResumeCooldown).
	UserStopResumeWindow = 10 * time.Minute
	// latchedAbortBudget bounds the harness abort a latch fires.
	latchedAbortBudget = 30 * time.Second
	// latchedAbortAttempts / latchedAbortBackoff bound the retries of a
	// failed latched abort (the turn is live and the user believes it
	// stopped — one transient failure must not leave it running).
	latchedAbortAttempts = 3
	latchedAbortBackoff  = time.Second
)

// stopIntentClock is the clock seam (tests).
var stopIntentClock = time.Now

type stopIntent struct {
	// stoppedAt is the last user Stop.
	stoppedAt time.Time
	// latchedAt is non-zero while a latched stop waits for a turn to go
	// live.
	latchedAt time.Time
	// suppressLogged makes the auto-resume suppression log once per stop.
	suppressLogged bool
}

// isUserInterrupt reports whether an Act interrupt is the user's (the
// API proxy stamps USER; UNSPECIFIED is a legacy client's stop).
func isUserInterrupt(ia *abiv1.InterruptAction) bool {
	switch ia.GetReason() {
	case abiv1.InterruptReason_INTERRUPT_REASON_USER, abiv1.InterruptReason_INTERRUPT_REASON_UNSPECIFIED:
		return true
	default:
		return false
	}
}

// holdsAutoResume reports whether an interrupt is a person's stop that
// auto-resume must honor: the user's, and an operator's force-abort
// (tsk-ember-pelican-supports: the force-abort kills the turn — the
// resume supervisor must not restart it). Only the user's stop latches.
func holdsAutoResume(ia *abiv1.InterruptAction) bool {
	return isUserInterrupt(ia) || ia.GetReason() == abiv1.InterruptReason_INTERRUPT_REASON_ADMIN
}

// stopIntentLocked returns the session's record, creating it. a.mu held.
func (a *Authority) stopIntentLocked(sessionID string) *stopIntent {
	if a.stopIntents == nil {
		a.stopIntents = map[string]*stopIntent{}
	}
	st := a.stopIntents[sessionID]
	if st == nil {
		st = &stopIntent{}
		a.stopIntents[sessionID] = st
	}
	return st
}

// noteUserStop stamps a user Stop on the session (the recent-stop window).
func (a *Authority) noteUserStop(sessionID string) {
	if sessionID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.stopIntentLocked(sessionID)
	st.stoppedAt = stopIntentClock()
	st.suppressLogged = false
}

// clearStopIntent drops the session's latch and recent stop: the user
// sent again.
func (a *Authority) clearStopIntent(sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if st := a.stopIntents[sessionID]; st != nil {
		if !st.latchedAt.IsZero() {
			a.logger.Info("sessionstate: latched user stop cleared by a new send",
				zap.String("session", sessionID))
		}
		delete(a.stopIntents, sessionID)
	}
}

// latchUserStop is the Act interrupt's answer when a conditional USER
// stop cannot take the admission lock within W1's bound: a turn is being
// admitted. The stop is accepted (success, not 502):
//
//   - the named turn is in flight: abort it now. The abort does not wait
//     for the lock (the lock holder is that turn's own synchronous
//     admission), the same way Force Stop never waits;
//   - another turn is in flight: the named turn already ended, so the
//     stop is stale (409, exactly as the lock-held path would answer);
//   - nothing is in flight yet: latch. The turn being admitted is
//     aborted as soon as the harness reports it busy
//     (applyStopLatchLocked).
func (a *Authority) latchUserStop(sessionID string, ia *abiv1.InterruptAction) (*abiv1.ActionResult, error) {
	a.mu.Lock()
	rec := a.sessions[sessionID]
	inFlight := rec != nil && (rec.busy || len(rec.pending) > 0)
	latched := false
	switch {
	case inFlight && rec.turnID == ia.GetIfTurnSeq():
		a.mu.Unlock()
		a.logger.Info("sessionstate: user stop during an admission — the named turn is live, aborting it now",
			zap.String("session", sessionID), zap.Int64("turn", ia.GetIfTurnSeq()))
		a.fireLatchedAbort(sessionID)
	case inFlight:
		a.mu.Unlock()
		a.countStop(StopOutcomeStale)
		return nil, connect.NewError(connect.CodeFailedPrecondition, errText(InterruptRefusedStaleTurn+": the turn this stop was aimed at is no longer in flight"))
	default:
		st := a.stopIntentLocked(sessionID)
		st.latchedAt = stopIntentClock()
		a.mu.Unlock()
		latched = true
		a.logger.Info("sessionstate: user stop latched — a turn is being admitted; it is aborted as soon as it starts, and auto-resume stays off",
			zap.String("session", sessionID), zap.Duration("window", StopIntentLatchWindow))
	}
	a.countStop(StopOutcomeLatched)
	return &abiv1.ActionResult{
		SessionId: sessionID,
		Result:    &abiv1.ActionResult_Interrupt{Interrupt: &abiv1.InterruptResult{Latched: latched}},
	}, nil
}

// applyStopLatchLocked runs when a harness event raises the session to
// busy (a turn went live): a pending latch fires its abort and is
// consumed. a.mu held; the abort runs on its own goroutine.
func (a *Authority) applyStopLatchLocked(sessionID string) {
	st := a.stopIntents[sessionID]
	if st == nil || st.latchedAt.IsZero() {
		return
	}
	latchedAt := st.latchedAt
	st.latchedAt = time.Time{}
	if stopIntentClock().Sub(latchedAt) >= StopIntentLatchWindow {
		return // expired: the latch is gone, the recent-stop window stays
	}
	a.logger.Info("sessionstate: the admitted turn went live under a latched user stop — aborting it",
		zap.String("session", sessionID))
	a.fireLatchedAbort(sessionID)
}

// fireLatchedAbort issues the user's stop as an unconditional USER
// interrupt through the actor, off the caller's goroutine (the caller
// may hold a.mu, and the Act request that latched has returned).
//
//nolint:contextcheck // the abort outlives the latching request by design (it fires when the turn goes live)
func (a *Authority) fireLatchedAbort(sessionID string) {
	if a.cfg.Actor == nil {
		return
	}
	go func() {
		var err error
		for i := 0; i < latchedAbortAttempts; i++ {
			if i > 0 {
				time.Sleep(latchedAbortBackoff)
			}
			ctx, cancel := context.WithTimeout(context.Background(), latchedAbortBudget)
			var res *abiv1.ActionResult
			res, err = a.cfg.Actor.Act(ctx, sessionID, &abiv1.ActionRequest{
				SessionId: sessionID,
				Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
					Reason: abiv1.InterruptReason_INTERRUPT_REASON_USER,
				}},
			})
			cancel()
			if err == nil {
				a.forgetSessionAsks(sessionID)
				a.noteInterruptResult(sessionID, res)
				return
			}
		}
		// The stop already answered 200: this counter (Metrics →
		// llmsafespaces_stop_latch_abort_failures_total) and the ERROR
		// are the only places the failure shows. The resume hold stays.
		a.mu.Lock()
		a.stopLatchAbortFails++
		a.mu.Unlock()
		a.countStop(StopOutcomeFailed)
		a.logger.Error("sessionstate: latched user stop's abort failed — the turn the user stopped may still be running",
			zap.String("session", sessionID), zap.Int("attempts", latchedAbortAttempts), zap.Error(err))
	}()
}

// UserStopHold reports whether a user's Stop holds auto-resume off for
// the session: a latched stop is pending, or the last user Stop is
// within UserStopResumeWindow. The first suppression after a stop logs
// once (the caller names itself in who). Both turn-resume supervisors
// consult it before re-prompting.
func (a *Authority) UserStopHold(sessionID, who string) bool {
	if a == nil || sessionID == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.stopIntents[sessionID]
	if st == nil {
		return false
	}
	now := stopIntentClock()
	latched := !st.latchedAt.IsZero() && now.Sub(st.latchedAt) < StopIntentLatchWindow
	recent := !st.stoppedAt.IsZero() && now.Sub(st.stoppedAt) < UserStopResumeWindow
	if !latched && !recent {
		delete(a.stopIntents, sessionID)
		return false
	}
	if !st.suppressLogged {
		st.suppressLogged = true
		a.logger.Info("auto-resume suppressed: the user stopped this session recently",
			zap.String("session", sessionID),
			zap.String("supervisor", who),
			zap.Bool("latched", latched),
			zap.Duration("sinceStop", now.Sub(st.stoppedAt)),
			zap.Duration("window", UserStopResumeWindow))
	}
	return true
}
