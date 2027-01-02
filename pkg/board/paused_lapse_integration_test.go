// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// paused_lapse_integration_test.go — tsk-fuzzy-rodeo-pricks (the
// 2027-01-01 restart park: tsk-basic-okra-rockets paused, its lease
// lapsed, the paused_lapse reclaim struck it 0→1 and archived its
// session). The pins:
//
//   - pause → lapse → reconcile: failure_count unchanged, no cooldown,
//     no session archived, no abort/depose, the implementer kept;
//   - resume → the next claim resumes the SAME implementer (the requeue
//     affinity) with the resume turn, consuming no attempt;
//   - a paused REVIEWER's lapse (the persona pass) is no strike either;
//   - the manager's forgiveStrike: failure_count minus one, audited,
//     refused when there is nothing to forgive, without a reason, mixed
//     with other fields, or by the story's own worker.

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func (s *BoardSuite) overlayCols(id string) (lastFailed bool, lastFailureAt, cooldown *time.Time) {
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT last_attempt_failed, last_failure_at, cooldown_until FROM tasks WHERE id=$1`, id).
		Scan(&lastFailed, &lastFailureAt, &cooldown))
	return
}

func (s *BoardSuite) lastEventPayload(action, taskID string) map[string]any {
	var raw []byte
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT payload FROM board_events WHERE action=$1 AND item_id=$2 ORDER BY created_at DESC LIMIT 1`,
		action, taskID).Scan(&raw))
	var m map[string]any
	s.Require().NoError(json.Unmarshal(raw, &m))
	return m
}

// THE INCIDENT PIN: pause, lapse, reconcile → no strike, no archive, the
// implementer kept; resume → the same implementer resumes.
func (s *BoardSuite) TestPausedLapse_NoStrikeNoArchive_ResumeKeepsImplementer() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "parked-for-restart", nil, false)
	r := s.newRequeueRig(s.cfg)

	c := r.claimNext(s, ws)
	s.Require().Equal(a.ID, c.TaskID)
	implementer := c.Assignee
	s.Require().NotEmpty(implementer)
	attemptsBefore := s.rawTask(a.ID).Attempts

	_, err := r.svc.PauseTask(ctx, s.owner(), "", a.ShortID, "")
	s.Require().NoError(err)

	aborter := &fakeAborter{}
	archives := &archiverRecorder{}
	recon := board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerAborter(aborter.Abort),
		board.WithSessionArchiver(archives.record),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
	s.expireLease(a.ID)
	s.rc1Sweep(recon)

	row := s.rawTask(a.ID)
	s.Equal(board.StageBacklog, row.Stage, "the paused lapse still releases the claim (LAPSE, not freeze)")
	s.Nil(row.ClaimToken)
	s.EqualValues(0, row.FailureCount, "BORN-RED: a paused row's lapse is NOT a failure (pre-fix: 0→1)")
	lastFailed, lastFailureAt, cooldown := s.overlayCols(a.ID)
	s.False(lastFailed, "no failure overlay")
	s.Nil(lastFailureAt, "no failure clock")
	s.Nil(cooldown, "no backoff cooldown")
	requeued, _, imp := s.requeueCols(a.ID)
	s.True(requeued, "the row parks re-queued (attempts-neutral next claim)")
	s.Require().NotNil(imp)
	s.Equal(implementer, *imp, "the implementer identity is kept for the resume's affinity")
	s.Empty(archives.calls, "BORN-RED: no session archived (pre-fix: the deposed session drained)")
	s.Zero(aborter.count(), "no abort: the HALT already stopped the worker")
	s.Zero(s.countEventsFor("reclaim_abort", a.ID), "no depose recorded")

	m := s.lastEventPayload("reclaim", a.ID)
	s.Equal(board.ReclaimReasonPausedLapse, m["reason"])
	s.Equal(false, m["strike"], "recorded as a non-strike release")
	s.Equal(false, m["last_attempt_failed"])

	// Still paused: nothing claims it.
	_, err = r.svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().ErrorIs(err, board.ErrNoCandidate, "the paused flag parks the released row")

	// Resume: the next claim resumes the SAME implementer session.
	_, err = r.svc.ResumeTask(ctx, s.owner(), "", a.ShortID, "", board.ResumeOptions{})
	s.Require().NoError(err)
	spawnsBefore := len(r.spawner.claims)
	c2 := r.claimNext(s, ws)
	s.Require().Equal(a.ID, c2.TaskID)
	s.Equal(implementer, c2.Assignee, "affinity: the resumed claim is stamped for the previous implementer")
	s.Len(r.spawner.claims, spawnsBefore, "no fresh spawn while the implementer lives")
	s.Require().Len(r.redispatch.to, 1)
	s.Equal(implementer, r.redispatch.to[0])
	s.Contains(r.redispatch.texts[0], "BOARD RESUME RE-DISPATCH", "the turn says resumed")
	s.NotContains(r.redispatch.texts[0], "failed review", "never the bounce's failed-review text")
	s.Contains(r.redispatch.texts[0], c2.ClaimToken, "the fresh token rides the turn")
	row = s.rawTask(a.ID)
	s.Equal(board.StageInProgress, row.Stage)
	s.Equal(attemptsBefore, row.Attempts, "the pause-interrupted attempt is not charged twice")
	s.EqualValues(0, row.FailureCount)
}

// The project- and epic-level pause compose the same exemption.
func (s *BoardSuite) TestPausedLapse_EffectivePauseScopeNoStrike() {
	for _, kind := range []string{"project", "epic"} {
		s.Run(kind, func() {
			ctx := context.Background()
			_, c := s.seedClaimedTask("pause-scope-strike-" + kind)
			var projectID, epicID string
			s.Require().NoError(s.pool.QueryRow(ctx,
				`SELECT project_id::text, epic_id::text FROM tasks WHERE id=$1`, c.TaskID).Scan(&projectID, &epicID))
			if kind == "project" {
				_, err := s.svc.PauseProject(ctx, s.owner(), projectID, "", "")
				s.Require().NoError(err)
			} else {
				_, err := s.pool.Exec(ctx, `UPDATE epics SET status='paused' WHERE id=$1`, epicID)
				s.Require().NoError(err)
			}
			s.expireLease(c.TaskID)
			s.rc1Sweep(s.pinRecon(&fakeLiveness{}, (&fakeNudger{}).Send))
			row := s.rawTask(c.TaskID)
			s.Equal(board.StageBacklog, row.Stage)
			s.EqualValues(0, row.FailureCount, "a %s-level pause lapse is no strike", kind)
		})
	}
}

// The in_review twin: a PAUSED reviewer's lapse (the persona pass) costs
// no strike, parks no backoff and deposes nothing.
func (s *BoardSuite) TestPausedLapse_PersonaLapseNoStrike() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "paused-reviewer-lapse", nil, false)

	spawner := &s8Spawner{}
	aborter := &fakeAborter{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithWorkerAborter(aborter.Abort),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})
	recon := board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithWorkerAborter(aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	c, err := svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	s.Require().NotNil(s.rawTask(task.ID).ClaimToken, "the reviewer claim minted")
	_, err = svc.PauseTask(ctx, s.owner(), task.ID, "", "")
	s.Require().NoError(err)

	s.expireLease(task.ID)
	s.fps.armAt("persona.post", errors.New("pin: stop after the persona pass"))
	_, err = recon.Sweep(ctx)
	s.Require().Error(err)
	s.fps.disarm("persona.post")

	row := s.rawTask(task.ID)
	s.Nil(row.ClaimToken, "the paused reviewer's lapse released the claim")
	s.EqualValues(0, row.FailureCount, "BORN-RED: a paused reviewer's lapse is no strike")
	_, _, cooldown := s.overlayCols(task.ID)
	s.Nil(cooldown, "no backoff")
	s.Zero(aborter.count(), "the paused reviewer is not deposed (the HALT stopped it)")
	s.Equal(board.ReclaimReasonPausedLapse, s.lastEventPayload("reclaim", task.ID)["reason"])
}

// --- forgiveStrike -------------------------------------------------------

func (s *BoardSuite) seedStrikes(taskID string, n int) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET failure_count=$2, last_attempt_failed=true, last_failure_at=now(),
			cooldown_until=now() + interval '1 hour' WHERE id=$1`, taskID, n)
	s.Require().NoError(err)
}

func (s *BoardSuite) TestForgiveStrike_ManagerForgivesOneAudited() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "wrongly-struck", nil, false)
	s.seedStrikes(a.ID, 2)
	mgr := s.managerActorOn(ws, "orchestrator-session")
	forgive := func(reason string) error {
		_, err := s.svc.UpdateTask(ctx, mgr, "", a.ShortID,
			board.TaskInput{ForgiveStrike: &board.StrikeForgiveness{Reason: reason}}, "")
		return err
	}

	s.Require().NoError(forgive("paused_lapse strike from the 2027-01-01 restart park"))
	row := s.rawTask(a.ID)
	s.EqualValues(1, row.FailureCount, "failure_count minus one")
	lastFailed, lastFailureAt, cooldown := s.overlayCols(a.ID)
	s.True(lastFailed, "one strike remains: the overlay stays (last_attempt_failed == failure_count > 0)")
	s.NotNil(lastFailureAt)
	s.Nil(cooldown, "the forgiven strike's backoff is released")

	m := s.lastEventPayload(board.ActionForgiveStrike, a.ID)
	s.Equal("paused_lapse strike from the 2027-01-01 restart park", m["reason"])
	s.EqualValues(2, m["failure_count_before"])
	s.EqualValues(1, m["failure_count_after"])
	var actor []byte
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT actor FROM board_events WHERE action=$1 AND item_id=$2`, board.ActionForgiveStrike, a.ID).Scan(&actor))
	s.Contains(string(actor), "orchestrator-session", "the audit row names who forgave")

	s.Require().NoError(forgive("second strike was the same park"))
	row = s.rawTask(a.ID)
	s.EqualValues(0, row.FailureCount)
	lastFailed, lastFailureAt, _ = s.overlayCols(a.ID)
	s.False(lastFailed, "at zero the failure overlay clears")
	s.Nil(lastFailureAt)
	s.Equal(2, s.countEventsFor(board.ActionForgiveStrike, a.ID))

	var ge *board.GuardError
	err := forgive("nothing left")
	s.Require().ErrorAs(err, &ge)
	s.Equal(board.GuardInput, ge.Code, "refused at failure_count 0 (never below zero)")
	s.Equal(2, s.countEventsFor(board.ActionForgiveStrike, a.ID), "a refusal audits nothing")
}

func (s *BoardSuite) TestForgiveStrike_Refusals() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	_ = s.seedTask(e, "struck-claimed", nil, false)
	c := s.claimOrFail(ws)
	s.seedStrikes(c.TaskID, 1)
	assignee := s.reloadTask(c.TaskID).AssigneeSession
	s.Require().NotEmpty(assignee)

	var ge *board.GuardError
	_, err := s.svc.UpdateTask(ctx, s.managerActorOn(ws, "mgr"), c.TaskID, "",
		board.TaskInput{ForgiveStrike: &board.StrikeForgiveness{Reason: "  "}}, "")
	s.Require().ErrorAs(err, &ge)
	s.Equal(board.GuardInput, ge.Code, "a reason is required")

	_, err = s.svc.UpdateTask(ctx, s.managerActorOn(ws, "mgr"), c.TaskID, "",
		board.TaskInput{Title: "retitle", ForgiveStrike: &board.StrikeForgiveness{Reason: "x"}}, "")
	s.Require().ErrorAs(err, &ge)
	s.Equal(board.GuardInput, ge.Code, "forgiveStrike rides alone")

	_, err = s.svc.UpdateTask(ctx, s.managerActorOn(ws, assignee), c.TaskID, "",
		board.TaskInput{ForgiveStrike: &board.StrikeForgiveness{Reason: "mine"}}, "")
	s.Require().ErrorAs(err, &ge)
	s.Equal(board.GuardManagerSurface, ge.Code, "the story's own worker never forgives its strikes")

	s.EqualValues(1, s.rawTask(c.TaskID).FailureCount, "every refusal left the count alone")
	s.Zero(s.countEventsFor(board.ActionForgiveStrike, c.TaskID))
}

// requirePausedReleaseNoStrike: the claim is gone, no strike, no backoff.
func (s *BoardSuite) requirePausedReleaseNoStrike(taskID, arm string) {
	row := s.rawTask(taskID)
	s.Require().Nil(row.ClaimToken, "%s: the paused row's claim is released", arm)
	s.EqualValues(0, row.FailureCount, "%s: a paused row never gains a strike", arm)
	lastFailed, lastFailureAt, cooldown := s.overlayCols(taskID)
	s.False(lastFailed, "%s: no failure overlay", arm)
	s.Nil(lastFailureAt, "%s: no failure clock", arm)
	s.Nil(cooldown, "%s: no park-originated backoff gates the claim after resume", arm)
}

// The phantom reap (the owner session gone from the index) on a PAUSED row.
func (s *BoardSuite) TestPausedLapse_PhantomReapNoStrikeNoCooldown() {
	ctx := context.Background()
	recon := s.phantomRecon(nil)
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "paused-phantom", nil, false)
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.claimRegistered(ws)
	_, err := s.svc.PauseTask(ctx, s.owner(), c.TaskID, "", "")
	s.Require().NoError(err)
	s.ageMintRefreshLeaseLong(c.TaskID)
	s.deleteIndexedSession(ws, "sess-"+c.Task.ShortID)

	res, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(1, res.PhantomReaps, "the phantom arm took the paused claim")
	s.requirePausedReleaseNoStrike(c.TaskID, "phantom reap")
	m := s.lastEventPayload("reclaim", c.TaskID)
	s.Equal(true, m["paused"])
	s.Equal(false, m["last_attempt_failed"])

	// The next sweep's RC1 takes the tokenless paused row: still no strike.
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	s.Equal(board.StageBacklog, s.rawTask(c.TaskID).Stage)
	s.requirePausedReleaseNoStrike(c.TaskID, "phantom reap + RC1")

	// Review r2: the phantom arm carries the implementer too.
	original := c.Assignee
	s.Require().NotEmpty(original)
	requeued, _, imp := s.requeueCols(c.TaskID)
	s.True(requeued)
	s.Require().NotNil(imp, "BORN-RED: the phantom arm's paused branch carries the assignee into implementer_session")
	s.Equal(original, *imp)

	// The workspace returns and the supervisor re-registers the session:
	// resume re-dispatches the SAME implementer, no fresh spawn.
	s.registerSession(ws, "sess-"+c.Task.ShortID)
	r := s.newRequeueRig(s.cfg)
	_, err = r.svc.ResumeTask(ctx, s.owner(), c.TaskID, "", "", board.ResumeOptions{})
	s.Require().NoError(err)
	c2 := r.claimNext(s, ws)
	s.Require().Equal(c.TaskID, c2.TaskID)
	s.Equal(original, c2.Assignee, "resume keeps the implementer across the phantom-reap path")
	s.Empty(r.spawner.claims, "no fresh spawn while the implementer lives")
	s.Require().Len(r.redispatch.to, 1)
	s.Equal(original, r.redispatch.to[0])
	s.Contains(r.redispatch.texts[0], "BOARD RESUME RE-DISPATCH")
}

// The stale-lease chain reconcile (the session resolves but shows no live
// process — the post-restart class) on a PAUSED row.
func (s *BoardSuite) TestPausedLapse_ChainReconcileNoStrikeNoCooldown() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "paused-chain-ghost", nil, false)
	liveSrc := &fakeSessionLiveSource{}
	frozenSrc := &fakeSuspendSource{}
	liveSrc.setLive(ws, "sess-"+task.ShortID)
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSuspendSource(frozenSrc),
		board.WithSessionLiveSource(liveSrc))
	c := s.claimRegistered(ws)
	_, err := s.svc.PauseTask(ctx, s.owner(), c.TaskID, "", "")
	s.Require().NoError(err)
	liveSrc.setLive(ws) // the restart: no process evidence
	s.ageMintRefreshLeaseLong(c.TaskID)
	time.Sleep(600 * time.Millisecond)

	res, err := s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond).Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(1, res.ResumeReaps, "the chain check reaped the paused ghost")
	s.hasEventWith(c.TaskID, "reclaim", board.ReclaimReasonStaleLease)
	s.requirePausedReleaseNoStrike(c.TaskID, "chain reconcile")
	s.Equal(true, s.lastEventPayload("reclaim", c.TaskID)["paused"])
	original := c.Assignee
	s.Require().NotEmpty(original)

	// Review r1: the restart path keeps the implementer. The chain arm
	// cleared the claim (stage kept); the next sweep's RC1 paused-lapse
	// release parks the row — the implementer identity survives both.
	liveSrc.setLive(ws, "sess-"+task.ShortID) // the restart brought the session back
	_, err = s.resumeRecon(frozenSrc, liveSrc, 500*time.Millisecond).Sweep(ctx)
	s.Require().NoError(err)
	s.Equal(board.StageBacklog, s.rawTask(c.TaskID).Stage)
	s.requirePausedReleaseNoStrike(c.TaskID, "chain reconcile + RC1")
	requeued, _, imp := s.requeueCols(c.TaskID)
	s.True(requeued)
	s.Require().NotNil(imp, "BORN-RED: the chain arm's paused branch carries the assignee into implementer_session")
	s.Equal(original, *imp)

	// Resume: the SAME implementer is re-dispatched, no fresh spawn.
	r := s.newRequeueRig(s.cfg)
	_, err = r.svc.ResumeTask(ctx, s.owner(), c.TaskID, "", "", board.ResumeOptions{})
	s.Require().NoError(err)
	c2 := r.claimNext(s, ws)
	s.Require().Equal(c.TaskID, c2.TaskID)
	s.Equal(original, c2.Assignee, "resume keeps the implementer across the restart path")
	s.Empty(r.spawner.claims, "no fresh spawn while the implementer lives")
	s.Require().Len(r.redispatch.to, 1)
	s.Equal(original, r.redispatch.to[0])
	s.Contains(r.redispatch.texts[0], "BOARD RESUME RE-DISPATCH")
}

// The manager depose of a PAUSED row's lapsed claim: accelerated reclaim,
// same no-strike release.
func (s *BoardSuite) TestPausedLapse_DeposeNoStrikeNoCooldown() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "paused-depose", nil, false)
	lives := &fakeLiveness{}
	s.svc = s.newDeposeService(&fakeMessenger{}, lives)
	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	assignee := s.rawTask(t.ID).Assignee
	s.Require().NotNil(assignee)
	_, err := s.svc.PauseTask(ctx, s.owner(), t.ID, "", "")
	s.Require().NoError(err)
	s.expireLease(t.ID)
	lives.set(*assignee, board.AssigneeObservation{Observed: true, Exists: false})

	out, err := s.svc.DeposeTask(ctx, s.agentManager(ws, "orchestrator-depose"), "", t.ShortID, deposePtr(), "")
	s.Require().NoError(err)
	s.Equal(board.StageBacklog, out.Stage, "the depose still requeues")
	s.requirePausedReleaseNoStrike(t.ID, "depose")
}
