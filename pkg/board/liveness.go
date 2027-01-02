// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import "context"

// AssigneeLivenessSource is the seamless lease's harness-agnostic
// observation seam (reports/specs/seamless-lease-design.md,
// owner-approved 2026-10-28).
//
// The engine NEVER imports harness internals: everything it knows about an
// assignee session's state arrives through AssigneeLivenessSource, an
// injectable seam in the turnEvidence/WorkerMessenger house pattern — Nil
// = inert, and every engine guarantee holds at Nil (the existing suite
// passes unchanged; that inert contract is pinned).
//
// Three facts per session, deliberately POOR (poverty is the portability):
//
//   - MovedSinceLastSweep: the harness observed the session do ANYTHING
//     since the previous observation of this row. A same-source delta —
//     never a wall-clock recency comparison, which is skew-fragile (a
//     cached observation or a 90s clock offset would renew dead workers).
//     #2130 (owner ruling 2026-12-03): while the row carries a live
//     sentinel (the ordinal question below is armed), the movement fact
//     is the REACTION class only — a delivered nudge auto-starts the
//     claimant's turn, and that turn's own message-only events are the
//     harness's echo, not the worker; message-only non-response reaches
//     the quiet arms on the first sentinel. Sources that cannot
//     classify reaction evidence report the general delta and accept
//     the (bounded) renewal orbit the pre-fix engine had.
//   - Exists: false = dead-evidence — the session provably no longer
//     exists (reaped, deleted). Absence of evidence NEVER decodes as
//     death: an unobservable session is no-evidence, and no-evidence
//     degrades to the honest wall-clock path, never a fast reclaim.
//   - EventsAfterNudge: the ordinal wedge query — did the worker
//     ANSWER after the transcript position of the message carrying the
//     row's latest nudge marker? Answered in the harness's totally
//     ordered event log; valid only when the row carries a nudge_id.
//     Position, not time: the sentinel exists precisely so no timestamp
//     is ever compared across processes. #2130: the answer requires
//     evidence beyond turn-start — a real tool call. A delivered nudge
//     auto-starts the claimant's turn (the platform's own delivery
//     emits turn-start events, the model streams reasoning and text
//     parts, the delivered message bumps any message counter), so
//     turn-start/message-only events are the harness answering itself,
//     never the worker: silence after a positioned sentinel — silence
//     of the ANSWERING kind, tool calls — is a machine wedge verdict,
//     not a heuristic. The 90m #2043 lapse arm remains the backstop
//     for sources that cannot classify beyond turn-start.
//
// The wedge predicate is THREE-legged (item 6 amendment): nudged ∧ no
// post-sentinel events ∧ no post-nudge HEARTBEAT ⇒ wedge. The
// heartbeat (board_heartbeat, the nudge-response channel) is a strong
// ALIVE signal OR'd in at EVERY rung — its arrival is recorded on the
// row at server clock (last_heartbeat_at), so a response later than
// nudged_at saves the worker whatever the observation seam reports. At
// the no-evidence rung (Nil source, degraded adapter, unindexed
// session) the heartbeat is the ONLY wedge detector: deliver-a-message
// + call-a-tool is the minimal harness capability — the
// harness-agnostic wedge floor.
//
// Call hygiene: implementations must be cheap (~2s budget per call — the
// reconciler sweeps on a cadence and stalls here stall reclaims GLOBALLY,
// which would break the honest-lapse property for every row). Failure to
// answer = no-evidence, loudly. K consecutive failures should
// circuit-break the source to inert until recovery — and the degraded
// state must be VISIBLE (a gauge/counter), because a silently dead source
// regresses the whole fleet to heartbeat semantics and the churn returns
// wearing a different hat.
//
// Wake capability is NOT per-session: board assignees are spawner-minted
// top-level sessions by construction (claims issue only to them — pinned),
// so "can the platform wake this session" is a wiring fact (source +
// messenger installed), not an observation.
type AssigneeLivenessSource interface {
	ObserveAssignees(ctx context.Context, sess SessionObservations) SessionObservationResults
}

// AssigneeRef is one row's observation request: the assignee session and,
// when the row carries a live nudge, the marker to anchor the ordinal
// query against ("" = skip the wedge arm).
type AssigneeRef struct {
	SessionID string
	NudgeID   string
}

// AssigneeObservation is the per-session answer. The zero value is the
// safest possible answer: no movement claimed, existence unknown, no
// post-nudge events claimed — the engine renews nothing and reclaims
// nothing on the strength of a zero value.
type AssigneeObservation struct {
	// Observed is false when the source could not answer for this
	// session at all (timeout, degraded, unknown session to THIS
	// harness — distinct from Exists=false, which is positive
	// dead-evidence).
	Observed bool
	// Degraded is the consult FAILURE typing (#2420 class 2, the
	// #2043/#2128 transport plane): the source could not answer because
	// of a transport/availability fault (relay stall, store stall, hub
	// backlog) — NOT an honest unknown-session absence. The two are
	// DIFFERENT facts and the ladder must never conflate them: unknown
	// (Observed=false, Degraded=false) is evidence-absence and takes
	// the quiet arms (#2047 fail-toward-silence, unchanged); degraded
	// is an ERROR, and routing it to the quiet arms reads the fault as
	// silence — a healthy mid-turn worker gets nudged, a
	// sentinel-carrying one can wedge on an unmeasurable consult. A
	// degraded answer routes the victim to the R4 defer posture
	// (renewSource=consult_degraded: lease held in place, no nudge, no
	// wedge, no attempt burn — re-decided next sweep with evidence
	// re-consulted), bounded by the #2043 progress-lapse arm and the
	// #2128 fresh-due-mark arm (a worker-anchored truth outranks the
	// fault — a lapsed row still takes its quiet arms, a fresh park
	// still gets its nudge this sweep). The zero value is INERT:
	// sources that never report degraded (NilLiveness, pre-#2420
	// adapters, fakes) take today's semantics unchanged.
	Degraded bool
	// MovedSinceLastSweep: renewal evidence (delta since the source's
	// previous answer for this session). After the #2040 movement
	// allowlist this is WORKER-ACTIVITY delta only (message/part
	// activity) — management frames (settles, reseeds, lease-state
	// transitions, input materializations, errors) never assert it.
	// #2130: while the row carries a live sentinel this is REACTION-class
	// delta only (tool calls) in the production source — the
	// auto-started turn's message-only frames are the harness's echo.
	MovedSinceLastSweep bool
	// MovedOpaque: the source observed a NON-worker-activity delta for
	// this session (the opaque class). It carries ZERO renewal
	// authority engine-side — quiet arms arm on the FIRST settle-only
	// evidence (a settle is never worker evidence; #2042 round-1
	// review). It is telemetry, not renewal input: the engine ignores
	// it for renewal. Unknown future frame types are opaque — never
	// invisible; their only cost is one wrongful nudge a healthy
	// worker answers.
	MovedOpaque bool
	// Exists: false = the session provably does not exist. Only
	// meaningful when Observed.
	Exists bool
	// EventsAfterNudge: any session events after the latest nudge
	// marker's transcript position. Only meaningful when NudgeMarkKnown
	// (see below) — an source that cannot see the marker must leave
	// BOTH false and say so.
	EventsAfterNudge bool
	// NudgeMarkKnown: the source holds the ordinal anchor for the row's
	// live nudge id — its EventsAfterNudge answer is a MEASUREMENT.
	// false means "this source never saw that sentinel" (a replica that
	// did not send it, a restarted process, an evicted mark): the
	// ordinal question is UNANSWERABLE, and the engine must never wedge
	// on an unmeasured silence — it re-nudges instead (a duplicate
	// sentinel is benign under latest-only; a wrongful wedge is not).
	NudgeMarkKnown bool
	// Busy: the harness reports the session MID-TURN (the #1574 derived
	// busy — streaming or an in-flight tool call, never a raw status
	// string). Busy ⇒ ALIVE at every OBSERVED rung of the ladder: a
	// session whose turn is still running is executing a tool call
	// (however long it sleeps inside it) and the wedge verdict must
	// NEVER kill it — the harness's own tool timebox bounds the turn,
	// and the queued nudge delivers the moment the turn ends (the
	// 2026-10-29 live-fire: three healthy workers died mid-`sleep`-poll
	// because a silent-but-busy turn is observationally identical to a
	// wedged one). Two boundaries, stated honestly: (1) the no-evidence
	// rung never consults Busy (unknown observation means unknown busy
	// — the heartbeat floor governs there); (2) the renewal arm
	// precedes dead-evidence, so a self-contradictory {Exists:false,
	// Busy:true} defensively RENEWS (unreachable via the production
	// adapter's deleted-row guard; the safe direction on a seam that
	// must never kill). The deferral is BOUNDED engine-side: after
	// boardBusyRenewCap consecutive busy-ONLY renewals (reconciler.go)
	// Busy evidence is exhausted for the claim epoch and the ladder
	// proceeds as if busy were false — a source latched busy-true
	// forever cannot hold a lease forever. The zero value (false) is
	// INERT: a source that cannot see busy state never blocks a
	// verdict — today's semantics, unchanged (the inert contract).
	Busy bool
}

// SessionObservations batches one sweep's questions: one call per sweep,
// not one round trip per row (the seam is the reconciler's hot path).
type SessionObservations struct {
	Refs []AssigneeRef
}

// SessionObservationResults is the batched answer keyed by session id.
type SessionObservationResults map[string]AssigneeObservation

// NilLiveness is the inert source: every question answered with the zero
// observation. The engine degrades honestly — with no nudge seam either,
// pure wall-clock lease + clean arbitration (today's semantics, correct,
// merely less seamless); with a nudge seam, the ladder still runs its
// nudge → heartbeat-or-wedge floor (the response channel needs no
// observation). Correctness never depends on integration depth.
type NilLiveness struct{}

func (NilLiveness) ObserveAssignees(_ context.Context, sess SessionObservations) SessionObservationResults {
	out := make(SessionObservationResults, len(sess.Refs))
	for _, ref := range sess.Refs {
		out[ref.SessionID] = AssigneeObservation{Observed: false}
	}
	return out
}

// NudgePayload is one lease-nudge sentinel: the id the engine minted and
// stored on the row (nudge_id — the ordinal anchor the next observation
// sweep's EventsAfterNudge answers against), the task it concerns, and
// the directive prose contract (item 6: RESPOND first via
// board_heartbeat, then continue working, advance the stage, or declare
// failure — never restart). The harness-side sender composes the
// agentmessage-v1 sentinel + the surgical prose and delivers through
// the session-message machinery.
type NudgePayload struct {
	NudgeID     string
	TaskShortID string
	TaskID      string
	// Reason attributes the nudge to the ladder arm that armed it (""
	// = the ordinary quiet path). The #2043 heartbeat-lapse arm stamps
	// NudgeReasonHeartbeatLapse so the harness-side sentinel — and any
	// bus projection of it — can say WHY the worker was asked, not just
	// that it was asked (the arm's always-on observability, per the
	// issue's "or the nudge payload carries it" arm).
	Reason string
}

// NudgeReasonHeartbeatLapse is the sentinel arm that armed this nudge:
// the worker-anchored progress clock is stale past
// HeartbeatLapseThreshold, so observation evidence was overridden and
// the quiet arms took the row. The worker's move is the same as any
// nudge (respond first, then continue/advance/fail), but the
// attribution distinguishes "you were quiet" from "you have not
// evidenced progress in N minutes" in every surface the payload feeds.
const NudgeReasonHeartbeatLapse = "heartbeat_lapse"

// NudgeReasonQuietWake is the quiet-threshold wake's arm attribution
// (the 2026-12-16 incident's turn-idle wake arm): the sentinel was
// armed because the
// claim holder's WORKER activity has been quiet past QuietWakeThreshold
// — a turn-idle worker between turns, INDEPENDENT of the lease TTL.
// The harness-side sentinel and any bus projection distinguish "your
// turn ended and the claim is idle — CONTINUE" (this reason, the
// between-turns wake) from the heartbeat-lapse arm's "you have not
// evidenced progress" shape.
const NudgeReasonQuietWake = "quiet_wake"

// NudgeSender delivers one sentinel nudge. An error means delivery
// could not be attempted (bounce/transport) — the engine then treats
// the nudge arm as unavailable this sweep and falls to wall-clock; a
// delivered-but-ignored nudge is NOT this function's concern (the
// ordinal sweep question answers it).
type NudgeSender func(ctx context.Context, sessionID string, p NudgePayload) error
