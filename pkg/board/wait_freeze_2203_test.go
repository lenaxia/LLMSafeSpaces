// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// wait_freeze_2203_test.go — issue #2203's born-red pins (the lane-4
// soak's F1, the hard-gate failure): a DECLARED user-wait must hold the
// wait-freeze contract against the WHOLE sweep, not just the victims
// scan. The soak's single M2 wedge was this story-class's own row —
// wedged at 20:10:58Z through the wait it declared at 19:25:38Z.
//
// The production chain these pins redden (reconstructed from the soak
// evidence, every step pinned to the code that took it):
//
//  1. the worker declares board_wait{waitOn=user} — pending_input
//     set, wait_on='user', worker-authored reason;
//  2. the sweep's pendingCoupling RESUME half (#2127) consults the
//     harness ask registry, sees NO asks (a declared wait is not an
//     ask — the worker waits on the OWNER), and "resumes" the row:
//     the flag, wait_on, and wait_reason are CLEARED and the lease is
//     re-armed — the resume arm never carried the stage arm's
//     declared-reason guard, so it destroys the declared wait
//     (the re-armed lease is the soak's own "reclaimed-as-wedged 45
//     minutes into the wait" arithmetic: 19:25:38 + LeaseDuration
//     2700s = the 20:10:50 lapse the wedge landed on);
//  3. the row — now an ordinary unflagged in_progress row with a
//     lapsed lease — is the rc1 victim the scan was protecting it
//     from being: quiet arms, sentinel armed, no heartbeat answer →
//     the v2 silence verdict → the wedge (M2's false wedge).
//
// The fix (the fix story's charter): the wait's exit is the
// advance-or-declare contract — the coupling resumes only the parks IT
// staged (the composer's own reason prefix, the same key the stage
// arm's refresh leg already guards with), and the ladder's post-scan
// writes (the wedge verdict, the nudge stamp, the failed-nudge
// reclaim) belt-check pending_input at the write site: a declared
// user-wait freezes BOTH arms (nudge AND wedge); the row sits until
// the wait resolves or the manager moves it.
//
// Pins:
//   - 2203-A (born-red, the root cause): a declared user-wait
//     SURVIVES a full sweep with a quiet ask registry — no resume,
//     no flag clear, no reason clobber.
//   - 2203-B (born-red, the charter's pin): a declared user-wait
//     with an expired nudge clock (a live, unanswered sentinel + a
//     lapsed lease) does NOT wedge across repeated full sweeps — the
//     row sits, the claim kept, no wedge event, no sentinel
//     dispatched.
//   - 2203-C (no-regression): the coupling's OWN park (the composed
//     reason, the #2127 contract) still auto-resumes when the asks
//     resolve — the guard narrows the exit, never the feature.
//   - 2203-D (the boundary): the manager alias's reason-less flag
//     (move_stage toStage=pending_input) is not the coupling's to
//     clear either — the manager surface owns that wait's exits.
package board_test

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// armSentinelExpired plants the expired-nudge-clock shape directly on
// the row (the soak's post-wait state, minus the wait destruction): a
// live sentinel positioned N minutes ago, the last heartbeat BEFORE
// it (no answer on the response channel), and the lease lapsed — the
// v2 silence verdict's exact input, one sweep away from the wedge the
// moment the row stops being pending_input.
func (s *BoardSuite) armSentinelExpired(taskID string, quiet time.Duration) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET nudge_id='pin-2203-sentinel', nudged_at=now()-make_interval(secs=>$2::float8),
			last_heartbeat_at=now()-make_interval(secs=>$3::float8),
			lease_expires_at=now()-interval '1 millisecond'
		WHERE id=$1`,
		taskID, quiet.Seconds(), (2 * quiet).Seconds())
	s.Require().NoError(err)
}

// declaredUserWait enters the typed wait through the WORKER verb (the
// soak worker's exact move) with a human-question reason.
func (s *BoardSuite) declaredUserWait(c *board.Claim, reason string) {
	_, err := s.svc.DeclareWait(context.Background(), s.agent(c.Assignee, c.ClaimToken),
		"", c.ShortID, board.WaitOnUser, reason, "", "")
	s.Require().NoError(err)
}

// PIN 2203-A (born-red, AC1's root cause): the declared wait survives
// the sweep's pendingCoupling — the ask registry holds no asks for the
// assignee (a declared wait waits on the OWNER, not on a question the
// harness can see), and that is NOT a resume condition. Pre-fix, the
// resume half clears the flag/wait_on/reason and re-arms the lease
// (the soak's wait destruction); post-fix the row sits untouched.
func (s *BoardSuite) TestPin_2203A_DeclaredWaitSurvivesTheCouplingSweep() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2203-declared-survives", nil, false)

	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	// The ask registry is QUIET for the assignee (the fake's default —
	// the production shape: no question, no permission ask, just the
	// declared owner-wait).
	reason := "owner decision: the re-soak window opens after the fix deploys"
	s.declaredUserWait(c, reason)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)

	res := s.sweep()
	s.Equal(0, res.Resumes, "a declared user-wait is not a pending_input to resume — the coupling's exits are the manager's")

	row := s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	s.Require().NotNil(row.ClaimToken)
	s.Equal(c.ClaimToken, *row.ClaimToken, "the wait holds the claim (the freeze, not a kill)")
	won, wr := s.waitState(task.ID)
	s.Equal(board.WaitOnUser, won, "the typed wait dress survives the sweep")
	s.Equal(reason, wr, "the declared reason is never the coupling's to clear")
}

// sweepFull runs the WHOLE sweep over the pin's own reconciler (rc1
// AND the pendingCoupling pass — the phase ordering the soak's chain
// rode; rc1Sweep alone cannot see the coupling leg).
func (s *BoardSuite) sweepFull(recon *board.Reconciler) {
	_, err := recon.Sweep(context.Background())
	s.Require().NoError(err)
}

// PIN 2203-B (born-red, the charter's pin): a declared user-wait with
// an EXPIRED nudge clock does not wedge. The sentinel is live and
// unanswered, the lease is lapsed — everything the v2 silence verdict
// reads — and the wait holds ALL of it off: no wedge, no fresh
// sentinel, the row sits until the wait resolves or the manager moves
// it. Pre-fix, sweep #1's coupling destroys the wait and sweep #2
// lands the wedge (the soak's M2, end to end).
func (s *BoardSuite) TestPin_2203B_DeclaredWaitExpiredNudgeClockNeverWedges() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2203-expired-clock-sits", nil, false)

	c := s.claimOrFail(ws)
	assignee := s.reloadTask(task.ID).AssigneeSession
	s.Require().NotEmpty(assignee)

	// The expired nudge clock: sentinel 10m old, no heartbeat answer,
	// lease lapsed. Then the wait is declared OVER it (the soak
	// worker's exact order — a row can be mid-orbit when the human
	// question lands).
	s.armSentinelExpired(task.ID, 10*time.Minute)
	s.declaredUserWait(c, "owner decision: cut scope")
	nid, _ := s.nudgeState(task.ID)
	s.Require().NotEmpty(nid, "the pre-wait sentinel is planted — the wedge arm's input")

	lives := &fakeLiveness{}
	lives.set(assignee, liveQuiet())
	nudger := &fakeNudger{}
	recon := s.pinRecon(lives, nudger.Send)

	// Sweep #1 (FULL — rc1 AND the coupling): pre-fix the coupling
	// leg destroys the wait here; post-fix nothing happens.
	s.sweepFull(recon)
	// Sweep #2 and #3: the row would be re-decided every sweep for as
	// long as the wait holds — the freeze is a SIT, not a one-sweep
	// deferral (the lease is re-expired to keep the victim predicate
	// live: the scan would take the row the moment the flag clears).
	for i := 0; i < 2; i++ {
		s.armSentinelExpired(task.ID, 10*time.Minute)
		s.sweepFull(recon)
	}

	s.Equal(0, nudger.count(), "the wait freezes the NUDGE arm too — no sentinel is dispatched to a waiting row")
	s.Equal(0, s.countEventsFor("wedge", task.ID), "no wedge verdict — the wait is immune to the wedge clock")
	s.Equal(0, s.countEventsFor("reclaim", task.ID), "no reclaim while a human is awaited")
	s.Equal(0, s.countEventsFor("resume", task.ID), "the coupling did not resume the declared wait")
	row := s.rawTask(task.ID)
	s.Equal(board.StageInProgress, row.Stage, "the row SITS — the wait's exit is the advance-or-declare contract")
	s.True(row.PendingInput)
	s.Require().NotNil(row.ClaimToken)
	s.Equal(c.ClaimToken, *row.ClaimToken, "the claim outlives every sweep of the wait")
	s.False(rowIsMarkedFailed(s, task.ID), "the failure overlay never lands on a waiting row")

	// The control leg (the pin's teeth): the SAME row shape minus the
	// wait DOES wedge — the silence verdict itself is unchanged, only
	// its reach over waiting rows is gone. This is what reddens
	// pre-fix: with the wait destroyed by sweep #1, the row takes the
	// verdict and this pin's assertions above already failed.
	ctrl := s.seedTask(e, "2203-expired-clock-control", nil, false)
	s.claimOrFail(ws)
	s.armSentinelExpired(ctrl.ID, 10*time.Minute)
	s.sweepFull(recon)
	s.Equal(board.StageFailed, s.rawTask(ctrl.ID).Stage,
		"the control row (no wait) wedges — the verdict machinery is intact")
}

// PIN 2203-C (no-regression, the #2127 contract): the coupling's OWN
// park — the composed reason the stage arm writes — auto-resumes when
// the session's asks resolve. The guard keys on the composer's prefix;
// the feature it guards (ask-based stage/resume) rides untouched.
func (s *BoardSuite) TestPin_2203C_CouplingParkStillAutoResumes() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2203-ask-park-resumes", nil, false)

	c := s.claimOrFail(ws)
	assignee := c.Assignee
	s.Require().NotEmpty(assignee)

	// Ask rises → the coupling stages its own park (composed reason).
	s.pending.set(assignee, true)
	res := s.sweep()
	s.Equal(1, res.PendingStaged)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	_, wr := s.waitState(task.ID)
	s.Contains(wr, "permission", "the coupling's composed reason names the ask")

	// The park holds the claim the worker minted (the resume's
	// precondition — the token-keeping write).
	s.Require().NotNil(s.rawTask(task.ID).ClaimToken)

	// Ask resolves → the coupling resumes its own park (flag cleared,
	// lease re-armed). The 45m re-arm is the RESUME's lease — the
	// same write the soak's wait-destruction rode, now scoped to the
	// parks the coupling itself staged.
	s.expireLease(task.ID)
	s.pending.set(assignee, false)
	res = s.sweep()
	s.Equal(1, res.Resumes, "the coupling's own park auto-resumes when the asks resolve")
	row := s.rawTask(task.ID)
	s.False(row.PendingInput, "the flag clears in place (the #2127 contract)")
	s.Equal(board.StageInProgress, row.Stage)
	s.leaseFuture(task.ID)
}

// PIN 2203-D (the boundary): the ALIAS's reason-less flag —
// move_stage(toStage=pending_input), the board_wait alias with no
// wait_reason — is not the coupling's either. The flag-op parked the
// row for a human without prose; the ask registry's quiet is not that
// human's answer. Pre-fix the resume half cleared these too; post-fix
// the row waits for the enumerated exits (the re-claim / re-queue
// pair).
func (s *BoardSuite) TestPin_2203D_AliasFlagNotCouplingResumable() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2203-alias-flag-sits", nil, false)

	c := s.claimOrFail(ws)
	assignee := c.Assignee
	s.Require().NotEmpty(assignee)

	// The alias entry: the worker's own flag-op, no reason prose (the
	// pre-typed 000050 shape, still a live surface).
	_, err := s.svc.MoveStage(context.Background(), s.agent(assignee, c.ClaimToken),
		"", c.ShortID, board.StagePendingInput, "", "")
	s.Require().NoError(err)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	won, wr := s.waitState(task.ID)
	s.Equal(board.WaitOnUser, won, "the alias stamps the typed dress (no reason)")
	s.Empty(wr)

	res := s.sweep()
	s.Equal(0, res.Resumes, "the alias's reason-less flag is not a coupling park — no auto-resume")
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
}

// PIN 2203-E (review round 1 — the discriminator is reserved at the
// verb): a DECLARED reason may not carry the coupling's prefix. The
// resume guard's LIKE keys on that prefix to tell the coupling's own
// parks from declared waits; a worker-authored reason beginning with
// the platform phrasing (worker-visible on board_health/reads — the
// collision needs imitation, not an adversary) would be resumed away
// on the first quiet-registry sweep, resurrecting the #2203 defect
// through one forgeable key. The verb refuses it: the discriminator
// stays single-key and unforgeable.
func (s *BoardSuite) TestPin_2203E_DeclaredReasonCannotCarryTheCouplingPrefix() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2203-prefix-reserved", nil, false)

	c := s.claimOrFail(ws)
	forged := "worker session holds an unanswered ask — honest prose, wrong prefix"
	_, err := s.svc.DeclareWait(context.Background(), s.agent(c.Assignee, c.ClaimToken),
		"", c.ShortID, board.WaitOnUser, forged, "", "")
	s.Require().Error(err)
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Equal(board.GuardInput, guard.Code)
	s.False(s.rawTask(task.ID).PendingInput, "the refused declaration wrote nothing")
	won, wr := s.waitState(task.ID)
	s.Empty(won)
	s.Empty(wr)

	// The same reservation on the event-wait class (the validation is
	// shared; the reason rides the row there too).
	_, err = s.svc.DeclareWait(context.Background(), s.agent(c.Assignee, c.ClaimToken),
		"", c.ShortID, board.WaitOnEvent, forged, "pr_merged(2083)", "")
	s.Require().Error(err)
	s.Require().ErrorAs(err, &guard)
	s.Equal(board.GuardInput, guard.Code)

	// The worker's OWN prose still passes (the reservation is the
	// prefix, not the verb).
	_, err = s.svc.DeclareWait(context.Background(), s.agent(c.Assignee, c.ClaimToken),
		"", c.ShortID, board.WaitOnUser, "owner decision: the runtime-bump scope", "", "")
	s.Require().NoError(err)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
}

// PIN 2203-F (review round 1 — the F2 escalation arm's narrowed
// predicate, driven): an ask-budget-exhausted DECLARED wait is never
// ask-loop-escalated — the escalation, like the resume, is the
// coupling's to write only over its own parks; a declared wait is an
// owner question already. The contrast leg (the coupling's own park,
// same exhausted budget) still escalates — the F2 arm itself is
// unchanged.
func (s *BoardSuite) TestPin_2203F_ExhaustedBudgetDeclaredWaitNotAskLoopEscalated() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "2203-budget-declared-sits", nil, false)
	ctrl := s.seedTask(e, "2203-budget-coupling-escalates", nil, false)

	c := s.claimOrFail(ws)
	c2 := s.claimOrFail(ws)
	s.Require().Equal(task.ID, c.TaskID)
	s.Require().Equal(ctrl.ID, c2.TaskID)

	// The declared wait.
	_, err := s.svc.DeclareWait(context.Background(), s.agent(c.Assignee, c.ClaimToken),
		"", c.ShortID, board.WaitOnUser, "owner decision: cut scope", "", "")
	s.Require().NoError(err)

	// The control: the coupling's OWN park (asks live → auto-stage with
	// the composed, prefixed reason).
	s.pending.set(c2.Assignee, true)
	s.sweep()
	s.parkedPin(ctrl.ID, board.StageInProgress, board.PendingOriginWorker)

	// The budget exhausts for BOTH assignees' workspace (one source,
	// both consults), and the asks resolve (quiet registry).
	recon := s.pinRecon(&fakeLiveness{}, func(context.Context, string, board.NudgePayload) error { return nil })
	recon.SetAskEpisodeSource(func(context.Context, string, string) (int, bool) { return 99, true })
	s.pending.set(c2.Assignee, false)
	s.sweepFull(recon)

	// The declared wait: SITS — never the coupling's to escalate.
	s.Equal(0, s.countEventsFor("ask_loop_escalation", task.ID), "a declared wait is never ask-loop-escalated")
	row := s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	won, wr := s.waitState(task.ID)
	s.Equal(board.WaitOnUser, won)
	s.Equal("owner decision: cut scope", wr)
	s.Require().NotNil(row.ClaimToken)
	s.Equal(c.ClaimToken, *row.ClaimToken, "the owner question holds the claim")

	// The control: the F2 arm still escalates the coupling's own park.
	s.Equal(1, s.countEventsFor("ask_loop_escalation", ctrl.ID), "the coupling's own park still escalates at the exhausted budget")
	s.parkedPin(ctrl.ID, board.StageInProgress, board.PendingOriginAskLoop)
}
