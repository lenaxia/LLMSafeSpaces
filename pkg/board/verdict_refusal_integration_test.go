// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// verdict_refusal_integration_test.go — tsk-salted-hurdle-covers
// (2026-12-29). The incidents: a reviewer's fail verdict on a project at
// worker_slots was refused by the bounce's slot gate (200, applied=false),
// the idle reviewer was reaped for a strike, and fresh reviewers
// re-failed the story to the attempts cap (tsk-dual-snorkel-covers: 4
// reaps in 23 min); the approve twin — an unmet criterion refused every
// approve by the Done guard (tsk-wooden-nutmeg-stencils, escalated at
// failure_count 5). The pins:
//
//   - the fail-verdict bounce is slot-gate EXEMPT (applies at the cap,
//     implementer claim minted, no strike) while normal dispatch stays
//     gated and the project drains back under its cap;
//   - a paused story still refuses the bounce — and the refusal costs
//     no strike when the reaper takes the answered reviewer;
//   - an approve refused by the Done guard costs no strike, the
//     response names the unmet criteria and the next step, repeated
//     refusals surface on board_health.verdict_loops, and the reviewer
//     acting on the next step completes the story;
//   - born-red control: an UNANSWERED reviewer reaped in the same sweep
//     still takes its strike (the exemption is scoped to answered claims).

import (
	"context"
	"strings"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// toReviewWithPersona claims the next story in ws, moves it to in_review
// (minting the reviewer persona claim), and returns the reviewer token.
func (s *BoardSuite) toReviewWithPersona(ws string, task *board.Task) string {
	c := s.claimOrFail(ws)
	s.Require().Equal(task.ID, c.TaskID)
	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", task.ShortID,
		board.StageInReview, "https://evidence.example/"+task.ShortID, "")
	s.Require().NoError(err)
	tok, persona := s.claimPersona(task.ID)
	s.Require().NotNil(tok, "the in_review entry minted the reviewer persona claim")
	s.Require().NotNil(persona)
	return *tok
}

// stampReviewer records the reviewer's session identity (the async
// spawn-stamp's effect) so the stale-lease arms can address it.
func (s *BoardSuite) stampReviewer(taskID, session string) {
	_, err := s.pool.Exec(context.Background(), `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, taskID, session)
	s.Require().NoError(err)
}

// personaRecon is a reconciler that resolves the stage persona (the
// role directory) — the persona lapse + re-arm passes need it.
func (s *BoardSuite) personaRecon() *board.Reconciler {
	return board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
}

func failVerdict() board.VerdictInput {
	return board.VerdictInput{Verdict: board.VerdictFail, Reviewer: "reviewer-x",
		Findings: []board.VerdictFinding{{Severity: board.SeverityBlocker, Pointer: "pkg/x.go:1"}}}
}

// TestVerdictBounce_FailAtSlotCapBouncesWithoutStrike — THE INCIDENT,
// fixed: the project is at worker_slots, the reviewer fails the story,
// and the bounce APPLIES (in_progress, a fresh implementer claim, no
// strike). Normal dispatch stays gated (it counts the bounce claim), and
// the project drains back under its cap as stories complete.
func (s *BoardSuite) TestVerdictBounce_FailAtSlotCapBouncesWithoutStrike() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "bounce-me", nil, false)
	b := s.seedTask(e, "holder", nil, true)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	reviewerTok := s.toReviewWithPersona(ws, a)
	cb := s.claimOrFail(ws) // fills the project's one slot
	require.Equal(s.T(), b.ID, cb.TaskID)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse, "the project is AT worker_slots")
	before := s.rawTask(a.ID)

	out, v, err := s.svc.RecordVerdict(ctx, s.agent("reviewer-x", reviewerTok), "", a.ShortID, failVerdict(), "")
	require.NoError(s.T(), err)
	require.True(s.T(), v.Applied, "the fail-verdict bounce is slot-gate EXEMPT (pre-fix: refused:backpressure) — got %s", v.Transition)
	require.Equal(s.T(), board.StageInProgress, v.Transition)
	require.Empty(s.T(), board.VerdictNotice(v), "an applied verdict carries no refusal notice")
	require.Equal(s.T(), board.StageInProgress, out.Stage)
	row := s.rawTask(a.ID)
	require.NotNil(s.T(), row.ClaimToken, "the implementer claim was minted in the verdict transaction")
	require.NotEqual(s.T(), reviewerTok, *row.ClaimToken, "the reviewer claim converted into a FRESH implementer claim")
	require.EqualValues(s.T(), 0, row.FailureCount, "a valid fail verdict never costs a strike")
	require.Equal(s.T(), before.Attempts, row.Attempts, "the bounce is an iteration, never an attempt")

	// The bounded overshoot, attributed: in_use 2 against 1 slot, one of
	// them the exempt bounce claim; the GATED claims stay within slots.
	h := s.healthNow()
	ps := s.slotsFor(h, p)
	require.Equal(s.T(), 2, ps.InUse)
	require.Equal(s.T(), 1, ps.VerdictBounces, "the overshoot is the verdict bounce's exempt claim")
	require.True(s.T(), h.SlotGate.OK, "in_use - verdict_bounces <= worker_slots: no violation")

	// NORMAL DISPATCH STAYS GATED: a fresh ready story is not claimed
	// while the project is over its cap...
	c := s.seedTask(e, "waits-for-a-slot", nil, false)
	s.expectNoCandidate(ws)
	// ...nor after b completes (the bounce claim still occupies the one
	// slot — the gate counts it)...
	_, err = s.svc.MoveStage(ctx, s.agent(cb.Assignee, cb.ClaimToken), "", b.ShortID, board.StageDone, "https://evidence.example/b", "")
	require.NoError(s.T(), err)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse)
	s.expectNoCandidate(ws)
	// ...and the project drains back: the bounced story returns to review,
	// its slot frees, and the next dispatch mints through the gate.
	_, err = s.svc.MoveStage(ctx, s.agent("implementer", *row.ClaimToken), "", a.ShortID, board.StageInReview, "https://evidence.example/a", "")
	require.NoError(s.T(), err)
	require.Equal(s.T(), 0, s.slotsFor(s.healthNow(), p).InUse)
	cc := s.claimOrFail(ws)
	require.Equal(s.T(), c.ID, cc.TaskID)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse)
	require.True(s.T(), s.healthNow().SlotGate.OK)
}

// TestVerdictBounce_PausedStillRefusesAndCostsNoStrike — the paused
// refusal is KEPT (no re-entry while paused, #1747) and stated plainly;
// when the stale-lease reaper takes the answered reviewer, the claim
// ends WITHOUT a strike. Born-red control in the same sweep: an
// unanswered reviewer reaped beside it still takes its strike.
func (s *BoardSuite) TestVerdictBounce_PausedStillRefusesAndCostsNoStrike() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 3)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "paused-answered", nil, false)
	ctrl := s.seedTask(e, "unanswered-control", nil, false)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	tokA := s.toReviewWithPersona(ws, a)
	s.toReviewWithPersona(ws, ctrl)
	_, err := s.svc.PauseTask(ctx, s.owner(), "", a.ShortID, "")
	require.NoError(s.T(), err)

	_, v, err := s.svc.RecordVerdict(ctx, s.agent("reviewer-a", tokA), "", a.ShortID, failVerdict(), "")
	require.NoError(s.T(), err, "a refused transition is a recorded outcome, not an error")
	require.False(s.T(), v.Applied, "a paused story still refuses the bounce")
	require.Equal(s.T(), "refused:"+board.GuardPaused, v.Transition)
	require.NotEmpty(s.T(), v.RefusalReason)
	require.Contains(s.T(), v.NextStep, "PAUSED")
	notice := board.VerdictNotice(v)
	require.Contains(s.T(), notice, "TRANSITION REFUSED")
	require.Contains(s.T(), notice, "refused:"+board.GuardPaused)
	row := s.rawTask(a.ID)
	require.Equal(s.T(), board.StageInReview, row.Stage)
	require.NotNil(s.T(), row.ClaimToken)
	require.Equal(s.T(), tokA, *row.ClaimToken, "the reviewer keeps its claim until the reaper would fire")

	// Both reviewers go idle; the chain reconcile finds no live process
	// for either (registered sessions: the phantom arm stays out).
	liveSrc := &fakeSessionLiveSource{}
	for _, t := range []*board.Task{a, ctrl} {
		sess := "sess-rev-" + t.ShortID
		s.stampReviewer(t.ID, sess)
		s.registerSession(ws, sess)
		s.ageMintRefreshLeaseLong(t.ID)
	}
	liveSrc.setLive(ws)
	res, err := s.resumeRecon(nil, liveSrc, 500*time.Millisecond).Sweep(ctx)
	require.NoError(s.T(), err)
	require.Equal(s.T(), 2, res.ResumeReaps)

	row = s.rawTask(a.ID)
	require.Nil(s.T(), row.ClaimToken, "the answered reviewer's claim ended")
	require.EqualValues(s.T(), 0, row.FailureCount, "a refused verdict never costs a strike")
	s.hasEventWith(a.ID, "reclaim", board.ReclaimReasonVerdictAnswered)

	ctrlRow := s.rawTask(ctrl.ID)
	require.Nil(s.T(), ctrlRow.ClaimToken)
	require.EqualValues(s.T(), 1, ctrlRow.FailureCount, "born-red control: an UNANSWERED idle reviewer still takes its strike")
	s.hasEventWith(ctrl.ID, "reclaim", board.ReclaimReasonStaleLease)
}

// TestVerdictApprove_UnmetCriterionCostsNoStrike — the approve twin
// (tsk-wooden-nutmeg-stencils): an approve refused by the Done guard
// (an unmet criterion) names the criteria and the next step, the
// reviewer's lease lapse costs no strike, the repeated refusal surfaces
// on board_health.verdict_loops, and the reviewer acting on the next
// step (setCriteriaMet with its claim token, approve again) completes
// the story.
func (s *BoardSuite) TestVerdictApprove_UnmetCriterionCostsNoStrike() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "unmet-criterion", nil, false)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})
	// Criterion 0 is checked; criterion 1 (the operator-pending check) is not.
	tok := s.toReviewWithPersona(ws, a)
	_, err := s.svc.SetCriteriaMet(ctx, s.agent("reviewer-1", tok), "", a.ShortID, board.CriteriaCheck{Index: 0, Met: true}, "")
	require.NoError(s.T(), err)

	approve := board.VerdictInput{Verdict: board.VerdictApprove, Reviewer: "reviewer-1", EvidenceURL: "https://evidence.example/pr"}
	_, v, err := s.svc.RecordVerdict(ctx, s.agent("reviewer-1", tok), "", a.ShortID, approve, "")
	require.NoError(s.T(), err)
	require.False(s.T(), v.Applied)
	require.Equal(s.T(), "refused:"+board.GuardDone, v.Transition)
	require.Contains(s.T(), v.NextStep, "criteria 1 (0-based)", "the next step names the unmet criterion")
	require.Contains(s.T(), v.NextStep, "setCriteriaMet")
	require.Contains(s.T(), v.NextStep, "verdict=fail")
	require.Contains(s.T(), board.VerdictNotice(v), "the move to done did not happen")

	// The reviewer idles; its lease lapses (the persona lapse arm).
	before := s.rawTask(a.ID)
	s.expireLease(a.ID)
	recon := s.personaRecon()
	s.sweepFull(recon)
	row := s.rawTask(a.ID)
	require.Nil(s.T(), row.ClaimToken, "the lapse ended the answered reviewer's claim")
	require.Equal(s.T(), board.StageInReview, row.Stage)
	require.EqualValues(s.T(), before.FailureCount, row.FailureCount, "a refused approve never costs a strike (pre-fix: +1 per reviewer, escalated at the cap)")
	s.hasEventWith(a.ID, "reclaim", board.ReclaimReasonVerdictAnswered)
	require.Empty(s.T(), s.healthNow().VerdictLoops, "one refusal is not a loop")

	// A fresh reviewer re-arms and reaches the same refused approve: the
	// loop signal fires.
	s.clearTaskBackoff(a.ID)
	s.sweepFull(recon)
	tok2, _ := s.claimPersona(a.ID)
	require.NotNil(s.T(), tok2, "the re-arm minted a fresh reviewer")
	require.NotEqual(s.T(), tok, *tok2)
	_, v, err = s.svc.RecordVerdict(ctx, s.agent("reviewer-2", *tok2), "", a.ShortID, approve, "")
	require.NoError(s.T(), err)
	require.False(s.T(), v.Applied)
	loops := s.healthNow().VerdictLoops
	require.Len(s.T(), loops, 1, "two consecutive refused verdicts on one review round is a loop")
	require.Equal(s.T(), a.ID, loops[0].TaskID)
	require.Equal(s.T(), 2, loops[0].RefusedCount)
	require.Equal(s.T(), "refused:"+board.GuardDone, loops[0].LastTransition)
	require.Equal(s.T(), string(board.VerdictApprove), loops[0].LastVerdict)

	// The reviewer acts on the next step: flag the verified criterion,
	// approve again — the story completes.
	_, err = s.svc.SetCriteriaMet(ctx, s.agent("reviewer-2", *tok2), "", a.ShortID, board.CriteriaCheck{Index: 1, Met: true}, "")
	require.NoError(s.T(), err)
	out, v, err := s.svc.RecordVerdict(ctx, s.agent("reviewer-2", *tok2), "", a.ShortID, approve, "")
	require.NoError(s.T(), err)
	require.True(s.T(), v.Applied, "got %s", v.Transition)
	require.Equal(s.T(), board.StageDone, out.Stage)
	require.Empty(s.T(), s.healthNow().VerdictLoops, "a done row leaves the loop signal")
}

// TestVerdictRefusal_PhantomReapCostsNoStrike — the third reaper arm
// that can strike an in_review claim (the phantom reap: the reviewer's
// session never registered) honors the answered exemption too.
func (s *BoardSuite) TestVerdictRefusal_PhantomReapCostsNoStrike() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "phantom-answered", nil, false)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})
	tok := s.toReviewWithPersona(ws, a)

	_, v, err := s.svc.RecordVerdict(ctx, s.agent("reviewer-p", tok), "", a.ShortID,
		board.VerdictInput{Verdict: board.VerdictApprove, Reviewer: "reviewer-p", EvidenceURL: "https://evidence.example/pr"}, "")
	require.NoError(s.T(), err)
	require.False(s.T(), v.Applied)

	s.stampReviewer(a.ID, "sess-never-registered-"+a.ShortID)
	s.ageMintRefreshLeaseLong(a.ID)
	res := s.sweep()
	require.GreaterOrEqual(s.T(), res.PhantomReaps, 1)
	row := s.rawTask(a.ID)
	require.Nil(s.T(), row.ClaimToken, "the phantom reviewer claim ended")
	require.EqualValues(s.T(), 0, row.FailureCount, "an answered phantom reviewer costs no strike")
	s.hasEventWith(a.ID, "reclaim", board.ReclaimReasonVerdictAnswered)
	require.False(s.T(), strings.Contains(v.NextStep, "PAUSED"))
}
