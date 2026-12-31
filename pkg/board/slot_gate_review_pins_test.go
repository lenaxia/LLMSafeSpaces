// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// slot_gate_review_pins_test.go — the 2026-12-14 live-validation
// findings' second pin file (tsk-fragrant-textile-loses, findings 3–5;
// findings 1–2 pin in slot_gate_live_pins_test.go):
//
//   (3) REVIEW-LANE LEASE HOLD — a bounce re-claim minted for a PROVABLY
//       dead implementer is a workerless claim nobody can serve: its
//       lease lapses through the full ladder (nudge → sentinel → wedge)
//       and the row wedge-terminalizes on a timer — the exact
//       production shape (a merged, reviewer-APPROVED story failed
//       purely on lease bookkeeping at 10:56:10Z, then auto-re-queued).
//       The bounce now consults the platform's death evidence and falls
//       back to the fresh-implementer spawn (a born-alive worker serves
//       the re-claim). The wedge itself never touches in_review rows
//       (its victims scan keys stage='in_progress' — pinned in the
//       ladder_v3 suite); a story that reached in_review with its
//       deliverable merged has no path to a timer terminal.
//
//   (4) TERMINAL SETTLEMENT RACE — a fresh slot mint landed 2m36s AFTER
//       the row settled done (session spawned, verified, closed with
//       zero writes — benign but wasteful). A done/failed row never
//       mints a worker, however fresh the queue entry: every claim-mint
//       write carries its legal source-stage predicate (slots.go's
//       terminal-mint ruling); the drive-level contract is pinned here.
//
//   (5) CLAIM-LEDGER INTEGRITY — a working verify-and-close session
//       held its charter token while the row's LIVE claim token read a
//       different mint whose owning session did not resolve in the
//       session index: the fully-verified worker could not write its
//       own in_review handoff (409 claim_token), stalling a merged-PR
//       close for a lease lifetime. A claim whose owning session does
//       not resolve is a PHANTOM — the reconciler's phantom-reap arm
//       reaps it (depose-or-lapse; phantom_reap.go) rather than letting
//       it block the real worker.
//
// Every pin here fails against the pre-fix tree (born-red), like the
// sibling pin files.

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// registerSession seeds a LIVE session_index row (the registry verdict:
// the owner resolves).
func (s *BoardSuite) registerSession(ws, sessionID string) {
	_, err := s.pool.Exec(context.Background(),
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count, created_at, updated_at)
		 VALUES ($1, $2, $2, 0, now(), now())
		 ON CONFLICT (workspace_id, session_id) DO UPDATE SET deleted_at = NULL, updated_at = now()`,
		ws, sessionID)
	s.Require().NoError(err)
}

// deathMarkSession seeds a DURABLE death mark (#1882: the platform's
// own delete evidence — the registry knows the session is gone).
func (s *BoardSuite) deathMarkSession(ws, sessionID string) {
	s.registerSession(ws, sessionID)
	_, err := s.pool.Exec(context.Background(),
		`UPDATE session_index SET deleted_at = now() WHERE workspace_id=$1 AND session_id=$2`, ws, sessionID)
	s.Require().NoError(err)
}

// ageMintAndRefreshLease puts a claim in the phantom scan's window: the
// mint is an hour old (past any grace), the lease deliberately LIVE
// (the blockage shape — the phantom is invisible to every lapse-keyed
// arm precisely because its lease has not lapsed yet).
// ageMintAndRefreshLease ages the row's MINT past the test grace — BOTH
// mint clocks (stage_entered_at AND last_progress_at, the claim-mint
// clock the phantom reap's grace proxy rides) — and refreshes the lease
// so the row stays the phantom arm's jurisdiction.
func (s *BoardSuite) ageMintAndRefreshLease(taskID string) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage_entered_at = now() - interval '1 hour',
			last_progress_at = now() - interval '1 hour',
			lease_expires_at = now() + interval '10 minutes'
		WHERE id=$1`, taskID)
	s.Require().NoError(err)
}

// phantomRecon builds a reconciler whose phantom grace is test-scale
// (the suite's config otherwise; the production default is 5m).
func (s *BoardSuite) phantomRecon(spawner *claimCapture) *board.Reconciler {
	cfg := s.cfg
	cfg.PhantomReapGrace = 500 * time.Millisecond
	opts := []board.Option{
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
	}
	if spawner != nil {
		opts = append(opts, board.WithWorkerSpawner(spawner.Spawn))
	}
	return board.NewReconciler(s.pool, cfg, opts...)
}

// TestSlotGate_PhantomClaimReapedAndRowReconverges — finding 5's mint
// shape: a LIVE claim (fresh lease, no sentinel — invisible to every
// lapse-keyed arm) whose owning session does not resolve in the session
// index. The reap clears the claim the sweep after the grace; the row
// converges through the ordinary machinery (RC1 reclaim → drive
// re-claim through the gate) — the real worker's blockage ends in
// sweeps, not lease lifetimes.
func (s *BoardSuite) TestSlotGate_PhantomClaimReapedAndRowReconverges() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "phantom-holder", nil, false)

	spawner := &claimCapture{}
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(spawner.Spawn))
	c := s.claimOrFail(ws)
	require.NotEmpty(s.T(), c.Assignee, "the grant is stamped")

	// The ghost: the supervisor re-adopted a session the registry never
	// knew (or death-marked) — the spawn-stamped identity does not
	// resolve. The registry has NO live row for it.
	s.ageMintAndRefreshLease(c.TaskID)

	recon := s.phantomRecon(spawner)
	res, err := recon.Sweep(ctx)
	s.Require().NoError(err)
	require.Equal(s.T(), 1, res.PhantomReaps, "the phantom claim was reaped")

	row := s.rawTask(c.TaskID)
	require.Nil(s.T(), row.ClaimToken, "the phantom claim cleared")
	require.Nil(s.T(), row.Assignee, "the ghost identity cleared (#1832 corpse-identity rule)")
	require.Nil(s.T(), row.LeaseExp, "the phantom lease cleared")
	var failures int32
	var cooled *time.Time
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT failure_count, cooldown_until FROM tasks WHERE id=$1`, c.TaskID).Scan(&failures, &cooled))
	require.EqualValues(s.T(), 1, failures, "the reap counts (#1813: a reap/re-mint loop hits the attempts cap)")
	require.NotNil(s.T(), cooled, "the reap parks behind the #1813 backoff")

	s.hasEventWith(c.TaskID, "reclaim", "phantom_owner_unresolved")

	// Convergence: the cooldown cleared, the next sweep reclaims the
	// tokenless row (RC1 requeues it), and the sweep after that re-claims
	// it THROUGH the gate — a fresh claim, a fresh worker, the blockage
	// over.
	row = s.rawTask(c.TaskID)
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	row = s.rawTask(c.TaskID)
	require.Equal(s.T(), board.StageBacklog, row.Stage, "RC1 reclaimed the tokenless row (the reap converged)")
	s.clearTaskBackoff(c.TaskID)
	_, err = recon.Sweep(ctx)
	s.Require().NoError(err)
	row = s.rawTask(c.TaskID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the row re-claimed through the gate")
	require.NotNil(s.T(), row.ClaimToken, "a fresh claim minted")
	require.NotEqual(s.T(), c.ClaimToken, *row.ClaimToken, "the fresh claim is a new token")
}

// TestSlotGate_PhantomReapControls — the reap's negative legs: a
// resolving owner, a fresh mint (the grace), a fresh presence row (the
// liveness vouch), a parked row (the park owns the episode), and an
// expired lease (RC1's jurisdiction, not the phantom arm's) are each
// never reaped.
func (s *BoardSuite) TestSlotGate_PhantomReapControls() {
	ctx := context.Background()

	mk := func(title string) (ws string, taskID string) {
		ws = s.seedWorkspace()
		p := s.seedProject(ws, 2)
		e := s.seedEpic(p, board.EpicActive)
		s.seedTask(e, title, nil, false)
		spawner := &claimCapture{}
		s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(spawner.Spawn))
		c := s.claimOrFail(ws)
		return ws, c.TaskID
	}
	phantomRecon := func(spawner *claimCapture) *board.Reconciler {
		cfg := s.cfg
		cfg.PhantomReapGrace = 500 * time.Millisecond
		opts := []board.Option{
			board.WithPRDriftSource(s.drift),
			board.WithPendingInputSource(s.pending),
			board.WithFailpoint(s.fps.fp),
		}
		if spawner != nil {
			opts = append(opts, board.WithWorkerSpawner(spawner.Spawn))
		}
		return board.NewReconciler(s.pool, cfg, opts...)
	}
	reaps := func() int {
		res, err := phantomRecon(nil).Sweep(ctx)
		s.Require().NoError(err)
		return res.PhantomReaps
	}

	// (a) A resolving owner is never a phantom.
	wsA, idA := mk("registered-owner")
	s.registerSession(wsA, *s.rawTask(idA).Assignee)
	s.ageMintAndRefreshLease(idA)
	require.Equal(s.T(), 0, reaps(), "the registry vouches the owner")
	require.NotNil(s.T(), s.rawTask(idA).ClaimToken, "the claim survived")

	// (b) A fresh mint is grace-protected (the stamp/register window).
	wsB, idB := mk("fresh-mint")
	s.refreshLease(idB)
	require.Equal(s.T(), 0, reaps(), "the mint is inside the grace")
	require.NotNil(s.T(), s.rawTask(idB).ClaimToken, "the claim survived")
	// The grace is 500ms in this pin's config and (e)'s sweep counts
	// the WHOLE sweep's reaps: an unregistered mint exits the grace
	// window while the later arms run (the CI-timing flake this pin
	// carried invisibly until the #2480 G4 gate made the slot-gate
	// family CI-executed — run 51654602745). Register the mint now
	// that (b)'s own assertions are done, so the later arms' global
	// count stays 0 deterministically.
	s.registerSession(wsB, *s.rawTask(idB).Assignee)

	// (c) A fresh presence row vouches the owner alive (the false-reap
	// guard: a registry lag must not reap a working session).
	wsC, idC := mk("presence-vouched")
	s.seedPresence(wsC, *s.rawTask(idC).Assignee, board.PresenceStateIdle, 3)
	s.ageMintAndRefreshLease(idC)
	require.Equal(s.T(), 0, reaps(), "the presence feed vouches the owner")
	require.NotNil(s.T(), s.rawTask(idC).ClaimToken, "the claim survived")

	// (d) A parked row is skipped (the park owns the episode; the
	// resume re-claim mints a fresh token regardless).
	_, idD := mk("parked")
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET pending_input=true, pending_origin='drift_review', wait_on='user', wait_reason='question' WHERE id=$1`, idD)
	s.Require().NoError(err)
	s.ageMintAndRefreshLease(idD)
	require.Equal(s.T(), 0, reaps(), "the park owns the episode")
	require.NotNil(s.T(), s.rawTask(idD).ClaimToken, "the parked claim is retained (the slot-gate ruling)")

	// (e) An expired lease is RC1's jurisdiction (the arms do not
	// overlap): the phantom arm reports nothing; RC1 reclaims.
	_, idE := mk("expired-lease")
	s.ageMintAndRefreshLease(idE)
	s.expireLease(idE)
	require.Equal(s.T(), 0, reaps(), "a lapsed lease is not the phantom arm's victim")
}

// stampingSpawner — every claim kind's spawn returns a UNIQUE stamped
// identity (the reviewer's stamp must land AND be distinguishable from
// the implementer's — the mirror of windowSpawner's window arm).
type stampingSpawner struct {
	mu     sync.Mutex
	claims []*board.Claim
	n      int
}

func (w *stampingSpawner) Spawn(_ context.Context, c *board.Claim) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cp := *c
	w.claims = append(w.claims, &cp)
	w.n++
	return "sess-" + c.ShortID + "-" + strconv.Itoa(w.n), nil
}

// TestSlotGate_RearmMintNeverReapedStaleStageEntry — review round 1
// (rearm-mint-stale-grace-proxy): the persona re-arm mints IN PLACE on
// a row already in_review (personaClaimSQL), so its stage_entered_at
// stays at the ORIGINAL stage entry — routinely far past the grace —
// while the mint itself is seconds old. The grace proxy must ride the
// claim-mint clock (last_progress_at): a re-armed reviewer claim inside
// its own stamp→register window (assignee stamped, the session_index
// row not yet landed) is HEALTHY and is never reaped. The control ages
// the mint clock past the grace — the same shape is honestly reaped
// (the proxy is live, never vacuously never-reaping). Born-red: the
// stage-entry proxy reaped the healthy claim in the re-arm sweep.
func (s *BoardSuite) TestSlotGate_RearmMintNeverReapedStaleStageEntry() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "rearm-stale-stage-entry", nil, false)

	spawner := &stampingSpawner{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})
	c := s.claimOrFail(ws)

	// Forward exit → in_review: the reviewer persona claim mints and its
	// spawn stamps a unique identity.
	_, err := s.svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "file:///ws/rearm-stale-stage-entry.txt", "")
	s.Require().NoError(err)

	// The production shape: the row has sat in review for an hour (the
	// stage entry is ancient) when its reviewer claim lapses and the
	// reconciler re-arms. The re-arm mints IN PLACE — stage_entered_at is
	// untouched — so the stale stage entry is the point of the pin.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET stage_entered_at = now() - interval '1 hour' WHERE id=$1`, task.ID)
	s.Require().NoError(err)

	// The full re-arm path on a spawner-attached reconciler: the lapse
	// clears the expired reviewer claim (#1947), the re-arm mints a fresh
	// persona claim (last_progress_at=now() — the mint clock;
	// stage_entered_at stays stale), and the fresh reviewer's spawn
	// stamps its identity — still unregistered: exactly the
	// stamp→register window the grace exists to cover.
	recon := func(grace time.Duration) *board.Reconciler {
		cfg := s.cfg
		cfg.PhantomReapGrace = grace
		return board.NewReconciler(s.pool, cfg,
			board.WithWorkerSpawner(spawner.Spawn),
			board.WithWorkerAborter(s.aborter.Abort),
			board.WithPRDriftSource(s.drift),
			board.WithPendingInputSource(s.pending),
			board.WithFailpoint(s.fps.fp),
			board.WithRoleDirectory(personaRoleDirectory()),
		)
	}
	s.expireLease(task.ID)
	_, err = recon(2 * time.Minute).Sweep(ctx) // the lapse sweep
	s.Require().NoError(err)
	s.clearTaskBackoff(task.ID)
	res, err := recon(2 * time.Minute).Sweep(ctx) // the re-arm sweep: in-place mint + spawn stamp
	s.Require().NoError(err)
	s.Require().Equal(0, res.PhantomReaps, "a just-re-armed reviewer claim is never a phantom (the mint clock is the grace proxy)")
	row := s.rawTask(task.ID)
	s.Require().NotNil(row.ClaimToken, "the re-arm minted a fresh reviewer claim")
	s.Require().NotNil(row.Assignee, "the fresh reviewer's stamp landed (the window's start)")
	s.Require().NotEqual(c.Assignee, *row.Assignee, "the fresh reviewer's OWN identity stamped")

	// The sweep after the re-arm: the mint is seconds old (the mint
	// clock) and the owner is still unregistered — INSIDE the grace, so
	// the claim survives its own stamp→register window.
	res, err = recon(2 * time.Minute).Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(0, res.PhantomReaps, "the re-armed claim survives its stamp→register window")
	row = s.rawTask(task.ID)
	s.Require().NotNil(row.ClaimToken, "the healthy re-armed claim was never reaped")
	s.Require().NotNil(row.Assignee, "the stamp survived")

	// The control: the SAME shape with the mint clock aged past the grace
	// (lease still live, owner still unregistered) is reaped — an honest
	// phantom with the #1813 accounting.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET last_progress_at = now() - interval '3 minutes' WHERE id=$1`, task.ID)
	s.Require().NoError(err)
	res, err = recon(2 * time.Minute).Sweep(ctx)
	s.Require().NoError(err)
	s.Require().Equal(1, res.PhantomReaps, "past the grace with an unresolvable owner, the re-armed claim is an honest phantom")
	row = s.rawTask(task.ID)
	s.Require().Nil(row.ClaimToken, "the phantom claim cleared")
}

// TestSlotGate_ReviewBounceOnDeadImplementerSpawnsFreshWorker — finding
// 3's wedge-feeder close: a fail verdict bouncing an in_review row to
// an implementer the platform can prove dead (the registry's durable
// death mark) must NOT mint a workerless claim for the corpse — the
// fresh-implementer spawn serves the re-claim instead, so the row
// cannot wedge-terminalize on a timer. The control pins the #1959
// legacy semantics: an UNREGISTERED ref (no row at all) still
// re-dispatches — resolution never makes an id unaddressable.
func (s *BoardSuite) TestSlotGate_ReviewBounceOnDeadImplementerSpawnsFreshWorker() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "bounce-dead-impl", nil, false)

	spawner := &windowSpawner{}
	redispatch := &redispatchCapture{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithBounceRedispatcher(redispatch.Deliver),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})

	c := s.claimOrFail(ws)
	implementer := c.Assignee
	require.NotEmpty(s.T(), implementer, "the implementer grant is stamped")

	// Forward exit → in_review: the reviewer persona claim mints and
	// its spawn stamps (the windowSpawner's non-persona arm returns a
	// unique id).
	_, err := s.svc.MoveStage(ctx, s.agent(implementer, c.ClaimToken), "", c.ShortID, board.StageInReview, "file:///ws/bounce-dead-impl.txt", "")
	s.Require().NoError(err)
	row := s.rawTask(task.ID)
	require.NotNil(s.T(), row.ClaimToken, "the reviewer persona claim holds the row")
	reviewerToken := *row.ClaimToken

	// The implementer is PROVABLY dead: the registry's durable death
	// mark (the platform's own delete evidence — the restart killed the
	// session and the platform knows it).
	s.deathMarkSession(ws, implementer)

	_, v, err := s.svc.RecordVerdict(ctx, s.agent("reviewer-session", reviewerToken), "", task.ShortID, board.VerdictInput{
		Verdict:  board.VerdictFail,
		Reviewer: "reviewer",
		Findings: []board.VerdictFinding{{
			Severity:       board.SeverityBlocker,
			Pointer:        "/workspace/bounce-dead-impl.txt:1 contains 'TOKEN-INITIAL'; the criterion requires exactly 'TOKEN-FINAL'",
			CriterionIndex: intPtr1959(0),
		}},
	}, "")
	s.Require().NoError(err)
	require.True(s.T(), v.Applied, "the fail verdict applied")
	s.reclaimRequeued(s.svc, ws, task) // the re-queued story's next claim (tsk-torrid-pulley-types)

	// The claim landed in_progress WITHOUT a corpse claim: the mint
	// took the fresh-spawn arm — the fresh worker's OWN identity stamps
	// (born-alive; the suite's spawn seam is synchronous), never the
	// dead implementer's.
	row = s.rawTask(task.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the re-queued story was claimed")
	require.NotNil(s.T(), row.Assignee, "the fresh spawn stamped its own identity")
	require.NotEqual(s.T(), implementer, *row.Assignee, "no corpse identity rides the re-claim")
	require.NotNil(s.T(), row.ClaimToken, "the re-claim holds a fresh token")

	// The delivery posture: NO re-dispatch turn to the dead session;
	// the fresh-worker spawn fired for the re-claim.
	require.Empty(s.T(), redispatch.to, "a dead implementer never consumes a re-dispatch turn")
	found := false
	for _, cl := range spawner.claims {
		if cl.TaskID == task.ID && cl.ClaimToken == *row.ClaimToken && cl.Persona == nil {
			found = true
		}
	}
	require.True(s.T(), found, "the fresh-worker spawn fired for the bounce re-claim")
}

// TestSlotGate_ReviewBounceOnUnregisteredImplementerRedispatches — the
// control: #1663's rule holds. An implementer ref with NO registry row
// at all is not provably dead (pre-registry rows, test fixtures): the
// #1959 re-dispatch semantics keep their pinned shape.
func (s *BoardSuite) TestSlotGate_ReviewBounceOnUnregisteredImplementerRedispatches() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "bounce-unregistered-impl", nil, false)

	spawner := &windowSpawner{}
	redispatch := &redispatchCapture{}
	s.svc = board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithBounceRedispatcher(redispatch.Deliver),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})

	c := s.claimOrFail(ws)
	implementer := c.Assignee

	_, err := s.svc.MoveStage(ctx, s.agent(implementer, c.ClaimToken), "", c.ShortID, board.StageInReview, "file:///ws/bounce-unregistered.txt", "")
	s.Require().NoError(err)
	row := s.rawTask(task.ID)
	reviewerToken := *row.ClaimToken

	// NO registry row for the implementer at all (neither live nor
	// death-marked): not provably dead — legacy semantics.
	_, v, err := s.svc.RecordVerdict(ctx, s.agent("reviewer-session", reviewerToken), "", task.ShortID, board.VerdictInput{
		Verdict:  board.VerdictFail,
		Reviewer: "reviewer",
		Findings: []board.VerdictFinding{{
			Severity:       board.SeverityBlocker,
			Pointer:        "/workspace/bounce-unregistered.txt:1 needs the re-entry",
			CriterionIndex: intPtr1959(0),
		}},
	}, "")
	s.Require().NoError(err)
	require.True(s.T(), v.Applied, "the fail verdict applied")
	s.reclaimRequeued(s.svc, ws, task)

	row = s.rawTask(task.ID)
	require.Equal(s.T(), board.StageInProgress, row.Stage, "the re-queued story's claim landed")
	require.NotNil(s.T(), row.Assignee, "the legacy mint stamps the implementer identity")
	require.Equal(s.T(), implementer, *row.Assignee, "the re-claim is the ORIGINAL implementer's")
	require.Len(s.T(), redispatch.to, 1, "the re-dispatch turn reached the original implementer")
}

// TestSlotGate_TerminalRowNeverMintsAWorker — finding 4's contract at
// the two public levers: a done row is invisible to the drive (the
// candidate predicate) and refuses task_start (the manual lever) — a
// terminal row never mints a worker, however fresh the queue entry.
// The statement-level stage predicates live at every mint write
// (slots.go's terminal-mint ruling; the bounce primitive's own refusal
// pins in the internal pin file).
func (s *BoardSuite) TestSlotGate_TerminalRowNeverMintsAWorker() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t := s.seedTask(e, "settled-done", nil, false)

	spawner := &claimCapture{}
	s.svc = board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(spawner.Spawn))
	c := s.claimOrFail(ws)
	spawnedBefore := len(spawner.claims)

	// The row settles done (the deliverable merged, the verdict applied
	// — the production shape). The stale dispatch entry from BEFORE the
	// settlement is still "fresh" in the queue.
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET stage='done', stage_entered_at=now(),
			claim_token=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL
		WHERE id=$1`, c.TaskID)
	s.Require().NoError(err)

	// The drive sweeps: no worker mints for the terminal row.
	_, err = s.svc.ClaimNext(ctx, "worker-"+ws, ws)
	require.ErrorIs(s.T(), err, board.ErrNoCandidate, "the drive grants nothing on a terminal row")
	require.Len(s.T(), spawner.claims, spawnedBefore, "no spawn fired")

	// The manual lever refuses loud (the same terminal, never a mint).
	_, err = s.svc.TaskStart(ctx, s.owner(), c.TaskID, "", "")
	var guard *board.GuardError
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardStage, guard.Code, "task_start refuses a terminal row")

	// The row is still exactly where settlement left it.
	row := s.rawTask(t.ID)
	require.Equal(s.T(), board.StageDone, row.Stage, "the terminal stage survived the dispatch attempts")
	require.Nil(s.T(), row.ClaimToken, "no claim rode the terminal row")
}
