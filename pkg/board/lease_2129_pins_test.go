// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// lease_2129_pins_test.go — #2129: the heartbeat/nudge-commit race.
//
// Live evidence (probe A, deployed v0.44.20): the heartbeat handler's
// response-arm predicate (nudge_id IS NOT NULL, evaluated against
// COMMITTED state) loses to the sweep's nudge stamp — the stamp rode the
// RC1 transaction, whose commit trails the sentinel's delivery by up to
// the ~10s bounded-delivery window, so a response to a JUST-DELIVERED
// nudge landed in the ADVISORY arm (extended:false, "no active lease
// nudge") even though the nudge was live in the worker's session.
//
// The fix these pins guard: the nudge slot is stamped in its OWN short
// transaction that COMMITS BEFORE the sentinel is delivered (the
// delivery-time stamp) — a response can only be CAUSED by a delivery,
// so it always arrives after the slot is committed: the response arm by
// causality, never the advisory arm. The abort side: the stamp+delivery
// pass runs only after the sweep's transaction committed, so a failed
// sweep delivers no sentinel at all — the [sentinel live in the session,
// row shows no slot] state (the #2129 trap) is unreachable.
package board_test

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// cancelOnceLiveness wraps the scripted source and cancels the sweep's
// context at the OBSERVATION consult — which rc1Reclaims performs inside
// its open transaction, BEFORE any decision, delivery, or apply write.
// The cancel is the pin's deterministic abort: the sweep's next
// context-consuming statement (an apply write, or the commit) fails and
// the transaction rolls back — standing in for any apply-loop failure a
// production sweep can hit AFTER its sentinels are out.
type cancelOnceLiveness struct {
	inner  *fakeLiveness
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelOnceLiveness) ObserveAssignees(ctx context.Context, sess board.SessionObservations) board.SessionObservationResults {
	c.once.Do(func() { c.cancel() })
	return c.inner.ObserveAssignees(ctx, sess)
}

// TestPin_2129_AbortedSweepDeliversNoSentinel (born-red): a sweep whose
// transaction FAILS after the quiet rung decided a nudge must not have
// delivered the sentinel. On the pre-#2129 code the delivery ran INSIDE
// the sweep transaction, so a rolled-back sweep left the sentinel live
// in the worker's session with no committed nudge slot — the worker's
// response landed in the ADVISORY arm (probe A's "no active lease
// nudge" while the nudge was live). Post-fix the delivery runs in a
// post-commit pass: an aborted sweep delivers NOTHING, and the row
// lapses to the next sweep honestly.
func (s *BoardSuite) TestPin_2129_AbortedSweepDeliversNoSentinel() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	quiet := s.seedTask(e, "2129-quiet-claim", nil, false)
	poison := s.seedTask(e, "2129-abort-poison", nil, false)

	c := s.claimOrFail(ws)
	assignee := s.reloadTask(quiet.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	// The poison row: an identity-less in_progress victim whose
	// wall-clock reclaim write consumes the (canceled) context inside
	// the sweep transaction — guaranteeing the abort on the apply loop
	// itself, independent of the driver's commit-time context handling.
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage='in_progress', lease_expires_at=NULL, assignee_session=NULL
		WHERE id=$1`, poison.ID)
	s.Require().NoError(err)

	// The worker answers from inside the delivery (the delivery lag):
	// the callback fires the heartbeat the moment the sentinel reaches
	// the session, exactly as the probe did.
	type hbOutcome struct {
		res board.HeartbeatResult
		err error
	}
	hbCtx := context.Background()
	hb := make(chan hbOutcome, 4)
	var mu sync.Mutex
	delivered := 0
	nudger := func(_ context.Context, _ string, p board.NudgePayload) error {
		mu.Lock()
		delivered++
		mu.Unlock()
		if p.TaskID == quiet.ID {
			go func() {
				res, err := s.svc.Heartbeat(hbCtx, s.agent("sess", c.ClaimToken), quiet.ID, "", time.Now().UTC())
				hb <- hbOutcome{res: res, err: err}
			}()
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lives := &fakeLiveness{}
	lives.set(assignee, liveQuiet())
	recon := s.pinRecon(&cancelOnceLiveness{inner: lives, cancel: cancel}, nudger)

	s.expireLease(quiet.ID)
	_, err = recon.Sweep(ctx)
	s.Require().Error(err, "the observation-consult cancel aborts the sweep")

	// THE #2129 CONTRACT (born-red on the pre-fix code, which had
	// already delivered): an aborted sweep delivers no sentinel — a
	// delivered nudge without a committed slot is exactly the trap that
	// answered a live nudge with "no active lease nudge".
	mu.Lock()
	d := delivered
	mu.Unlock()
	s.Equal(0, d, "no sentinel may leave a sweep whose transaction did not commit")
	nid, _ := s.nudgeState(quiet.ID)
	s.Empty(nid, "no nudge slot without a committed stamp")
	s.Equal(board.StageInProgress, s.rawTask(quiet.ID).Stage,
		"the abort rolled back cleanly — the claim survives for the next sweep")

	// The clean re-sweep: the quiet claimant is nudged for real now, and
	// the delivery-lag heartbeat lands in the RESPONSE arm — the nudge
	// slot is committed BEFORE the sentinel goes out, so the response
	// cannot race it.
	s.expireLease(quiet.ID)
	s.rc1Sweep(recon)
	mu.Lock()
	d = delivered
	mu.Unlock()
	s.Equal(1, d, "the clean re-sweep nudges the quiet claimant exactly once")

	select {
	case out := <-hb:
		s.Require().NoError(out.err)
		s.True(out.res.Extended,
			"#2129: a heartbeat within the delivery lag of a nudge counts as the RESPONSE (response arm, not advisory)")
		s.NotContains(out.res.Reason, "no active lease nudge")
	case <-time.After(10 * time.Second):
		s.T().Fatalf("the delivery-lag heartbeat never completed — the response was dropped")
	}

	// And the episode is over: slot cleared, live claim, no wedge.
	cleared, _ := s.nudgeState(quiet.ID)
	s.Empty(cleared)
	s.leaseFuture(quiet.ID)
	s.Equal(board.StageInProgress, s.rawTask(quiet.ID).Stage)
}

// TestPin_2129_HeartbeatInDeliveryLagIsResponseArm pins the response
// contract on the clean path: the heartbeat fired the moment the
// sentinel reaches the session (the delivery lag — the fastest possible
// response, the probe's shape) takes the RESPONSE arm, while a PERIODIC
// heartbeat on a nudge-less row stays ADVISORY — the predicate stays
// honest in both directions (never advisory for a live nudge, never
// vacuously-response for a periodic pulse).
func (s *BoardSuite) TestPin_2129_HeartbeatInDeliveryLagIsResponseArm() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2129-lag-response", nil, false)

	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	// Contrast half: a periodic heartbeat on a nudge-less row is
	// advisory — the response arm must stay slot-gated.
	pre, err := s.svc.Heartbeat(context.Background(), s.agent("sess", c.ClaimToken), task.ID, "", time.Now().UTC())
	s.Require().NoError(err)
	s.False(pre.Extended, "a periodic heartbeat with no live nudge is advisory")
	s.Contains(pre.Reason, "no active lease nudge")

	type hbOutcome struct {
		res board.HeartbeatResult
		err error
	}
	hbCtx := context.Background()
	hb := make(chan hbOutcome, 1)
	nudger := func(_ context.Context, _ string, _ board.NudgePayload) error {
		go func() {
			res, err := s.svc.Heartbeat(hbCtx, s.agent("sess", c.ClaimToken), task.ID, "", time.Now().UTC())
			hb <- hbOutcome{res: res, err: err}
		}()
		return nil
	}
	lives := &fakeLiveness{}
	lives.set(assignee, liveQuiet())
	recon := s.pinRecon(lives, nudger)

	s.expireLease(task.ID)
	s.rc1Sweep(recon)

	select {
	case out := <-hb:
		s.Require().NoError(out.err)
		s.True(out.res.Extended,
			"#2129: the delivery-lag heartbeat takes the response arm — the nudge slot is committed before the sentinel is delivered")
		s.NotContains(out.res.Reason, "no active lease nudge")
	case <-time.After(10 * time.Second):
		s.T().Fatalf("the delivery-lag heartbeat never completed — the response was dropped")
	}

	// The episode is over: slot cleared, lease renewed, and the next
	// quiet expiry opens a FRESH episode (a new sentinel at most —
	// never a wedge on the answered one).
	cleared, _ := s.nudgeState(task.ID)
	s.Empty(cleared, "the response consumed the episode")
	s.leaseFuture(task.ID)
	s.Equal(board.StageInProgress, s.rawTask(task.ID).Stage)
}

// TestPin_2129_ReclaimCommitFailureEmitsNothing pins the
// delivery-failure fallback's post-commit-emission discipline (review
// round 0's finding): when the fallback's commit fails, the reclaim
// (overlay + transition + event) rolled back with its transaction —
// the S4 sink must see NOTHING for it and the row keeps the stamped
// slot (its own short transaction committed before the delivery),
// lapsing to the next sweep's re-decide. The kill-test seam
// (nudge.reclaim_commit) fires immediately before the commit and
// returns through the same branch a failed COMMIT takes.
func (s *BoardSuite) TestPin_2129_ReclaimCommitFailureEmitsNothing() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2129-reclaim-commit-fail", nil, false)

	s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	lives := &fakeLiveness{}
	lives.set(assignee, liveQuiet())
	// The delivery fails (bounce/transport), driving the fallback; the
	// failpoint aborts the fallback's commit.
	recon, rec := s.pinReconWithSink(lives, func(context.Context, string, board.NudgePayload) error {
		return errors.New("pin: delivery undecidable")
	})
	rec.pool = s.pool
	s.fps.armAt("nudge.reclaim_commit", errors.New("pin: reclaim commit fails"))
	defer s.fps.disarm("nudge.reclaim_commit")

	s.expireLease(task.ID)
	s.rc1Sweep(recon)

	events, _ := rec.snapshot()
	s.Empty(events,
		"a rolled-back reclaim projects NOTHING — the sink never sees a decision the transaction did not land")

	// The row kept the delivery-time stamp (committed before the
	// delivery): measure-armed, claim intact — the honest \"row lapses
	// to the next sweep\" outcome the fallback's failure log names.
	nid, _ := s.nudgeState(task.ID)
	s.Require().NotEmpty(nid, "the stamp survives the fallback's rollback")
	s.leaseFuture(task.ID)
	row := s.rawTask(task.ID)
	s.Equal(board.StageInProgress, row.Stage)
	s.NotNil(row.ClaimToken)
}
