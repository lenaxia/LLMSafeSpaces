// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// renewal_retry_integration_test.go — issue #2420 item 2's born-red
// pins (design 0080 §1.2/§3.2, lane R): the liveness-renewal plane's
// TRANSPORT/availability failures (#2043/#2128 class — "renewals
// dropped under load"). #2043 and #2128 fixed the DECISION
// correctness; nothing touched the plane underneath: one faulted
// renewal write aborted the ENTIRE RC1 sweep transaction (every
// renewal, nudge, and reclaim decision in the pass discarded — the
// failure a bare log line), and a degraded evidence consult read as
// evidence-absence, routing healthy mid-turn workers to the quiet
// arms (nudged, or wedged on an unmeasurable consult).
//
// Fix under test:
//
//   - the per-write savepoint guard (renewalWriteRetry): each
//     renewal-plane write (applyRenewTx / applyLadderDeferTx) runs in
//     its own SAVEPOINT; a fault rolls back to it, ticks the retry
//     counter, backs off (bounded ≤1s — the sweep holds the victims'
//     FOR UPDATE locks), and re-attempts up to the budget
//     (RenewalWriteAttempts, clamped [1..8], default 3); exhaustion
//     DEFERS the victim (held: no write, no nudge, no wedge, no
//     attempt burn — re-decided next sweep) LOUDLY (the exhausted
//     counter + the typed lease.{task}.deferred S4 event). The sweep
//     transaction survives every fault — the silent-drop shape is
//     structurally gone.
//   - the consult FAILURE typing (AssigneeObservation.Degraded): a
//     transport fault is an ERROR, never evidence-absence — unknown ≠
//     error ≠ quiet (#2047's boundary asserted unchanged). A degraded
//     consult routes the victim to the consult_degraded defer
//     posture, bounded by the worker-anchored #2043 lapse arm and the
//     #2128 fresh-due-mark arm (a landed row-side truth outranks the
//     fault), and the heartbeat-response arm keeps its row-side
//     authority ahead of it.
//   - the whole-sweep abort is COUNTED (board_ladder_sweep_aborts_
//     total): the residual abort surface (the scan, the commit, the
//     non-renewal arms' writes) is loud, never a bare log line.
//
// Pins (design 0080 §3.2, all born-red against the pre-fix tree —
// see the worklog for the mutation proof):
//
//	RP-1  TestPin_RP_RenewalWriteFailureDefersNotWedges — a
//	      persistently faulted renewal write holds the victim (no
//	      nudge, no wedge, no attempt burn, no lease write), the
//	      budget-exhaustion counter moves, and the typed deferred
//	      event projects; the defer write's own exhaustion holds the
//	      consult-degraded victim the same way.
//	RP-2  TestPin_RP_ConsultFailureNeverReadsAsQuiet — a degraded
//	      consult defers (renew-in-place, source=consult_degraded,
//	      slot survives, no sentinel, no wedge); an HONEST unknown
//	      still nudges (#2047 unchanged); a degraded consult cannot
//	      shield a progress-lapsed worker (#2043 compose bound).
//	RP-3  TestPin_RP_RetryBackoffBounded — a transient fault is
//	      absorbed (the write lands on a later attempt, the retry
//	      counter names it, the exhaustion counter silent); the
//	      configured backoff is clamped ≤1s (no lock-holding storm;
//	      the 5s-configured budget walks like a 1s one).
//	RP-4  TestPin_RP_SweepAbortCounterObservable — the whole-sweep
//	      abort (the S8 pre-commit seam) increments the published
//	      counter; the next sweep converges (the self-healing that
//	      sustained contention repeatedly defeated pre-fix).
//
// Clock: the house seams — expireLease arms the victims query, the
// #2043 lapse arms by rewinding last_progress_at, and no sleep sits on
// the critical path except the backoff the pins assert (bounded
// milliseconds).

package board_test

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// pinRPRecon builds the pin reconciler with the S4 sink recording every
// projection and a config hook (the pin2128Recon pattern — the
// renewal-retry pins need the retry budget's knobs and a long lease so
// a renewal reads unambiguously as LeaseDuration-scale).
func (s *BoardSuite) pinRPRecon(lives board.AssigneeLivenessSource, nudger board.NudgeSender, mutate func(*board.EngineConfig)) (*board.Reconciler, *recordingLeaseSink) {
	cfg := s.cfg
	cfg.LeaseDuration = 10 * time.Minute // a renewal is future-scale by 10m; a hold leaves the lease in the past
	if mutate != nil {
		mutate(&cfg)
	}
	rec := &recordingLeaseSink{}
	return board.NewReconciler(s.pool, cfg,
		board.WithLivenessSource(lives),
		board.WithNudgeSender(nudger),
		board.WithLeaseEventSink(rec.Sink),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	), rec
}

// rpRetries / rpExhausted read the #2420 class-2 counters by op
// (prometheus counters are process-global; the suite is sequential —
// every pin asserts DELTAS).
func rpRetries(op string) float64 {
	return testutil.ToFloat64(board.RenewalWriteRetries().WithLabelValues(op))
}
func rpExhausted(op string) float64 {
	return testutil.ToFloat64(board.RenewalWriteExhausted().WithLabelValues(op))
}

func rpConsultDegraded() float64 { return testutil.ToFloat64(board.ConsultDegradedCounter()) }
func rpSweepAborts() float64     { return testutil.ToFloat64(board.LadderSweepAbortsCounter()) }

// deferredEventsFor copies the sink's projected DEFERRED events for one
// task (the typed failure holds).
func deferredEventsFor(rec *recordingLeaseSink, taskID string) []board.LeaseEvent {
	events, _ := rec.snapshot()
	var out []board.LeaseEvent
	for _, ev := range events {
		if ev.Kind == board.LeaseEventDeferred && ev.TaskID == taskID {
			out = append(out, ev)
		}
	}
	return out
}

// leasePast asserts the row's lease is STILL expired — the hold wrote
// nothing (the exhaustion posture: re-decided next sweep, never a
// phantom renewal).
func (s *BoardSuite) leasePast(taskID string) {
	var lease time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT lease_expires_at FROM tasks WHERE id=$1`, taskID).Scan(&lease))
	s.True(lease.Before(time.Now()), "the hold wrote nothing — the lease stays expired (got %s)", lease)
}

// noAttemptBurn asserts the transport failure never touched the claim's
// accounting (a wedge/reclaim burns attempts; a hold must not).
func (s *BoardSuite) noAttemptBurn(taskID string) {
	var failures int
	var lastFailed bool
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT failure_count, last_attempt_failed FROM tasks WHERE id=$1`, taskID).Scan(&failures, &lastFailed))
	s.Equal(0, failures, "a transport failure is never an attempt failure")
	s.False(lastFailed, "the failure overlay belongs to the verdict arms, never the renewal plane")
}

// armLapse rewinds the worker-anchored progress clock past the
// HeartbeatLapseThreshold default (90m) — the #2043 arm's arming lever
// (the heartbeat_lapse_2044 suite's own seam).
func (s *BoardSuite) armLapse(taskID string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET last_progress_at = now() - make_interval(secs=>$2::float8) WHERE id=$1`,
		taskID, (2 * time.Hour).Seconds())
	s.Require().NoError(err)
}

// TestPin_RP_RenewalWriteFailureDefersNotWedges — RP-1 (design 0080
// §3.2). BORN-RED: pre-fix the persistently faulted write returned
// `return 0, rerr` — the whole sweep aborted, every decision in the
// pass discarded, the row left for the next sweep to lose again under
// sustained contention (the measured "renewals dropped under load"
// shape), and NO surface named it. Post-fix: the sweep transaction
// SURVIVES (the guard's savepoints absorb the faults), the victim is
// HELD (no write, no nudge, no wedge, no attempt burn — re-decided
// next sweep), and the failure is a typed decision: the exhausted
// counter + the lease.{task}.deferred projection with
// reason=renewal_write_exhausted.
func (s *BoardSuite) TestPin_RP_RenewalWriteFailureDefersNotWedges() {
	// --- leg 1: the RENEW write exhausts --------------------------------
	_, c := s.seedClaimedTask("rp-exhausted-renew")
	assignee := s.reloadTask(c.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee)
	s.expireLease(c.TaskID)

	lives := &fakeLiveness{}
	lives.set(assignee, liveMoving()) // the movement rung decides renew
	nudger := &fakeNudger{}
	recon, rec := s.pinRPRecon(lives, nudger.Send, nil) // budget default: 3

	retriesBefore, exhaustedBefore := rpRetries("renew"), rpExhausted("renew")
	s.fps.armAt("rc1.renew_write", errors.New("pin: the renewal plane is faulted"))
	s.rc1Sweep(recon) // rc1.post aborts AFTER rc1Reclaims committed — the faults never abort the pass

	// The hold: the row is untouched, the claim intact, the accounting
	// clean — a transport failure is never a verdict.
	require.Equal(s.T(), board.StageInProgress, s.rawTask(c.TaskID).Stage,
		"the exhausted renewal must not reclaim, wedge, or park the row")
	require.NotNil(s.T(), s.rawTask(c.TaskID).ClaimToken, "the claim survives the transport failure")
	require.Equal(s.T(), 0, nudger.count(),
		"no sentinel on a transport failure — a nudge a faulted plane's victim did not earn is the pre-fix neighbor shape")
	require.Equal(s.T(), 0, s.countEventsFor("renew", c.TaskID),
		"no renewal landed — the budget exhausted before any attempt succeeded")
	require.Equal(s.T(), 0, s.countEventsFor("wedge", c.TaskID), "no wedge on a transport failure")
	s.leasePast(c.TaskID)
	s.noAttemptBurn(c.TaskID)

	// The loudness: the counters name the exhaustion, the S4 plane
	// carries the typed decision.
	require.InDelta(s.T(), exhaustedBefore+1, rpExhausted("renew"), 0.0001,
		"the exhaustion is counted (pre-fix: a bare log line)")
	require.InDelta(s.T(), retriesBefore+2, rpRetries("renew"), 0.0001,
		"the budget is 3 attempts — exactly 2 retries between them")
	deferred := deferredEventsFor(rec, c.TaskID)
	require.Len(s.T(), deferred, 1, "the hold projects ONE typed deferred event")
	require.Equal(s.T(), board.LeaseReasonRenewalExhausted, deferred[0].Reason,
		"the S4 vocabulary names WHY the decision was held")
	require.Equal(s.T(), board.RenewSourceMovement, deferred[0].Source,
		"the event names the rung that decided — the decision itself was sound, the plane was not")

	// The held row exits the victims pool (SetupTest truncates per test
	// METHOD, not per leg — leg 2's sweep re-scans the shared DB and a
	// still-expired leg-1 row would be re-decided by leg 2's fresh
	// consult, muddying leg 2's zero-nudge assertion with leg 1's
	// residue). The assertions above are already durably observed; the
	// re-arm changes nothing they measured.
	s.armLiveLease(c.TaskID)

	// --- leg 2: the DEFER write exhausts (the consult-degraded victim) --
	_, c2 := s.seedClaimedTask("rp-exhausted-defer")
	assignee2 := s.reloadTask(c2.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee2)
	s.expireLease(c2.TaskID)

	lives2 := &fakeLiveness{}
	lives2.set(assignee2, board.AssigneeObservation{Observed: false, Degraded: true})
	nudger2 := &fakeNudger{}
	recon2, rec2 := s.pinRPRecon(lives2, nudger2.Send, nil)

	retriesBefore2, exhaustedBefore2 := rpRetries("defer"), rpExhausted("defer")
	s.fps.armAt("rc1.defer_write", errors.New("pin: the defer write is faulted"))
	s.rc1Sweep(recon2)

	require.Equal(s.T(), board.StageInProgress, s.rawTask(c2.TaskID).Stage)
	require.NotNil(s.T(), s.rawTask(c2.TaskID).ClaimToken)
	require.Equal(s.T(), 0, nudger2.count(), "no sentinel from the defer write's own exhaustion")
	require.Equal(s.T(), 0, s.countEventsFor("defer", c2.TaskID), "no defer audit row landed")
	s.leasePast(c2.TaskID)
	s.noAttemptBurn(c2.TaskID)
	require.InDelta(s.T(), exhaustedBefore2+1, rpExhausted("defer"), 0.0001)
	require.InDelta(s.T(), retriesBefore2+2, rpRetries("defer"), 0.0001)
	deferred2 := deferredEventsFor(rec2, c2.TaskID)
	require.Len(s.T(), deferred2, 1)
	require.Equal(s.T(), board.LeaseReasonRenewalExhausted, deferred2[0].Reason)
	require.Equal(s.T(), board.RenewSourceConsultDegraded, deferred2[0].Source)
}

// TestPin_RP_ConsultFailureNeverReadsAsQuiet — RP-2 (design 0080 §3.2).
// BORN-RED: pre-fix a degraded consult answered plain no-evidence, and
// the no-evidence rung routed the victim to the quiet arms — a healthy
// mid-turn worker NUDGED (or a sentinel-carrying one WEDGED on an
// unmeasurable consult). Post-fix: the typed Degraded fact routes the
// victim to the consult_degraded defer posture (renew-in-place, the
// slot survives, no sentinel, no verdict); the boundary legs assert the
// distinctions the fix must NOT blur: an honest unknown still nudges
// (#2047 unchanged) and the fault cannot shield a progress-lapsed
// worker (#2043's arm is a landed row-side truth — the compose rule).
func (s *BoardSuite) TestPin_RP_ConsultFailureNeverReadsAsQuiet() {
	// --- leg 1: the degraded consult DEFERS -----------------------------
	_, c := s.seedClaimedTask("rp-consult-degraded")
	assignee := s.reloadTask(c.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee)
	s.expireLease(c.TaskID)

	lives := &fakeLiveness{}
	lives.set(assignee, board.AssigneeObservation{Observed: false, Degraded: true})
	nudger := &fakeNudger{}
	recon, rec := s.pinRPRecon(lives, nudger.Send, nil)

	degradedBefore := rpConsultDegraded()
	v3DefersBefore := testutil.ToFloat64(board.LadderV3Defers().WithLabelValues(board.RenewSourceConsultDegraded))
	s.rc1Sweep(recon)

	require.Equal(s.T(), 0, nudger.count(),
		"a faulted consult never asks the worker a question it cannot measure the answer to")
	require.Equal(s.T(), board.StageInProgress, s.rawTask(c.TaskID).Stage,
		"the defer posture holds the claim — no wedge on an unmeasurable consult")
	require.NotNil(s.T(), s.rawTask(c.TaskID).ClaimToken)
	require.Equal(s.T(), 1, s.countEventsFor("defer", c.TaskID),
		"the R4 defer write LANDED (a different plane than the faulted consult) — the #2100-R4 audit row names the source")
	s.leaseFuture(c.TaskID)
	s.noAttemptBurn(c.TaskID)
	nudgeID, _ := s.nudgeState(c.TaskID)
	require.Empty(s.T(), nudgeID, "the nudge slot SURVIVES (a deferral keeps it; a renewal would clear it)")
	require.InDelta(s.T(), degradedBefore+1, rpConsultDegraded(), 0.0001,
		"the fault's own visibility (the liveness seam contract: the degraded state must be VISIBLE)")
	require.InDelta(s.T(), v3DefersBefore+1,
		testutil.ToFloat64(board.LadderV3Defers().WithLabelValues(board.RenewSourceConsultDegraded)), 0.0001,
		"the deferral counter carries the typed source")
	deferred := deferredEventsFor(rec, c.TaskID)
	require.Len(s.T(), deferred, 1)
	require.Equal(s.T(), board.LeaseReasonConsultDegraded, deferred[0].Reason,
		"the S4 plane distinguishes a FAILURE hold from the evidence-backed freeze deferrals")
	require.Equal(s.T(), board.RenewSourceConsultDegraded, deferred[0].Source)

	// --- leg 2: the #2047 boundary — an HONEST unknown still nudges -----
	_, c2 := s.seedClaimedTask("rp-consult-unknown")
	assignee2 := s.reloadTask(c2.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee2)
	s.expireLease(c2.TaskID)

	lives2 := &fakeLiveness{}
	lives2.set(assignee2, board.AssigneeObservation{Observed: false, Degraded: false}) // unknown ≠ error
	nudger2 := &fakeNudger{}
	recon2, rec2 := s.pinRPRecon(lives2, nudger2.Send, nil)

	s.rc1Sweep(recon2)

	require.Equal(s.T(), 1, nudger2.count(),
		"evidence-absence keeps the quiet arms — the #2047 unknown-quiet boundary is asserted UNCHANGED")
	nudgeID2, _ := s.nudgeState(c2.TaskID)
	require.NotEmpty(s.T(), nudgeID2)
	require.Len(s.T(), deferredEventsFor(rec2, c2.TaskID), 0, "an honest unknown never projects a failure hold")
	require.Equal(s.T(), 0, s.countEventsFor("defer", c2.TaskID))

	// --- leg 3: the #2043 compose bound — the fault cannot shield a -----
	// --- progress-lapsed worker (the landed row-side truth outranks it) -
	_, c3 := s.seedClaimedTask("rp-consult-lapsed")
	assignee3 := s.reloadTask(c3.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee3)
	s.expireLease(c3.TaskID)
	s.armLapse(c3.TaskID)

	lives3 := &fakeLiveness{}
	lives3.set(assignee3, board.AssigneeObservation{Observed: false, Degraded: true})
	nudger3 := &fakeNudger{}
	recon3, _ := s.pinRPRecon(lives3, nudger3.Send, nil)

	s.rc1Sweep(recon3)

	require.Equal(s.T(), 1, nudger3.count(),
		"a worker silent past the #2043 threshold takes the quiet arms whatever the consult's state — the fault never overrides a landed worker-anchored truth")
	require.Equal(s.T(), 0, s.countEventsFor("defer", c3.TaskID))
}

// TestPin_RP_RetryBackoffBounded — RP-3 (design 0080 §3.2). BORN-RED:
// pre-fix there was no retry at all — the first fault aborted the
// sweep (RP-4's shape). Post-fix the budget is bounded (attempts, not
// an unbounded loop), the pause between attempts is a bounded
// micro-pause CLAMPED ≤1s (the sweep holds the victims' FOR UPDATE
// locks while it waits — a configured balloon must not walk like one:
// a 5s-configured backoff takes a 1s-class budget, never 5s per
// attempt), and a transient fault is ABSORBED (the write lands on a
// later attempt; the sweep never notices).
func (s *BoardSuite) TestPin_RP_RetryBackoffBounded() {
	// --- leg 1: a transient fault is absorbed (fail twice, land third) --
	_, c := s.seedClaimedTask("rp-transient-fault")
	assignee := s.reloadTask(c.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee)
	s.expireLease(c.TaskID)

	lives := &fakeLiveness{}
	lives.set(assignee, liveMoving())
	nudger := &fakeNudger{}
	recon, _ := s.pinRPRecon(lives, nudger.Send, nil) // budget default: 3

	var faults int64
	s.fps.armAtFn("rc1.renew_write", func() error {
		if atomic.AddInt64(&faults, 1) <= 2 {
			return errors.New("pin: transient contention") // the first 2 attempts fault
		}
		return nil // the 3rd lands
	})

	retriesBefore, exhaustedBefore := rpRetries("renew"), rpExhausted("renew")
	s.rc1Sweep(recon)

	require.Equal(s.T(), int64(3), atomic.LoadInt64(&faults),
		"the budget gave the write its 3 attempts (the seam proves the loop ran)")
	require.Equal(s.T(), 1, s.countEventsFor("renew", c.TaskID),
		"the transient fault never reached the caller — the renewal LANDED on the retried attempt")
	s.leaseFuture(c.TaskID)
	require.Equal(s.T(), 0, nudger.count())
	require.InDelta(s.T(), retriesBefore+2, rpRetries("renew"), 0.0001,
		"each absorbed fault ticks the retry counter (the contention's forensic scrape)")
	require.InDelta(s.T(), exhaustedBefore, rpExhausted("renew"), 0.0001,
		"the exhaustion counter stays silent — the fault was absorbed, never exhausted")

	// --- leg 2: the backoff is CLAMPED ≤1s (no lock-holding storm) ------
	_, c2 := s.seedClaimedTask("rp-backoff-clamp")
	assignee2 := s.reloadTask(c2.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee2)
	s.expireLease(c2.TaskID)

	lives2 := &fakeLiveness{}
	lives2.set(assignee2, liveMoving())
	nudger2 := &fakeNudger{}
	// A 5s-configured pause: unclamped, the default budget of 3 would
	// hold the victims' row locks for 2×5s of pure backoff. The clamp
	// must hold the whole walk to a 1s-class pause.
	recon2, _ := s.pinRPRecon(lives2, nudger2.Send, func(cfg *board.EngineConfig) {
		cfg.RenewalWriteRetryBackoff = 5 * time.Second
	})
	s.fps.armAt("rc1.renew_write", errors.New("pin: sustained contention"))

	retriesBefore2, exhaustedBefore2 := rpRetries("renew"), rpExhausted("renew")
	start := time.Now()
	s.rc1Sweep(recon2)
	elapsed := time.Since(start)

	require.Less(s.T(), elapsed, 4*time.Second,
		"the 5s-configured backoff walked like a ≤1s one (the clamp held; unclamped this is ≥10s)")
	require.GreaterOrEqual(s.T(), elapsed, 100*time.Millisecond,
		"the retry actually backed off between attempts — not a tight storm")
	require.InDelta(s.T(), exhaustedBefore2+1, rpExhausted("renew"), 0.0001,
		"the sustained contention exhausts the budget — loudly, never silently")
	require.InDelta(s.T(), retriesBefore2+2, rpRetries("renew"), 0.0001,
		"the bounded budget: 3 attempts, 2 retries, hold")
}

// TestPin_RP_SweepAbortCounterObservable — RP-4 (design 0080 §3.2).
// BORN-RED: pre-fix the whole-sweep abort was a bare log line —
// `return 0, rerr` with no counter anywhere (the #2100-R4 precedent:
// renewals are one-per-expiry, so an abort counter is rate-bounded and
// cheap). Post-fix the residual abort surface (the scan, the commit,
// the non-renewal arms' writes — the S8 pre-commit seam stands in for
// all of them) increments the published counter, and the next sweep
// converges (the self-healing that sustained contention repeatedly
// defeated pre-fix — every aborted pass re-decided and lost again).
func (s *BoardSuite) TestPin_RP_SweepAbortCounterObservable() {
	_, c := s.seedClaimedTask("rp-sweep-abort")
	assignee := s.reloadTask(c.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee)
	s.expireLease(c.TaskID)

	lives := &fakeLiveness{}
	lives.set(assignee, liveMoving())
	nudger := &fakeNudger{}
	recon, _ := s.pinRPRecon(lives, nudger.Send, nil)

	// The abort: the S8 pre-commit seam fails the WHOLE RC1 transaction
	// after the decisions are recorded — the exact pre-fix silent-drop
	// shape (decisions discarded, nothing durable).
	abortsBefore := rpSweepAborts()
	retriesBefore := rpRetries("renew")
	s.fps.armAt("rc1.precommit", errors.New("pin: the commit is lost"))
	_, err := recon.Sweep(context.Background())
	s.Require().Error(err, "the armed abort must fail the sweep")
	s.Require().Contains(err.Error(), "rc1.precommit", "the abort is the sweep's error")
	s.fps.disarm("rc1.precommit")

	require.InDelta(s.T(), abortsBefore+1, rpSweepAborts(), 0.0001,
		"the whole-sweep abort is COUNTED — pre-fix this was a bare log line and nothing else")
	require.InDelta(s.T(), retriesBefore, rpRetries("renew"), 0.0001,
		"an abort is not a write-level fault — the planes are distinct and the counters must not conflate them")
	require.Equal(s.T(), 0, s.countEventsFor("renew", c.TaskID),
		"the aborted pass's decisions are NOT durable (the rollback was real)")
	require.Equal(s.T(), board.StageInProgress, s.rawTask(c.TaskID).Stage)

	// The convergence: the next sweep re-decides and lands the renewal —
	// the self-healing arm that sustained contention defeated pre-fix
	// (each abort discarded the pass and the row lapsed spuriously).
	s.rc1Sweep(recon)
	require.Equal(s.T(), 1, s.countEventsFor("renew", c.TaskID),
		"the next sweep re-decides the held-back row — the renewal lands once the plane recovers")
	s.leaseFuture(c.TaskID)
}
