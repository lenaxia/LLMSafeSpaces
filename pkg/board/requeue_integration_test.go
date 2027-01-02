// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// requeue_integration_test.go — tsk-torrid-pulley-types (owner decision
// 2026-12-30): a fail verdict re-queues the story to BACKLOG instead of
// bouncing it in_review → in_progress through #2720's slot-gate
// exemption. The pins:
//
//   - at the project's cap the fail verdict lands backlog: no overshoot,
//     no strike, no attempt, the reviewer claim ended;
//   - when a seat frees, the re-queued story is the NEXT story picked
//     (ahead of an older never-started story), resuming the previous
//     implementer's session, with the latest findings leading the turn;
//   - FIFO among re-queued stories, all ahead of never-started backlog;
//   - affinity falls back to a fresh spawn when the implementer is gone;
//   - the review-round cap ends the loop: failed, escalated, needs a human;
//   - a still-running implementer is stopped (pause-mode abort, then
//     HALT) before the row moves.

import (
	"context"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// modeAborter records every abort with its pause-mode mark and the row's
// stage AT the abort (the "stopped before the requeue" ordering).
type modeAborter struct {
	mu    sync.Mutex
	calls []modeAbort
	stage func(taskID string) string
}

type modeAbort struct {
	task, session, stageAtAbort string
	pause                       bool
}

func (m *modeAborter) Abort(ctx context.Context, taskID, session string) error {
	st := ""
	if m.stage != nil {
		st = m.stage(taskID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, modeAbort{task: taskID, session: session, stageAtAbort: st, pause: agent.IsPauseAbort(ctx)})
	return nil
}

type requeueRig struct {
	svc        *board.Service
	spawner    *windowSpawner
	redispatch *redispatchCapture
	busy       *fakeBusySource
	msgs       *fakeMessenger
	aborts     *modeAborter
}

func (s *BoardSuite) newRequeueRig(cfg board.EngineConfig) *requeueRig {
	r := &requeueRig{
		spawner:    &windowSpawner{},
		redispatch: &redispatchCapture{},
		busy:       &fakeBusySource{},
		msgs:       &fakeMessenger{},
	}
	r.aborts = &modeAborter{stage: func(id string) string { return s.rawTask(id).Stage }}
	r.svc = board.NewService(s.pool, cfg,
		board.WithWorkerSpawner(r.spawner.Spawn),
		board.WithBounceRedispatcher(r.redispatch.Deliver),
		board.WithTurnEvidenceSource(turnsEvidence{turns: 3}),
		board.WithBusySource(r.busy),
		board.WithWorkerMessenger(r.msgs.Deliver),
		board.WithWorkerAborter(r.aborts.Abort),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	return r
}

// claimNext claims through the rig's service.
func (r *requeueRig) claimNext(s *BoardSuite, ws string) *board.Claim {
	c, err := r.svc.ClaimNext(context.Background(), "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().False(c.Escalated)
	return c
}

// toReview claims the expected story, moves it to in_review (the reviewer
// persona mints) and returns the implementer session + reviewer token.
func (s *BoardSuite) rigToReview(r *requeueRig, ws string, task *board.Task) (implementer, reviewerTok string) {
	c := r.claimNext(s, ws)
	s.Require().Equal(task.ID, c.TaskID)
	s.Require().NotEmpty(c.Assignee)
	_, err := r.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", task.ShortID,
		board.StageInReview, "https://evidence.example/"+task.ShortID, "")
	s.Require().NoError(err)
	tok, _ := s.claimPersona(task.ID)
	s.Require().NotNil(tok)
	return c.Assignee, *tok
}

func (s *BoardSuite) failWith(r *requeueRig, task *board.Task, reviewerTok, pointer string) *board.Verdict {
	_, v, err := r.svc.RecordVerdict(context.Background(), s.agent("reviewer", reviewerTok), "", task.ShortID, board.VerdictInput{
		Verdict: board.VerdictFail, Reviewer: "rev-requeue",
		Findings: []board.VerdictFinding{{Severity: board.SeverityBlocker, Pointer: pointer}},
	}, "")
	s.Require().NoError(err)
	return v
}

func (s *BoardSuite) requeueCols(id string) (requeued bool, rounds int, implementer *string) {
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT requeued_at IS NOT NULL, review_rounds, implementer_session FROM tasks WHERE id=$1`, id).
		Scan(&requeued, &rounds, &implementer))
	return
}

// THE OWNER'S PIN: the project is at its cap, the reviewer fails the
// story, the story goes to backlog (no overshoot, no strike, no attempt);
// when a seat frees it is the next story picked — ahead of an OLDER
// never-started story — and it resumes the same implementer session.
func (s *BoardSuite) TestVerdictRequeue_AtCapToBacklogThenNextPickResumesImplementer() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	r := s.newRequeueRig(s.cfg)
	s.setStagePersonas(r.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	older := s.seedTask(e, "never-started-older", nil, false) // created FIRST
	_, err := r.svc.PauseTask(ctx, s.owner(), "", older.ShortID, "")
	s.Require().NoError(err)
	a := s.seedTask(e, "fails-review", nil, false)
	holder := s.seedTask(e, "holder", nil, true)

	implementer, reviewerTok := s.rigToReview(r, ws, a)
	ch := r.claimNext(s, ws) // fills the project's one slot
	s.Require().Equal(holder.ID, ch.TaskID)
	_, err = r.svc.ResumeTask(ctx, s.owner(), "", older.ShortID, "", board.ResumeOptions{})
	s.Require().NoError(err)
	s.Require().Equal(1, s.slotsFor(s.healthNow(), p).InUse, "the project is AT worker_slots")
	before := s.rawTask(a.ID)

	v := s.failWith(r, a, reviewerTok, "pkg/x.go:42 the latest finding")
	s.Require().True(v.Applied, "a fail verdict always applies — nothing is minted, so no gate can refuse it (got %s)", v.Transition)
	s.Require().Equal(board.StageBacklog, v.Transition)
	s.Require().Empty(board.VerdictNotice(v))

	row := s.rawTask(a.ID)
	s.Require().Equal(board.StageBacklog, row.Stage, "fail verdict → backlog")
	s.Require().Nil(row.ClaimToken, "the reviewer's claim ended; nothing was minted")
	s.Require().EqualValues(0, row.FailureCount, "a fail-verdict requeue is not a failure")
	s.Require().Equal(before.Attempts, row.Attempts, "a review round consumes no attempt")
	requeued, rounds, imp := s.requeueCols(a.ID)
	s.Require().True(requeued)
	s.Require().Equal(1, rounds)
	s.Require().NotNil(imp)
	s.Require().Equal(implementer, *imp, "the implementer identity is kept for affinity")

	h := s.healthNow()
	s.Require().Equal(1, s.slotsFor(h, p).InUse, "NO overshoot: the verdict minted no claim")
	s.Require().True(h.SlotGate.OK)
	_, err = r.svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().ErrorIs(err, board.ErrNoCandidate, "the requeued story waits for a seat like any backlog story (no exemption)")

	// A seat frees: the re-queued story is the NEXT pick — not the older
	// never-started story — and it resumes the same implementer session.
	_, err = r.svc.MoveStage(ctx, s.agent(ch.Assignee, ch.ClaimToken), "", holder.ShortID, board.StageDone, "https://evidence.example/holder", "")
	s.Require().NoError(err)
	spawnsBefore := len(r.spawner.claims)
	c := r.claimNext(s, ws)
	s.Require().Equal(a.ID, c.TaskID, "the re-queued story is picked ahead of never-started backlog")
	s.Require().Equal(implementer, c.Assignee, "affinity: the claim is stamped for the previous implementer")
	s.Require().Len(r.spawner.claims, spawnsBefore, "no fresh spawn while the implementer is alive")
	s.Require().Len(r.redispatch.to, 1)
	s.Require().Equal(implementer, r.redispatch.to[0], "the turn resumes the SAME implementer session")
	s.Require().Contains(r.redispatch.texts[0], c.ClaimToken)
	s.Require().Contains(r.redispatch.texts[0], "LATEST REVIEW FAILED", "the latest fail findings lead the turn")
	s.Require().Contains(r.redispatch.texts[0], "pkg/x.go:42 the latest finding")
	row = s.rawTask(a.ID)
	s.Require().Equal(board.StageInProgress, row.Stage)
	s.Require().Equal(before.Attempts, row.Attempts, "the requeued claim consumes no attempt")
	s.Require().False(row.ClaimIncr, "claim_incremented_attempts=false on the requeued claim")
	requeued, _, _ = s.requeueCols(a.ID)
	s.Require().False(requeued, "requeued_at clears with the mint")
	s.Require().Equal(1, s.slotsFor(s.healthNow(), p).InUse)

	// And the never-started story is next once the seat frees again.
	_, err = r.svc.MoveStage(ctx, s.agent(implementer, c.ClaimToken), "", a.ShortID, board.StageInReview, "https://evidence.example/a2", "")
	s.Require().NoError(err)
	c2 := r.claimNext(s, ws)
	s.Require().Equal(older.ID, c2.TaskID)
}

// FIFO among re-queued stories (by requeued_at), all ahead of
// never-started backlog — within the one project.
func (s *BoardSuite) TestVerdictRequeue_FIFOAmongRequeuedAheadOfNeverStarted() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 3)
	e := s.seedEpic(p, board.EpicActive)
	r := s.newRequeueRig(s.cfg)
	s.setStagePersonas(r.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	x := s.seedTask(e, "x", nil, false)
	y := s.seedTask(e, "y", nil, false)
	_, xTok := s.rigToReview(r, ws, x)
	_, yTok := s.rigToReview(r, ws, y)
	z := s.seedTask(e, "z-never-started", nil, false)
	// y fails FIRST, then x: FIFO by requeued_at, not by creation.
	s.Require().True(s.failWith(r, y, yTok, "y:1").Applied)
	s.Require().True(s.failWith(r, x, xTok, "x:1").Applied)

	s.Require().Equal(y.ID, r.claimNext(s, ws).TaskID, "first re-queued, first picked")
	s.Require().Equal(x.ID, r.claimNext(s, ws).TaskID)
	s.Require().Equal(z.ID, r.claimNext(s, ws).TaskID, "never-started backlog after every re-queued story")
}

// Affinity is a preference, never a wait: a gone implementer (the
// durable tombstone the #1966 retainer's delete leaves) means a fresh
// spawn, the normal path.
func (s *BoardSuite) TestVerdictRequeue_GoneImplementerFallsBackToFreshSpawn() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	r := s.newRequeueRig(s.cfg)
	s.setStagePersonas(r.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})
	a := s.seedTask(e, "gone-implementer", nil, false)

	implementer, tok := s.rigToReview(r, ws, a)
	s.Require().True(s.failWith(r, a, tok, "a:1").Applied)
	_, err := s.pool.Exec(ctx, `INSERT INTO session_tombstones (workspace_id, session_id, short_id) VALUES ($1, $2, $2)`, ws, implementer)
	s.Require().NoError(err)

	spawnsBefore := len(r.spawner.claims)
	c := r.claimNext(s, ws)
	s.Require().Equal(a.ID, c.TaskID)
	s.Require().Empty(r.redispatch.to, "a gone implementer is never messaged")
	s.Require().Len(r.spawner.claims, spawnsBefore+1, "the claim spawns fresh")
	row := s.rawTask(a.ID)
	s.Require().NotNil(row.Assignee)
	s.Require().NotEqual(implementer, *row.Assignee, "the fresh worker's identity, not the gone one")
}

// The review-round cap ends the loop: the fail verdict that brings the
// story to the cap lands it failed (escalated, needs a human) instead of
// re-queuing; rearm resets the rounds.
func (s *BoardSuite) TestVerdictRequeue_ReviewRoundCapFailsForAHuman() {
	ctx := context.Background()
	cfg := s.cfg
	cfg.ReviewRoundCap = 2
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	r := s.newRequeueRig(cfg)
	s.setStagePersonas(r.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})
	a := s.seedTask(e, "loops", nil, false)

	_, tok := s.rigToReview(r, ws, a)
	s.Require().True(s.failWith(r, a, tok, "round 1").Applied)
	s.Require().Equal(board.StageBacklog, s.rawTask(a.ID).Stage)
	_, tok = s.rigToReview(r, ws, a)
	v := s.failWith(r, a, tok, "round 2")
	s.Require().True(v.Applied)
	s.Require().Equal(board.StageFailed, v.Transition, "the cap's fail verdict lands failed")

	row := s.rawTask(a.ID)
	s.Require().Equal(board.StageFailed, row.Stage)
	s.Require().NotNil(row.PendingOrigin)
	s.Require().Equal(board.PendingOriginEscalated, *row.PendingOrigin, "needs a human")
	s.Require().Nil(row.ClaimToken)
	s.Require().EqualValues(0, row.FailureCount, "review rounds are not strikes")
	s.Require().Equal(1, row.Attempts, "the whole loop consumed one attempt")
	s.hasEventWith(a.ID, "escalate", "review-round cap reached")
	_, err := r.svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().ErrorIs(err, board.ErrNoCandidate, "a capped story is never re-picked")

	_, err = r.svc.RearmTask(ctx, s.owner(), "", a.ShortID, "")
	s.Require().NoError(err)
	_, rounds, _ := s.requeueCols(a.ID)
	s.Require().Equal(0, rounds, "rearm is a fresh judgment: the rounds reset")
}

// The implementer is idle before the seat is handed on: a fail verdict
// landing while the implementer's turn still runs applies the pause-mode
// abort, then HALT, BEFORE the row moves to backlog. An idle implementer
// is left alone.
func (s *BoardSuite) TestVerdictRequeue_RunningImplementerPauseAbortThenHalt() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	r := s.newRequeueRig(s.cfg)
	s.setStagePersonas(r.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})
	busy := s.seedTask(e, "still-running", nil, false)
	idle := s.seedTask(e, "idle", nil, false)

	busyImp, busyTok := s.rigToReview(r, ws, busy)
	_, idleTok := s.rigToReview(r, ws, idle)
	r.busy.set(busyImp, true)

	s.Require().True(s.failWith(r, busy, busyTok, "busy:1").Applied)
	s.Require().Len(r.aborts.calls, 1)
	ab := r.aborts.calls[0]
	s.Require().Equal(busyImp, ab.session)
	s.Require().True(ab.pause, "the PAUSE-MODE abort (no re-queue of drained steering)")
	s.Require().Equal(board.StageInReview, ab.stageAtAbort, "the turn is stopped BEFORE the row moves to backlog")
	s.Require().NotEmpty(r.msgs.calls)
	s.Require().Contains(r.msgs.calls[0], board.DirectiveHalt+":"+busyImp+":", "then HALT to the implementer")
	s.Require().Equal(board.StageBacklog, s.rawTask(busy.ID).Stage)

	s.Require().True(s.failWith(r, idle, idleTok, "idle:1").Applied)
	s.Require().Len(r.aborts.calls, 1, "an idle implementer is not aborted")
}

// claimEvents returns the payloads of the task's grant events (claim
// and task_start), oldest first.
func (s *BoardSuite) claimEvents(taskID string) []map[string]any {
	rows, err := s.pool.Query(context.Background(),
		`SELECT payload FROM board_events WHERE item_kind='task' AND item_id=$1 AND action IN ('claim','task_start') ORDER BY created_at, id`, taskID)
	s.Require().NoError(err)
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var p map[string]any
		s.Require().NoError(rows.Scan(&p))
		out = append(out, p)
	}
	s.Require().NoError(rows.Err())
	return out
}

// Review round 1 (PR #2730): a re-queued story whose attempts already
// reached the cap is GRANTED by the drive — the attempts cap never ends a
// review loop (the review-round cap does), the same as TaskStart — and
// every re-queued claim's audit event lands (its id is discriminated by
// the review round, so it never collides with the claim that set the
// attempts value).
func (s *BoardSuite) TestVerdictRequeue_AttemptsCapRequeuedClaimGranted() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	r := s.newRequeueRig(s.cfg)
	s.setStagePersonas(r.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	a := s.seedTask(e, "attempts-at-cap", nil, false)
	// Two attempts already burned: the next (implementer) claim takes the
	// row TO the cap, so the re-queued claim mints the same attempts value.
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET attempts=$2 WHERE id=$1`, a.ID, s.cfg.AttemptsCap-1)
	s.Require().NoError(err)
	_, tok := s.rigToReview(r, ws, a)
	s.Require().Equal(s.cfg.AttemptsCap, s.rawTask(a.ID).Attempts)
	s.Require().True(s.failWith(r, a, tok, "round 1").Applied)

	// The drive grants (it used to escalate at attempts >= cap).
	c := r.claimNext(s, ws)
	s.Require().Equal(a.ID, c.TaskID)
	row := s.rawTask(a.ID)
	s.Require().Equal(board.StageInProgress, row.Stage)
	s.Require().Equal(s.cfg.AttemptsCap, row.Attempts, "the re-queued claim consumes no attempt")
	s.Require().False(row.ClaimIncr)
	evs := s.claimEvents(a.ID)
	s.Require().Len(evs, 2, "the first claim AND the re-queued claim are both audited")
	s.Require().Equal(true, evs[1]["requeued"])

	// Round 2 through TaskStart: also granted, also audited.
	_, err = r.svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", a.ShortID, board.StageInReview, "https://evidence.example/r2", "")
	s.Require().NoError(err)
	tok2, _ := s.claimPersona(a.ID)
	s.Require().NotNil(tok2)
	s.Require().True(s.failWith(r, a, *tok2, "round 2").Applied)
	tc, err := r.svc.TaskStart(ctx, s.owner(), "", a.ShortID, "")
	s.Require().NoError(err)
	s.Require().False(tc.Escalated)
	s.Require().Equal(s.cfg.AttemptsCap, s.rawTask(a.ID).Attempts)
	evs = s.claimEvents(a.ID)
	s.Require().Len(evs, 3)
	s.Require().Equal(true, evs[2]["requeued"])
}
