// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// lease_events.go — the seamless lease's observation plane (design
// 0072 S4): the ladder's DECISIONS — which rung renewed a lease, which
// evidence wedged a claim, which lapse re-queued a row — projected to
// an optional sink the app wiring points at the workspace event bus.
//
// The engine stays harness- and transport-agnostic (the same
// construction as NudgeSender): it reports WHAT it decided; the sink
// owns where the report goes. The nudge rung is deliberately absent —
// the app-side nudger IS the nudge publisher (design 0072 §9.3: it
// publishes lease.{task}.nudged onto the bus with a v1 point-to-point
// fallback, so a sentinel's bus event means its delivery is the
// consumer's, and a v1 send means the bus could not be trusted);
// emitting nudged here too would double-report every sentinel.
//
// Emissions are POST-COMMIT and fail-open by contract: the sink is
// observability, never a dependency — a sink failure logs at the sink
// and changes no board state. Sources and reasons are flat strings (a
// convention, not an enum — the bus vocabulary's rule): the launch set
// is pinned by the wiring tests and consumed by agentd's lease group.

import (
	"context"
	"log/slog"
)

// LeaseEvent kinds — the arm of lease.{task_id}.{kind} on the bus.
const (
	// LeaseEventRenewed: the ladder answered ALIVE at one of its rungs
	// and extended the lease (bus topic lease.{task}.renewed).
	LeaseEventRenewed = "renewed"
	// LeaseEventWedged: the sentinel was positioned in the session's
	// event order and nothing followed it — the machine verdict (bus
	// topic lease.{task}.wedge_verdict).
	LeaseEventWedged = "wedge_verdict"
	// LeaseEventReclaimed: the claim lapsed and the row was re-queued
	// (or escalated) — the reclaim the 2026-10-30 incident could not
	// see (bus topic lease.{task}.reclaimed).
	LeaseEventReclaimed = "reclaimed"
	// LeaseEventDeferred: the sweep decided to act on the row but the
	// RENEWAL PLANE could not carry it — the write's bounded retry
	// budget exhausted (#2420 class 2, the #2043/#2128 transport
	// plane) or the observation consult is faulted (typed degraded) —
	// so the victim is HELD: no write, no nudge, no wedge, no attempt
	// burn; the next sweep re-decides with evidence re-consulted. The
	// pre-fix shape was the silent drop: a faulted renewal write
	// aborted the whole sweep (a bare log line) and a faulted consult
	// read as evidence-absence, nudging healthy mid-turn workers. The
	// deferral makes the failure a DECISION — projected, counted,
	// audited — never a vanishing (bus topic lease.{task}.deferred).
	LeaseEventDeferred = "deferred"
)

// Renewal sources — WHICH rung answered alive (LeaseEventRenewed).
const (
	RenewSourceHeartbeat = "heartbeat_response"  // the worker answered the sentinel on the response channel
	RenewSourceMovement  = "movement"            // observed delta since last sweep (frame stream / index)
	RenewSourceReaction  = "post_nudge_reaction" // events landed after the sentinel
	RenewSourceBusy      = "busy_gate"           // derived-busy: mid-turn, silent but alive (the 2026-10-29 busy-gate; superseded by the belt below)
	// RenewSourceBusyBelt — 0073 lane 3, §4 busy row's rollout note
	// (red-team F8): the busy arm DEMOTED from the silent busy_gate
	// renewal to the R4-shaped BELT — a deferral (freeze-class write,
	// nudge slot survives, one audit row per cycle, busy_renews still
	// climbs to the boardBusyRenewCap bound). TEMPORARY by design:
	// this is the soak posture ("during the soak the busy arm stays as
	// a temporary, loudly-marked belt under R4"); the post-soak owner
	// review (lane 4) removes it and the busy map goes badge+#2047-only
	// (§2's end state). The belt is vetoed by an authority-class
	// presence row saying idle/dead (the published truth beats the
	// derived map — pin: #2132 verbatim).
	RenewSourceBusyBelt = "busy_belt"
	// RenewSourceChannelDown — 0073 §8.1, lane 3's stale-channel
	// re-route (the design review's amendment 1 on #2151): a victim
	// whose workspace's presence channel row is STALE (the publisher
	// stopped beating) takes the channel-down freeze — renew in place,
	// never a nudge it cannot answer, never a wedge on a worker it
	// cannot observe. Composes idempotently with lane 1's watchdog
	// (the same audit-event id scheme, the same source string): the
	// watchdog owns pre-expiry, this arm owns the between-ticks race.
	RenewSourceChannelDown = "channel_down"
	// RenewSourceSuspended: the workspace-suspension freeze (suspend.go)
	// — the workspace is Suspending/Suspended, the worker CANNOT answer,
	// so the claim is renewed without expiry evaluation (no attempt
	// burn; the 2026-11-13/14 incident class).
	RenewSourceSuspended = "workspace_suspended"
	// RenewSourceConsultDegraded (#2420 class 2): the observation
	// consult is FAULTED — the source could not answer because of a
	// transport/availability failure (typed by AssigneeObservation.
	// Degraded, distinct from an honest unknown-session absence). The
	// victim takes the defer posture: lease held in place, no nudge a
	// possibly-mid-turn worker cannot answer, no wedge on an
	// unmeasurable consult, no attempt burn — re-decided next sweep.
	// Bounded by the #2043 progress-lapse arm (a worker silent past
	// HeartbeatLapseThreshold takes the quiet arms whatever the
	// consult's state) and the #2128 fresh-due-mark arm (a fresh park
	// still gets its nudge this sweep) — the fault never overrides a
	// landed worker-anchored truth.
	RenewSourceConsultDegraded = "consult_degraded"
)

// Deferral reasons — WHY the decision was held (LeaseEventDeferred).
const (
	// LeaseReasonRenewalExhausted: the renewal-plane write's bounded
	// retry budget (RenewalWriteAttempts × RenewalWriteRetryBackoff)
	// exhausted — the row is untouched and re-decided next sweep.
	LeaseReasonRenewalExhausted = "renewal_write_exhausted"
	// LeaseReasonConsultDegraded: the observation consult is faulted
	// (typed degraded) — the quiet arms would read the fault as
	// evidence-absence, so the row is held instead.
	LeaseReasonConsultDegraded = "consult_degraded"
)

// Reclaim reasons — WHY the claim was re-queued (LeaseEventReclaimed).
const (
	ReclaimReasonLapse          = "lease_lapse"            // quiet past the sentinel's measurement window
	ReclaimReasonDeadEvidence   = "dead_evidence"          // the session row is soft-deleted — provably gone
	ReclaimReasonDeliveryFailed = "nudge_delivery_failed"  // the sentinel could not be attempted; honest wall-clock path
	ReclaimReasonNoAssignee     = "lapse_no_assignee"      // no identity to observe or nudge: the wall-clock path
	ReclaimReasonPersonaLapse   = "persona_lapse"          // stage-persona (in_review) lease lapse
	ReclaimReasonPersonaCleared = "persona_config_cleared" // persona config removed mid-flight; claim converged away
	// The claim-ledger integrity ruling (the 2026-12-14 finding): a live
	// claim whose owning session does not resolve in the session index is
	// a PHANTOM — reaped (lapsed) rather than left blocking the real
	// worker for a lease lifetime (phantom_reap.go).
	ReclaimReasonPhantomOwner = "phantom_owner_unresolved"
	// The chain reconcile (resume_reconcile.go, the 2026-12-15 dispatch
	// starvation): a live claim whose owning session shows NO
	// live-process evidence — a stale lease holder the session-index
	// existence vouch wrongly protected (the #2356 reap generalized off
	// the existence check). Distinct from phantom_owner_unresolved: the
	// session RESOLVES in the index; what is missing is the
	// lease→session→claim-token chain.
	ReclaimReasonStaleLease = "stale_lease_owner"
	// S5: the DEPOSED directive's manager-accelerated reclaim (depose.go)
	// — the salvage-handoff reclaim; the pointer rides the row, the
	// event tells the lease plane WHICH claim went away and why.
	ReclaimReasonDeposed = "deposed"
	// #2100-R3: the PAUSED-row lapse (pause.go's documented LAPSE-not-
	// freeze accounting) — a paused row is exempt from the ladder's
	// arms, so its expiry lapses it straight to backlog where the
	// paused flag parks it. Distinct from lease_lapse: the row was
	// never asked whether it was alive (PAUSE MUST PAUSE).
	ReclaimReasonPausedLapse = "paused_lapse"
	// tsk-salted-hurdle-covers: a reviewer claim that ALREADY ANSWERED
	// with a recorded-but-refused verdict (applied=false) ended by a
	// reaper arm WITHOUT a strike (verdict_refusal.go) — the reviewer
	// did its job; the refusal is never billed to the story.
	ReclaimReasonVerdictAnswered = "verdict_answered"
	// tsk-thematic-cathedral-squeals: a claim whose session is gone was
	// released by the phantom reap or the chain check WHILE its declared
	// event-wait was active (event_wait_hold.go activeEventWaitSQL) — the
	// holder idled by design and lost its session; released WITHOUT a
	// strike, the story re-queued.
	ReclaimReasonSessionLostWhileWaiting = "session_lost_while_waiting"
)

// LeaseEvent is one ladder decision, projected post-commit. The bus
// payload contract (pkg/eventbus's lease topics) is built by the app
// sink; the engine's fields are the decision's own facts.
type LeaseEvent struct {
	Kind        string // LeaseEventRenewed | LeaseEventWedged | LeaseEventReclaimed
	TaskID      string
	TaskShortID string
	ProjectID   string
	// Assignee is the claim's session ref at the decision ("" when the
	// row carried none — the no-identity reclaim path).
	Assignee string
	// NudgeID is the sentinel the decision measured against (nudged /
	// wedged; "" otherwise).
	NudgeID string
	// Source is the renewal's rung (LeaseEventRenewed).
	Source string
	// Evidence is the wedge verdict's evidence summary (the human-
	// readable "why this is a machine verdict, not a guess").
	Evidence string
	// Reason is the reclaim's reason (LeaseEventReclaimed).
	Reason string
	// FailureCount is the row's consecutive-failure count as of the
	// decision: AFTER the increment for reclaims and wedge verdicts,
	// unchanged for renewals (the ladder's renew writes never touch it).
	FailureCount int32
}

// LeaseEventSink receives the ladder's post-commit decisions. Installed
// via WithLeaseEventSink; nil (the default) is the inert pre-S4
// posture — the ladder's behavior is byte-identical, only the
// projection is absent.
type LeaseEventSink func(ctx context.Context, ev LeaseEvent)

// emitLease projects one decision to the installed sink. Fail-open:
// a nil sink is a no-op; the sink's own contract keeps a slow or
// failing bus from stalling the sweep (the app adapter bounds every
// publish). A sink that PANICS is contained here — the stamp leg's
// declared contract (emitStamp), lifted to this leg by review r6:
// lease emissions run on the reconciler sweep goroutine and the
// Heartbeat request path, and a broken projection must never take
// either down. Loud, then on.
func (s *Service) emitLease(ctx context.Context, ev LeaseEvent) {
	if s.leaseEvents == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "board: lease event sink panicked — contained (the ladder decision itself landed)",
				"task_id", ev.TaskID, "kind", ev.Kind, "panic", r)
		}
	}()
	s.leaseEvents(ctx, ev)
}
