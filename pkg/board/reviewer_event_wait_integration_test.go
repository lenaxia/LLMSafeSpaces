// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// reviewer_event_wait_integration_test.go — tsk-tonal-sitar-generates
// (2026-12-29, 091fa3f6 on v0.44.82). A reviewer on an in_review claim
// waited for CI and went idle; board_wait refused event-waits outside
// in_progress, so the stale-lease chain check reaped the reviewer 300s
// after its claim clock (+1 strike), and every replacement reviewer hit
// the same wall up to the attempts cap. The pins (real PG, full sweeps):
//
//   - RW-A: a reviewer declares ci_green, idles past the 5-min-class
//     grace with no live process: the chain check does NOT reap it, the
//     persona lease lapse is HELD (renewed in place, no strike, no
//     escalation); a non-waiting reviewer idling beside it IS reaped
//     (born-red control). The fail verdict then clears the wait and
//     applies at the slot cap: the story re-queues to backlog (the side
//     issue: the incident's refused:backpressure; tsk-torrid-pulley-types).
//   - RW-B: a REFUSED verdict (the Done guard's) clears the wait too — the
//     answered reviewer is released strike-free, never held to the bound.
//   - RW-C: past EventWaitMax the reviewer's wait expires and the lapse
//     RELEASES the claim (audited), never the owner question.
//   - RW-D: the verb's guards — a reviewer user-wait still refuses, the
//     token guard holds, one event-wait per story.

import (
	"context"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// reviewerWaitRecon is a reconciler wired for the reviewer arms: the role
// directory (the persona lapse + re-arm passes resolve the stage
// persona), the chain check's live leg and grace, a long lease (the
// production 45-min analog), and an optional EventWaitMax.
func (s *BoardSuite) reviewerWaitRecon(live *fakeSessionLiveSource, grace, maxWait time.Duration) *board.Reconciler {
	cfg := s.cfg
	cfg.ResumeReconcileGrace = grace
	cfg.LeaseDuration = 10 * time.Second
	if maxWait > 0 {
		cfg.EventWaitMax = maxWait
	}
	return board.NewReconciler(s.pool, cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
		board.WithSessionLiveSource(live))
}

// reviewerOnCI moves task to in_review under a reviewer persona claim,
// stamps + registers the reviewer's session, and (when declare) has the
// reviewer declare board_wait{waitOn:event, ci_green(2709)} — the
// incident's exact call. Returns the reviewer's token and session.
func (s *BoardSuite) reviewerOnCI(ws string, task *board.Task, declare bool) (string, string) {
	tok := s.toReviewWithPersona(ws, task)
	sess := "sess-rev-" + task.ShortID
	s.stampReviewer(task.ID, sess)
	s.registerSession(ws, sess)
	if declare {
		out, err := s.svc.DeclareWait(context.Background(), s.agent(sess, tok), "", task.ShortID,
			board.WaitOnEvent, "CI on PR 2709 (the PR under review)", "ci_green(2709)", "")
		s.Require().NoError(err, "a reviewer on its in_review claim may declare an event-wait")
		s.Require().Equal(board.StageInReview, out.Stage)
		on, _ := s.waitDress(task.ID)
		s.Require().Equal(board.WaitOnEvent, on)
		s.hasEventWith(task.ID, "wait_declared", "ci_green(2709)")
	}
	return tok, sess
}

// RW-A — THE INCIDENT, fixed end to end.
func (s *BoardSuite) TestReviewerEventWait_HeldPastGraceAndLapse_VerdictClears() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "reviewer-waits-on-ci", nil, false)
	ctrl := s.seedTask(e, "reviewer-no-wait", nil, false)
	holder := s.seedTask(e, "slot-holder", nil, true)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	tokA, _ := s.reviewerOnCI(ws, a, true)
	s.reviewerOnCI(ws, ctrl, false)
	ch := s.claimOrFail(ws) // the project AT worker_slots (the incident's 3/3)
	require.Equal(s.T(), holder.ID, ch.TaskID)

	// Both reviewers idle well past the grace: no working presence, no
	// live process (the turn ended), their sessions still indexed.
	s.ageMintRefreshLeaseLong(a.ID)
	s.ageMintRefreshLeaseLong(ctrl.ID)
	live := &fakeSessionLiveSource{}
	live.setLive(ws)
	recon := s.reviewerWaitRecon(live, 500*time.Millisecond, 0)

	res, err := recon.Sweep(ctx)
	require.NoError(s.T(), err)
	require.Equal(s.T(), 1, res.ResumeReaps, "only the NON-waiting reviewer is reaped")
	row := s.rawTask(a.ID)
	require.NotNil(s.T(), row.ClaimToken, "the event-waiting reviewer survives the chain check")
	require.Equal(s.T(), tokA, *row.ClaimToken)
	require.Equal(s.T(), board.StageInReview, row.Stage)
	require.EqualValues(s.T(), 0, row.FailureCount, "no strike while the reviewer waits on CI")
	require.False(s.T(), row.PendingInput, "never escalated")

	ctrlRow := s.rawTask(ctrl.ID)
	require.Nil(s.T(), ctrlRow.ClaimToken, "born-red control: a reviewer WITHOUT a wait is still reaped")
	require.EqualValues(s.T(), 1, ctrlRow.FailureCount)
	s.hasEventWith(ctrl.ID, "reclaim", board.ReclaimReasonStaleLease)

	// The persona lease lapses while CI is still pending: HELD, not
	// reclaimed (pre-fix: the lapse pass struck it and re-armed a fresh
	// reviewer).
	s.expireLease(a.ID)
	_, err = recon.Sweep(ctx)
	require.NoError(s.T(), err)
	row = s.rawTask(a.ID)
	require.NotNil(s.T(), row.ClaimToken, "the lapse is held")
	require.Equal(s.T(), tokA, *row.ClaimToken, "no replacement reviewer")
	require.NotNil(s.T(), row.LeaseExp)
	require.True(s.T(), row.LeaseExp.After(time.Now()), "the lease was renewed in place")
	require.EqualValues(s.T(), 0, row.FailureCount)
	require.False(s.T(), row.PendingInput, "the hold never escalates inside the bound")
	on, _ := s.waitDress(a.ID)
	require.Equal(s.T(), board.WaitOnEvent, on, "the wait is intact")
	s.hasEventWith(a.ID, board.ActionEventWaitHold, board.StageInReview)

	// And the chain check still holds it after the renewal.
	res, err = recon.Sweep(ctx)
	require.NoError(s.T(), err)
	require.Equal(s.T(), 0, res.ResumeReaps)
	require.NotNil(s.T(), s.rawTask(a.ID).ClaimToken)

	// CI resolves red: the reviewer records FAIL. The verdict clears the
	// wait and the fail verdict APPLIES at the slot cap: it re-queues the
	// story to backlog (tsk-torrid-pulley-types), ending the reviewer
	// claim without a strike (the incident's verdict was
	// refused:backpressure on v0.44.82, so the reviewer was reaped 300s
	// after its claim clock).
	out, v, err := s.svc.RecordVerdict(ctx, s.agent("sess-rev-"+a.ShortID, tokA), "", a.ShortID, failVerdict(), "")
	require.NoError(s.T(), err)
	require.True(s.T(), v.Applied, "the fail verdict applies at the slot cap — got %s", v.Transition)
	require.Equal(s.T(), board.StageBacklog, out.Stage)
	on, reason := s.waitDress(a.ID)
	require.Empty(s.T(), on, "the verdict cleared the wait")
	require.Empty(s.T(), reason)
	s.hasEventWith(a.ID, "wait_cleared", `"cleared": "verdict"`)
	row = s.rawTask(a.ID)
	require.Nil(s.T(), row.ClaimToken, "the reviewer claim ended; nothing was minted")
	require.EqualValues(s.T(), 0, row.FailureCount)
}

func failVerdict() board.VerdictInput {
	return board.VerdictInput{Verdict: board.VerdictFail, Reviewer: "reviewer-x",
		Findings: []board.VerdictFinding{{Severity: board.SeverityBlocker, Pointer: "pkg/x.go:1"}}}
}

// RW-B — a refused verdict is still the reviewer's answer: the wait
// clears and the answered claim is released strike-free (never held to
// EventWaitMax).
func (s *BoardSuite) TestReviewerEventWait_RefusedVerdictClearsWait() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "refused-verdict-waiter", nil, false)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	tok, sess := s.reviewerOnCI(ws, a, true)
	// A fail verdict on a paused row re-queues it (tsk-torrid-pulley-types),
	// so the refused verdict here is the Done guard's: an approve with the
	// criteria unchecked.
	approve := board.VerdictInput{Verdict: board.VerdictApprove, Reviewer: "reviewer-x", EvidenceURL: "https://evidence.example/pr"}
	_, v, err := s.svc.RecordVerdict(ctx, s.agent(sess, tok), "", a.ShortID, approve, "")
	require.NoError(s.T(), err)
	require.False(s.T(), v.Applied)
	require.Equal(s.T(), "refused:"+board.GuardDone, v.Transition)
	on, _ := s.waitDress(a.ID)
	require.Empty(s.T(), on, "a refused verdict clears the wait too")
	s.hasEventWith(a.ID, "wait_cleared", `"applied": false`)
	require.Equal(s.T(), tok, *s.rawTask(a.ID).ClaimToken, "the answered reviewer keeps its claim until the reaper fires")

	s.ageMintRefreshLeaseLong(a.ID)
	live := &fakeSessionLiveSource{}
	live.setLive(ws)
	res, err := s.reviewerWaitRecon(live, 500*time.Millisecond, 0).Sweep(ctx)
	require.NoError(s.T(), err)
	require.Equal(s.T(), 1, res.ResumeReaps, "the answered reviewer is released (no wait holds it)")
	row := s.rawTask(a.ID)
	require.Nil(s.T(), row.ClaimToken)
	require.EqualValues(s.T(), 0, row.FailureCount, "an answered reviewer costs no strike")
	s.hasEventWith(a.ID, "reclaim", board.ReclaimReasonVerdictAnswered)
}

// RW-C — the bound: past EventWaitMax the reviewer's wait expires and the
// persona lapse RELEASES the claim (the next reviewer re-checks the
// condition) — audited, never the owner question.
func (s *BoardSuite) TestReviewerEventWait_PastMaxWait_ReleasedByLapse() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "reviewer-wait-expires", nil, false)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	tok, _ := s.reviewerOnCI(ws, a, true)
	live := &fakeSessionLiveSource{}
	live.setLive(ws, "sess-rev-"+a.ShortID) // a live reviewer: the chain check is not the arm under test
	recon := s.reviewerWaitRecon(live, 500*time.Millisecond, 0)

	// Inside the bound (23h old): held.
	s.ageEventWait(a.ID, 23*time.Hour)
	s.expireLease(a.ID)
	_, err := recon.Sweep(ctx)
	require.NoError(s.T(), err)
	require.Equal(s.T(), tok, *s.rawTask(a.ID).ClaimToken, "inside EventWaitMax the lapse is held")

	// Past the bound (25h): the lapse releases.
	s.ageEventWait(a.ID, 2*time.Hour)
	s.expireLease(a.ID)
	_, err = recon.Sweep(ctx)
	require.NoError(s.T(), err)
	row := s.rawTask(a.ID)
	require.Nil(s.T(), row.ClaimToken, "past EventWaitMax the reviewer claim is released")
	require.Equal(s.T(), board.StageInReview, row.Stage, "the story stays in review (a fresh reviewer re-arms)")
	require.False(s.T(), row.PendingInput, "never the owner question on an in_review row")
	on, _ := s.waitDress(a.ID)
	require.Empty(s.T(), on)
	s.hasEventWith(a.ID, board.ActionWaitExpiredEscalation, "released")
	s.hasEventWith(a.ID, "wait_cleared", "wait_expired")
	s.hasEventWith(a.ID, "reclaim", board.ReclaimReasonPersonaLapse)
}

// RW-D — the verb's guards on the in_review arm.
func (s *BoardSuite) TestReviewerEventWait_Guards() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "reviewer-guards", nil, false)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})
	tok, sess := s.reviewerOnCI(ws, a, false)

	var guard *board.GuardError
	_, err := s.svc.DeclareWait(ctx, s.agent(sess, tok), "", a.ShortID, board.WaitOnUser, "scope call", "", "")
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardStage, guard.Code, "a reviewer USER-wait still refuses (the alias move_stage(pending_input) is its path)")
	require.Contains(s.T(), guard.Detail, "in_progress only")

	_, err = s.svc.DeclareWait(ctx, s.agent(sess, "not-the-token"), "", a.ShortID, board.WaitOnEvent, "CI", "ci_green(2709)", "")
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardClaimToken, guard.Code, "the token guard holds on the in_review arm")

	_, err = s.svc.DeclareWait(ctx, s.agent(sess, tok), "", a.ShortID, board.WaitOnEvent, "CI", "ci_green(2709)", "")
	require.NoError(s.T(), err)
	_, err = s.svc.DeclareWait(ctx, s.agent(sess, tok), "", a.ShortID, board.WaitOnEvent, "CI again", "ci_green(2710)", "")
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardWaitDeclared, guard.Code, "one event-wait per story on the in_review arm too")
}
