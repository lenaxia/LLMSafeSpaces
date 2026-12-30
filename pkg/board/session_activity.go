// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// session_activity.go — the wedge verdict's session-activity veto (the
// 2026-12-27 incident).
//
// THE INCIDENT. Three board workers were failed by the reconciler's
// wedge verdict while they were executing tool calls: the pod was
// CPU-starved (2 cores at 100%, memory at 98%), a single golangci-lint
// package run took ~12 minutes, and the workers' sessions were running
// shell steps up to the second the wedge's post-commit abort
// interrupted them. One had already pushed its PR.
//
// THE SIGNAL THE VERDICT KEYED ON. The wedge path never consulted the
// session. Its eligibility came from the BOARD progress clock:
//
//   - the victims scan (reconciler.go, rc1Reclaims) computes
//     progressLapsed := last_progress_at < now() − HeartbeatLapseThreshold
//     (EngineConfig.HeartbeatLapseThreshold, default 90m — board.go).
//     last_progress_at is written ONLY by the claim mint and the
//     worker's stage transitions (stage.go) — never by tool activity,
//     never by a heartbeat (#2043/#2044) — so a worker that stays in
//     in_progress for 90 minutes is progress-lapsed however busy it is;
//   - decideVictimV2's #2043 lapse arm then ZEROES the session's busy /
//     movement evidence, and decideVictimV3's busy belt refuses on
//     !v.progressLapsed — the busy session falls to the quiet arms;
//   - the quiet arms send the sentinel; the worker is mid-turn (a
//     single long agentic turn), so it cannot answer before the
//     measure window (NudgeMeasureWindow, 10m) closes, and the next
//     sweep lands ladderWedge: failed, failure_count+1, the session
//     aborted and archived.
//
// The arithmetic matches the incident to the sweep: claim 04:14:28 →
// lease 04:59:28 (busy-belt deferral) → 05:44:28 (+90m: progress
// lapsed, belt refused, nudge) → +10m measure window → wedge at
// 05:55:28.
//
// THE FIX. A wedge verdict is VETOED when the platform's own session
// signals say the holder is actively executing:
//
//   - a worker-activity frame (MESSAGE_*/PART_* — streamed tokens,
//     tool-call parts) inside SessionActivityWindow (default 10m), from
//     the liveness hub's worker wall-clock index (AssigneeQuietSource,
//     #2047 — the same QuietSeconds the board read edge shows) or the
//     presence row's last_frame_at; or
//   - the derived-busy truth (mid-turn: streaming or a tool call in
//     flight — BusySeconds) while the busy worker's frame silence is
//     inside SessionBusyQuietBound (default 60m — a single tool call
//     may legitimately run that long; a busy bit latched past it is
//     not trusted).
//
// Vetoed verdicts never kill. Below the busy cap (boardBusyRenewCap)
// the row takes the R4-shaped deferral (source=session_active —
// renew-in-place, audited, the sentinel slot survives so the worker's
// answer at its turn boundary still lands); at the cap (or the #2044
// no-advance cap) the row escalates to the owner question
// (pending_origin=stuck_turn, the claim HELD) — activity without board
// progress is an owner decision, never a silent kill and never a
// silent forever-renewal (the #2043 orbit stays closed).
//
// DETECTION IS KEPT. The veto needs POSITIVE, time-bounded evidence:
// an idle session (no frame inside the window, not busy), a tool-silent
// busy bit past the bound, a dead presence row, a deleted session
// (the hub answers unknown), or no consultable source at all — each
// leaves the wedge verdict exactly as before. The hub's answer is
// in-memory (no I/O beyond one batched identity resolve) and is asked
// only for rows the ladder already decided to wedge.

import (
	"context"
	"fmt"
	"time"
)

// Session-activity veto defaults (EngineConfig knobs; zero = default).
const (
	// SessionActivityWindowDefault: a worker-activity frame younger than
	// this is live execution. 10m = the nudge measure window: the wedge
	// lands ≥ one window after the sentinel, so a session that went
	// idle at (or before) the nudge is always older than the window by
	// the time the verdict is evaluated.
	SessionActivityWindowDefault = 10 * time.Minute
	// SessionBusyQuietBoundDefault bounds a frame-silent busy worker (a
	// tool call in flight): 60m covers the longest observed tool call
	// on a starved pod (the shell tool's own 30m ceiling, doubled),
	// while a latched busy bit on a dead stream ages out.
	SessionBusyQuietBoundDefault = 60 * time.Minute
)

// RenewSourceSessionActive is the deferral source for a vetoed wedge
// (the 2026-12-27 fix): the session was actively executing.
const RenewSourceSessionActive = "session_active"

func (c EngineConfig) sessionActivityWindowOrDefault() time.Duration {
	if c.SessionActivityWindow <= 0 {
		return SessionActivityWindowDefault
	}
	return c.SessionActivityWindow
}

func (c EngineConfig) sessionBusyQuietBoundOrDefault() time.Duration {
	if c.SessionBusyQuietBound <= 0 {
		return SessionBusyQuietBoundDefault
	}
	return c.SessionBusyQuietBound
}

// SessionActivity is the classifier's verdict for one holder session.
type SessionActivity struct {
	// Active: the platform observed the session executing inside the
	// bounds — the wedge verdict is vetoed.
	Active bool
	// Evidence names the signal (active) or the reason no signal held
	// (inactive) — the audit prose.
	Evidence string
}

// ClassifySessionActivity is the pure classifier (no I/O). quiet is the
// liveness hub's answer for the holder (nil = no answer / no source);
// row is the holder's presence row (nil = none). window and busyBound
// are the EngineConfig bounds (already defaulted).
//
// Order: a dead authority-class presence row is never active (the pod
// is gone); then fresh frames (presence last_frame_at, then the hub's
// quiet clock); then the derived-busy truth bounded by busyBound — which
// an authority-class row publishing idle vetoes (the #2132 rule: the
// published truth beats a busy map that may be latched).
func ClassifySessionActivity(now time.Time, window, busyBound time.Duration, quiet *AssigneeQuietAnswer, row *PresenceRow) SessionActivity {
	if row != nil && row.Authority && row.State == PresenceStateDead {
		return SessionActivity{Evidence: "presence row dead (the session is gone)"}
	}
	if row != nil && row.State != PresenceStateDead && row.LastFrameAt != nil {
		if age := now.Sub(*row.LastFrameAt); age <= window {
			return SessionActivity{Active: true, Evidence: fmt.Sprintf(
				"presence last frame %s ago (inside the %s activity window)", nonNeg(age), window)}
		}
	}
	if quiet != nil && quiet.QuietSeconds != nil {
		age := time.Duration(*quiet.QuietSeconds) * time.Second
		if age <= window {
			return SessionActivity{Active: true, Evidence: fmt.Sprintf(
				"worker-activity frame %s ago (inside the %s activity window)", nonNeg(age), window)}
		}
	}
	if quiet != nil && quiet.BusySeconds != nil {
		silent := time.Duration(*quiet.BusySeconds) * time.Second
		vetoed := row != nil && row.Authority && row.EffectiveState == PresenceStateIdle
		switch {
		case vetoed:
			// fall through to inactive: the published idle row wins
		case silent <= busyBound:
			return SessionActivity{Active: true, Evidence: fmt.Sprintf(
				"session mid-turn (busy: a tool call in flight), frame-silent %s (inside the %s busy bound)", nonNeg(silent), busyBound)}
		}
	}
	switch {
	case quiet == nil && row == nil:
		return SessionActivity{Evidence: "no session-activity signal available"}
	case quiet != nil && quiet.QuietSeconds == nil && row == nil:
		return SessionActivity{Evidence: "session activity unknown (never observed / deleted)"}
	default:
		return SessionActivity{Evidence: fmt.Sprintf(
			"session idle: no worker-activity frame inside %s and not busy inside %s", window, busyBound)}
	}
}

func nonNeg(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	return d.Round(time.Second)
}

// sessionActivityFor consults the platform's session signals for one
// victim: the liveness hub's quiet/busy answer (one batched in-memory
// read) plus the presence row the caller already holds.
func (s *Service) sessionActivityFor(ctx context.Context, v victim, row *PresenceRow) SessionActivity {
	var quiet *AssigneeQuietAnswer
	if s.quietSrc != nil && v.assignee != "" {
		if ans, ok := s.quietSrc.AssigneeQuiet(ctx, []string{v.assignee})[v.assignee]; ok {
			quiet = &ans
		}
	}
	return ClassifySessionActivity(time.Now().UTC(),
		s.cfg.sessionActivityWindowOrDefault(), s.cfg.sessionBusyQuietBoundOrDefault(), quiet, row)
}

// composeActiveSessionWaitReason dresses the at-cap escalation of a
// vetoed wedge: the session is executing but the board has seen no
// progress — the owner's call, the claim held.
func composeActiveSessionWaitReason(evidence string, sinceProgress *time.Duration) string {
	progress := "no board progress recorded"
	if sinceProgress != nil {
		progress = "no board progress for " + nonNeg(*sinceProgress).String()
	}
	return "stuck turn: the wedge verdict was vetoed — " + evidence + ", but " + progress +
		" and the session-activity hold is exhausted; activity-without-progress is an owner question; decide (keep waiting, nudge, or release the claim)"
}

// vetoWedgeOnSessionActivity is the post-decision veto both ladder
// graphs share: a victim the decision arm sentenced to ladderWedge is
// re-examined against the platform's session signals; an actively
// executing session is deferred (below the cap) or escalated to the
// owner (at the cap) — never wedged. Every other decision passes
// through untouched.
func (s *Service) vetoWedgeOnSessionActivity(ctx context.Context, p *ladderPass, v victim, row *PresenceRow) {
	if p.decisions[v.id] != ladderWedge {
		return
	}
	act := s.sessionActivityFor(ctx, v, row)
	if !act.Active {
		ladderWedgeActivityChecks.WithLabelValues("idle").Inc()
		return
	}
	noAdvAtCap, _ := noAdvanceAtCap(s.cfg.NoAdvanceHeartbeatCap, v.noAdvance, v.noEpochMotion)
	delete(p.wedgeEvidence, v.id)
	if v.busyRenews < boardBusyRenewCap && !noAdvAtCap {
		ladderWedgeActivityChecks.WithLabelValues("deferred").Inc()
		p.decisions[v.id] = ladderDefer
		p.renewSource[v.id] = RenewSourceSessionActive
		p.busyOnlyRenew[v.id] = true // the hold counts busy_renews: the cap bounds it
		p.activityEvidence[v.id] = act.Evidence
		return
	}
	ladderWedgeActivityChecks.WithLabelValues("escalated").Inc()
	var since *time.Duration
	if v.lastProgress != nil {
		d := time.Since(*v.lastProgress)
		since = &d
	}
	p.decisions[v.id] = ladderEscalate
	p.escalateOrigin[v.id] = PendingOriginStuckTurn
	p.escalateReason[v.id] = composeActiveSessionWaitReason(act.Evidence, since)
}
