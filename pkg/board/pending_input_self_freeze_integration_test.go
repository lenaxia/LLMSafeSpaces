// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// pending_input_self_freeze_integration_test.go — the pending-input
// self-freeze pins (tsk-smooth-myriad-remembers, the 2026-12-16 live
// diagnosis: worker 93de995d's own flag-op froze its routes and the
// clear paths were undiscoverable without reading pkg/board/stage.go —
// multiple turns spent exploring). Three contracts, DB-arbitration
// shapes (the pure-prose pins ride the unit file):
//
//   1. THE RETAINED RESUME PATH — the worker's own flag-op (the
//      board_move_stage alias, wait.go's pinned enter) can no longer
//      strand the setter: the same worker's same-stage move RETRACTS
//      the flag in place (claim, token, lease, attempts, stage — all
//      untouched; ledger-neutral) and the frozen routes un-freeze.
//   2. THE DISCOVERABILITY PIN — the frozen state surfaces the exit:
//      the flagged row's read edge carries pendingInputExit naming
//      both clear paths, and every frozen-route refusal names them
//      (the pre-fix refusals named nothing).
//   3. THE HIERARCHY — the retraction is scoped to the SETTER: a
//      manager-set flag (pending_origin='manager', the new provenance
//      stamp) keeps its manager-only exits; the worker cannot retract
//      a park it did not make. The manager exit lands fresh-claim +
//      attempts-reset, byte-identically to the #1832 pin.

import (
	"context"
	"strings"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// TestPin_PI_WorkerFlagOpRetainsItsResumePath — the setter's own
// un-freeze route: set (legal, the alias) → frozen → retract in place
// → routes un-frozen, ledger untouched.
func (s *BoardSuite) TestPin_PI_WorkerFlagOpRetainsItsResumePath() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "self-frozen", nil, true)

	c := s.claimOrFail(ws)
	before := s.rawTask(t.ID)

	// The flag-op stays legal from the worker surface (wait.go's pinned
	// alias: the worker's question entry, dressed wait_on='user').
	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)
	parked := s.parkedPin(t.ID, board.StageInProgress, board.PendingOriginWorker)
	s.Require().True(parked.PendingInput)

	// The freeze: the forward route refuses — and the refusal NAMES the
	// flag and the clear paths (the pre-fix refusal said only "not
	// enumerated" for the pair-class and pointed nowhere for the
	// surface-class). The worker's forward move lands the surface denial
	// (the policy block precedes the enumerated table); the detail is
	// the frozen state's discovery surface.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().Error(err, "the flag gates forward progress until it clears")
	var guard *board.GuardError
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardManagerSurface, guard.Code)
	require.Contains(s.T(), guard.Detail, "retraction", "the refusal names the setter's own in-place clear")
	require.Contains(s.T(), guard.Detail, "pendingInputExit", "the refusal points at the read edge that names the paths")

	// THE RETAINED RESUME PATH: the same worker's same-stage move
	// retracts the flag in place.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err, "the setter retains its resume path — the in-place retraction")

	after := s.rawTask(t.ID)
	require.False(s.T(), after.PendingInput, "the flag cleared")
	require.Empty(s.T(), after.PendingOrigin, "the origin cleared with the flag (the 000052 paired constraint)")
	require.Equal(s.T(), before.ClaimToken, after.ClaimToken, "the claim is UNTOUCHED — no re-claim mint, the setter keeps working")
	require.Equal(s.T(), before.Assignee, after.Assignee, "the identity is untouched")
	require.Equal(s.T(), before.Attempts, after.Attempts, "ledger-neutral: the retraction is not the attempts reset")
	require.Equal(s.T(), board.StageInProgress, after.Stage, "the real stage never moved")
	var waitOn *string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT wait_on FROM tasks WHERE id=$1`, t.ID).Scan(&waitOn))
	require.Nil(s.T(), waitOn, "the typed wait cleared with the flag")

	// The routes are un-frozen: the ordinary forward move works again.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err, "the retraction un-froze the worker's routes")
}

// TestPin_PI_FrozenStateSurfacesTheExit — the discoverability pin: the
// frozen state's read edge and refusals name the clear paths.
func (s *BoardSuite) TestPin_PI_FrozenStateSurfacesTheExit() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "undiscoverable", nil, true)

	c := s.claimOrFail(ws)
	// The manager-grade park's walk: the worker forwards to review (the
	// suite's no-persona shape ends the worker's claim), then the
	// manager-grade surface sets the flag — the in_review flag-set is
	// the manager's enumerated op (the in_progress flag-set is token-bound
	// to the live claim: the token-less manager ride is the review walk).
	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	_, err = s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-session-1"), "", c.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)
	s.parkedPin(t.ID, board.StageInReview, board.PendingOriginManager)

	// THE READ EDGE NAMES THE EXIT (board_read/board surfaces): the
	// flagged row carries pendingInputExit with both clear paths.
	out, err := s.svc.GetTask(context.Background(), t.ID, "")
	s.Require().NoError(err)
	require.NotEmpty(s.T(), out.PendingInputExit, "the frozen state's read edge names the exit — the pre-fix board_read named nothing")
	for _, needle := range []string{"retraction", board.StageInProgress, board.StageBacklog, "board_move_stage"} {
		require.Contains(s.T(), out.PendingInputExit, needle, "the exit prose names the clear-path element %q", needle)
	}

	// The frozen routes' refusals name the paths too. The WORKER's
	// forward move lands the surface denial (its detail names the
	// clear paths); the MANAGER-grade surface's illegal drag (→done is
	// not enumerated while the flag is set) lands the flag-aware
	// stage refusal — the two refusal classes, both discoverable.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageDone, "", "")
	s.Require().Error(err)
	var guard *board.GuardError
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardManagerSurface, guard.Code)
	require.Contains(s.T(), guard.Detail, "retraction")
	require.Contains(s.T(), guard.Detail, "pendingInputExit")

	_, err = s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-session-2"), "", c.ShortID, board.StageDone, "", "")
	s.Require().Error(err, "the flag freezes even the manager surface's non-exit drags")
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardStage, guard.Code)
	require.Contains(s.T(), guard.Detail, "pending_input-flagged")
	require.Contains(s.T(), guard.Detail, "retraction")
	require.Contains(s.T(), guard.Detail, "pendingInputExit")

	// The worker's re-queue attempt stays the human's decision — and
	// its refusal names the in-place clear instead of nothing.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageBacklog, "", "")
	s.Require().Error(err)
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardManagerSurface, guard.Code)
	require.Contains(s.T(), guard.Detail, "retraction", "the worker exit refusal names the setter's retained retraction")
	require.Contains(s.T(), guard.Detail, "claim", "the worker exit refusal names the token-less manager move")

	// The manager exit lands byte-identically to the #1832 pin: the
	// flag clears, a fresh claim mints, the attempts reset.
	mout, err := s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-session-2"), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err)
	require.Equal(s.T(), board.StageInProgress, mout.Stage)
	row := s.rawTask(t.ID)
	require.NotEmpty(s.T(), row.ClaimToken, "the exit re-arms a fresh claim")
	require.NotEqual(s.T(), c.ClaimToken, row.ClaimToken, "the re-claim mint is fresh")
	require.Equal(s.T(), 0, row.Attempts, "the exit is the ONE attempts reset")
	require.False(s.T(), row.PendingInput)
}

// TestPin_PI_ManagerFlagNotWorkerRetractable — the hierarchy: the
// retraction is scoped to the SETTER's own flag; a manager-set park
// keeps its manager-only exits.
func (s *BoardSuite) TestPin_PI_ManagerFlagNotWorkerRetractable() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "manager-parked", nil, true)

	c := s.claimOrFail(ws)
	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	_, err = s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-session-1"), "", c.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)
	require.Equal(s.T(), board.PendingOriginManager, *s.rawTask(t.ID).PendingOrigin)

	// The worker's un-freeze attempt on a flag IT did not set (the
	// in_progress target is the exit pair's shape — the retraction's
	// same-stage shape on this row would be in_review→in_review) is the
	// manager-exit denial, not a retraction.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().Error(err, "a manager-set park is not the worker's to retract")
	var guard *board.GuardError
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardManagerSurface, guard.Code)

	// The manager still exits (the enumerated re-claim).
	_, err = s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-session-2"), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err)
}

// TestPin_PI_FlagOpOriginStampedBySurface — the provenance: the flag-op
// stamps who set it (worker surface → 'worker'; manager-grade/REST →
// 'manager'), the key the retraction's scoping reads.
func (s *BoardSuite) TestPin_PI_FlagOpOriginStampedBySurface() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)

	w := s.seedTask(e, "worker-set", nil, true)
	c := s.claimOrFail(ws)
	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)
	require.Equal(s.T(), board.PendingOriginWorker, *s.rawTask(w.ID).PendingOrigin,
		"the worker surface's own flag-op stamps 'worker' — the retraction's scope key")

	m := s.seedTask(e, "manager-set", nil, true)
	// The manager park's walk on m (w is flagged — not a claim candidate):
	// claim, forward to review, then the manager-grade in_review flag-set
	// (the claimed in_progress write is token-bound; the review walk is
	// the token-less manager ride).
	mc := s.claimOrFail(ws)
	require.Equal(s.T(), m.ID, mc.Task.ID, "m is the walk's claim (w is flagged — not a candidate)")
	_, err = s.svc.MoveStage(context.Background(), s.agent(mc.Assignee, mc.ClaimToken), "", m.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	_, err = s.svc.MoveStage(context.Background(), s.agentManager(ws, "orchestrator-session-3"), "", m.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)
	require.Equal(s.T(), board.PendingOriginManager, *s.rawTask(m.ID).PendingOrigin,
		"a manager-grade set stamps 'manager' — the manager's park keeps its manager-only exits")
}

// The retraction does not fire on a stale token: the capability is the
// LIVE claim's, not the wire's shape.
func (s *BoardSuite) TestPin_PI_RetractionRequiresTheLiveToken() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "stale-token", nil, true)

	c := s.claimOrFail(ws)
	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)

	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, "tok-stale"), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().Error(err, "the retraction requires the row's live claim token")
	var guard *board.GuardError
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardClaimToken, guard.Code)
	require.True(s.T(), strings.Contains(guard.Detail, "live claim token"), "the refusal names the retained capability")

	// The row is untouched by the refused attempt.
	require.True(s.T(), s.rawTask(t.ID).PendingInput)
}

// TestPin_PI_ReviewParkRetraction_RestoresTheRouteToDone — the
// INCIDENT's own shape (the 2026-12-16 freeze): the flag set from
// in_review AFTER the forward exit cleared the claim (no persona
// configured — the review stage is token-less). The token-keyed
// retraction is unreachable here; the review-stage park's undo is the
// worker surface's same-stage move, and the route to done is restored
// the moment the flag lifts.
func (s *BoardSuite) TestPin_PI_ReviewParkRetraction_RestoresTheRouteToDone() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "review-parked", nil, true) // criteria met — done follows the un-freeze

	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	require.Empty(s.T(), s.rawTask(t.ID).ClaimToken,
		"the no-persona review stage is token-less — the forward exit cleared the claim (the incident's own starting line)")

	// The incident's flag-op: the worker flags from review (the token
	// guard never covered from==in_review; the op was always accepted).
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)
	parked := s.parkedPin(t.ID, board.StageInReview, board.PendingOriginWorker)
	s.Require().True(parked.PendingInput)
	// The frozen state's FIRST surface — the flag-op's own write echo —
	// names the clear paths (the echo edge is the discoverability pin's
	// earliest tripwire; the pre-fix echo named nothing).
	echo := s.reloadTask(t.ID)
	require.NotEmpty(s.T(), echo.PendingInputExit, "the write echo carries the frozen-state exit note")
	require.Contains(s.T(), echo.PendingInputExit, "retraction")

	// The frozen route to done — the exact refusal the incident burned
	// its turns on — still refuses, and names the paths.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageDone, "https://evidence.example/review-parked", "")
	s.Require().Error(err, "the flag gates the route to done until it clears")
	var guard *board.GuardError
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardManagerSurface, guard.Code)

	// THE UNDO on the token-less review park: the same-stage move —
	// no token exists to match, the surface + the setter class are the
	// authority.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err, "the review-stage park retains its resume path — the undo cannot demand a token the row no longer has")
	after := s.rawTask(t.ID)
	require.False(s.T(), after.PendingInput, "the flag cleared")
	require.Nil(s.T(), after.PendingOrigin, "the origin cleared with the flag (the 000052 paired constraint)")
	require.Empty(s.T(), after.ClaimToken, "the review shape keeps its token-less shape — nothing minted, nothing demanded")
	require.Equal(s.T(), board.StageInReview, after.Stage, "the real stage never moved")

	// The route to done is RESTORED: the incident's own terminal leg
	// lands once the flag is gone.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageDone, "https://evidence.example/review-parked", "")
	s.Require().NoError(err, "the retraction restored the route to done — the freeze is fully undone")
	require.Equal(s.T(), board.StageDone, s.rawTask(t.ID).Stage)
}

// TestPin_PI_RetractionReArmsTheParkClock — the park's suspended lease
// clock resumes on retraction, never consumed: the RC1 scan excluded
// the flagged row (the clock suspended by the stage predicate), so a
// long park must not resume with a lapsed lease — the ladder would
// re-park the freshly un-frozen row within one sweep, re-freezing what
// the retraction just freed. The stale nudge sentinel clears with the
// park (a stale sentinel on an unflagged row is the pre-#2203 wedge
// shape). Born-red: the pre-fix retraction touched neither the lease
// nor the sentinel.
func (s *BoardSuite) TestPin_PI_RetractionReArmsTheParkClock() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "stale-clock", nil, true)

	c := s.claimOrFail(ws)
	s.Require().Equal(t.ID, c.TaskID)
	_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)
	s.parkedPin(t.ID, board.StageInProgress, board.PendingOriginWorker)

	// Age the park: the lease the park kept runs out (the wall clock
	// moved while the wait sat), and a stale nudge sentinel survives
	// from the pre-park ladder contact.
	_, err = s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at=now()-interval '1 hour', last_progress_at=now()-interval '2 hour',
			nudge_id='stale-sentinel', nudged_at=now()-interval '1 hour' WHERE id=$1`, t.ID)
	s.Require().NoError(err)

	// The setter's retraction — the undo resumes the clock.
	_, err = s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInProgress, "", "")
	s.Require().NoError(err)

	row := s.rawTask(t.ID)
	require.False(s.T(), row.PendingInput)
	require.NotNil(s.T(), row.LeaseExp, "the claim's lease is live again")
	require.True(s.T(), row.LeaseExp.After(time.Now().Add(-time.Second)),
		"the lease was RE-ARMED (the suspended clock resumes, never consumed) — the pre-fix retraction left the hour-stale expiry and the ladder would have re-parked the row within one sweep")
	require.NotNil(s.T(), row.ClaimToken)
	require.Equal(s.T(), c.ClaimToken, *row.ClaimToken, "the claim is untouched — the re-arm is the park's clock, not a re-claim mint")
	var nudgeID *string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT nudge_id::text FROM tasks WHERE id=$1`, t.ID).Scan(&nudgeID))
	require.Nil(s.T(), nudgeID, "the stale nudge sentinel cleared with the park")
	var progress *time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT last_progress_at FROM tasks WHERE id=$1`, t.ID).Scan(&progress))
	require.NotNil(s.T(), progress, "the retraction call is the liveness proof — progress stamped")
}

// TestPin_PI_ReFlagAfterRetraction_StillPublishesTheQuestion — review
// r0 finding 1: the retraction's attempts-preserving unflag made
// flag→retract→re-flag a natural same-attempts worker cycle whose
// second raise replayed the first's deterministic event id —
// recordEventTx's ON CONFLICT DO NOTHING swallowed the second question
// and the subscribed question wake silently never minted (the exact
// degradation class the flag arm's own comment warns about). The
// per-episode raise epoch (migration 000069) is the uniqueness
// dimension: every raise's question LANDS, every retraction audits its
// own undo, and no deterministic id repeats within an episode.
func (s *BoardSuite) TestPin_PI_ReFlagAfterRetraction_StillPublishesTheQuestion() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "re-ask wake", nil, true)
	c := s.claimOrFail(ws)
	attemptsBefore := s.rawTask(t.ID).Attempts

	move := func(to string) {
		_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, to, "", "")
		s.Require().NoError(err, "toStage=%s", to)
	}

	move(board.StagePendingInput) // raise #1 — the worker's question
	move(board.StageInProgress)   // the retraction (in place — attempts untouched)
	move(board.StagePendingInput) // raise #2 — the re-ask, the SAME attempts episode
	move(board.StageInProgress)   // retract #2

	// The episode invariant: the retraction cycle never touched the
	// ledger (the ONE reset stays the human exit) — this is exactly why
	// the attempts-keyed id replayed pre-fix.
	require.Equal(s.T(), attemptsBefore, s.rawTask(t.ID).Attempts, "the retraction cycle is ledger-neutral")

	// Every raise's question LANDED (the pre-fix tree wrote ONE flag
	// event: the second raise replayed the first's id and the conflict
	// no-op swallowed it), and each retraction audited its own undo.
	var raises, retracts, distinctIDs int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action='pending_input_flag' AND item_id=$1 AND (payload->>'flag')::boolean`, t.ID).Scan(&raises))
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action='pending_input_flag' AND item_id=$1 AND (payload->>'flag')::boolean = false AND (payload->>'retracted')::boolean`, t.ID).Scan(&retracts))
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(DISTINCT id) FROM board_events WHERE action='pending_input_flag' AND item_id=$1`, t.ID).Scan(&distinctIDs))
	s.Assert().Equal(2, raises, "the re-ask's question lands — never swallowed by a replayed id (the wake's silent hole is closed)")
	s.Assert().Equal(2, retracts, "each retraction audits its own undo")
	s.Assert().Equal(raises+retracts, distinctIDs, "the deterministic ids never repeat within the episode")
}

// TestPin_PI_WaitReAskAfterRetraction_StillPublishesTheQuestion — the
// review residual (wait.go's WaitOnUser arm): the retraction makes
// DECLARED waits retractable too (the PR's own unit pin asserts the
// declaredWait shape retracts), so declare→retract→re-declare is the
// same same-attempts worker cycle — and the wait-op raise minted the
// attempts-keyed deterministic id WITHOUT the epoch dimension: the
// re-ask's question replayed the first declaration's id, the conflict
// no-op swallowed it while the flag SAT SET (the row frozen with a
// question the human never hears). The wait-op raise rides the same
// per-episode epoch now — 000069's "incremented at EVERY raise"
// invariant holds on every raise path.
func (s *BoardSuite) TestPin_PI_WaitReAskAfterRetraction_StillPublishesTheQuestion() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "wait re-ask wake", nil, true)
	c := s.claimOrFail(ws)
	attemptsBefore := s.rawTask(t.ID).Attempts

	declare := func() {
		_, err := s.svc.DeclareWait(context.Background(), s.agent(c.Assignee, c.ClaimToken), t.ID, "",
			board.WaitOnUser, "owner decision: the re-ask", "", "")
		s.Require().NoError(err)
	}
	retract := func() {
		_, err := s.svc.MoveStage(context.Background(), s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInProgress, "", "")
		s.Require().NoError(err)
	}

	declare() // raise #1 — the declared question
	retract() // the setter's retraction (the declared wait is retractable)
	declare() // raise #2 — the re-ask, the SAME attempts episode
	retract() // retract #2

	require.Equal(s.T(), attemptsBefore, s.rawTask(t.ID).Attempts, "the declare→retract cycle is ledger-neutral")

	var raises, retracts, distinctIDs int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action='pending_input_flag' AND item_id=$1 AND (payload->>'flag')::boolean`, t.ID).Scan(&raises))
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action='pending_input_flag' AND item_id=$1 AND (payload->>'flag')::boolean = false AND (payload->>'retracted')::boolean`, t.ID).Scan(&retracts))
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(DISTINCT id) FROM board_events WHERE action='pending_input_flag' AND item_id=$1`, t.ID).Scan(&distinctIDs))
	s.Assert().Equal(2, raises, "the re-declared question lands — the wait-op raise rides the same per-raise epoch")
	s.Assert().Equal(2, retracts, "each retraction audits its own undo")
	s.Assert().Equal(raises+retracts, distinctIDs, "no deterministic id repeats within the episode — on ANY raise path")
}
