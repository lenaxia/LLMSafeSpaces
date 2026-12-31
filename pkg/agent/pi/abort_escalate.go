// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// abort_escalate.go — a Stop that the pi child does not answer is
// escalated to killing the child (tsk-ember-pelican-supports).
//
// The cooperative abort (clear_queue → abort → clear_queue) is three
// RPC calls to the child. A child that is wedged (blocked inside a tool
// call, not reading its RPC channel) never answers them, and before
// this file the Stop simply timed out with the turn still running.
//
// Now the cooperative abort, plus a check that the turn really went
// idle, runs under a bound (StopEscalateAfter, default 10 s). When the
// bound passes, the adapter asks the transport to kill the session's
// child (ChildKiller — the bridge's /kill route: SIGTERM, a short
// grace, SIGKILL, the tool processes it started included). The
// session's .jsonl file survives, so the next command attaches a fresh
// child that resumes from it. A Force stop skips the cooperative abort
// and kills at once.
//
// Queued input survives a kill the same way it survives an abort
// (tsk-level-seasoning-seizes): whatever the first clear_queue drained
// is re-queued into the fresh child, and a ledger-backed message that
// died in the killed child's in-memory queue is re-prompted by its
// held ledger row (the new child generation resets the bridge's dedupe
// ledger, so the re-drive is not swallowed).
//
// This is the one kill escalation: the Stop, the Force stop, the
// latched stop and the in-flight stall watchdog (#2761) all interrupt
// through the actor, and the actor's interrupt is AbortEscalating.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// ChildKiller is the optional Transport capability behind the
// escalation: kill the session's live child at once (no graceful
// ladder) and keep its persisted file. Idempotent: a session with no
// live child succeeds. Transports without it keep the cooperative abort
// only.
type ChildKiller interface {
	KillSession(ctx context.Context, userID, workspaceID, sessionID string) error
}

// SessionBusyReader is the optional Transport capability the idle check
// prefers: the bridge aggregator's live busy verdict for the session
// (GET /v1/pi/status). It never addresses the child: a child that died
// right after answering the abort is not waited for (a get_state would
// block on its respawn and delay the re-queue behind held re-drives).
type SessionBusyReader interface {
	SessionBusy(ctx context.Context, userID, workspaceID, sessionID string) (bool, error)
}

// sessionBusyFromStatus reads one session's busy verdict off the
// bridge's status route.
func sessionBusyFromStatus(ctx context.Context, tgt target, client *http.Client, sessionID string) (bool, error) {
	var body piStatusBody
	if err := tgt.call(ctx, client, http.MethodGet, "/v1/pi/status", nil, &body); err != nil {
		return false, err
	}
	return body.Sessions[sessionID] == "busy", nil
}

// AbortOutcome is what AbortEscalating did.
type AbortOutcome string

const (
	// AbortOutcomeAborted: the child aborted the turn itself.
	AbortOutcomeAborted AbortOutcome = "aborted"
	// AbortOutcomeKilled: the child was killed (it did not complete the
	// abort within the bound, or the stop was forced).
	AbortOutcomeKilled AbortOutcome = "killed"
)

// DefaultStopEscalateAfter bounds the cooperative abort before the
// child is killed.
const DefaultStopEscalateAfter = 10 * time.Second

// Escalation tunables (vars for tests).
var (
	// stopKillBudget bounds the kill call itself (the bridge's ladder is
	// SIGTERM, a 2 s grace, SIGKILL).
	stopKillBudget = 30 * time.Second
	// forceDrainBudget bounds the best-effort clear_queue a forced stop
	// runs before the kill (a healthy child answers in milliseconds; a
	// wedged one must not delay the kill).
	forceDrainBudget = 2 * time.Second
	// idlePollInterval spaces the post-abort idle checks.
	idlePollInterval = 200 * time.Millisecond
)

// WithStopEscalation sets the cooperative-abort bound (d <= 0 keeps
// DefaultStopEscalateAfter).
func WithStopEscalation(d time.Duration) AdapterOption {
	return func(a *Adapter) {
		if d > 0 {
			a.stopEscalateAfter = d
		}
	}
}

func (a *Adapter) stopBound() time.Duration {
	if a.stopEscalateAfter > 0 {
		return a.stopEscalateAfter
	}
	return DefaultStopEscalateAfter
}

// errTurnStillRunning: the abort answered but the child still reports
// a streaming turn at the bound.
var errTurnStillRunning = errors.New("pi abort: the turn was still running when the stop bound passed")

// attachError marks a failure to reach the session at all (validation,
// attach): there is no child to escalate against.
type attachError struct{ err error }

func (e *attachError) Error() string { return e.err.Error() }
func (e *attachError) Unwrap() error { return e.err }

// AbortEscalating stops the session's in-flight turn and reports how.
// force skips the cooperative abort. Without a ChildKiller transport it
// is the cooperative abort only (an unanswered abort returns its
// error, as before).
//
// The drained queue is re-queued in every outcome except a pause-mode
// abort (agent.IsPauseAbort), whose drained input rides the held
// ledger rows instead (see Abort).
func (a *Adapter) AbortEscalating(ctx context.Context, userID, workspaceID, sessionID string, force bool) (AbortOutcome, error) {
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}
	requeue := !agent.IsPauseAbort(ctx)
	killer, canKill := a.transport.(ChildKiller)
	if force && canKill {
		dctx, cancel := context.WithTimeout(ctx, forceDrainBudget)
		held := a.bestEffortDrain(dctx, userID, workspaceID, sessionID)
		cancel()
		a.logger.Warn("pi stop: forced — killing the session's agent process",
			zap.String("session", sessionID), zap.Int("drained", len(held)))
		return a.killAndRestore(ctx, killer, userID, workspaceID, sessionID, held, requeue, nil)
	}

	bound := a.stopBound()
	cctx, cancel := context.WithTimeout(ctx, bound)
	held, err := a.abortAndDrain(cctx, userID, workspaceID, sessionID, true)
	cancel()
	if err == nil {
		if requeue {
			if rerr := a.Requeue(ctx, userID, workspaceID, sessionID, held); rerr != nil {
				return AbortOutcomeAborted, rerr
			}
		} else if len(held) > 0 {
			a.logger.Warn("pi pause-mode abort: drained queue not re-queued (ledger-backed messages are re-delivered by their held rows)",
				zap.String("session_id", sessionID), zap.Int("drained", len(held)))
		}
		return AbortOutcomeAborted, nil
	}
	if !canKill || !escalatable(ctx, err) {
		if requeue {
			if rerr := a.Requeue(ctx, userID, workspaceID, sessionID, held); rerr != nil {
				return "", errors.Join(err, rerr)
			}
		}
		return "", err
	}
	a.logger.Warn("pi stop: the agent process did not complete the abort within the bound — killing it",
		zap.String("session", sessionID), zap.Duration("bound", bound), zap.Int("drained", len(held)), zap.Error(err))
	return a.killAndRestore(ctx, killer, userID, workspaceID, sessionID, held, requeue, err)
}

// escalatable reports whether a failed cooperative abort is the
// unresponsive-child class the kill answers: not an attach failure, not
// a session that is gone, and not the caller giving up.
func escalatable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var ae *attachError
	if errors.As(err, &ae) {
		return false
	}
	return !errors.Is(err, agent.ErrSessionNotFound)
}

// killAndRestore kills the child and hands the drained messages to the
// fresh one. The kill and the restore run detached from the caller's
// context: a stop whose caller gave up mid-kill must still finish it.
func (a *Adapter) killAndRestore(ctx context.Context, killer ChildKiller, userID, workspaceID, sessionID string, held []string, requeue bool, cause error) (AbortOutcome, error) {
	kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopKillBudget)
	kerr := killer.KillSession(kctx, userID, workspaceID, sessionID)
	cancel()
	if kerr != nil {
		err := fmt.Errorf("pi stop: killing the agent process failed: %w", kerr)
		if cause != nil {
			err = fmt.Errorf("pi stop: the abort did not complete (%v) and killing the agent process failed: %w", cause, kerr)
		}
		if requeue {
			if rerr := a.Requeue(ctx, userID, workspaceID, sessionID, held); rerr != nil {
				return "", errors.Join(err, rerr)
			}
		}
		return "", err
	}
	a.logger.Info("pi stop: agent process killed; the next command starts a fresh one from the session file",
		zap.String("session", sessionID), zap.Int("requeue", len(held)))
	if requeue {
		if rerr := a.Requeue(ctx, userID, workspaceID, sessionID, held); rerr != nil {
			return AbortOutcomeKilled, rerr
		}
	}
	return AbortOutcomeKilled, nil
}

// bestEffortDrain is one bounded clear_queue (a forced stop's attempt
// to carry a healthy child's queue across the kill). Failure drains
// nothing; ledger-backed messages are re-delivered by their held rows.
func (a *Adapter) bestEffortDrain(ctx context.Context, userID, workspaceID, sessionID string) []string {
	c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
	if err != nil {
		return nil
	}
	held, err := a.drainQueue(ctx, c)
	if err != nil {
		a.logger.Warn("pi forced stop: clear_queue before the kill failed; ledger-backed messages are re-delivered by their held rows",
			zap.String("session", sessionID), zap.Error(err))
		return nil
	}
	return held
}

// awaitIdle confirms the aborted turn reached idle, polling until the
// context's bound. With a SessionBusyReader transport the verdict is the
// bridge aggregator's (no child RPC); otherwise get_state's isStreaming.
// A read that errors without the bound passing proves nothing either
// way and is accepted (the abort itself answered); only an unanswered
// read, or a turn still running at the bound, fails the abort.
func (a *Adapter) awaitIdle(ctx context.Context, userID, workspaceID, sessionID string) error {
	busy := func() (bool, error) {
		if r, ok := a.transport.(SessionBusyReader); ok {
			return r.SessionBusy(ctx, userID, workspaceID, sessionID)
		}
		c, err := a.transport.Session(ctx, userID, workspaceID, sessionID)
		if err != nil {
			return false, err
		}
		st, err := a.state(ctx, c)
		if err != nil {
			return false, err
		}
		return st.IsStreaming, nil
	}
	for {
		running, err := busy()
		switch {
		case err != nil && ctx.Err() != nil:
			return fmt.Errorf("pi abort: idle check unanswered: %w", err)
		case err != nil:
			return nil
		case !running:
			return nil
		}
		select {
		case <-ctx.Done():
			return errTurnStillRunning
		case <-time.After(idlePollInterval):
		}
	}
}
