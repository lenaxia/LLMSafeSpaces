// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

import (
	"context"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// claim_unify_integration_test.go — the EngineClaim ≡ Reclaim
// unification's own pin family (SprintBoard.tla: the model proved the
// two actions structurally identical — both assign a worker with a
// fresh claim token to an unclaimed, unblocked, non-cooling story — so
// the production claiming code is ONE path; the bounce exit clears the
// claim and the engine's sweep serves the row, #2245's
// duplicated-path class dies by construction).
//
// Born-RED against the pre-unification tree (the separate bounce mint):
//   - the engine serving a bounced (in_progress, unclaimed) row at all
//     — the ready-set predicate was backlog-only;
//   - the bounce's re-claim consuming a DRR unit (vft) — the bounce
//     mint never touched the epic's fairness counters;
//   - the 'reclaim' audit event — the bounce mint recorded none;
//   - an unclaimed in_progress row holding NO worker slot and NO cap
//     space — every count was stage-based, so a bounced row waiting on
//     the sweep would eat its own slot (self-starvation at
//     worker_slots=1) and its owner's in-flight cap.
//
// The 1959 bounce pins (bounce_1959_*) stay green unchanged beside this
// family: they pin the CONTRACT (the re-dispatch to the original
// implementer, the fallbacks, the attempts ledger), and the unified
// path serves that same contract through the engine's claim arm.

// seedBouncedRow plants the exact post-clear shape the bounce exit
// leaves: in_progress, NoClaim (token, lease, holder identity, persona
// all cleared), the captured implementer identity retained, the
// attempt ledger untouched.
func (s *BoardSuite) seedBouncedRow(t *board.Task, implementer string, attempts int) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage='in_progress', stage_entered_at=now(),
			claim_token=NULL, lease_expires_at=NULL, assignee_session=NULL, claim_persona=NULL,
			claim_incremented_attempts=false, implementer_session=$2, attempts=$3,
			cooldown_until=NULL, is_blocked=false, pending_input=false, paused=false
		WHERE id=$1`, t.ID, implementer, attempts)
	s.Require().NoError(err)
}

// reclaimEvents returns the engine's unified re-claim audit rows for a
// task (action 'reclaim', id 'engine:reclaim:<task>:<nanos>' — the
// mint-episode discipline; the attempts-keyed 'claim' ids cannot serve
// attempts-stable re-claims).
func (s *BoardSuite) reclaimEvents(t *board.Task) []string {
	rows, err := s.pool.Query(context.Background(),
		`SELECT id FROM board_events WHERE item_id=$1 AND action='reclaim' ORDER BY created_at`, t.ID)
	s.Require().NoError(err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		s.Require().NoError(rows.Scan(&id))
		out = append(out, id)
	}
	return out
}

// TestClaimUnify_EngineServesBouncedRow — THE unification pin: a
// bounced row (in_progress, unclaimed, non-cooling, unblocked) is
// served by the engine's ONE claiming path exactly like a backlog one:
// a grant with a fresh token, NO attempts increment (a bounce is an
// iteration, never an attempt), NO stage transition (already
// in_progress), the 'reclaim' audit row — and the #1959 delivery
// contract intact: the recorded implementer's live session is
// re-dispatched, no fresh spawn fires.
func (s *BoardSuite) TestClaimUnify_EngineServesBouncedRow() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "unify-serve", nil, false)

	spawner := &windowSpawner{}
	redispatch := &redispatchCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithBounceRedispatcher(redispatch.Deliver),
		board.WithTurnEvidenceSource(turnsEvidence{turns: 3}),
		board.WithRoleDirectory(personaRoleDirectory()))

	s.seedBouncedRow(t1, "sess-unify-orig", 1)
	spawnsBefore := len(spawner.claims)

	c, err := svc.ClaimNext(ctx, "w-unify", ws)
	s.Require().NoError(err, "the unified predicate serves the bounced in_progress row (born RED: the backlog-only ready set starved it)")
	s.Require().NotNil(c.Task)
	s.Require().False(c.Escalated)
	s.Require().Equal(t1.ID, c.TaskID)

	// The re-claim arm's ledger: a fresh token, attempts UNTOUCHED, the
	// increment flag false (the throttle rollback stays inert).
	row := s.rawTask(t1.ID)
	s.Require().NotNil(row.ClaimToken)
	s.Require().Equal(board.StageInProgress, row.Stage, "no stage transition — the row was already in_progress")
	s.Require().Equal(1, row.Attempts, "a bounce is an iteration inside the verdict chain, never an attempt")
	s.Require().False(row.ClaimIncr)
	s.Require().NotNil(row.LeaseExp, "the re-claim mints a lease like every claim")

	// The audit row: the engine's 'reclaim' event (the model's Reclaim
	// action; the pre-unification bounce mint recorded no claim-path
	// event at all).
	ids := s.reclaimEvents(t1)
	s.Require().NotEmpty(ids, "the engine's re-claim leaves its 'reclaim' audit row")
	s.Require().Contains(ids[0], "engine:reclaim:"+t1.ID)

	// The #1959 delivery: the ORIGINAL implementer's live session is
	// re-dispatched with the fresh token; no fresh spawn fires.
	s.Require().Len(redispatch.to, 1, "exactly one re-dispatch delivery")
	s.Require().Equal("sess-unify-orig", redispatch.to[0])
	s.Require().Contains(redispatch.texts[0], *row.ClaimToken, "the re-dispatch carries the FRESH re-claim token")
	s.Require().Len(spawner.claims, spawnsBefore, "no fresh spawn when the original implementer is live")
}

// TestClaimUnify_BounceExitClearsAndEngineReclaims — the exit's whole
// behavior: a fail verdict clears the claim (the model's Fail: stage →
// in_progress, claim → NoClaim) and the engine re-claims it in the same
// request's wake — the bounce-side mint with its own thinner guard set
// no longer exists. The row's observable contract is the 1959 one
// (claimed, attempts unchanged, the original implementer served), and
// the re-claim now rides the DRR quota (vft: a served claim) and the
// engine's audit trail ('reclaim') — both invisible to the old mint.
func (s *BoardSuite) TestClaimUnify_BounceExitClearsAndEngineReclaims() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "unify-exit", nil, false)

	spawner := &windowSpawner{}
	redispatch := &redispatchCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithBounceRedispatcher(redispatch.Deliver),
		board.WithTurnEvidenceSource(turnsEvidence{turns: 3}),
		board.WithRoleDirectory(personaRoleDirectory()))

	c, err := svc.ClaimNext(ctx, "w-unify2", ws)
	s.Require().NoError(err)
	s.Require().Equal(t1.ID, c.TaskID)
	implementer := c.Assignee
	s.Require().NotEmpty(implementer)
	vftBefore, _, _ := s.epicDRR(e.ID)
	attempts := s.rawTask(t1.ID).Attempts

	// The forward exit: in_review unclaimed (no persona), the
	// implementer identity captured.
	_, err = svc.MoveStage(ctx, s.agent(implementer, c.ClaimToken), "", c.ShortID, board.StageInReview, "file:///ws/unify.txt", "")
	s.Require().NoError(err)

	// The fail verdict: the bounce clears the claim, the engine's sweep
	// re-claims it in-request.
	out, v, err := svc.RecordVerdict(ctx, s.owner(), "", c.ShortID, board.VerdictInput{
		Verdict:  board.VerdictFail,
		Reviewer: "rev-unify",
		Findings: []board.VerdictFinding{{Severity: board.SeverityBlocker, Pointer: "criterion 0: no evidence"}},
	}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied)
	s.Require().Equal(board.StageInProgress, out.Stage)

	row := s.rawTask(t1.ID)
	s.Require().NotNil(row.ClaimToken, "the engine's re-claim minted the fresh claim")
	s.Require().NotEqual(c.ClaimToken, *row.ClaimToken, "a NEW token, not the review-era one")
	s.Require().Equal(attempts, row.Attempts, "the bounce re-claim never increments attempts")
	s.Require().Equal(implementer, deref(row.Assignee), "the re-claim stamps the recorded implementer (the #1959 mint-stamp shape)")

	// The unified path's own observables (born RED: the separate mint
	// had none of them): the DRR unit consumed (a served claim), the
	// 'reclaim' audit row, the re-dispatch delivery.
	vftAfter, _, _ := s.epicDRR(e.ID)
	s.Require().Equal(vftBefore+1, vftAfter, "the re-claim is a served claim — the DRR unit the bounce mint never consumed")
	s.Require().NotEmpty(s.reclaimEvents(t1), "the engine's 'reclaim' audit row")
	s.Require().Len(redispatch.to, 1)
	s.Require().Equal(implementer, redispatch.to[0], "the re-dispatch reaches the ORIGINAL implementer")
	s.Require().Len(spawner.claims, 1, "no fresh spawn beyond the original implementer's grant (the live original is re-dispatched)")
}

// TestClaimUnify_UnclaimedRowHoldsNoSlotOrCap — the in-flight counts
// are CLAIM-based (a live token IS an in-flight worker): a bounced row
// waiting on the sweep holds NO worker slot and NO in-flight cap space
// — stage-based counting would let it starve its own re-claim at
// worker_slots=1 and park a whole owner at cap=1.
func (s *BoardSuite) TestClaimUnify_UnclaimedRowHoldsNoSlotOrCap() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	// The cap leg (its own workspace — a live claim elsewhere would
	// legitimately hold the owner's cap space): cap=1, the bounced row
	// must not eat the owner's in-flight slot — a second story stays
	// servable.
	ws2 := s.seedWorkspace()
	cfg := s.cfg
	cfg.UserClaimCap = 1
	p2 := s.seedProject(ws2, 2)
	e2 := s.seedEpic(p2, board.EpicActive)
	t2 := s.seedTask(e2, "unify-cap-bounced", nil, false)
	t3 := s.seedTask(e2, "unify-cap-fresh", nil, false)
	s.seedBouncedRow(t2, "sess-unify-orig2", 1)
	svc := board.NewService(s.pool, cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))

	c2, err := svc.ClaimNext(ctx, "w-unify-cap", ws2)
	s.Require().NoError(err, "the unclaimed bounced row holds no cap space — the owner is not at cap (born RED: the stage-based census counted it)")
	s.Require().NotNil(c2.Task)
	// The slot leg: one slot, the bounced row is the ONLY story.
	p1 := s.seedProject(ws, 1)
	e1 := s.seedEpic(p1, board.EpicActive)
	t1 := s.seedTask(e1, "unify-slot", nil, false)
	s.seedBouncedRow(t1, "sess-unify-orig", 1)

	c, err := s.svc.ClaimNext(ctx, "w-unify-slot", ws)
	s.Require().NoError(err, "an unclaimed in_progress row holds no worker slot — the engine must serve it (born RED: stage-based slots starved it)")
	s.Require().Equal(t1.ID, c.TaskID)

	// FIFO over the union: the bounced row (created first) is served
	// before the fresh backlog story — one ready set, one order.
	s.Require().Equal(t2.ID, c2.TaskID, "FIFO over the unified ready set: the older bounced row precedes the fresh story")
	_ = t3
}

// TestClaimUnify_BounceAtCapStillReclaims — the escalation gate arms
// the FRESH-serving arm only (the model's Reclaim carries no attempts
// guard; a bounce is an iteration inside the verdict chain): a bounced
// row at the attempts cap still re-claims, and the escalation lands on
// the story's next FRESH serving (a requeue through backlog), never on
// the verdict chain's continuation.
func (s *BoardSuite) TestClaimUnify_BounceAtCapStillReclaims() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "unify-cap-bounce", nil, false)

	c, err := s.svc.ClaimNext(ctx, "w-unify-capb", ws)
	s.Require().NoError(err)
	s.Require().Equal(t1.ID, c.TaskID)
	_, err = s.svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)

	// The story sits at the attempts cap when the reviewer fails it.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET attempts=$2 WHERE id=$1`, t1.ID, s.cfg.AttemptsCap)
	s.Require().NoError(err)

	_, err = s.svc.MoveStage(ctx, s.owner(), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err)
	row := s.rawTask(t1.ID)
	s.Require().Equal(board.StageInProgress, row.Stage, "the bounced row re-entered in_progress — not the failure terminus")
	s.Require().NotNil(row.ClaimToken, "the re-claim was granted at the cap (an iteration, never an attempt)")
	s.Require().Equal(s.cfg.AttemptsCap, row.Attempts, "attempts stay at the cap")
	s.Require().Nil(row.PendingOrigin, "no escalation — the gate is the fresh-serving arm's")
}

// TestClaimUnify_FreshBacklogClaimUnchanged — the fresh-story arm is
// byte-identical to the pre-unification grant: attempts+1, the
// increment flag true, the 'claim' audit row keyed on attempts, and the
// backlog→in_progress transition row. The unification widened the
// predicate; it changed nothing about the fresh serving.
func (s *BoardSuite) TestClaimUnify_FreshBacklogClaimUnchanged() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "unify-fresh", nil, false)

	c, err := s.svc.ClaimNext(ctx, "w-unify-fresh", ws)
	s.Require().NoError(err)
	s.Require().Equal(t1.ID, c.TaskID)

	row := s.rawTask(t1.ID)
	s.Require().Equal(1, row.Attempts, "the fresh claim increments attempts")
	s.Require().True(row.ClaimIncr, "claim_incremented_attempts rides the increment")
	s.Require().Equal(board.StageInProgress, row.Stage)

	var claimEvents int
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND action='claim'`, t1.ID).Scan(&claimEvents))
	s.Require().Equal(1, claimEvents, "the fresh claim's audit row")

	var transitions int
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT count(*) FROM board_transitions WHERE task_id=$1 AND from_stage='backlog' AND to_stage='in_progress'`, t1.ID).Scan(&transitions))
	s.Require().Equal(1, transitions, "the backlog→in_progress transition row")
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
