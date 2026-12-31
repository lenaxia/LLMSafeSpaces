// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// reap_fresh_heartbeat_integration_test.go — tsk-solvent-sunrise-verifies
// (the 2026-12-30 12:51 PT workspace-restart incident, tsk-mild-rift-hauls):
//
//	12:54:20 lease nudge → 12:54:24 heartbeat 200 extended:true (lease →
//	13:04) → 12:54:31 "stale lease reaped — the owning session shows no
//	live-process evidence" → 12:54:53 the worker's move to in_review 409
//	"backlog→in_review is not enumerated" → re-dispatched as duplicate
//	work although its PR was CI-green.
//
// The pins: a heartbeat accepted inside the reap check's own window IS
// live-process evidence (scan side AND under the row lock, for a heartbeat
// landing between the evidence snapshot and the write), and a reaped
// worker's next stage write gets the typed claim_reaped answer.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// raceLiveSource wraps the live leg with a one-shot hook that fires INSIDE
// the evidence consult — after the reap scan read the row, before the
// guarded write (the race window the row-lock re-check must close).
type raceLiveSource struct {
	*fakeSessionLiveSource
	hook func()
}

func (r *raceLiveSource) LiveSessions(ctx context.Context, ws string) (map[string]bool, error) {
	if h := r.hook; h != nil {
		r.hook = nil
		h()
	}
	return r.fakeSessionLiveSource.LiveSessions(ctx, ws)
}

// staleLeaseGhost builds the incident's row: a registered claim whose
// session is NOT in the live set (the restart cut the turn; the boot
// presence republish marked it idle), the mint aged past the grace, the
// lease live. The claim service rides a long lease so a heartbeat
// response's extension cannot lapse inside the test.
func (s *BoardSuite) staleLeaseGhost(live board.SessionLiveSource) (ws string, e *board.Epic, c *board.Claim) {
	ws = s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e = s.seedEpic(p, board.EpicActive)
	_ = s.seedTask(e, "restart-cut-worker", nil, false)
	svcCfg := s.cfg
	svcCfg.LeaseDuration = 10 * time.Second
	s.svc = board.NewService(s.pool, svcCfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithSessionLiveSource(live))
	c = s.claimRegistered(ws)
	s.ageMintRefreshLeaseLong(c.TaskID)
	return ws, e, c
}

// answerNudge arms a lease nudge on the row and has the worker answer it
// with board_heartbeat — the incident's 12:54:20/12:54:24 pair.
func (s *BoardSuite) answerNudge(c *board.Claim) {
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET nudge_id='nudge-restart', nudged_at=now() WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	hb, err := s.svc.Heartbeat(ctx, s.agent("sess-"+c.Task.ShortID, c.ClaimToken), "", c.Task.ShortID, time.Now())
	s.Require().NoError(err)
	require.True(s.T(), hb.Extended, "the nudge response extended the lease (heartbeat 200 extended:true)")
}

// TestPin_ReapFreshHeartbeat_ScanSide — the incident's exact order: the
// nudge is answered (lease extended, sentinel cleared), THEN the sweep's
// stale-lease scan runs with no presence/live-set evidence. The fresh
// heartbeat is live-process evidence: no reap.
func (s *BoardSuite) TestPin_ReapFreshHeartbeat_ScanSide() {
	ctx := context.Background()
	live := &fakeSessionLiveSource{}
	ws, e, c := s.staleLeaseGhost(live)
	time.Sleep(600 * time.Millisecond) // the grace window closes on the mint
	s.answerNudge(c)

	res, err := s.resumeRecon(nil, live, 500*time.Millisecond).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 0, res.ResumeReaps, "a heartbeat accepted inside the reap window is live-process evidence — never reaped")
	row := s.rawTask(c.TaskID)
	require.Equal(s.T(), board.StageInProgress, row.Stage)
	require.NotNil(s.T(), row.ClaimToken, "the heartbeating worker keeps its claim")
	require.Equal(s.T(), c.ClaimToken, *row.ClaimToken)

	// The worker's stage write lands (the incident's 12:54:53 move).
	_, err = s.svc.MoveStage(ctx, s.agent("sess-"+c.Task.ShortID, c.ClaimToken), "", c.Task.ShortID,
		board.StageInReview, "https://github.com/lenaxia/llmsafespaces/pull/58", "")
	s.Require().NoError(err)

	// The window is bounded: once the heartbeat ages past it, a session
	// that still shows no evidence converges through the ordinary arm.
	other := s.seedTask(e, "aged-heartbeat", nil, false)
	c2 := s.claimRegistered(ws)
	require.Equal(s.T(), other.ID, c2.TaskID)
	s.ageMintRefreshLeaseLong(c2.TaskID)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET last_heartbeat_at = now() - interval '1 hour' WHERE id=$1`, c2.TaskID)
	s.Require().NoError(err)
	res, err = s.resumeRecon(nil, live, 500*time.Millisecond).Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps, "a heartbeat older than the window is no evidence — the ordinary reap stands")
}

// TestPin_ReapFreshHeartbeat_RowLockRace — the race: the scan reads the
// row (nudge clear, no evidence), and the heartbeat lands DURING the
// evidence consult — after the snapshot the reap acted on, before its
// write. The guarded write re-checks under the row lock (the lease the
// scan saw vs the row's now, and the heartbeat clock): no reap.
func (s *BoardSuite) TestPin_ReapFreshHeartbeat_RowLockRace() {
	ctx := context.Background()
	live := &raceLiveSource{fakeSessionLiveSource: &fakeSessionLiveSource{}}
	_, _, c := s.staleLeaseGhost(live)
	time.Sleep(600 * time.Millisecond)
	// The last heartbeat is OLD at scan time (the scan-side window does
	// not vouch) — only the in-window one can save the claim.
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET last_heartbeat_at = now() - interval '1 hour' WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)
	fired := false
	live.hook = func() {
		fired = true
		s.answerNudge(c)
	}

	res, err := s.resumeRecon(nil, live, 500*time.Millisecond).Sweep(ctx)
	s.Require().NoError(err)
	require.True(s.T(), fired, "the heartbeat landed inside the reap's evidence window")
	require.Equal(s.T(), 0, res.ResumeReaps, "the row-lock re-check sees the post-snapshot heartbeat — never reaped")
	row := s.rawTask(c.TaskID)
	require.NotNil(s.T(), row.ClaimToken, "the claim survives the race")
	require.Equal(s.T(), c.ClaimToken, *row.ClaimToken)
}

// TestPin_ClaimReaped_TypedAnswer — a worker whose claim WAS reaped gets
// the typed claim_reaped answer on its next stage write (when, why, what
// next), both while the row still sits claim-less in_progress and after
// RC1 re-queued it to backlog (the incident's "backlog→in_review is not
// enumerated"). A token that was never reaped keeps its claim_token class.
func (s *BoardSuite) TestPin_ClaimReaped_TypedAnswer() {
	ctx := context.Background()
	live := &fakeSessionLiveSource{}
	_, _, c := s.staleLeaseGhost(live)
	time.Sleep(600 * time.Millisecond)
	recon := s.resumeRecon(nil, live, 500*time.Millisecond)
	res, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.ResumeReaps, "the no-evidence claim is reaped")

	// The reclaim payload is written to board_events and broadcast on the
	// SSE stream: it carries the token's fingerprint, never the bearer token.
	var payload string
	s.Require().NoError(s.pool.QueryRow(ctx, `
		SELECT payload::text FROM board_events
		WHERE item_id=$1 AND action='reclaim' ORDER BY created_at DESC LIMIT 1`, c.TaskID).Scan(&payload))
	require.Contains(s.T(), payload, `"claim_token_sha256"`, "the reap stamps the token fingerprint")
	require.NotContains(s.T(), payload, c.ClaimToken, "the raw claim token never lands in the event payload")

	worker := s.agent("sess-"+c.Task.ShortID, c.ClaimToken)
	assertReaped := func(when string) {
		_, err := s.svc.MoveStage(ctx, worker, "", c.Task.ShortID, board.StageInReview,
			"https://github.com/lenaxia/llmsafespaces/pull/58", "")
		var g *board.GuardError
		require.True(s.T(), errors.As(err, &g), "%s: a guard error, got %v", when, err)
		require.Equal(s.T(), board.GuardClaimReaped, g.Code, "%s: the typed claim_reaped answer, got %q", when, g.Detail)
		require.Contains(s.T(), g.Detail, board.ReclaimReasonStaleLease, "%s: names why", when)
		require.Contains(s.T(), g.Detail, "no live-process evidence", "%s: explains why", when)
		require.Contains(s.T(), g.Detail, "re-queued", "%s: names what happened to the story", when)
		require.Contains(s.T(), g.Detail, "stop", "%s: names what to do", when)
		require.NotContains(s.T(), g.Detail, "not enumerated", "%s: never the bare machine refusal", when)
		require.Regexp(s.T(), `reaped at \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}`, g.Detail, "%s: names when", when)

		// The heartbeat channel answers the same way.
		_, err = s.svc.Heartbeat(ctx, worker, "", c.Task.ShortID, time.Now())
		require.True(s.T(), errors.As(err, &g), "%s: heartbeat guard error, got %v", when, err)
		require.Equal(s.T(), board.GuardClaimReaped, g.Code, "%s: heartbeat claim_reaped", when)
	}
	assertReaped("claim-less in_progress")

	// RC1 re-queues the token-less row (the next sweep): the incident's
	// backlog shape.
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), board.StageBacklog, s.rawTask(c.TaskID).Stage, "RC1 re-queued the reaped row")
	assertReaped("re-queued to backlog")

	// A never-reaped wrong token keeps the plain classes (no false claim_reaped).
	_, err = s.svc.MoveStage(ctx, s.agent("sess-x", "never-issued-token"), "", c.Task.ShortID, board.StageInReview, "", "")
	var g *board.GuardError
	require.True(s.T(), errors.As(err, &g))
	require.NotEqual(s.T(), board.GuardClaimReaped, g.Code, "an unrelated token is not a reaped claim: %s", g.Detail)
	require.False(s.T(), strings.Contains(g.Detail, "reaped at"))
}

// TestPin_ClaimReaped_NotForVerdictRequeue — the #2730 fail-verdict re-queue
// ends claims without a platform reap (it stamps no token fingerprint): the
// implementer's and the reviewer's stale tokens keep the ordinary refusal
// classes, never claim_reaped.
func (s *BoardSuite) TestPin_ClaimReaped_NotForVerdictRequeue() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	r := s.newRequeueRig(s.cfg)
	s.setStagePersonas(r.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})
	a := s.seedTask(e, "requeued-by-verdict", nil, false)

	c := r.claimNext(s, ws)
	s.Require().Equal(a.ID, c.TaskID)
	_, err := r.svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", a.ShortID,
		board.StageInReview, "https://evidence.example/"+a.ShortID, "")
	s.Require().NoError(err)
	tok, _ := s.claimPersona(a.ID)
	s.Require().NotNil(tok)
	v := s.failWith(r, a, *tok, "pkg/x.go:1 finding")
	s.Require().Equal(board.StageBacklog, v.Transition)

	for who, actor := range map[string]board.Actor{
		"implementer": s.agent(c.Assignee, c.ClaimToken),
		"reviewer":    s.agent("reviewer", *tok),
	} {
		_, err := r.svc.MoveStage(ctx, actor, "", a.ShortID, board.StageInReview, "https://evidence.example/stale", "")
		var g *board.GuardError
		s.Require().True(errors.As(err, &g), "%s: a guard error, got %v", who, err)
		s.Require().NotEqual(board.GuardClaimReaped, g.Code, "%s: a verdict re-queue is not a reap: %s", who, g.Detail)
	}
}
