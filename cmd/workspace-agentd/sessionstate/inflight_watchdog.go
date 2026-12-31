// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstate

import (
	"context"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
)

// inflight_watchdog.go — #2761: the in-flight stall watchdog.
//
// The 2026-12-31 incident (workspace 43b2d0f4, a pi session): a turn
// went in flight and never resolved. The queued user messages stayed
// LEDGERED here and pending in the outbox, blocked behind the turn, and
// nothing retried them. The #2045 admission canary never fired: it
// counts admission failures, and a delivery blocked behind a live turn
// never attempts. The wedge lasted until the user pressed Stop.
//
// Two signals declare a wedge suspect for an in-flight session (busy,
// or holding in-flight parts; never one parked on a pending ask, which
// waits on the user):
//
//   - event_silence: the harness emitted no event for the session for
//     InFlightStallBound (default 10m, LLMSAFESPACES_INFLIGHT_STALL_BOUND
//     in seconds). A tool part in flight that declared a deadline still
//     in the future exempts the session (the tool's own contract governs
//     until then); a tool in flight with no declared deadline stretches
//     the bound by inFlightToolSilenceFactor (a quiet build is not a
//     wedge for the first half hour).
//   - blocked_starvation: the session's oldest LEDGERED delivery (a
//     queued message blocked behind the turn) is older than
//     BlockedStarvationBound (default 10m,
//     LLMSAFESPACES_BLOCKED_STARVATION_BOUND in seconds) AND the turn
//     made no progress for the same stall bound. Progress is any harness
//     event other than a session status/update frame, so a child that
//     only re-emits status heartbeats is caught even though it is never
//     silent.
//
// The recovery ladder is #2045's, interrupt first:
//
//  1. abort the turn (the harness interrupt through the Actor, the same
//     path a user's Stop takes; on pi the abort clears the live
//     registry and the held messages deliver — #2745's requeue and the
//     ledger's exactly-once admission apply unchanged);
//  2. if the session is still wedged InFlightAbortGrace after a landed
//     abort (or every abort attempt failed), the pass reports it in
//     Escalate and the wiring requests ONE supervised restart through
//     the #2045 seam (its storm guard bounds restarts per workspace).
//     Re-escalation within one episode waits inFlightEscalateEvery.
//
// The protocol is model-checked in spec/tla/InFlightStall.tla (queue
// drain liveness; a stopped turn is never resumed).
//
// The user's Stop is respected: the watchdog only ever stops (a latched
// user stop fires its own abort the moment its turn goes live, so the
// two never disagree), every watchdog abort stamps the session's stop
// hold so neither harness's auto-resume re-prompts the turn the
// watchdog stopped, and an existing user stop hold is never cleared.
// The watchdog itself never prompts.

// Wedge signals (metric label values).
const (
	WedgeSignalEventSilence      = "event_silence"
	WedgeSignalBlockedStarvation = "blocked_starvation"
)

// Watchdog tunables (vars so tests can shorten them).
var (
	// InFlightStallBoundDefault is the event-silence bound.
	InFlightStallBoundDefault = 10 * time.Minute
	// BlockedStarvationBoundDefault bounds the oldest blocked delivery.
	BlockedStarvationBoundDefault = 10 * time.Minute
	// InFlightAbortGrace is how long a landed abort gets to clear the
	// wedge before the ladder escalates to the supervised restart.
	InFlightAbortGrace = 2 * time.Minute
	// inFlightEscalateEvery spaces re-escalations within one episode.
	inFlightEscalateEvery = 30 * time.Minute
	// inFlightToolSilenceFactor stretches the bounds while a tool part
	// with no declared deadline is in flight.
	inFlightToolSilenceFactor = 3
	// inFlightAbortBudget bounds one watchdog abort.
	inFlightAbortBudget = 30 * time.Second
	// inFlightAbortAttempts bounds the aborts per episode before the
	// ladder escalates without waiting for the grace.
	inFlightAbortAttempts = 3
	// turnDurationBuffer bounds the completed-turn durations held for
	// the metrics bridge between scrapes.
	turnDurationBuffer = 1024
)

func envSeconds(name string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	secs, err := strconv.Atoi(v)
	if err != nil || secs <= 0 {
		return def
	}
	return time.Duration(secs) * time.Second
}

// wedgeEpisode is one session's ladder state for one turn.
type wedgeEpisode struct {
	turnID        int64
	signal        string
	declaredAt    time.Time
	abortAttempts int
	abortLanded   bool
	lastAbortAt   time.Time
	escalatedAt   time.Time
}

// WedgeSuspect names one session declared this pass.
type WedgeSuspect struct {
	SessionID string
	Signal    string
	// Silence is the harness event silence at declaration; BlockedFor is
	// the oldest blocked delivery's age (zero when none).
	Silence    time.Duration
	BlockedFor time.Duration
}

// InFlightWedgeStats is one watchdog pass's outcome.
type InFlightWedgeStats struct {
	// Declared are the sessions newly declared wedge suspects.
	Declared []WedgeSuspect
	// Aborted / AbortFailures count this pass's ladder aborts.
	Aborted       int
	AbortFailures int
	// Escalate lists the sessions the abort did not clear: the caller
	// requests the supervised restart (#2045 seam) for them.
	Escalate []string
}

// TurnStall is one in-flight session's watchdog view (statusz).
type TurnStall struct {
	TurnStartedAt time.Time
	LastEventAt   time.Time
	// OldestBlockedAt is the oldest blocked delivery's first ledger
	// stamp (zero when nothing is blocked).
	OldestBlockedAt time.Time
	// Suspect is the active wedge signal ("" when none).
	Suspect string
}

// inFlightBounds resolves the effective bounds.
func (a *Authority) inFlightBounds() (stall, starvation time.Duration) {
	stall, starvation = a.cfg.InFlightStallBound, a.cfg.BlockedStarvationBound
	if stall <= 0 {
		stall = InFlightStallBoundDefault
	}
	if starvation <= 0 {
		starvation = BlockedStarvationBoundDefault
	}
	return stall, starvation
}

// inFlightLocked reports whether the session holds a turn the watchdog
// may judge: busy or holding in-flight parts, not errored, and not
// parked on an ask (that turn waits on the user). a.mu held.
func inFlightLocked(rec *sessionRecord) bool {
	if rec == nil || rec.status == abiv1.SessionStatus_SESSION_STATUS_ERROR {
		return false
	}
	if len(rec.pending) > 0 {
		return false
	}
	return rec.busy || len(rec.inFly) > 0
}

// declaredToolDeadlinePending reports a tool part in flight whose
// declared deadline is still ahead. a.mu held.
func declaredToolDeadlinePending(rec *sessionRecord, now time.Time) bool {
	for _, dl := range rec.toolDeadlines {
		if dl.After(now) {
			return true
		}
	}
	return false
}

// turnAnchor is the start of the session's current turn as the fold
// knows it (the harness-attested rising edge, else the last busy mark).
func turnAnchor(rec *sessionRecord) time.Time {
	if !rec.turnStartedAt.IsZero() {
		return rec.turnStartedAt
	}
	return rec.busySince
}

// wedgeSignalLocked evaluates the two signals for one in-flight
// session. a.mu held.
func wedgeSignalLocked(rec *sessionRecord, now time.Time, stall, starvation time.Duration, blockedAt time.Time) (signal string, silence, blockedFor time.Duration) {
	if declaredToolDeadlinePending(rec, now) {
		return "", 0, 0
	}
	bound := stall
	if toolInFlight(rec) {
		bound *= time.Duration(inFlightToolSilenceFactor)
	}
	lastEvent := rec.lastFrameAt
	if lastEvent.IsZero() {
		lastEvent = turnAnchor(rec)
	}
	if lastEvent.IsZero() {
		return "", 0, 0 // no measurement — never a verdict
	}
	silence = now.Sub(lastEvent)
	if !blockedAt.IsZero() {
		blockedFor = now.Sub(blockedAt)
	}
	if silence > bound {
		return WedgeSignalEventSilence, silence, blockedFor
	}
	lastProgress := rec.lastProgressAt
	if anchor := turnAnchor(rec); lastProgress.IsZero() || anchor.After(lastProgress) {
		lastProgress = anchor
	}
	if blockedFor > starvation && !lastProgress.IsZero() && now.Sub(lastProgress) > bound {
		return WedgeSignalBlockedStarvation, silence, blockedFor
	}
	return "", silence, blockedFor
}

// CheckInFlightWedges runs one watchdog pass (the sessionstate
// watchdog loop's cadence): declare suspects, run the ladder's aborts
// synchronously (each bounded by inFlightAbortBudget), and report the
// sessions to escalate. Never prompts.
func (a *Authority) CheckInFlightWedges(ctx context.Context) InFlightWedgeStats {
	var stats InFlightWedgeStats
	var blocked map[string]time.Time
	if a.ledger != nil {
		blocked = a.ledger.oldestLedgeredBySession()
	}
	stall, starvation := a.inFlightBounds()
	now := a.presenceClock()

	type abortReq struct {
		sid  string
		turn int64
	}
	var aborts []abortReq

	a.mu.Lock()
	if a.wedges == nil {
		a.wedges = map[string]*wedgeEpisode{}
	}
	var maxSilence, oldestBlocked time.Duration
	for sid, rec := range a.sessions {
		if !inFlightLocked(rec) {
			delete(a.wedges, sid)
			continue
		}
		signal, silence, blockedFor := wedgeSignalLocked(rec, now, stall, starvation, blocked[sid])
		if silence > maxSilence {
			maxSilence = silence
		}
		if blockedFor > oldestBlocked {
			oldestBlocked = blockedFor
		}
		if signal == "" {
			delete(a.wedges, sid)
			continue
		}
		ep := a.wedges[sid]
		if ep == nil || ep.turnID != rec.turnID {
			ep = &wedgeEpisode{turnID: rec.turnID, signal: signal, declaredAt: now}
			a.wedges[sid] = ep
			if a.wedgeSuspects == nil {
				a.wedgeSuspects = map[string]int64{}
			}
			a.wedgeSuspects[signal]++
			stats.Declared = append(stats.Declared, WedgeSuspect{SessionID: sid, Signal: signal, Silence: silence, BlockedFor: blockedFor})
		}
		switch {
		case !ep.abortLanded && ep.abortAttempts < inFlightAbortAttempts && a.cfg.Actor != nil:
			ep.abortAttempts++
			ep.lastAbortAt = now
			aborts = append(aborts, abortReq{sid: sid, turn: rec.turnID})
		case now.Sub(ep.lastAbortAt) >= InFlightAbortGrace || (!ep.abortLanded && ep.abortAttempts >= inFlightAbortAttempts) || a.cfg.Actor == nil:
			if ep.escalatedAt.IsZero() || now.Sub(ep.escalatedAt) >= inFlightEscalateEvery {
				ep.escalatedAt = now
				a.wedgeEscalations++
				stats.Escalate = append(stats.Escalate, sid)
				// The restart cuts the wedged turn: re-stamp the stop hold
				// (a send since the abort cleared it) so auto-resume does
				// not re-prompt it (InFlightStall.tla NeverResumeStoppedTurn).
				a.stampSystemStopLocked(sid)
			}
		}
	}
	a.maxInFlightSilence = maxSilence
	a.oldestBlockedDelivery = oldestBlocked
	a.mu.Unlock()

	for _, d := range stats.Declared {
		a.logger.Warn("sessionstate: in-flight turn declared a wedge suspect — running the recovery ladder (interrupt first)",
			zap.String("session", d.SessionID), zap.String("signal", d.Signal),
			zap.Duration("eventSilence", d.Silence), zap.Duration("oldestBlocked", d.BlockedFor))
	}
	for _, r := range aborts {
		landed, err := a.wedgeAbort(ctx, r.sid, r.turn)
		if err != nil {
			stats.AbortFailures++
			a.logger.Warn("sessionstate: in-flight watchdog abort failed — retried next pass, then escalated",
				zap.String("session", r.sid), zap.Error(err))
			continue
		}
		if landed {
			stats.Aborted++
		}
	}
	sort.Strings(stats.Escalate)
	if len(stats.Escalate) > 0 {
		a.logger.Warn("sessionstate: in-flight wedge survived the abort — escalating to the supervised restart",
			zap.Strings("sessions", stats.Escalate))
	}
	return stats
}

// wedgeAbort fires the ladder's interrupt for one session: re-checked
// against the turn the pass judged (a turn that ended or was replaced
// meanwhile is never aborted), then the harness abort through the Actor
// (unconditional, like Force Stop — the session admission lock may be
// held by the very admission the wedged turn blocks). A landed abort
// stamps the session's stop hold: auto-resume must not re-prompt the
// turn the watchdog stopped.
func (a *Authority) wedgeAbort(ctx context.Context, sid string, turn int64) (bool, error) {
	a.mu.Lock()
	rec := a.sessions[sid]
	if !inFlightLocked(rec) || rec.turnID != turn {
		delete(a.wedges, sid)
		a.mu.Unlock()
		return false, nil
	}
	a.mu.Unlock()
	actx, cancel := context.WithTimeout(ctx, inFlightAbortBudget)
	defer cancel()
	_, err := a.cfg.Actor.Act(actx, sid, &abiv1.ActionRequest{
		SessionId: sid,
		Action: &abiv1.ActionRequest_Interrupt{Interrupt: &abiv1.InterruptAction{
			Reason: abiv1.InterruptReason_INTERRUPT_REASON_SYSTEM_STUCK_INPUT, IfTurnSeq: &turn,
		}},
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.wedgeAbortFails++
		return false, err
	}
	a.wedgeAborts++
	if ep := a.wedges[sid]; ep != nil && ep.turnID == turn {
		ep.abortLanded = true
	}
	a.stampSystemStopLocked(sid)
	return true, nil
}

// stampSystemStopLocked stamps the session's stop hold for a watchdog
// stop (a user's recent stop keeps its attribution). a.mu held.
func (a *Authority) stampSystemStopLocked(sid string) {
	st := a.stopIntentLocked(sid)
	now := stopIntentClock()
	userStopped := !st.stoppedAt.IsZero() && !st.bySystem && now.Sub(st.stoppedAt) < UserStopResumeWindow
	st.stoppedAt = now
	st.suppressLogged = false
	st.bySystem = !userStopped
}

// TurnStalls reports every in-flight session's watchdog view (statusz:
// the API's /queue turnStartedAt + blocking reason).
func (a *Authority) TurnStalls() map[string]TurnStall {
	if a == nil {
		return nil
	}
	var blocked map[string]time.Time
	if a.ledger != nil {
		blocked = a.ledger.oldestLedgeredBySession()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]TurnStall{}
	for sid, rec := range a.sessions {
		if !inFlightLocked(rec) {
			continue
		}
		ts := TurnStall{TurnStartedAt: turnAnchor(rec), LastEventAt: rec.lastFrameAt, OldestBlockedAt: blocked[sid]}
		if ep := a.wedges[sid]; ep != nil && ep.turnID == rec.turnID {
			ts.Suspect = ep.signal
		}
		out[sid] = ts
	}
	return out
}

// DrainTurnDurations hands the completed turns' in-flight durations
// collected since the last drain to the metrics bridge (the module is
// prometheus-free).
func (a *Authority) DrainTurnDurations() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.turnDurations
	a.turnDurations = nil
	return out
}

// noteTurnEndedLocked records a harness-attested turn end's in-flight
// duration (bounded buffer: the oldest drop if nobody drains). a.mu
// held.
func (a *Authority) noteTurnEndedLocked(rec *sessionRecord) {
	start := turnAnchor(rec)
	if start.IsZero() {
		return
	}
	d := a.presenceClock().Sub(start)
	if d < 0 {
		return
	}
	if len(a.turnDurations) >= turnDurationBuffer {
		a.turnDurations = a.turnDurations[1:]
	}
	a.turnDurations = append(a.turnDurations, d)
	rec.turnStartedAt = time.Time{}
}

// noteHarnessActivityLocked stamps the watchdog's clocks for one
// harness-attested event: the turn's start on the busy rising edge and
// the progress clock on any non-status event. a.mu held.
func (a *Authority) noteHarnessActivityLocked(rec *sessionRecord, evt *abiv1.Event, wasBusy bool) {
	now := a.presenceClock()
	if !wasBusy && rec.busy {
		rec.turnStartedAt = now
		rec.lastProgressAt = now
	}
	switch evt.GetType() {
	case abiv1.EventType_EVENT_TYPE_SESSION_STATUS, abiv1.EventType_EVENT_TYPE_SESSION_UPDATED:
	default:
		rec.lastProgressAt = now
	}
}
