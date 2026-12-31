// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// admitctl_0082_integration_test.go — design 0082 §8.2's PostgreSQL pins
// for story S2 (the admission controller, `flat` policy). Each pin is
// born red on main (the legacy policy IS main's decision maker: flip the
// suite to legacy and the pin fails on the named §1.3 defect), green
// under flat. The numbering is the design doc's.

package board_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// flat0082 switches the suite to the flat policy with hour-long leases
// (the census counts live leases only; the suite's 200ms default would
// drain every seat mid-pin) and the given caps.
func (s *BoardSuite) flat0082(userCap, workerCap int) {
	s.keepCfg0082()
	s.cfg.LeaseDuration = time.Hour
	s.cfg.UserClaimCap = userCap
	s.cfg.WorkerCap = workerCap
	s.buildService()
	s.setPolicy(board.AdmissionPolicyFlat)
}

// keepCfg0082 restores the suite's engine config when the test ends
// (s.cfg outlives SetupTest; an hour-long lease would leak into the
// lease-expiry pins that run after these).
func (s *BoardSuite) keepCfg0082() {
	orig := s.cfg
	s.T().Cleanup(func() { s.cfg = orig })
}

// stampSeat stamps one live seat-holding claim directly (the quota pins'
// SQL-stamp shape), stage_entered_at minsAgo in the past (eviction order
// is oldest first). Returns the assignee session.
func (s *BoardSuite) stampSeat(t *board.Task, stage string, minsAgo int) string {
	sess := "sess-0082-" + uuid.NewString()[:8]
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage=$1, claim_token=gen_random_uuid(), assignee_session=$2,
		  lease_expires_at = now() + interval '1 hour',
		  stage_entered_at = now() - make_interval(mins=>$3), last_progress_at = now(),
		  claim_admission='admitted'
		WHERE id=$4`, stage, sess, minsAgo, t.ID)
	s.Require().NoError(err)
	return sess
}

func (s *BoardSuite) ownerSeats() int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM tasks t JOIN projects p ON p.id = t.project_id
		WHERE p.user_id = $1 AND t.stage = 'in_progress' AND t.claim_token IS NOT NULL
		  AND t.lease_expires_at >= now() AND NOT t.pending_input
		  AND t.claim_admission IS DISTINCT FROM 'queued'`, testUser).Scan(&n))
	return n
}

func (s *BoardSuite) fleetSeats(ws string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM tasks t JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id = $1::uuid AND t.stage IN ('in_progress','in_review')
		  AND t.claim_token IS NOT NULL AND t.lease_expires_at >= now() AND NOT t.pending_input
		  AND t.claim_admission IS DISTINCT FROM 'queued'`, ws).Scan(&n))
	return n
}

func (s *BoardSuite) allQuotaEvictions() int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE action = 'reclaim' AND payload->>'reason' = 'quota_eviction'`).Scan(&n))
	return n
}

func (s *BoardSuite) admissionCols(id string) (class *string, queuedAt *time.Time) {
	s.Require().NoError(s.pool.QueryRow(context.Background(), `
		SELECT claim_admission, admission_queued_at FROM tasks WHERE id=$1`, id).Scan(&class, &queuedAt))
	return
}

func (s *BoardSuite) wideQuantum(e *board.Epic) {
	_, err := s.pool.Exec(context.Background(), `UPDATE epics SET quantum = 64 WHERE id = $1`, e.ID)
	s.Require().NoError(err)
}

func guardCode(err error) string {
	var g *board.GuardError
	if errors.As(err, &g) {
		return g.Code
	}
	return ""
}

// §8.2.2 — the cross-workspace race: two drives for two workspaces of one
// owner at 7/8, both parked behind the census-then-mint failpoint
// (claim.post_census: after the owner census, before the mint — the
// legacy claim.pre_mint seam sits before the census), produce exactly ONE
// mint. Red on main (§1.3.1: the workspace lock does not cover the owner
// census — both read 7/8 and both mint, 9/8).
func (s *BoardSuite) TestAdmit0082_02_CrossWorkspaceRaceMintsOnce() {
	s.flat0082(8, 25)
	ctx := context.Background()
	w1, w2 := s.seedWorkspace(), s.seedWorkspace()
	p1, p2 := s.seedProject(w1, 10), s.seedProject(w2, 4)
	e1, e2 := s.seedEpic(p1, board.EpicActive), s.seedEpic(p2, board.EpicActive)
	s.wideQuantum(e1)
	for i := 0; i < 7; i++ {
		s.stampSeat(s.seedTask(e1, fmt.Sprintf("held-%d", i), nil, false), board.StageInProgress, 10+i)
	}
	s.seedTask(e1, "w1-ready", nil, false)
	s.seedTask(e2, "w2-ready", nil, false)
	s.Require().Equal(7, s.ownerSeats())

	var hits int32
	s.fps.armAtFn("claim.post_census", func() error {
		atomic.AddInt32(&hits, 1)
		deadline := time.Now().Add(1500 * time.Millisecond)
		for atomic.LoadInt32(&hits) < 2 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, ws := range []string{w1, w2} {
		wg.Add(1)
		go func(i int, ws string) {
			defer wg.Done()
			_, errs[i] = s.svc.ClaimNext(ctx, "race-"+ws, ws)
		}(i, ws)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			s.Require().ErrorIs(err, board.ErrNoCandidate)
		}
	}
	s.Equal(8, s.ownerSeats(), "exactly one of the two racing drives mints: the owner lock makes census-then-mint atomic across workspaces")
}

// §8.2.3 — the TaskStart race in one workspace: the unlocked pre-flight
// passes at 7/8, a concurrent drive takes the last owner seat, and
// TaskStart must NOT mint. Red on main (§1.3.2: the under-lock re-check
// covers only the fleet and project predicates).
func (s *BoardSuite) TestAdmit0082_03_TaskStartRaceSameWorkspace() {
	s.flat0082(8, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 12)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	for i := 0; i < 7; i++ {
		s.stampSeat(s.seedTask(e, fmt.Sprintf("held-%d", i), nil, false), board.StageInProgress, 10+i)
	}
	first := s.seedTask(e, "drive-takes-me", nil, false)
	named := s.seedTask(e, "task-start-names-me", nil, false)

	var once sync.Once
	s.fps.armAtFn("taskstart.pre_tx", func() error {
		once.Do(func() {
			c, err := s.svc.ClaimNext(ctx, "drive", ws)
			s.Require().NoError(err)
			s.Require().Equal(first.ID, c.TaskID)
		})
		return nil
	})
	_, err := s.svc.TaskStart(ctx, s.owner(), named.ID, "", "")
	s.Require().Error(err, "the owner cap binds under the lock: the pre-flight's 7/8 is stale")
	s.Equal(board.GuardConcurrency, guardCode(err))
	s.Equal(board.StageBacklog, s.rawTask(named.ID).Stage)
	s.Equal(8, s.ownerSeats())
}

// §8.2.4 — eviction ordering: fleet full AND owner at cap. The drive
// neither evicts nor mints. Red on main (§1.3.4a: claimOnce evicts first,
// before the owner gate).
func (s *BoardSuite) TestAdmit0082_04_FleetFullOwnerAtCapNeitherEvictsNorMints() {
	s.flat0082(3, 3)
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 10)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	for i := 0; i < 3; i++ {
		s.stampSeat(s.seedTask(e, fmt.Sprintf("held-%d", i), nil, false), board.StageInProgress, 10+i)
	}
	ready := s.seedTask(e, "ready", nil, false)

	s.expectNoCandidate(ws)
	s.Equal(0, s.allQuotaEvictions(), "no eviction: the owner cap denies before the eviction runs")
	s.Equal(3, s.fleetSeats(ws))
	s.Equal(board.StageBacklog, s.rawTask(ready.ID).Stage)
}

// §8.2.5 — the eviction census: 20 live + 5 parked claims against
// WorkerCap 25. No eviction (parked rows hold no seat). Red on main
// (§1.3.4b: the eviction's own census counts every claimed row).
func (s *BoardSuite) TestAdmit0082_05_EvictionCensusIgnoresParkedClaims() {
	s.flat0082(64, 25)
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 64)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	for i := 0; i < 25; i++ {
		t := s.seedTask(e, fmt.Sprintf("held-%02d", i), nil, false)
		s.stampSeat(t, board.StageInProgress, 30+i)
		if i < 5 {
			_, err := s.pool.Exec(context.Background(),
				`UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user' WHERE id=$1`, t.ID)
			s.Require().NoError(err)
		}
	}
	ready := s.seedTask(e, "ready", nil, false)
	s.Require().Equal(20, s.fleetSeats(ws))

	c := s.claimOrFail(ws)
	s.Equal(ready.ID, c.TaskID)
	s.Equal(0, s.allQuotaEvictions(), "20 seats < 25: nothing is evicted")
	s.Equal(21, s.fleetSeats(ws))
}

// §8.2.6 — the eviction deadlock: a bounce-shaped writer holds the
// oldest victim's row and then wants the workspace lock while a drive
// evicts. No 40P01: the drive's victim select is SKIP LOCKED and evicts
// the next oldest. Red on main (§1.3.5: the blocking eviction UPDATE
// under the advisory lock cycles against the row-first writer).
func (s *BoardSuite) TestAdmit0082_06_EvictionSkipsLockedVictimNoDeadlock() {
	s.flat0082(64, 2)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	held := s.seedTask(e, "in-review-oldest", nil, false)
	s.stampSeat(held, board.StageInReview, 60)
	next := s.seedTask(e, "next-oldest", nil, false)
	s.stampSeat(next, board.StageInProgress, 30)
	ready := s.seedTask(e, "ready", nil, false)

	tx, err := s.pool.Begin(ctx)
	s.Require().NoError(err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT id FROM tasks WHERE id=$1 FOR UPDATE`, held.ID)
	s.Require().NoError(err)

	type out struct {
		c   *board.Claim
		err error
	}
	done := make(chan out, 1)
	go func() {
		c, err := s.svc.ClaimNext(ctx, "drive", ws)
		done <- out{c, err}
	}()
	// Wait until the drive either finished or blocked on a row lock.
	var res *out
	deadline := time.Now().Add(3 * time.Second)
	for res == nil && time.Now().Before(deadline) {
		select {
		case o := <-done:
			res = &o
		default:
			var blocked int
			_ = s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE wait_event_type='Lock' AND query ILIKE '%UPDATE tasks SET%'`).Scan(&blocked)
			if blocked > 0 {
				deadline = time.Time{} // the drive waits on the held row (main's shape)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	// The row-first writer now takes the workspace lock (storyClaimGateTx's order).
	_, lockErr := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, ws)
	var pgErr *pgconn.PgError
	s.False(errors.As(lockErr, &pgErr) && pgErr.Code == "40P01", "no deadlock on the row-first side")
	s.Require().NoError(lockErr)
	s.Require().NoError(tx.Rollback(ctx))
	if res == nil {
		o := <-done
		res = &o
	}
	s.Require().NoError(res.err, "no deadlock on the drive side")
	s.Equal(ready.ID, res.c.TaskID)
	s.Equal(board.StageInReview, s.rawTask(held.ID).Stage, "the locked victim was skipped")
	s.NotNil(s.rawTask(held.ID).ClaimToken)
	s.Equal(board.StageBacklog, s.rawTask(next.ID).Stage, "the next oldest seat holder was evicted")
}

// §8.2.11 — the empty-project exclusion: a project whose candidate is
// locked by a concurrent writer is picked ONCE per drive, not up to 64
// times.
func (s *BoardSuite) TestAdmit0082_11_LockedCandidateProjectPickedOncePerDrive() {
	s.flat0082(64, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()
	pLocked, pOpen := s.seedProject(ws, 4), s.seedProject(ws, 4)
	eL, eO := s.seedEpic(pLocked, board.EpicActive), s.seedEpic(pOpen, board.EpicActive)
	s.wideQuantum(eL)
	s.wideQuantum(eO)
	locked := s.seedTask(eL, "locked-candidate", nil, false)
	s.seedTask(eO, "open-1", nil, false)
	s.seedTask(eO, "open-2", nil, false)

	tx, err := s.pool.Begin(ctx)
	s.Require().NoError(err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT id FROM tasks WHERE id=$1 FOR UPDATE`, locked.ID)
	s.Require().NoError(err)

	before := s.fps.hitsFor("admit.pick")
	n, err := s.svc.DriveProject(ctx, pOpen.ID)
	s.Require().NoError(err)
	s.Equal(2, n)
	s.Equal(3, s.fps.hitsFor("admit.pick")-before, "the locked project is picked once, then excluded for the rest of the drive")
}

// §8.2.12 — the policy flag: two services (two replicas) over one setting
// read the same value per decision; the default is legacy.
func (s *BoardSuite) TestAdmit0082_12_PolicyReadPerDecisionByBothReplicas() {
	ctx := context.Background()
	a := board.NewService(s.pool, s.cfg, board.WithAdmissionPolicySource(s.policySource))
	b := board.NewService(s.pool, s.cfg, board.WithAdmissionPolicySource(s.policySource))
	s.setPolicy(board.AdmissionPolicyLegacy)
	s.Equal(board.AdmissionPolicyLegacy, board.NewService(s.pool, s.cfg).AdmissionPolicy(ctx), "no source ⇒ legacy")
	s.Equal(board.AdmissionPolicyLegacy, a.AdmissionPolicy(ctx))
	s.setPolicy(board.AdmissionPolicyFlat)
	s.Equal(board.AdmissionPolicyFlat, a.AdmissionPolicy(ctx))
	s.Equal(board.AdmissionPolicyFlat, b.AdmissionPolicy(ctx))
	s.setPolicy("hierarchical-not-yet")
	s.Equal(board.AdmissionPolicyLegacy, a.AdmissionPolicy(ctx), "an unknown value reads legacy (the safe direction)")
	s.Equal(board.AdmissionPolicyLegacy, board.ParseAdmissionPolicy(""))
}

// §8.2.14 — the owner lock under a constrained pool (this pin runs in
// both TestBoardSuite and TestBoardSuiteConstrainedPool): lock_timeout
// raises 55P03 on an advisory-lock wait; a drive fails its try-lock
// cleanly; an HTTP admission past lock_timeout gets the retryable 409;
// the per-replica semaphore refuses a third HTTP admission without
// touching the pool.
func (s *BoardSuite) TestAdmit0082_14_OwnerLockTryLockTimeoutAndSemaphore() {
	s.flat0082(8, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	t1 := s.seedTask(e, "t1", nil, false)
	t2 := s.seedTask(e, "t2", nil, false)
	t3 := s.seedTask(e, "t3", nil, false)

	holder, err := s.pool.Begin(ctx)
	s.Require().NoError(err)
	defer func() { _ = holder.Rollback(ctx) }()
	_, err = holder.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('board-owner:' || $1::text, 0))`, testUser)
	s.Require().NoError(err)

	// The pin: lock_timeout bounds an advisory-lock wait (55P03).
	{
		w, err := s.pool.Begin(ctx)
		s.Require().NoError(err)
		_, err = w.Exec(ctx, `SET LOCAL lock_timeout = '150ms'`)
		s.Require().NoError(err)
		_, err = w.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('board-owner:' || $1::text, 0))`, testUser)
		var pgErr *pgconn.PgError
		s.Require().True(errors.As(err, &pgErr), "got %v", err)
		s.Equal("55P03", pgErr.Code)
		_ = w.Rollback(ctx)
	}

	// The drive fails its try-lock cleanly (no wait, no mint).
	start := time.Now()
	s.expectNoCandidate(ws)
	s.Less(time.Since(start), time.Second)

	// HTTP admissions: two hold the semaphore (waiting on the owner
	// lock), the third is refused at once.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, t := range []*board.Task{t1, t2} {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			_, errs[i] = s.svc.TaskStart(ctx, s.owner(), id, "", "")
		}(i, t.ID)
	}
	deadline := time.Now().Add(2 * time.Second)
	for s.svc.AdmissionSlotsHeldForTest() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	s.Require().Equal(2, s.svc.AdmissionSlotsHeldForTest())
	start = time.Now()
	_, err = s.svc.TaskStart(ctx, s.owner(), t3.ID, "", "")
	s.Equal(board.GuardConcurrency, guardCode(err), "the third HTTP admission is the retryable 409")
	s.Contains(err.Error(), "admission busy")
	s.Less(time.Since(start), 500*time.Millisecond, "refused without waiting on the pool or the lock")
	wg.Wait()
	for _, err := range errs {
		s.Equal(board.GuardConcurrency, guardCode(err), "past lock_timeout the HTTP caller gets the retryable 409, got %v", err)
	}
	s.Require().NoError(holder.Rollback(ctx))
	s.Equal(0, s.svc.AdmissionSlotsHeldForTest(), "every slot released")
	s.Equal(0, s.ownerSeats())

	// With the lock free, the HTTP admission proceeds.
	_, err = s.svc.TaskStart(ctx, s.owner(), t3.ID, "", "")
	s.Require().NoError(err)
}

// stageCouplingPark parks a claimed row as the coupling stages it (a
// worker-origin flag with the composer's wait_reason prefix).
func (s *BoardSuite) stageCouplingPark(id string) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user',
		  wait_reason='worker session holds 1 pending permission' WHERE id=$1`, id)
	s.Require().NoError(err)
}

func overshoot(level string) float64 {
	mfs, _ := prometheus.DefaultGatherer.Gather()
	for _, mf := range mfs {
		if mf.GetName() != "llmsafespaces_board_continuation_overshoot_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "level" && l.GetValue() == level {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

// §8.2.15 — park-exit gating (MF-A): owner at cap; a row parks and another
// is admitted into the freed seat. The coupling resume lands as an
// accounted continuation and continuation_overshoot_total ticks. A worker
// retraction in the same state gets the non-retryable "queued: end your
// turn", the turn is aborted, the row is queued with token and session
// kept, and the drive later regrants it WITHOUT a new token and delivers
// RESUME. Red on main (both exits re-occupy silently).
func (s *BoardSuite) TestAdmit0082_15_ParkExitsAreAccountedAndGated() {
	s.flat0082(2, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	a := s.seedTask(e, "coupling-parked", nil, false)
	b := s.seedTask(e, "self-flagged", nil, false)
	c := s.seedTask(e, "takes-the-freed-seat", nil, false)
	d := s.seedTask(e, "takes-the-second-freed-seat", nil, false)

	ca := s.claimOrFail(ws)
	s.Require().Equal(a.ID, ca.TaskID)
	cb := s.claimOrFail(ws)
	s.Require().Equal(b.ID, cb.TaskID)
	s.Require().Equal(2, s.ownerSeats())

	// M7: a's question parks it (coupling), c takes the freed seat, the
	// answer resumes a — accounted, never refused, the overshoot counted.
	s.stageCouplingPark(a.ID)
	s.Equal(c.ID, s.claimOrFail(ws).TaskID)
	before := overshoot("owner")
	s.pending.set(ca.Assignee, false)
	s.sweep()
	ar := s.rawTask(a.ID)
	s.False(ar.PendingInput, "the coupling resume lands (the harness turn proceeds whatever the board decides)")
	cls, _ := s.admissionCols(a.ID)
	s.Require().NotNil(cls)
	s.Equal(board.ClaimContinuation, *cls)
	s.Equal(3, s.ownerSeats())
	s.Equal(before+1, overshoot("owner"), "the owner level landed above its cap")

	// M8: b flags itself; d is admitted once a's seat frees; b's
	// retraction is denied → queued.
	_, err := s.svc.MoveStage(ctx, s.agent(cb.Assignee, cb.ClaimToken), b.ID, "", board.StagePendingInput, "", "")
	s.Require().NoError(err)
	s.expireLease(a.ID) // a's seat drains
	s.Equal(d.ID, s.claimOrFail(ws).TaskID)
	s.Require().Equal(2, s.ownerSeats())
	abortsBefore := s.aborter.countFor(b.ID)
	_, err = s.svc.MoveStage(ctx, s.agent(cb.Assignee, cb.ClaimToken), b.ID, "", board.StageInProgress, "", "")
	s.Require().Error(err)
	s.Equal(board.GuardBackpressure, guardCode(err))
	s.Contains(err.Error(), "queued: end your turn; a RESUME follows")
	s.Contains(err.Error(), "do not retry")
	s.Equal(abortsBefore+1, s.aborter.countFor(b.ID), "the in-flight turn is aborted")
	br := s.rawTask(b.ID)
	s.True(br.PendingInput, "the queued row stays parked")
	s.Require().NotNil(br.ClaimToken)
	s.Equal(cb.ClaimToken, *br.ClaimToken, "token kept")
	s.Require().NotNil(br.Assignee)
	s.Equal(cb.Assignee, *br.Assignee, "session kept")
	bc, queuedAt := s.admissionCols(b.ID)
	s.Require().NotNil(bc)
	s.Equal(board.ClaimQueued, *bc)
	s.NotNil(queuedAt)
	s.Equal(2, s.ownerSeats(), "a queued row holds no seat")

	// A seat frees; the drive regrants b first — same token, RESUME.
	msg := &fakeMessenger{}
	drive := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerMessenger(msg.Deliver),
		board.WithAdmissionPolicySource(s.policySource))
	s.expireLease(c.ID)
	got, err := drive.ClaimNext(ctx, "drive", ws)
	s.Require().NoError(err)
	s.Equal(b.ID, got.TaskID)
	br = s.rawTask(b.ID)
	s.False(br.PendingInput)
	s.Equal(cb.ClaimToken, *br.ClaimToken, "a grant, not a mint: no new token")
	s.Equal(1, br.Attempts, "attempts unchanged")
	bc, queuedAt = s.admissionCols(b.ID)
	s.Equal(board.ClaimAdmitted, *bc)
	s.Nil(queuedAt)
	resumes := 0
	for _, call := range msg.calls {
		if strings.Contains(strings.ToLower(call), "resume") && strings.Contains(call, cb.Assignee) {
			resumes++
		}
	}
	s.Equal(1, resumes, "RESUME delivered to the same session")
}

// §8.2.17 — the eviction victim and the sweep (MF-C/D): with paused,
// queued and lapsed rows present, the dispatch eviction and the sweep's
// surplus eviction pick only seat-holding, unpaused victims; the sweep's
// surplus counts continuations (M7). Red on main (the victim scan has no
// lease, pause or queued term and the sweep counts every claimed row).
func (s *BoardSuite) TestAdmit0082_17_EvictionVictimsAreSeatHolders() {
	s.flat0082(64, 3)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 16)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	lapsed := s.seedTask(e, "lapsed-oldest", nil, false)
	s.stampSeat(lapsed, board.StageInProgress, 90)
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 minute' WHERE id=$1`, lapsed.ID)
	s.Require().NoError(err)
	// The queued and paused rows live in a second project of the same
	// workspace whose one slot the paused row holds (so the drive does
	// not regrant the queued row — queued rows go first, §4.4.4).
	p2 := s.seedProject(ws, 1)
	e2 := s.seedEpic(p2, board.EpicActive)
	queued := s.seedTask(e2, "queued", nil, false)
	s.stampSeat(queued, board.StageInProgress, 80)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user',
		claim_admission='queued', admission_queued_at=now() WHERE id=$1`, queued.ID)
	s.Require().NoError(err)
	paused := s.seedTask(e2, "paused", nil, false)
	s.stampSeat(paused, board.StageInProgress, 70)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET paused=true WHERE id=$1`, paused.ID)
	s.Require().NoError(err)
	oldestLive := s.seedTask(e, "oldest-live", nil, false)
	s.stampSeat(oldestLive, board.StageInProgress, 60)
	young := s.seedTask(e, "young-live", nil, false)
	s.stampSeat(young, board.StageInProgress, 50)
	ready := s.seedTask(e, "ready", nil, false)
	s.Require().Equal(3, s.fleetSeats(ws), "paused + two live hold the three seats")

	c := s.claimOrFail(ws)
	s.Equal(ready.ID, c.TaskID)
	s.Equal(board.StageBacklog, s.rawTask(oldestLive.ID).Stage, "the oldest UNPAUSED seat holder is the victim")
	for _, id := range []string{lapsed.ID, queued.ID, paused.ID, young.ID} {
		s.NotNil(s.rawTask(id).ClaimToken, "non-seat-holders and paused rows are never victims")
	}
	s.Equal(1, s.allQuotaEvictions())

	// The sweep: one continuation pushes the fleet to 4/3 → exactly one
	// surplus eviction, again a seat holder.
	cont := s.seedTask(e, "continuation", nil, false)
	s.stampSeat(cont, board.StageInProgress, 1)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET claim_admission='continuation' WHERE id=$1`, cont.ID)
	s.Require().NoError(err)
	s.Require().Equal(4, s.fleetSeats(ws))
	s.sweep()
	s.Equal(3, s.fleetSeats(ws), "the sweep removes exactly the surplus (continuations count hard)")
	s.Equal(2, s.allQuotaEvictions())
	s.Equal(board.StageBacklog, s.rawTask(young.ID).Stage, "the oldest unpaused seat holder again")
	for _, id := range []string{queued.ID, paused.ID} { // (the lapsed row is RC1's to reclaim)
		s.NotNil(s.rawTask(id).ClaimToken)
	}
}

// §8.2.18 — escalation never commits an eviction (MF-E): fleet full, the
// candidate at the attempts cap. Red on main (claimOnce evicts first and
// the escalation commits it with nothing taking the seat).
func (s *BoardSuite) TestAdmit0082_18_EscalationCommitsNoEviction() {
	s.flat0082(64, 2)
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	s.stampSeat(s.seedTask(e, "held-1", nil, false), board.StageInProgress, 30)
	s.stampSeat(s.seedTask(e, "held-2", nil, false), board.StageInProgress, 20)
	exhausted := s.seedTask(e, "exhausted", nil, false)
	_, err := s.pool.Exec(context.Background(), `UPDATE tasks SET attempts=$2 WHERE id=$1`, exhausted.ID, s.cfg.AttemptsCap)
	s.Require().NoError(err)

	c, err := s.svc.ClaimNext(context.Background(), "drive", ws)
	s.Require().NoError(err)
	s.True(c.Escalated)
	s.Equal(0, s.allQuotaEvictions(), "the escalation's transaction carries no eviction")
	s.Equal(2, s.fleetSeats(ws))
}

// §8.2.22 — the narrow fairness belt (MF-1): owner well under cap, an
// agent task_start into a project under its share is admitted even though
// it is not the drive's pick; the same call into a workspace at its share
// while an eligible sibling is below is refused fair_share, naming the
// sibling. Red on main (no belt: agent dispatch is never refused for
// fairness).
func (s *BoardSuite) TestAdmit0082_22_NarrowFairnessBeltForAgentTaskStart() {
	s.flat0082(4, 25)
	ctx := context.Background()
	w1, w2 := s.seedWorkspace(), s.seedWorkspace()
	p1, p2 := s.seedProject(w1, 4), s.seedProject(w2, 2)
	e1, e2 := s.seedEpic(p1, board.EpicActive), s.seedEpic(p2, board.EpicActive)
	s.wideQuantum(e1)
	s.wideQuantum(e2)
	s.stampSeat(s.seedTask(e1, "held-1", nil, false), board.StageInProgress, 20)
	s.stampSeat(s.seedTask(e1, "held-2", nil, false), board.StageInProgress, 10)
	named := s.seedTask(e1, "agent-named", nil, false)
	s.seedTask(e1, "w1-ready-2", nil, false)
	s.seedTask(e2, "w2-ready-1", nil, false)
	s.seedTask(e2, "w2-ready-2", nil, false)

	// alloc(4, {W1: 4, W2: 2}) = {2, 2}: W1 holds 2 (at its share), W2
	// holds 0 with ready work (below) → the agent dispatch into W1 is unfair.
	_, err := s.svc.TaskStart(ctx, s.agent("orchestrator", ""), named.ID, "", "")
	s.Require().Error(err)
	s.Equal(board.GuardConcurrency, guardCode(err))
	s.Contains(err.Error(), "fair_share")
	s.Contains(err.Error(), w2[:8], "the refusal names the starved sibling")
	s.Equal(board.StageBacklog, s.rawTask(named.ID).Stage)

	// A human names the story: no belt.
	_, err = s.svc.TaskStart(ctx, s.owner(), named.ID, "", "")
	s.Require().NoError(err, "human task_start has no fairness belt")

	// Owner well under cap: W1's share grows past its holdings, so the
	// agent dispatch into W1 — not the drive's pick — is admitted.
	s.flat0082(12, 25)
	named2 := s.seedTask(e1, "agent-named-2", nil, false)
	_, err = s.svc.TaskStart(ctx, s.agent("orchestrator", ""), named2.ID, "", "")
	s.Require().NoError(err, "under its share at every level: admitted")
}

// §8.2.23 — the fleet outside the drive (should-fix 3): at a full fleet
// M3 and M8 evict inline and never overshoot; M7 overshoots and the next
// rcQuotaEvictions pass removes exactly the surplus; human task_start
// refuses. Red on main (M3/M8 mint past the fleet cap). M5's fleet gate
// is not built: under the owner's 2026-12-30 simplification the drift
// re-entry re-queues to backlog (tsk-torrid-pulley-types).
func (s *BoardSuite) TestAdmit0082_23_FleetOutsideTheDrive() {
	s.flat0082(64, 3)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 16)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)

	// M3: a manager park exits to in_progress at a full fleet.
	m3 := s.seedTask(e, "m3", nil, false)
	c3 := s.claimOrFail(ws)
	s.Require().Equal(m3.ID, c3.TaskID)
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET pending_input=true, pending_origin='manager', wait_on='user' WHERE id=$1`, m3.ID)
	s.Require().NoError(err)
	for i := 0; i < 3; i++ {
		s.stampSeat(s.seedTask(e, fmt.Sprintf("fill-%d", i), nil, false), board.StageInProgress, 100-i)
	}
	s.Require().Equal(3, s.fleetSeats(ws))
	_, err = s.svc.MoveStage(ctx, s.owner(), m3.ID, "", board.StageInProgress, "", "")
	s.Require().NoError(err)
	s.Equal(board.StageInProgress, s.rawTask(m3.ID).Stage)
	s.False(s.rawTask(m3.ID).PendingInput)
	s.Equal(3, s.fleetSeats(ws), "M3 evicted inline: never past the fleet cap")
	s.Equal(1, s.allQuotaEvictions())

	// M8: a worker's retraction at a full fleet.
	m8 := s.seedTask(e, "m8", nil, false)
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET created_at = now() - interval '1 day' WHERE id=$1`, m8.ID)
	s.Require().NoError(err)
	c8 := s.claimOrFail(ws) // evicts one fill (the drive's own eviction)
	s.Require().Equal(m8.ID, c8.TaskID)
	_, err = s.svc.MoveStage(ctx, s.agent(c8.Assignee, c8.ClaimToken), m8.ID, "", board.StagePendingInput, "", "")
	s.Require().NoError(err)
	s.stampSeat(s.seedTask(e, "fill-again", nil, false), board.StageInProgress, 1)
	s.Require().Equal(3, s.fleetSeats(ws))
	_, err = s.svc.MoveStage(ctx, s.agent(c8.Assignee, c8.ClaimToken), m8.ID, "", board.StageInProgress, "", "")
	s.Require().NoError(err, "the retraction is admitted (owner and project have room) and evicts inline")
	s.False(s.rawTask(m8.ID).PendingInput)
	s.Equal(3, s.fleetSeats(ws), "M8 never overshoots the fleet")

	// Human task_start at a full fleet refuses (intended: a human can
	// choose what to stop).
	named := s.seedTask(e, "human-named", nil, false)
	_, err = s.svc.TaskStart(ctx, s.owner(), named.ID, "", "")
	s.Require().Error(err)
	s.Equal(board.GuardProjectState, guardCode(err))

	// M7: a coupling resume at a full fleet overshoots; the next sweep
	// pass evicts exactly the surplus.
	m7 := s.seedTask(e, "m7", nil, false)
	sess := s.stampSeat(m7, board.StageInProgress, 0)
	s.stageCouplingPark(m7.ID)
	s.Require().Equal(3, s.fleetSeats(ws))
	evBefore := s.allQuotaEvictions()
	s.pending.set(sess, false)
	s.sweep()
	s.False(s.rawTask(m7.ID).PendingInput, "M7 takes the seat anyway")
	s.sweep()
	s.Equal(3, s.fleetSeats(ws), "rcQuotaEvictions removed the surplus")
	s.Equal(evBefore+1, s.allQuotaEvictions(), "exactly one surplus eviction")
}

// The legacy policy stays decision-equivalent: under legacy every mint
// still writes its class bookkeeping (inert), and the controller's paths
// are never entered.
func (s *BoardSuite) TestAdmit0082_LegacyWritesClassBookkeepingOnly() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "legacy", nil, false)
	c := s.claimOrFail(ws)
	s.Equal(t.ID, c.TaskID)
	cls, queuedAt := s.admissionCols(t.ID)
	s.Require().NotNil(cls)
	s.Equal(board.ClaimAdmitted, *cls)
	s.Nil(queuedAt)
	_ = testutil.ToFloat64
}

// M3's DENIED arm (review round 0): owner at cap, a manager resume of a
// parked claim under flat is the graceful degrade — the flag clears, the
// row lands backlog ready (attempts reset), nothing is minted and the
// owner's seats are unchanged. Red on main (the pending exit never
// consults the owner cap).
func (s *BoardSuite) TestAdmit0082_M3DeniedAtOwnerCapParksReady() {
	s.flat0082(2, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 8)
	e := s.seedEpic(p, board.EpicActive)
	s.wideQuantum(e)
	parked := s.seedTask(e, "parked", nil, false)
	c := s.claimOrFail(ws)
	s.Require().Equal(parked.ID, c.TaskID)
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET pending_input=true, pending_origin='manager', wait_on='user', attempts=2 WHERE id=$1`, parked.ID)
	s.Require().NoError(err)
	s.stampSeat(s.seedTask(e, "held-1", nil, false), board.StageInProgress, 20)
	s.stampSeat(s.seedTask(e, "held-2", nil, false), board.StageInProgress, 10)
	s.Require().Equal(2, s.ownerSeats())
	spawnsBefore := s.spawner.count()

	_, err = s.svc.MoveStage(ctx, s.owner(), parked.ID, "", board.StageInProgress, "", "")
	s.Require().NoError(err, "the human exit always lands — the degrade is the backlog branch")
	r := s.rawTask(parked.ID)
	s.Equal(board.StageBacklog, r.Stage, "denied at the owner cap: the row parks ready")
	s.False(r.PendingInput, "the flag clears")
	s.Nil(r.ClaimToken, "no mint")
	s.Equal(0, r.Attempts, "the human re-queue resets attempts")
	s.Equal(2, s.ownerSeats(), "the owner's seats are unchanged")
	s.Equal(spawnsBefore, s.spawner.count(), "no worker spawned")
}

func projectSlotsRow(h *board.Health, projectID string) *board.HealthProjectSlots {
	for i := range h.ProjectSlots {
		if h.ProjectSlots[i].ProjectID == projectID {
			return &h.ProjectSlots[i]
		}
	}
	return nil
}

// The flat health shape (review round 2): under flat the slot gate reads
// admitted_in_use ≤ worker_slots, with M7's overshoot reported beside it
// as continuation_in_use. A fail verdict at a full project re-queues the
// story to backlog (#2730: no mint, no exemption) and the gate stays
// healthy; a
// coupling resume above the dial is reported, not flagged; a second
// gated claim written past the gate fires the typed violation carrying
// admitted_in_use; under legacy the class fields are omitted. Red under
// legacy (the fields are never reported there).
func (s *BoardSuite) TestAdmit0082_FlatSlotGateHealth() {
	s.flat0082(64, 25)
	ctx := context.Background()
	ws := s.seedWorkspace()

	// (a) A fail verdict at a full project re-queues to backlog.
	pb := s.seedProject(ws, 1)
	eb := s.seedEpic(pb, board.EpicActive)
	s.wideQuantum(eb)
	x := s.seedTask(eb, "bounced", nil, false)
	s.seedTask(eb, "fills-the-slot", nil, false)
	cx := s.claimOrFail(ws)
	s.Require().Equal(x.ID, cx.TaskID)
	_, err := s.svc.MoveStage(ctx, s.agent(cx.Assignee, cx.ClaimToken), x.ID, "", board.StageInReview, "", "")
	s.Require().NoError(err)
	s.claimOrFail(ws) // the second story takes the project's one slot
	_, v, err := s.svc.RecordVerdict(ctx, s.owner(), x.ID, "", board.VerdictInput{
		Verdict: board.VerdictFail, Reviewer: "rev-0082",
		Findings: []board.VerdictFinding{{Severity: board.SeverityBlocker, Pointer: "criterion 0"}},
	}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied, "the fail verdict applies at a full project")
	s.Require().Equal(board.StageBacklog, s.rawTask(x.ID).Stage, "the fail verdict re-queues to backlog (#2730)")

	// (b) A coupling resume above the dial (M7).
	pc := s.seedProject(ws, 1)
	ec := s.seedEpic(pc, board.EpicActive)
	s.wideQuantum(ec)
	a := s.seedTask(ec, "coupling-parked", nil, false)
	s.seedTask(ec, "takes-the-freed-seat", nil, false)
	_, err = s.svc.TaskStart(ctx, s.owner(), a.ID, "", "")
	s.Require().NoError(err)
	ar := s.rawTask(a.ID)
	s.Require().NotNil(ar.Assignee)
	s.stageCouplingPark(a.ID)
	n, err := s.svc.DriveProject(ctx, pc.ID)
	s.Require().NoError(err)
	s.Require().Equal(1, n, "the freed seat is re-admitted")
	s.pending.set(*ar.Assignee, false)
	s.sweep()
	s.Require().False(s.rawTask(a.ID).PendingInput, "the coupling resume landed")

	h, err := s.svc.BoardHealth(ctx, testUser)
	s.Require().NoError(err)
	s.True(h.SlotGate.OK, "a re-queued fail verdict and an M7 overshoot are not violations under flat: %+v", h.SlotGate.Violations)
	rb := projectSlotsRow(h, pb.ID)
	s.Require().NotNil(rb)
	s.Equal(1, rb.InUse, "the re-queue minted nothing")
	s.Equal(1, rb.AdmittedInUse)
	s.Equal(0, rb.ContinuationInUse)
	rc := projectSlotsRow(h, pc.ID)
	s.Require().NotNil(rc)
	s.Equal(2, rc.InUse)
	s.Equal(1, rc.AdmittedInUse)
	s.Equal(1, rc.ContinuationInUse, "M7's overshoot is reported beside the gate")

	// (c) A second gated claim written past the gate fires the violation.
	pv := s.seedProject(ws, 1)
	ev := s.seedEpic(pv, board.EpicActive)
	s.stampSeat(s.seedTask(ev, "over-1", nil, false), board.StageInProgress, 2)
	s.stampSeat(s.seedTask(ev, "over-2", nil, false), board.StageInProgress, 1)
	h, err = s.svc.BoardHealth(ctx, testUser)
	s.Require().NoError(err)
	s.False(h.SlotGate.OK)
	s.Require().Len(h.SlotGate.Violations, 1)
	s.Equal(pv.ID, h.SlotGate.Violations[0].ProjectID)
	s.Equal(2, h.SlotGate.Violations[0].AdmittedInUse)

	// Under legacy the class fields are omitted.
	s.setPolicy(board.AdmissionPolicyLegacy)
	h, err = s.svc.BoardHealth(ctx, testUser)
	s.Require().NoError(err)
	s.Zero(projectSlotsRow(h, pc.ID).AdmittedInUse)
	s.Zero(projectSlotsRow(h, pc.ID).ContinuationInUse)
}
