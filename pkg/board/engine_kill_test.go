// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// Engine kill-tests (issue #1698, design 0067 §4.4 + §6 "Engine" pins).
// Postgres is the only arbiter: every race here runs real concurrent
// transactions against real rows.
package board_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// KILL-TEST 1 (§6 invariant 4 companion; engine pin "concurrent-claim
// race"): N concurrent dispatch-path claims × 1 ready task → exactly one
// winner, one spawn (ruling R9), attempts=1. Double dispatch is impossible
// by construction — this test kills any impl that checks-then-writes.
func (s *BoardSuite) TestKill_ConcurrentClaimsSingleWinner() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "only-one", nil, false)

	const racers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	var grants []*board.Claim
	var noCandidate, escalated int

	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := s.svc.ClaimNext(context.Background(), "racer", ws)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, board.ErrNoCandidate):
				noCandidate++ // the empty contract (r1-C5)
			case err != nil:
				s.T().Errorf("unexpected claim error: %v", err)
			case c.Escalated:
				escalated++
			case c.Task != nil:
				grants = append(grants, c)
			default:
				noCandidate++
			}
		}()
	}
	wg.Wait()

	s.Equal(1, len(grants), "exactly one racer wins the single task")
	s.Equal(racers-1, noCandidate, "everyone else gets a clean empty")
	s.Equal(0, escalated)
	s.Equal(1, s.spawner.count(), "exactly one fresh-worker spawn per granted claim (R9)")
	row := s.rawTask(grants[0].TaskID)
	s.Equal(board.StageInProgress, row.Stage)
	s.Equal(1, row.Attempts, "the claim is the only attempts increment site")
	s.NotNil(row.ClaimToken)
	s.Equal(grants[0].ClaimToken, *row.ClaimToken, "row carries the winner's token")
	s.Equal(1, s.countEvents("claim"))
}

// KILL-TEST 2 (engine pin "worker_slots cap race"): a project AT capacity
// (2 in_progress = worker_slots) — N+1 concurrent claimers all get clean
// empties and in_use NEVER exceeds worker_slots (the 2026-12-13 slot-gate
// ruling: the project predicate inside eligibleProjectsSQL, serialized by
// the workspace advisory lock + the project row lock — the count-then-mint
// window is atomic; SKIP LOCKED makes racers on a locked project return
// empty rather than block).
func (s *BoardSuite) TestKill_WorkerSlotsCapRace() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2) // 2 slots — the claim-time hard gate (slots.go)
	e := s.seedEpic(p, board.EpicActive)
	for i := 0; i < 12; i++ {
		s.seedTask(e, fmt.Sprintf("t%d", i), nil, false)
	}
	c1 := s.claimOrFail(ws)
	c2 := s.claimOrFail(ws)
	s.Equal(2, s.inProgressCount(p.ID))

	// 6 racers at capacity: the project gate refuses every racer
	// (occupancy 2 >= slots 2 — the fleet cap has room, the project gate
	// does not). SKIP LOCKED + the advisory keep the race safe: no
	// double-grant, no error, ZERO grants past the dial.
	const racers = 6
	var wg sync.WaitGroup
	var mu sync.Mutex
	grants := 0
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := s.svc.ClaimNext(context.Background(), "racer", ws)
			mu.Lock()
			defer mu.Unlock()
			if err == nil && c.Task != nil && !c.Escalated {
				grants++
			}
		}()
	}
	wg.Wait()

	// The KILL invariant is the CAP: whatever raced, the project never
	// exceeded worker_slots, no claimer errored, and every mint spawned
	// exactly its worker.
	n := s.inProgressCount(p.ID)
	s.Equal(2, n, "the project gate held through the race — never over worker_slots")
	s.Equal(0, grants, "zero claims minted past the dial — the wave serialized THROUGH the gate")
	s.Equal(n, s.spawner.count(), "one spawn per granted claim, none without a mint")
	s.expectNoCandidate(ws)
	_ = c1
	_ = c2
}

// KILL-TEST 3 (engine pin "escalation-at-claim"): pre-increment
// attempts >= N withholds the grant — pending_input/escalated, NO token, NO
// lease, NO spawn, attempts NOT incremented (fires on claim N+1, after N
// grants). Then the worker claims the next candidate normally.
func (s *BoardSuite) TestKill_EscalationAtClaimNPlusOne() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	tired := s.seedTask(e, "tired", nil, false) // will be driven to attempts=3
	fresh := s.seedTask(e, "fresh", nil, false)

	// 3 grants, each lapsing and reclaiming (RC1 never increments).
	for i := 0; i < s.cfg.AttemptsCap; i++ {
		c := s.claimOrFail(ws)
		s.Equal(tired.ID, c.TaskID, "priority ties break by created_at (tired first)")
		s.Equal(i+1, s.rawTask(tired.ID).Attempts)
		s.expireLease(tired.ID)
		res := s.sweep()
		s.Equal(1, res.Reclaims)
		// #1813: the reclaim parks the row behind failure backoff — this
		// test drives N attempts back-to-back, so it clears the cooldown
		// explicitly (the backoff-delays pin owns the parked behavior).
		s.clearTaskBackoff(tired.ID)
	}
	s.Equal(3, s.rawTask(tired.ID).Attempts)
	spawnsBeforeEscalation := s.spawner.count()

	// Claim N+1: the grant is withheld; escalation is returned to the caller.
	c, err := s.svc.ClaimNext(context.Background(), "w", ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.True(c.Escalated, "claim N+1 escalates instead of granting")
	s.Equal(tired.ID, c.TaskID)
	s.Empty(c.ClaimToken, "escalation mints nothing (grant withheld)")

	row := s.rawTask(tired.ID)
	s.Equal(board.StageFailed, row.Stage, "000050: escalation lands the failure terminus")
	s.Require().NotNil(row.PendingOrigin)
	s.Equal(board.PendingOriginEscalated, *row.PendingOrigin)
	s.False(row.PendingInput, "the terminus is unflagged (rearm's gate is the origin)")
	s.Nil(row.ClaimToken)
	s.Nil(row.LeaseExp)
	s.Nil(row.Assignee)
	s.Equal(3, row.Attempts, "escalation is NOT an increment")
	s.Equal(spawnsBeforeEscalation, s.spawner.count(), "no worker spawned for a withheld grant")
	s.Equal(1, s.countEvents("escalate"))

	// The worker claims again → the next candidate grants normally.
	c2 := s.claimOrFail(ws)
	s.Equal(fresh.ID, c2.TaskID)
	s.Equal(1, s.rawTask(fresh.ID).Attempts)
	s.Equal(spawnsBeforeEscalation+1, s.spawner.count(), "the withheld grant spawned nothing; the fresh grant spawned one")
	// The escalated row is no longer claimable (stage predicate).
	s.expectNoCandidate(ws)
}

// KILL-TEST 4 (engine pin "caller-workspace binding"): workspace A's worker
// cannot claim project B targeting workspace B — structurally (the p CTE
// predicate), 403 on task_start's explicit form.
func (s *BoardSuite) TestKill_WorkspaceBinding() {
	wsA := s.seedWorkspace()
	wsB := s.seedWorkspace()
	pB := s.seedProject(wsB, 2)
	eB := s.seedEpic(pB, board.EpicActive)
	task := s.seedTask(eB, "b-only", nil, false)

	_, err := s.svc.ClaimNext(context.Background(), "worker-in-a", wsA)
	s.Require().ErrorIs(err, board.ErrNoCandidate, "no candidate in A's scope: B's project is invisible")
	s.Equal(0, s.spawner.count())

	// The merged design binds task_start's workspace ENGINE-SIDE (from
	// the project row) — no caller-supplied identity exists to mismatch.
	// Pin it: the manual dispatch on B's task grants with the claim
	// envelope pointed at B's workspace (the spawn's destination).
	started, err := s.svc.TaskStart(context.Background(), s.owner(), task.ID, "", "")
	s.Require().NoError(err)
	s.Require().False(started.Escalated)
	s.Equal(wsB, started.WorkspaceID, "engine-side binding: the spawn targets the PROJECT's workspace")
	s.Equal(task.ID, started.TaskID)
	s.Equal(1, s.spawner.count(), "the manual dispatch spawns its fresh worker into B")
}

// KILL-TEST 5 (engine pin "throttle requeue rolls back that claim's
// increment"): claim-class token (flag=true) + 429 → net attempts unchanged,
// both cooldowns set, assignee retired, next claim blocked until cooldown
// clears.
func (s *BoardSuite) TestKill_ThrottleRollbackIncrementingGrant() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "throttled", nil, false)

	c := s.claimOrFail(ws)
	s.Equal(1, s.rawTask(task.ID).Attempts)

	_, err := s.svc.ReportThrottle(context.Background(), s.agent("sess", c.ClaimToken), task.ID, "", time.Minute, "")
	s.Require().NoError(err)

	row := s.rawTask(task.ID)
	s.Equal(board.StageBacklog, row.Stage, "429 requeues without attempt penalty")
	s.Equal(0, row.Attempts, "net attempts unchanged — the increment rolled back (flag was true)")
	s.Nil(row.Assignee, "worker identity retires with the claim")
	s.Nil(row.ClaimToken)
	s.False(row.ClaimIncr)
	var taskCooled bool
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT cooldown_until IS NOT NULL AND cooldown_until > now() FROM tasks WHERE id=$1`, task.ID).Scan(&taskCooled))
	s.True(taskCooled, "task cooldown_until is set in the future")

	var slotCool bool
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT slot_cooldown_until > now() FROM projects WHERE id=$1`, p.ID).Scan(&slotCool))
	s.True(slotCool, "project slot cooldown pauses NEW claims into the project")

	// New claims into the project are paused while the slot cooldown runs.
	s.expectNoCandidate(ws)

	// Cooldown clears → claimable again, and the grant re-increments
	// (BOTH cooldowns: the throttle set the project slot cooldown too).
	s.clearCooldowns(p, task.ID)
	c3 := s.claimOrFail(ws)
	s.Equal(task.ID, c3.TaskID)
	s.Equal(1, s.rawTask(task.ID).Attempts)
}

// KILL-TEST 6 (engine pin "bounce-throttle fixture"): re-claim-class token
// (flag=false — the review bounce) + 429 → requeue + cooldown with attempts
// UNCHANGED — never undercounted, never negative.
func (s *BoardSuite) TestKill_ThrottleBounceTokenNoDecrement() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "bounce-throttle", nil, false)

	// Grant 1 (incrementing), advance to in_review, bounce (re-claim, flag=false).
	c1 := s.claimOrFail(ws)
	_, err := s.svc.MoveStage(context.Background(), s.agent("sess", c1.ClaimToken), task.ID, "", board.StageInReview, "", "")
	s.Require().NoError(err)
	s.Equal(1, s.rawTask(task.ID).Attempts)

	c2, err := s.svc.MoveStage(context.Background(), s.owner(), task.ID, "", board.StageInProgress, "", "")
	s.Require().NoError(err)
	row := s.rawTask(task.ID)
	s.Equal(1, row.Attempts, "the bounce mints without incrementing")
	s.False(row.ClaimIncr, "re-claim-class token carries flag=false")
	bounceToken := s.reloadTask(task.ID).ClaimToken
	s.NotEmpty(bounceToken)
	_ = c2

	// 429 on the bounce token: no decrement (would undercount grant 1).
	_, err = s.svc.ReportThrottle(context.Background(), s.agent("sess", bounceToken), task.ID, "", time.Minute, "")
	s.Require().NoError(err)
	row = s.rawTask(task.ID)
	s.Equal(1, row.Attempts, "attempts UNCHANGED — the refused re-claim was never counted")
	s.Equal(board.StageBacklog, row.Stage)
	s.False(row.ClaimIncr)
}

// KILL-TEST 7 (engine pin "throttle guard"): a pending_input row's
// still-held token CANNOT report_throttle (a worker cannot self-exit
// pending_input through the 429 path).
func (s *BoardSuite) TestKill_ThrottlePendingInputTokenRejected() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "pending", nil, false)

	c := s.claimOrFail(ws)
	// Worker-origin pending_input FLAG: the token is retained (the worker
	// still holds the work; the lease clock is suspended by the RC1
	// scan's flag exclusion — 000050: the row keeps in_progress).
	_, err := s.svc.MoveStage(context.Background(), s.agent("sess", c.ClaimToken), task.ID, "", board.StagePendingInput, "", "")
	s.Require().NoError(err)
	row := s.rawTask(task.ID)
	s.parkedPin(task.ID, board.StageInProgress, board.PendingOriginWorker)
	s.NotNil(row.ClaimToken, "the flag keeps its token")
	s.Equal(c.ClaimToken, *row.ClaimToken)

	_, err = s.svc.ReportThrottle(context.Background(), s.agent("sess", c.ClaimToken), task.ID, "", time.Minute, "")
	s.Require().Error(err)
	var ge *board.GuardError
	s.Require().ErrorAs(err, &ge)
	s.Equal(board.GuardClaimToken, ge.Code, "flag guard rejects: a worker cannot self-exit the input wait through the 429 path")

	row2 := s.rawTask(task.ID)
	s.Equal(board.StageInProgress, row2.Stage, "no self-exit")
	s.True(row2.PendingInput, "the flag still holds")
	s.Equal(1, row2.Attempts)
	s.Equal(c.ClaimToken, *row2.ClaimToken, "token untouched")
}

// KILL-TEST 8 (engine pin "nudge-response gate", the item-6 amendment):
// extension's only key is a live NUDGE. A heartbeat without one is
// advisory (records the arrival, extends nothing); a heartbeat on a
// nudged row responds — renews, clears the slot. The wrong token still
// refuses before anything moves.
func (s *BoardSuite) TestKill_HeartbeatEvidenceGate() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "beat", nil, false)

	c := s.claimOrFail(ws)
	before := s.rawTask(task.ID).LeaseExp

	// No nudge: fresh evidence, matching token — still no extension
	// (the periodic self-report discipline is dead).
	res, err := s.svc.Heartbeat(context.Background(), s.agent("sess", c.ClaimToken), task.ID, "",
		time.Now().Add(-time.Hour))
	s.Require().NoError(err)
	s.False(res.Extended, "a heartbeat with no live nudge does not extend")
	silent := s.rawTask(task.ID).LeaseExp
	s.Require().NotNil(silent)
	s.WithinDuration(*before, *silent, 50*time.Millisecond)

	// The response: nudge armed → heartbeat renews and clears the slot.
	s.setNudge(task.ID, "nudge-kgate")
	res, err = s.svc.Heartbeat(context.Background(), s.agent("sess", c.ClaimToken), task.ID, "", time.Now())
	s.Require().NoError(err)
	s.True(res.Extended)
	after := s.rawTask(task.ID).LeaseExp
	s.Require().NotNil(after)
	s.True(after.After(*before), "the response re-arms the lease past the pre-heartbeat expiry")
	s.Equal(1, s.countEvents("heartbeat"))
	cleared, _ := s.nudgeState(task.ID)
	s.Empty(cleared, "the response clears the nudge slot")

	// Wrong token: the in-flight guard fails before anything moves.
	_, err = s.svc.Heartbeat(context.Background(), s.agent("sess", "00000000-0000-0000-0000-000000000000"), task.ID, "", time.Now())
	s.Require().Error(err)
	var ge *board.GuardError
	s.Require().ErrorAs(err, &ge)
	s.Equal(board.GuardClaimToken, ge.Code)
}

// KILL-TEST 9 (engine pin "lease lifecycle totality"): every write landing
// a row in in_progress sets/re-arms the lease in the same statement; every
// forward exit clears token+lease; the RC1 NULL-belt reclaims a NULL lease.
func (s *BoardSuite) TestKill_LeaseLifecycleTotality() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "life", nil, false)

	// claim: lease set.
	c := s.claimOrFail(ws)
	s.NotNil(s.rawTask(task.ID).LeaseExp)

	// forward exit in_review: token+lease cleared, identity retained.
	_, err := s.svc.MoveStage(context.Background(), s.agent("sess", c.ClaimToken), task.ID, "", board.StageInReview, "", "")
	s.Require().NoError(err)
	row := s.rawTask(task.ID)
	s.Nil(row.ClaimToken)
	s.Nil(row.LeaseExp)
	s.NotNil(row.Assignee, "in_review retains the identity (the bounce/RC2 consumer)")

	// re-claim-class write (bounce): lease re-armed, flag=false.
	_, err = s.svc.MoveStage(context.Background(), s.owner(), task.ID, "", board.StageInProgress, "", "")
	s.Require().NoError(err)
	row = s.rawTask(task.ID)
	s.NotNil(row.ClaimToken)
	s.NotNil(row.LeaseExp, "the bounce re-arms the lease in the same statement")
	s.False(row.ClaimIncr)

	// forward exit done: token+lease cleared.
	markCriteria := s.reloadTask(task.ID)
	markCriteria.AcceptanceCriteria = []board.AcceptanceCriterion{{Text: "c1", Met: true}, {Text: "c2", Met: true}}
	updated, err := s.svc.UpdateTask(context.Background(), s.owner(), task.ID, "",
		board.TaskInput{Title: markCriteria.Title, Description: "seeded charter", AcceptanceCriteria: markCriteria.AcceptanceCriteria}, "")
	s.Require().NoError(err)
	_ = updated
	// The bounced worker still holds the work: its (fresh) token drives
	// the forward exit. A manager drag here would snap back (in-flight).
	bounceToken := s.reloadTask(task.ID).ClaimToken
	_, err = s.svc.MoveStage(context.Background(), s.agent("sess", bounceToken), task.ID, "", board.StageDone, "https://evidence.example/x", "")
	s.Require().NoError(err)
	row = s.rawTask(task.ID)
	s.Equal(board.StageDone, row.Stage)
	s.Nil(row.ClaimToken)
	s.Nil(row.LeaseExp)

	// RC1 NULL-belt: a corrupted in_progress row (NULL lease) is still
	// reclaimed — never permanently unreclaimable. (Fresh epic: the main
	// flow's lone-task done completed the first epic — RC4.)
	beltEpic := s.seedEpic(p, board.EpicActive)
	belt := s.seedTask(beltEpic, "belt", nil, false)
	c2 := s.claimOrFail(ws)
	_ = c2
	_, err = s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at=NULL WHERE id=$1`, belt.ID)
	s.Require().NoError(err)
	res := s.sweep()
	s.Equal(1, res.Reclaims)
	s.Equal(board.StageBacklog, s.rawTask(belt.ID).Stage)
}

// KILL-TEST 10 (ruling R9 pin): every granted claim spawns exactly one
// fresh-charter session; a spawn FAILURE never revokes the claim — the
// lease-lapse path heals it (self-healing by convergence).
func (s *BoardSuite) TestKill_SpawnFailureHealsByLeaseLapse() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "spawnless", nil, false)

	s.spawner.failWith(errors.New("spawn backend down"))
	s.claimOrFail(ws)
	s.Equal(1, s.spawner.count(), "the spawn was attempted exactly once")
	row := s.rawTask(task.ID)
	s.Equal(board.StageInProgress, row.Stage, "the claim stands: spawn failure is not a claim failure")
	s.NotNil(row.ClaimToken)

	// The claim lapses; the reconciler reclaims; the next claim re-spawns
	// (#1813: after clearing the failure backoff — this arm pins the
	// re-spawn, not the park).
	s.expireLease(task.ID)
	res := s.sweep()
	s.Equal(1, res.Reclaims)
	s.clearTaskBackoff(task.ID)
	s.spawner.failWith(nil)
	c2 := s.claimOrFail(ws)
	s.Equal(task.ID, c2.TaskID)
	s.Equal(2, s.spawner.count())
}

// KILL-TEST 11 (§6 invariant 1, arm 1 — kill worker mid-lease): claim →
// kill the worker (abort recorded by the claim-then-spawn lifecycle) → stop
// heartbeats → advance past lease_expires_at → sweep → reclaimed to backlog
// with attempts UNCHANGED; re-claim increments; old token now fails.
func (s *BoardSuite) TestKill_WorkerDiedMidLeaseTaskReclaims() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "orphan", nil, false)

	c := s.claimOrFail(ws)
	oldToken := c.ClaimToken
	s.Equal(1, s.rawTask(task.ID).Attempts)

	// Worker dies silently: no more heartbeats, lease runs out.
	s.expireLease(task.ID)
	res := s.sweep()
	s.Equal(1, res.Reclaims)

	row := s.rawTask(task.ID)
	s.Equal(board.StageBacklog, row.Stage)
	s.Nil(row.ClaimToken)
	s.Nil(row.Assignee)
	s.Equal(1, row.Attempts, "reclaim NEVER increments (the increment belongs to the next claim)")
	s.Equal(1, s.countTransitions(task.ID, board.StageBacklog))

	// #1813: drop the reclaim's failure backoff — this arm pins the
	// re-claim's increment semantics, not the park (1813-b owns it).
	s.clearTaskBackoff(task.ID)

	// The next claim increments and grants.
	c2 := s.claimOrFail(ws)
	s.Equal(task.ID, c2.TaskID)
	s.Equal(2, s.rawTask(task.ID).Attempts)

	// The old token is dead: in-flight writes fail the guard even though
	// the row is claimed again (by another worker).
	_, err := s.svc.MoveStage(context.Background(), s.agent("dead", oldToken), task.ID, "", board.StageInReview, "", "")
	s.Require().Error(err)
	var ge *board.GuardError
	s.Require().ErrorAs(err, &ge)
	s.Equal(board.GuardClaimToken, ge.Code, "a stale worker fails the guard before authz")
}

// KILL-TEST (the r0 review's finding #3 — the workspace cap's
// cross-project race): the fleet predicate counts claimed rows across
// EVERY project targeting the workspace, but the project row lock only
// serializes the ONE project being arbitrated — two concurrent claimers
// locking different projects both read pre-mint counts and both grant
// (a transient overshoot; the old per-project predicate was race-exact
// only because its lock scope equaled its count scope). The
// workspaceFleetLock (a workspace-scoped pg_advisory_xact_lock, first
// statement of both mint transactions) makes the count-then-mint
// window atomic per workspace.
//
// The window is FORCED, not hoped for: the claim.pre_mint failpoint
// parks every claimer that has already read the count (and holds its
// project's row lock) but not yet minted — the second arrival's
// release sends two claimers on DIFFERENT projects into the mint
// together, the exact overlap. Without the advisory lock both counted
// 7 pre-mint and both grant (9 total); with it the second claimer
// never reaches the count (it blocks on the lock) and the first
// claims alone — the cap binds EXACTLY, whatever the project count.
func (s *BoardSuite) TestKill_WorkspaceCapCrossProjectRace() {
	// Leases outlive the race (2026-12-28, #2636): the racers park up to
	// 5s at the pre-mint barrier, far past the suite's 200ms lease. The
	// fleet gate counts only lease-live claims, so lapsed pre-fill
	// claims free fleet seats mid-race. This pin used to pass only
	// because the per-user cap census counted every in_progress row
	// (lapsed or not) and stopped the overshoot at 8; with the census
	// counting live claims, the fleet gate must be the limit that
	// answers, over claims that are actually live.
	orig := s.cfg
	defer func() { s.cfg = orig }()
	s.cfg.LeaseDuration = time.Hour
	s.buildService()

	ws := s.seedWorkspace()
	// slots=4: ABOVE the fleet cap of 8 — the fleet cap must be the only
	// limit that answers here (the project gate's own pin is
	// TestKill_WorkerSlotsCapRace; this pin isolates the cross-project
	// count-then-mint window).
	p1 := s.seedProject(ws, 4)
	e1 := s.seedEpic(p1, board.EpicActive)
	for i := 0; i < 6; i++ {
		s.seedTask(e1, fmt.Sprintf("race-a%d", i), nil, false)
	}
	p2 := s.seedProject(ws, 4)
	e2 := s.seedEpic(p2, board.EpicActive)
	for i := 0; i < 6; i++ {
		s.seedTask(e2, fmt.Sprintf("race-b%d", i), nil, false)
	}

	// Fill the fleet to cap−1 (7) across BOTH projects — the DRR
	// alternates; the mix is irrelevant, the count is workspace-wide.
	for i := 0; i < 7; i++ {
		s.claimOrFail(ws)
	}
	s.Equal(7, s.fleetCount(ws), "pre-fill: the workspace fleet at cap−1 (claimed rows across both projects)")

	// The forced-overlap barrier: parked claimers wait for the second
	// arrival (then both mint together) or the bounded timeout (the
	// armed arm — the advisory lock holds the second claimer OUT of the
	// window, so the first times out and proceeds alone).
	releases := make(chan struct{})
	var arrivals int32
	s.fps.armAtFn("claim.pre_mint", func() error {
		if atomic.AddInt32(&arrivals, 1) == 2 {
			close(releases) // two claimers hold pre-mint counts: the window is open
		}
		select {
		case <-releases:
		case <-time.After(5 * time.Second):
		}
		return nil
	})

	// Racers arbiter DIFFERENT projects' rows concurrently (SKIP LOCKED
	// spreads them across p1/p2 — without the advisory lock each locks
	// its own row, each counts 7 pre-mint, each grants → 9).
	const racers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	grants, empties := 0, 0
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := s.svc.ClaimNext(context.Background(), "racer", ws)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil && c != nil && c.Task != nil && !c.Escalated:
				grants++
			case err == nil, errors.Is(err, board.ErrNoCandidate):
				empties++ // the quiet no-grant contract (capped or raced away)
			default:
				s.T().Errorf("unexpected claim error: %v", err)
			}
		}()
	}
	wg.Wait()

	s.Require().GreaterOrEqual(s.fps.hitsFor("claim.pre_mint"), 1,
		"the race window actually engaged (a claimer parked between count and mint) — the pin must force the overlap, not hope for it")
	s.Equal(1, grants, "exactly one grant: the fleet was at cap−1 and the arbitration is atomic per workspace (the advisory lock closed the cross-project count-then-mint window)")
	s.Equal(racers-1, empties, "everyone else gets a clean empty — never an error")
	s.Equal(8, s.fleetCount(ws), "the workspace fleet is EXACTLY at the cap through the race — no transient overshoot")
	s.Equal(8, s.spawner.count(), "one spawn per granted claim, none past the cap")
}

// fleetCount is the workspace FLEET predicate's own count (claimed rows
// in_progress ∪ in_review carrying a token across every project
// targeting the workspace) — the number WorkerCap bounds.
func (s *BoardSuite) fleetCount(workspaceID string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM tasks t JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id = $1::uuid
		  AND t.stage IN ('in_progress','in_review')
		  AND t.claim_token IS NOT NULL`, workspaceID).Scan(&n))
	return n
}
