// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// quiet_wake_integration_test.go — the 2026-12-16 starvation leg's
// pins (deliverable 1 + the compose with deliverable 3): the
// quiet-threshold wake. The measured incident shape: seven workers
// completed turns and went idle 13–28 minutes; their next turns never
// started — the lease ladder's arms all key on lease-DUE rows, and the
// 24h lease-TTL change stretched the nudge cadence to ONE DAY. Every
// pin asserts state DELTAS, never wall-clock.
//
//	QW-A   (the born-red, the incident shape): a claim holder on a
//	       LIVE 24h lease whose worker activity is quiet past the
//	       threshold receives ONE CONTINUE sentinel per sweep — the
//	       pre-fix posture (the arm disabled) delivers NOTHING (the
//	       starvation pin). Reason=quiet_wake; the lease is untouched
//	       (the wake is independent of the lease TTL in BOTH
//	       directions); the due-mark counters do not move.
//	QW-B   the wake's guards: a derived-busy holder (a mid-turn
//	       attestation, the 2026-10-29 ruling) is never woken; an
//	       UNKNOWN quiet clock never alerts (fail toward silence).
//	QW-C   ownership: a lease-DUE row belongs to the ladder's quiet
//	       arms — the quiet pass skips it (no quiet_wake sentinel;
//	       the ladder's own nudge is the only one).
//	QW-D   the re-wake cadence: a fresh sentinel blocks a second wake
//	       (one wake per episode window); a sentinel aged past the
//	       threshold re-arms (a fresh nudge id — the wake repeats at
//	       the quiet cadence, never silent, never a storm).
//	QW-E   the suspension freeze's candidate-side philosophy: a
//	       suspended workspace's candidates are never woken.
//	QW-F   the delivery-failure reclaim (the dead-claim compose): a
//	       failed wake delivery (the provably-dead not-found — the
//	       compute-refresh class) reclaims the claim through the
//	       ladder's own arm; the LOUD cause rides the audit row.
package board_test

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// quietMinutes answers a quiet/busy-seconds pointer (minutes).
func quietMinutes(m int) *int {
	v := m * 60
	return &v
}

// callsFor returns the deliveries recorded for ONE task (the scoped
// form — the DB-wide scans make unscoped assertions count siblings).
func (f *fakeNudger) callsFor(taskID string) []nudgedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []nudgedCall
	for _, c := range f.sent {
		if c.Payload.TaskID == taskID {
			out = append(out, c)
		}
	}
	return out
}

// fakeQuietSource scripts the #2047 quiet seam: per-ref answers, the
// absent ref = unknown (never a fabricated figure).
type fakeQuietSource struct {
	answers map[string]board.AssigneeQuietAnswer
}

func (f *fakeQuietSource) AssigneeQuiet(_ context.Context, refs []string) map[string]board.AssigneeQuietAnswer {
	out := make(map[string]board.AssigneeQuietAnswer, len(refs))
	for _, r := range refs {
		if a, ok := f.answers[r]; ok {
			out[r] = a
		}
	}
	return out
}

// pinQuietRecon builds a reconciler with the quiet seam + a custom
// quiet-wake threshold (the arm's own knob — positive values pass
// through; negative is the pre-fix disabled posture).
func (s *BoardSuite) pinQuietRecon(threshold time.Duration, quiet board.AssigneeQuietSource,
	nudger *fakeNudger, suspended map[string]bool, extra ...board.Option) *board.Reconciler {
	cfg := s.cfg
	cfg.QuietWakeThreshold = threshold
	opts := []board.Option{
		board.WithLivenessSource(&fakeLiveness{}),
		board.WithQuietSource(quiet),
		board.WithNudgeSender(nudger.Send),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	}
	if suspended != nil {
		src := &fakeSuspendSource{set: suspended}
		opts = append(opts, board.WithSuspendSource(src))
	}
	opts = append(opts, extra...)
	return board.NewReconciler(s.pool, cfg, opts...)
}

// quietSweep runs the sweep up to (and including) the quiet pass: the
// quietwake.post fault aborts the sweep AFTER the pass, so its writes
// are observable with no later phase interfering.
func (s *BoardSuite) quietSweep(recon *board.Reconciler) {
	s.fps.armAt("quietwake.post", errors.New("pin: stop after the quiet wake"))
	defer s.fps.disarm("quietwake.post")
	_, err := recon.Sweep(context.Background())
	s.Require().Error(err, "the quietwake.post fault must abort the sweep")
	s.Require().Contains(err.Error(), "quietwake.post", "the fault is the sweep's error")
}

// quietWakes reads the quiet-wake counter (the delta-pair basis; the
// counters are process-global, the suite is sequential).
func quietWakes() float64 {
	return testutil.ToFloat64(board.QuietWakesCounter())
}

// TestPin_QW_A_24hLeaseQuietHolderNudgedBornRed is the incident shape,
// both postures: the arm DISABLED (the pre-fix world — a 24h lease and
// a turn-idle holder produce NO nudge, the starvation) and the arm
// ENABLED (the same shape produces ONE CONTINUE sentinel, the lease
// untouched, the counters honest).
func (s *BoardSuite) TestPin_QW_A_24hLeaseQuietHolderNudgedBornRed() {
	// --- the pre-fix posture: the arm disabled ⇒ NO nudge -------------
	_, c := s.seedClaimedTask("quiet-wake-born-red")
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '24 hours' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	assignee := s.reloadTask(c.TaskID).AssigneeSession

	quiet := &fakeQuietSource{answers: map[string]board.AssigneeQuietAnswer{
		assignee: {QuietSeconds: quietMinutes(20)}, // idle 20m — past any sane threshold
	}}
	nudger := &fakeNudger{}
	recon := s.pinQuietRecon(-time.Second /* the explicit disable — the pre-fix posture */, quiet, nudger, nil)
	s.quietSweep(recon)
	s.Equal(0, nudger.countFor(c.TaskID), "pre-fix: an idle holder with a 24h lease receives NO nudge (the starvation)")
	id, _ := s.nudgeState(c.TaskID)
	s.Empty(id, "pre-fix: no sentinel slot armed")

	// --- the post-fix posture: the arm armed ⇒ ONE continue wake ------
	nudger2 := &fakeNudger{}
	recon2 := s.pinQuietRecon(15*time.Minute, quiet, nudger2, nil)
	before := quietWakes()
	beforeLapse := dueMarks(board.DueMarkTriggerSweepLapse)
	s.quietSweep(recon2)
	require.InDelta(s.T(), before+1, quietWakes(), 0.0001, "the quiet-wake counter counts the fired sentinel")
	s.Equal(1, nudger2.countFor(c.TaskID), "post-fix: the idle holder receives exactly ONE wake")
	calls := nudger2.callsFor(c.TaskID)
	s.Require().Len(calls, 1)
	s.Equal(board.NudgeReasonQuietWake, calls[0].Payload.Reason,
		"the sentinel's payload attributes the quiet-threshold arm")

	// The slot is armed (the response arm's predicate), and the LEASE
	// IS UNTOUCHED — still ~24h out: the wake neither waits for expiry
	// nor renews the window (independent of the lease TTL, both ways).
	id, at := s.nudgeState(c.TaskID)
	s.NotEmpty(id)
	s.NotNil(at)
	var lease time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT lease_expires_at FROM tasks WHERE id=$1`, c.TaskID).Scan(&lease))
	s.True(lease.After(time.Now().Add(23*time.Hour)),
		"the quiet wake must NOT touch the 24h lease (got %s)", lease)
	// The stage is untouched: a wake is not a transition.
	s.Equal(board.StageInProgress, s.reloadTask(c.TaskID).Stage)
	// The ladder's entry counters do not move for a quiet wake — the
	// wake is its OWN entry lane (the row is not a victim; the sweep's
	// discovery count must not claim it).
	require.InDelta(s.T(), beforeLapse, dueMarks(board.DueMarkTriggerSweepLapse), 0.0001,
		"the quiet wake is not a sweep_lapse ladder entry (its own counter lane)")
}

// TestPin_QW_B_BusyAndUnknownQuietNeverWake pins the quiet clock's
// honesty guards: a derived-busy holder is ALIVE (the 2026-10-29
// ruling — a mid-turn attestation is not turn-idleness) and an unknown
// quiet clock never alerts (fail toward silence).
func (s *BoardSuite) TestPin_QW_B_BusyAndUnknownQuietNeverWake() {
	_, c := s.seedClaimedTask("quiet-wake-guards")
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '24 hours' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	assignee := s.reloadTask(c.TaskID).AssigneeSession

	quiet := &fakeQuietSource{answers: map[string]board.AssigneeQuietAnswer{
		assignee: {QuietSeconds: quietMinutes(20), BusySeconds: quietMinutes(20)}, // busy: mid-turn attestation
	}}
	nudger := &fakeNudger{}
	recon := s.pinQuietRecon(15*time.Minute, quiet, nudger, nil)
	s.quietSweep(recon)
	s.Equal(0, nudger.countFor(c.TaskID), "a busy (mid-turn) holder is never quiet-woken")

	// Unknown quiet (the seam answers nothing): never a wake.
	quiet2 := &fakeQuietSource{answers: map[string]board.AssigneeQuietAnswer{}}
	nudger2 := &fakeNudger{}
	recon2 := s.pinQuietRecon(15*time.Minute, quiet2, nudger2, nil)
	s.quietSweep(recon2)
	s.Equal(0, nudger2.countFor(c.TaskID), "an unknown quiet clock never alerts")
}

// TestPin_QW_C_LeaseDueRowBelongsToTheLadder pins the ownership split:
// a lease-DUE row is the ladder's victim — the quiet pass skips it and
// the ladder's quiet arms are the only sentinel source.
func (s *BoardSuite) TestPin_QW_C_LeaseDueRowBelongsToTheLadder() {
	_, c := s.seedClaimedTask("quiet-wake-ownership")
	// The suite's 200ms lease lapses immediately: the row is lease-DUE.
	time.Sleep(300 * time.Millisecond)
	assignee := s.reloadTask(c.TaskID).AssigneeSession

	quiet := &fakeQuietSource{answers: map[string]board.AssigneeQuietAnswer{
		assignee: {QuietSeconds: quietMinutes(20)},
	}}
	nudger := &fakeNudger{}
	recon := s.pinQuietRecon(15*time.Minute, quiet, nudger, nil)
	s.rc1Sweep(recon) // the ladder's phase ONLY (rc1.post abort)
	s.Equal(1, nudger.countFor(c.TaskID), "the ladder arms its own sentinel on the due row")
	calls := nudger.callsFor(c.TaskID)
	s.Require().Len(calls, 1)
	s.NotEqual(board.NudgeReasonQuietWake, calls[0].Payload.Reason,
		"the ladder's sentinel is not the quiet wake — the quiet pass must skip due rows")
}

// TestPin_QW_D_ReWakeCadence pins the wake window: a fresh sentinel
// blocks a second wake (one wake per episode window); a sentinel aged
// past the threshold re-arms with a FRESH nudge id (the wake repeats
// at the quiet cadence — bounded, visible, never silent, never a
// per-sweep storm).
func (s *BoardSuite) TestPin_QW_D_ReWakeCadence() {
	_, c := s.seedClaimedTask("quiet-wake-rewake")
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '24 hours' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	assignee := s.reloadTask(c.TaskID).AssigneeSession

	quiet := &fakeQuietSource{answers: map[string]board.AssigneeQuietAnswer{
		assignee: {QuietSeconds: quietMinutes(20)},
	}}
	nudger := &fakeNudger{}
	recon := s.pinQuietRecon(15*time.Minute, quiet, nudger, nil)
	s.quietSweep(recon)
	s.Equal(1, nudger.countFor(c.TaskID), "the first wake lands")
	firstID, _ := s.nudgeState(c.TaskID)
	s.NotEmpty(firstID)

	// The sentinel is FRESH: the next sweep does NOT re-wake.
	s.quietSweep(recon)
	s.Equal(1, nudger.countFor(c.TaskID), "a fresh sentinel blocks the second wake (the wake window)")

	// The sentinel AGES past the threshold: the next sweep re-arms.
	_, uerr := s.pool.Exec(context.Background(),
		`UPDATE tasks SET nudged_at = now() - interval '20 minutes' WHERE id=$1`, c.TaskID)
	s.Require().NoError(uerr)
	s.quietSweep(recon)
	s.Equal(2, nudger.countFor(c.TaskID), "the aged sentinel re-arms (the quiet cadence)")
	secondID, _ := s.nudgeState(c.TaskID)
	s.NotEmpty(secondID)
	s.NotEqual(firstID, secondID, "the re-wake mints a FRESH sentinel id (the latest-only anchor)")
}

// TestPin_QW_E_SuspendedWorkspaceCandidatesSkipped pins the freeze
// philosophy candidate-side: no nudge into a torn-down pod (the
// delivery would fail ambiguously and burn a reclaim on a row whose
// claim must survive the suspension).
func (s *BoardSuite) TestPin_QW_E_SuspendedWorkspaceCandidatesSkipped() {
	ws, c := s.seedClaimedTask("quiet-wake-suspended")
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '24 hours' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	assignee := s.reloadTask(c.TaskID).AssigneeSession

	quiet := &fakeQuietSource{answers: map[string]board.AssigneeQuietAnswer{
		assignee: {QuietSeconds: quietMinutes(20)},
	}}
	nudger := &fakeNudger{}
	recon := s.pinQuietRecon(15*time.Minute, quiet, nudger, map[string]bool{ws: true})
	s.quietSweep(recon)
	s.Equal(0, nudger.countFor(c.TaskID), "a suspended workspace's candidates are never woken")
	id, _ := s.nudgeState(c.TaskID)
	s.Empty(id, "no sentinel slot armed in a suspended workspace")
}

// TestPin_QW_F_DeliveryFailureReclaimsClaim pins the dead-claim
// compose (deliverable 3): a wake whose delivery fails (the
// provably-dead not-found — the compute-refresh class) reclaims the
// claim through the ladder's own arm; the row re-pools (re-arm) and
// the LOUD cause rides the reclaim audit row — never a silent drop.
func (s *BoardSuite) TestPin_QW_F_DeliveryFailureReclaimsClaim() {
	_, c := s.seedClaimedTask("quiet-wake-dead-claim")
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at = now() + interval '24 hours' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	assignee := s.reloadTask(c.TaskID).AssigneeSession

	quiet := &fakeQuietSource{answers: map[string]board.AssigneeQuietAnswer{
		assignee: {QuietSeconds: quietMinutes(20)},
	}}
	nudger := &fakeNudger{err: errors.New("POST /session/x/message: session not found (RESTORED — compute refresh)")}
	var leaseEvents []board.LeaseEvent
	recon := s.pinQuietRecon(15*time.Minute, quiet, nudger, nil,
		board.WithLeaseEventSink(func(_ context.Context, ev board.LeaseEvent) {
			leaseEvents = append(leaseEvents, ev)
		}))
	s.quietSweep(recon)

	t := s.reloadTask(c.TaskID)
	s.Equal(board.StageBacklog, t.Stage, "the failed wake reclaims the claim (the row re-pools for re-arm)")
	s.Empty(t.AssigneeSession, "the dead claim holder is cleared")
	s.True(t.LastAttemptFailed, "the accounting marks the failed attempt")
	var failures int32
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT failure_count FROM tasks WHERE id=$1`, c.TaskID).Scan(&failures))
	s.Equal(int32(1), failures, "the reclaim burns one failure (the ladder's own arm shape)")
	// The LOUD cause rides the audit trail.
	s.GreaterOrEqual(s.countEventsFor("reclaim", c.TaskID), 1, "the reclaim is on the trail")
	var payload string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT payload::text FROM board_events WHERE item_id=$1 AND action='reclaim' ORDER BY created_at DESC LIMIT 1`,
		c.TaskID).Scan(&payload))
	s.Contains(payload, "compute refresh", "the verbatim delivery cause rides the reclaim audit row (the LOUD leg)")
	// The reclaim projects onto the lease-event observation plane (the
	// 2026-10-30 invisible-reclaim contract): the quiet arm's re-arms
	// reach the sink — the pod-side lease-reclaimed WARN included —
	// exactly like the ladder's own.
	s.Require().Len(leaseEvents, 1, "exactly one lease event projects for the failed wake's reclaim")
	s.Equal(board.LeaseEventReclaimed, leaseEvents[0].Kind)
	s.Equal(board.ReclaimReasonDeliveryFailed, leaseEvents[0].Reason)
	s.Equal(c.TaskID, leaseEvents[0].TaskID, "the projection names the reclaimed row")
}
