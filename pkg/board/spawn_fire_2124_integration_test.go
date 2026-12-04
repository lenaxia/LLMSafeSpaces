// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// #2124 — the dead-claim grace loop family, pinned born-red:
//
//   - SPAWN-DEATH FAILED-FIRE RECORD: a spawn that dies before the
//     worker's first turn leaves a 'spawn_failed' board event — the
//     spawner's own error (the immediate leg) and the sweep's
//     no-first-turn detection (the reconciler leg, within one sweep
//     of the death passing the grace bound). Today both are a warn
//     log and a sitting claim: no event, no trail, no surface.
//   - BOUNDED DEAD-CLAIM GRACE: a provably-dead claimant (no session
//     record) past expiry+grace is deposable WITHOUT force even while
//     the lease reads unexpired (the nudge wake-loop's re-extension).
//     The bound anchors at the claim mint (stage_entered_at +
//     LeaseDuration + DeadClaimGrace) so the re-extension cannot move
//     it. Within the bound, on consult error, or with the seam inert,
//     the refusal stands (today's semantics).
//   - LOUD ESCALATION: an escalated row (stage='failed',
//     pending_origin='escalated') appears per-row in board_health's
//     Waiting section — today only the PendingInputByOrigin count
//     carries it, and a row sat escalated-and-unfed 9 days.

// fakeDeath scripts the AssigneeDeathSource seam (the provably-dead
// consult): per-session gone flags, an optional consult error (the
// unknown posture), and an ask log (pins assert the consult actually
// ran). The zero scripting is record-present (alive) — the safe
// default; a pin that expects death states it explicitly.
type fakeDeath struct {
	mu    sync.Mutex
	gone  map[string]bool
	err   error
	asked []string
}

func (f *fakeDeath) SessionRecordGone(_ context.Context, sessionID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, sessionID)
	if f.err != nil {
		return false, f.err
	}
	return f.gone[sessionID], nil
}

func (f *fakeDeath) setGone(sessionID string, gone bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone == nil {
		f.gone = map[string]bool{}
	}
	f.gone[sessionID] = gone
}

func (f *fakeDeath) failWith(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeDeath) askedFor(sessionID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.asked {
		if s == sessionID {
			n++
		}
	}
	return n
}

// new2124Service builds the #2124 service: spawner (assignee stamping
// at claim), messenger (directive capture), liveness (observation
// scripting), death (the provably-dead consult), turn evidence (the
// zero-turn arm). nil args stay unwired (the inert contract).
func (s *BoardSuite) new2124Service(msg *fakeMessenger, lives board.AssigneeLivenessSource, death board.AssigneeDeathSource, turns board.TurnEvidenceSource) *board.Service {
	opts := []board.Option{
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithWorkerMessenger(msg.Deliver),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
	}
	if lives != nil {
		opts = append(opts, board.WithLivenessSource(lives))
	}
	if death != nil {
		opts = append(opts, board.WithDeathSource(death))
	}
	if turns != nil {
		opts = append(opts, board.WithTurnEvidenceSource(turns))
	}
	return board.NewService(s.pool, s.cfg, opts...)
}

// spawnFailedEvents reads the minted spawn_failed events for one task
// (id + payload), in creation order.
func (s *BoardSuite) spawnFailedEvents(taskID string) []struct {
	ID      string
	Payload map[string]any
} {
	rows, err := s.pool.Query(context.Background(),
		`SELECT id, payload FROM board_events WHERE action='spawn_failed' AND item_id=$1 ORDER BY created_at`, taskID)
	s.Require().NoError(err)
	defer rows.Close()
	var out []struct {
		ID      string
		Payload map[string]any
	}
	for rows.Next() {
		var id string
		var raw []byte
		s.Require().NoError(rows.Scan(&id, &raw))
		var p map[string]any
		s.Require().NoError(json.Unmarshal(raw, &p))
		out = append(out, struct {
			ID      string
			Payload map[string]any
		}{ID: id, Payload: p})
	}
	s.Require().NoError(rows.Err())
	return out
}

// KILL-PIN 2124-a (the immediate leg): the spawner returning an error
// (the 429-at-boot class — pod activation or charter dispatch dying)
// mints the failed-fire event IN the claim's own aftermath, with the
// claim still sitting (lease-lapse heals, the row is not failed) —
// today the death is a warn log and nothing else.
func (s *BoardSuite) TestSpawnFire_SpawnerErrorMintsFailedFireEvent() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "spawn-dies", nil, false)

	msg := &fakeMessenger{}
	s.svc = s.new2124Service(msg, nil, nil, nil)
	s.spawner.failWith(errors.New(`APIError 429: "No deployments available for selected model"`))
	defer s.spawner.failWith(nil)

	c, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	require.Equal(s.T(), t.ID, c.TaskID)
	require.False(s.T(), c.Escalated, "the grant stands — a spawn failure never revokes the claim")

	evts := s.spawnFailedEvents(t.ID)
	require.Len(s.T(), evts, 1, "the failed spawn left exactly one failed-fire event")
	evt := evts[0]
	require.Equal(s.T(), "engine:spawn_failed:"+t.ID+":"+c.ClaimToken, evt.ID,
		"deterministic id keyed on the claim episode (idempotent under replay)")
	require.EqualValues(s.T(), 1, evt.Payload["attempts"])
	require.EqualValues(s.T(), t.ID, evt.Payload["task_id"])
	require.EqualValues(s.T(), "spawn_error", evt.Payload["reason"])
	require.NotEmpty(s.T(), evt.Payload["detail"], "the provider error rides the payload (the 429 evidence)")

	// The claim sits in_progress with its token: the event is the
	// RECORD, never a state change (the ladder still owns convergence).
	row := s.rawTask(t.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage)
	require.NotNil(s.T(), row.ClaimToken)
	require.Nil(s.T(), row.Assignee, "no session was minted — nothing to stamp")
	require.Equal(s.T(), 0, s.aborter.count(), "no abort fires on a spawn error")
}

// KILL-PIN 2124-b (the sweep leg, record gone): a claimed row whose
// assignee's session record is provably gone (the #2124 evidence —
// session_metadata/session_read answer not-found) mints the
// failed-fire event within ONE sweep, past the grace bound, exactly
// once per claim episode (deterministic id — the nudge wake-loop's
// re-extension cannot double-mint it).
func (s *BoardSuite) TestSpawnFire_SweepMintsFailedFireWhenSessionRecordGone() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "record-gone", nil, false)

	msg := &fakeMessenger{}
	lives := &fakeLiveness{}
	death := &fakeDeath{}
	turns := turnsEvidence{turns: 0}
	s.svc = s.new2124Service(msg, lives, death, turns)
	c := s.claimOrFail(ws)
	require.Equal(s.T(), t.ID, c.TaskID)
	assignee := *s.rawTask(t.ID).Assignee

	// The session dies: its record is gone; the row ages past the
	// grace bound (the claim mint rewound past expiry+grace). The
	// lease is deliberately STILL armed (the wake-loop shape).
	death.setGone(assignee, true)
	_, execErr := s.pool.Exec(ctx,
		`UPDATE tasks SET stage_entered_at = now() - interval '1 hour' WHERE id=$1`, t.ID)
	s.Require().NoError(execErr)
	_, execErr = s.pool.Exec(ctx,
		`UPDATE tasks SET lease_expires_at = now() + interval '10 minutes' WHERE id=$1`, t.ID)
	s.Require().NoError(execErr)

	recon := board.NewReconciler(s.pool, s.cfg,
		board.WithDeathSource(death),
		board.WithTurnEvidenceSource(turns),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
	res, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.FailedSpawns,
		"the sweep reports the failed fire it MINTED (episodes, not scan passes)")

	evts := s.spawnFailedEvents(t.ID)
	require.Len(s.T(), evts, 1, "one failed-fire event within one sweep of the death")
	require.Equal(s.T(), "reconciler:spawn_failed:"+t.ID+":"+c.ClaimToken, evts[0].ID,
		"deterministic id keyed on the claim episode")
	require.EqualValues(s.T(), "session_record_gone", evts[0].Payload["reason"],
		"the record-gone evidence class names itself")
	require.EqualValues(s.T(), assignee, evts[0].Payload["assignee"])
	require.GreaterOrEqual(s.T(), death.askedFor(assignee), 1, "the scan consulted the death seam")

	// Re-sweep (the row sits, the wake-loop re-extends): still exactly
	// one event for the episode — the id is deterministic — and the
	// count surfaces stay FLAT (review r1: a stuck grace-loop claimant
	// must not re-inflate the provider-eating-boots scrape every sweep).
	counterBefore := testutil.ToFloat64(board.SpawnFiresFailedCounter())
	_, execErr = s.pool.Exec(ctx,
		`UPDATE tasks SET lease_expires_at = now() + interval '10 minutes' WHERE id=$1`, t.ID)
	s.Require().NoError(execErr)
	res2, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Len(s.T(), s.spawnFailedEvents(t.ID), 1, "the deterministic id mints once per claim episode")
	require.Equal(s.T(), 0, res2.FailedSpawns,
		"the deduped replay reports nothing minted — FailedSpawns counts episodes")
	require.Equal(s.T(), counterBefore, testutil.ToFloat64(board.SpawnFiresFailedCounter()),
		"the re-sweep leaves the failed-fire counter flat (per-episode, not per-scan)")
}

// KILL-PIN 2124-c (the sweep leg, never-turned): the session record is
// still present but the assignee produced ZERO turns past the grace
// bound (the boot-death class — the charter never landed or the first
// turn never started): the failed-fire event carries the
// zero-turn-evidence reason. A session WITH turn evidence past the
// same bound mints nothing (a quiet worker is not a dead spawn).
func (s *BoardSuite) TestSpawnFire_SweepZeroTurnEvidenceArms() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "never-turned", nil, false)
	t2 := s.seedTask(e, "quiet-but-turned", nil, false)

	death := &fakeDeath{} // record present for both
	s.svc = s.new2124Service(&fakeMessenger{}, nil, death, turnsEvidence{turns: 0})
	c := s.claimOrFail(ws)
	require.Equal(s.T(), t.ID, c.TaskID)
	s.clearTaskBackoff(t.ID)
	c2 := s.claimOrFail(ws)
	require.Equal(s.T(), t2.ID, c2.TaskID)

	for _, id := range []string{t.ID, t2.ID} {
		_, execErr := s.pool.Exec(ctx,
			`UPDATE tasks SET stage_entered_at = now() - interval '1 hour' WHERE id=$1`, id)
		s.Require().NoError(execErr)
	}

	// t's assignee never turned; t2's assignee produced turns — the
	// scan answers per session, so the zero-turn arm can distinguish.
	scripted := &scriptedTurns{counts: map[string]int{}}
	scripted.counts[*s.rawTask(t.ID).Assignee] = 0
	scripted.counts[*s.rawTask(t2.ID).Assignee] = 3

	recon := board.NewReconciler(s.pool, s.cfg,
		board.WithDeathSource(death),
		board.WithTurnEvidenceSource(scripted),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
	_, err := recon.Sweep(ctx)
	s.Require().NoError(err)

	require.Len(s.T(), s.spawnFailedEvents(t.ID), 1,
		"the never-turned assignee past grace is a failed fire")
	require.EqualValues(s.T(), "zero_turn_evidence", s.spawnFailedEvents(t.ID)[0].Payload["reason"])
	require.Empty(s.T(), s.spawnFailedEvents(t2.ID),
		"a turned assignee is not a dead spawn — no event however quiet")
}

// KILL-PIN 2124-d (the scan's inert + bound discipline): without the
// seams installed the scan mints nothing (the inert contract — the
// existing suite's posture unchanged), and a row WITHIN the grace
// bound mints nothing even when the session record is already gone
// (index lag and fresh spawns must not mint phantom fires).
func (s *BoardSuite) TestSpawnFire_ScanInertAndGraceBounded() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "grace-window", nil, false)

	death := &fakeDeath{}
	s.svc = s.new2124Service(&fakeMessenger{}, nil, death, turnsEvidence{turns: 0})
	c := s.claimOrFail(ws)
	require.Equal(s.T(), t.ID, c.TaskID)
	assignee := *s.rawTask(t.ID).Assignee

	// The record is gone but the claim is FRESH (inside the grace
	// bound — the mint is now): no event.
	death.setGone(assignee, true)
	recon := board.NewReconciler(s.pool, s.cfg,
		board.WithDeathSource(death),
		board.WithTurnEvidenceSource(turnsEvidence{turns: 0}),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
	_, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Empty(s.T(), s.spawnFailedEvents(t.ID),
		"a claim inside the grace bound mints nothing — the bound covers index lag and spawn latency")

	// Inert: no seams on the reconciler → nothing mints, whatever the
	// row's age.
	_, execErr := s.pool.Exec(ctx,
		`UPDATE tasks SET stage_entered_at = now() - interval '1 hour' WHERE id=$1`, t.ID)
	s.Require().NoError(execErr)
	inert := board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	)
	_, err = inert.Sweep(ctx)
	s.Require().NoError(err)
	require.Empty(s.T(), s.spawnFailedEvents(t.ID),
		"the nil-seam reconciler mints nothing (the inert contract)")
}

// scriptedTurns is a per-session TurnEvidenceSource (the scan's
// zero-turn arm must distinguish sessions, not answer globally).
type scriptedTurns struct {
	mu     sync.Mutex
	counts map[string]int
}

func (st *scriptedTurns) SessionTurnEvidence(_ context.Context, sessionID string) (int, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	n, ok := st.counts[sessionID]
	if !ok {
		return 0, nil
	}
	return n, nil
}

// KILL-PIN 2124-e (the dead-claim escape): a provably-dead claimant
// past expiry+grace is deposable WITHOUT force while the lease reads
// unexpired — the #2124 grace loop's exact shape (the nudge arm
// re-extended the lease; the observation seam still reports stale
// movement). The escape anchors at the claim MINT, which the
// re-extension cannot move. The requeue, pointer, directive, and
// audit parity with the ordinary lapsed depose all hold, and the
// depose event records the escape.
func (s *BoardSuite) TestDepose_DeadClaimEscapeDeposesPastExpiryAndGrace() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "grace-loop", nil, false)

	msg := &fakeMessenger{}
	lives := &fakeLiveness{}
	death := &fakeDeath{}
	s.svc = s.new2124Service(msg, lives, death, nil)
	c := s.claimOrFail(ws)
	require.Equal(s.T(), t.ID, c.TaskID)
	assignee := *s.rawTask(t.ID).Assignee

	// The grace loop's shape: the lease was re-extended into the future
	// (the nudge arm's re-arm), the claim is long past its
	// mint-anchored expiry+grace, the session record is GONE, and the
	// observation seam still answers the stale-movement loop.
	_, execErr := s.pool.Exec(ctx, `
		UPDATE tasks SET lease_expires_at = now() + interval '10 minutes',
			stage_entered_at = now() - interval '1 hour',
			last_progress_at = now() - interval '1 hour'
		WHERE id=$1`, t.ID)
	s.Require().NoError(execErr)
	death.setGone(assignee, true)
	lives.set(assignee, board.AssigneeObservation{Observed: true, Exists: true, MovedSinceLastSweep: true})

	out, err := s.svc.DeposeTask(ctx, s.agentManager(ws, "orchestrator-depose"), "", t.ShortID, deposePtr(), "req-2124-escape")
	s.Require().NoError(err, "past expiry+grace with a provably-dead claimant, the re-extended lease no longer refuses")
	require.Equal(s.T(), board.StageBacklog, out.Stage, "the dead claim was deposed and requeued")

	// Reclaim parity: the ordinary lapsed-depose overlay, verbatim.
	row := s.rawTask(t.ID)
	require.Nil(s.T(), row.ClaimToken)
	require.Nil(s.T(), row.Assignee)
	var failures int
	s.Require().NoError(s.pool.QueryRow(ctx, `SELECT failure_count FROM tasks WHERE id=$1`, t.ID).Scan(&failures))
	require.Equal(s.T(), 1, failures)
	require.Equal(s.T(), 1, row.Attempts, "attempts untouched")
	require.NotNil(s.T(), s.salvageOnRow(t.ID), "the pointer landed")

	// The DEPOSED directive still rides the captured identity.
	require.Len(s.T(), msg.calls, 1)
	require.Contains(s.T(), msg.calls[0], board.DirectiveDeposed)

	// The audit event records the escape (the reviewer's ask: the
	// refusal's cause class is attributable).
	var payload []byte
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT payload FROM board_events WHERE action='depose' AND item_id=$1`, t.ID).Scan(&payload))
	var ev struct {
		DeadClaimEscape bool `json:"dead_claim_escape"`
	}
	s.Require().NoError(json.Unmarshal(payload, &ev))
	require.True(s.T(), ev.DeadClaimEscape, "the depose audit event names the dead-claim escape")
	require.GreaterOrEqual(s.T(), death.askedFor(assignee), 1, "the escape consulted the death seam")
}

// KILL-PIN 2124-f (the escape's bound is real): the escape refuses
// when the bound has NOT been reached (a fresh claim whose mint is
// recent), when the death consult ERRORS (unknown is never death),
// when the record is PRESENT (a live session is never escape-deposed
// on its unexpired lease), and when the seam is INERT (nil — today's
// semantics hold). Every arm refuses GuardClaimLive with nothing
// written. (Sequential arms in the method body — the house
// TestDepose_LiveClaimRefuses shape: helper calls from nested
// closures trip contextcheck, and the baseline will not adopt new
// findings.)
func (s *BoardSuite) TestDepose_DeadClaimEscapeBoundIsReal() {
	// refuseArm runs one arm's refusal end to end: fresh-or-aged mint,
	// scripted death consult, and the GuardClaimLive expectation.
	refuseArm := func(ws string, taskID string, ageMint bool, death *fakeDeath, gone bool, consultErr error) {
		msg := &fakeMessenger{}
		var lives board.AssigneeLivenessSource = &fakeLiveness{}
		var deathSrc board.AssigneeDeathSource
		if death != nil {
			deathSrc = death
		}
		s.svc = s.new2124Service(msg, lives, deathSrc, nil)
		assignee := *s.rawTask(taskID).Assignee

		// The lease is re-extended into the future in EVERY arm (the
		// escape's whole subject); only the mint age differs.
		_, execErr := s.pool.Exec(context.Background(), `
			UPDATE tasks SET lease_expires_at = now() + interval '10 minutes' WHERE id=$1`, taskID)
		s.Require().NoError(execErr)
		if ageMint {
			_, execErr = s.pool.Exec(context.Background(),
				`UPDATE tasks SET stage_entered_at = now() - interval '1 hour' WHERE id=$1`, taskID)
			s.Require().NoError(execErr)
		}
		if death != nil {
			death.setGone(assignee, gone)
			if consultErr != nil {
				death.failWith(consultErr)
			}
		}

		t, err := s.svc.DeposeTask(context.Background(), s.agentManager(ws, "orchestrator-depose"), "", s.reloadTask(taskID).ShortID, deposePtr(), "")
		var guard *board.GuardError
		require.ErrorAs(s.T(), err, &guard)
		require.Equal(s.T(), board.GuardClaimLive, guard.Code)
		require.Equal(s.T(), board.StageInProgress, s.rawTask(taskID).Stage, "nothing was written")
		require.Nil(s.T(), s.salvageOnRow(taskID))
		require.Empty(s.T(), msg.calls)
		require.Nil(s.T(), t)
	}

	// Fresh claim (mint now), record gone: the bound has not elapsed —
	// the mint's own lease window must run first. (No ctx is threaded
	// through the sub-closures — the 2043-B house shape: a captured ctx
	// would make the Background-using seed helpers a contextcheck
	// finding.)
	s.Run("fresh-claim-refuses", func() {
		ws := s.seedWorkspace()
		p := s.seedProject(ws, 2)
		e := s.seedEpic(p, board.EpicActive)
		t := s.seedTask(e, "bound-fresh", nil, false)
		death := &fakeDeath{}
		s.svc = s.new2124Service(&fakeMessenger{}, nil, death, nil)
		c := s.claimOrFail(ws)
		require.Equal(s.T(), t.ID, c.TaskID)
		refuseArm(ws, t.ID, false, death, true, nil)
	})

	// Past the bound, record gone, but the consult ERRORS: unknown is
	// never death — no escape on an unanswerable question.
	s.Run("consult-error-refuses", func() {
		ws := s.seedWorkspace()
		p := s.seedProject(ws, 2)
		e := s.seedEpic(p, board.EpicActive)
		t := s.seedTask(e, "bound-consult-err", nil, false)
		death := &fakeDeath{}
		s.svc = s.new2124Service(&fakeMessenger{}, nil, death, nil)
		c := s.claimOrFail(ws)
		require.Equal(s.T(), t.ID, c.TaskID)
		refuseArm(ws, t.ID, true, death, false, errors.New("index unreadable"))
	})

	// Past the bound, consult clean, record PRESENT: a live session's
	// unexpired lease refuses as ever.
	s.Run("record-present-refuses", func() {
		ws := s.seedWorkspace()
		p := s.seedProject(ws, 2)
		e := s.seedEpic(p, board.EpicActive)
		t := s.seedTask(e, "bound-record-present", nil, false)
		death := &fakeDeath{}
		s.svc = s.new2124Service(&fakeMessenger{}, nil, death, nil)
		c := s.claimOrFail(ws)
		require.Equal(s.T(), t.ID, c.TaskID)
		refuseArm(ws, t.ID, true, death, false, nil)
	})

	// Past the bound, record gone, but NO seam installed: inert —
	// today's semantics (the unexpired lease refuses).
	s.Run("inert-seam-refuses", func() {
		ws := s.seedWorkspace()
		p := s.seedProject(ws, 2)
		e := s.seedEpic(p, board.EpicActive)
		t := s.seedTask(e, "bound-inert", nil, false)
		s.svc = s.new2124Service(&fakeMessenger{}, nil, nil, nil)
		c := s.claimOrFail(ws)
		require.Equal(s.T(), t.ID, c.TaskID)
		refuseArm(ws, t.ID, true, nil, false, nil)
	})
}

// KILL-PIN 2124-g (loud escalation): an escalated row appears per-row
// in board_health's Waiting section on BOTH surfaces (the owner
// perimeter and the workspace-scoped agent surface) with wait_on
// 'escalated', a reason naming the re-arm exit, and since = the
// escalate event's timestamp. The PendingInputByOrigin count keeps
// carrying it too. A user-wait row still renders (no regression), and
// a plain claimed row renders in neither waiting surface.
func (s *BoardSuite) TestHealthLoudEscalation_EscalatedRowInWaitingSurfaces() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	escalated := s.seedTask(e, "escalated-and-unfed", nil, false)
	claimed := s.seedTask(e, "claimed-quiet", nil, false)
	userWait := s.seedTask(e, "waits-on-human", nil, false)

	// One claimed row (not waiting), one user-wait row, and one row
	// driven to the escalation terminus through the real path
	// (attempts at cap → claim → escalate; FIFO serves the escalated
	// row FIRST, so the escalation precedes the grant).
	s.svc = s.new2124Service(&fakeMessenger{}, nil, nil, nil)
	_, execErr := s.pool.Exec(ctx,
		`UPDATE tasks SET attempts=$2 WHERE id=$1`, escalated.ID, s.cfg.AttemptsCap)
	s.Require().NoError(execErr)
	esc, err := s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	s.Require().NoError(err)
	require.True(s.T(), esc.Escalated, "the at-cap claim escalates (the real path)")
	require.Equal(s.T(), escalated.ID, esc.TaskID)
	c := s.claimOrFail(ws)
	require.Equal(s.T(), claimed.ID, c.TaskID)
	_, execErr = s.pool.Exec(ctx, `
		UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user', wait_reason='needs a decision' WHERE id=$1`, userWait.ID)
	s.Require().NoError(execErr)

	// Owner surface.
	h, err := s.svc.BoardHealth(ctx, testUser)
	s.Require().NoError(err)

	var foundEsc, foundUser, foundClaimed bool
	var sinceEsc time.Time
	for _, w := range h.Waiting {
		switch w.TaskID {
		case escalated.ID:
			foundEsc = true
			require.Equal(s.T(), "escalated", w.WaitOn)
			require.NotEmpty(s.T(), w.WaitReason, "the entry names the exit (rearm)")
			require.Contains(s.T(), w.WaitReason, "rearm")
			sinceEsc = w.Since
		case userWait.ID:
			foundUser = true
			require.Equal(s.T(), "user", w.WaitOn)
		case claimed.ID:
			foundClaimed = true
		}
	}
	require.True(s.T(), foundEsc, "the escalated row is IN the waiting list (the 9-day silence pin)")
	require.True(s.T(), foundUser, "the user-wait row still renders")
	require.False(s.T(), foundClaimed, "a plain claimed row is not waiting")
	require.False(s.T(), sinceEsc.IsZero(), "since carries the escalate event's timestamp")
	require.Greater(s.T(), time.Since(sinceEsc), -time.Minute, "since is a real timestamp")
	require.EqualValues(s.T(), 1, h.PendingInputByOrigin["escalated"],
		"the count surface keeps carrying the escalation")

	// Agent (workspace-scoped) surface parity.
	hw, err := s.svc.BoardHealthInWorkspace(ctx, ws)
	s.Require().NoError(err)
	foundEsc = false
	for _, w := range hw.Waiting {
		if w.TaskID == escalated.ID {
			foundEsc = true
			require.Equal(s.T(), "escalated", w.WaitOn)
		}
	}
	require.True(s.T(), foundEsc, "the workspace-scoped health surface carries the escalated row too")
}
