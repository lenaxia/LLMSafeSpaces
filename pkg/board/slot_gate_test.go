// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// slot_gate_test.go — the SLOT GATE ruling pins (2026-12-13,
// tsk-fragrant-textile-loses). The board's evidence: in_use 5 against
// worker_slots 2, a user-wait park holding its slot 12h past lease
// expiry, and a re-arm wave minting past the gate. These pins hold the
// ONE occupancy arithmetic (pkg/board/slots.go) at every claim-mint
// site, the pending_input slot release, the expired-lease release, the
// reviewer-spawn decision, and the loud typed health surface.
//
// Born-red: every claim-site pin here fails against the pre-ruling
// engine (the #2265 preference tier granted past worker_slots; parks
// kept their slots; lapsed leases stayed counted).

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// slotsFor returns the health panel's project_slots entry for one
// project (the health pass and the gate share the ONE arithmetic).
func (s *BoardSuite) slotsFor(h *board.Health, p *board.Project) board.HealthProjectSlots {
	s.Require().NotNil(h.SlotGate, "the typed slot-gate condition is always present")
	for _, ps := range h.ProjectSlots {
		if ps.ProjectID == p.ID {
			return ps
		}
	}
	s.Require().Fail("project missing from the health panel", p.ID)
	return board.HealthProjectSlots{}
}

// storyClaims counts the project's story-claim occupancy by raw SQL —
// the gate arithmetic mirror (slots.go), independent of the health pass.
func (s *BoardSuite) storyClaims(p *board.Project) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM tasks
		WHERE project_id=$1 AND stage='in_progress' AND claim_token IS NOT NULL
		  AND lease_expires_at IS NOT NULL AND lease_expires_at >= now()
		  AND NOT pending_input`, p.ID).Scan(&n))
	return n
}

// fleetClaims counts the workspace fleet's live-claim occupancy by raw
// SQL (stories + reviewers; parked rows and lapsed leases release).
func (s *BoardSuite) fleetClaims(ws string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM tasks t JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id=$1::uuid
		  AND t.stage IN ('in_progress','in_review') AND t.claim_token IS NOT NULL
		  AND t.lease_expires_at IS NOT NULL AND t.lease_expires_at >= now()
		  AND NOT t.pending_input`, ws).Scan(&n))
	return n
}

// escalateFabricates stages the re-arm wave's raw material directly in
// storage: an attempts-exhausted failed row (pending_origin='escalated')
// with no live claim — exactly what the engine's escalation arm leaves.
func (s *BoardSuite) escalateFabricates(taskID string, cap int) {
	_, err := s.pool.Exec(context.Background(), `
		UPDATE tasks SET stage='failed', stage_entered_at=now(),
			pending_origin='escalated', attempts=$2,
			claim_token=NULL, lease_expires_at=NULL, assignee_session=NULL,
			implementer_session=NULL, claim_persona=NULL, pending_input=false
		WHERE id=$1`, taskID, cap)
	s.Require().NoError(err)
}

// TestSlotGate_BurstRearmWaveOnlyClaimsFreeSlots — the born-red burst
// pin: N stories re-armed simultaneously, then the claim storm (the
// dispatch drive's shape) races the freed slots. Only <=slots claims
// mint, the gate serializes the wave (no bypass), and board_health
// sampled DURING the burst never reports in_use > worker_slots.
func (s *BoardSuite) TestSlotGate_BurstRearmWaveOnlyClaimsFreeSlots() {
	ctx := context.Background()
	const slots = 2
	const n = 4 // the re-arm pool — twice the capacity
	ws := s.seedWorkspace()
	p := s.seedProject(ws, slots)
	e := s.seedEpic(p, board.EpicActive)
	tasks := make([]*board.Task, n)
	for i := 0; i < n; i++ {
		tasks[i] = s.seedTask(e, fmt.Sprintf("burst%d", i), nil, false)
		s.escalateFabricates(tasks[i].ID, s.cfg.AttemptsCap)
	}

	// The re-arm wave: N parallel manager re-pools (each pokes the
	// drive). All succeed — re-arm re-pools, it never mints.
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = s.svc.RearmTask(ctx, s.agentManager(ws, fmt.Sprintf("rearm-%d", i)), "", tasks[i].ShortID, "")
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		require.NoError(s.T(), errs[i], "re-arm %d", i)
		require.Equal(s.T(), board.StageBacklog, s.reloadTask(tasks[i].ID).Stage)
	}

	// The burst sampler: board_health sampled DURING the storm must be
	// truthful at every moment — in_use never over worker_slots, the
	// typed condition loud (ok) throughout.
	stop := make(chan struct{})
	sampled := 0
	maxInUse := 0
	var sampler sync.WaitGroup
	sampler.Add(1)
	go func() {
		defer sampler.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			h, err := s.svc.BoardHealth(ctx, testUser)
			require.NoError(s.T(), err)
			ps := s.slotsFor(h, p)
			require.LessOrEqual(s.T(), ps.InUse, ps.WorkerSlots,
				"the sampled health NEVER drifts over the project's slots")
			require.True(s.T(), h.SlotGate.OK, "no violation is sampleable during a gated burst")
			sampled++
			if ps.InUse > maxInUse {
				maxInUse = ps.InUse
			}
		}
	}()

	// The claim storm: racers over the re-pooled rows (what the drive
	// does the instant a wave re-pools). SKIP LOCKED + the advisory
	// serialize; the gate caps the mints at slots.
	const racers = 6
	var mu sync.Mutex
	grants := 0
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := s.svc.ClaimNext(ctx, "racer", ws)
			if err == nil && c.Task != nil && !c.Escalated {
				mu.Lock()
				grants++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	close(stop)
	sampler.Wait()

	// THE GATE (born-red: the preference tier granted all 4).
	require.LessOrEqual(s.T(), grants, slots,
		"only <=slots claims mint under the storm — the wave serialized THROUGH the gate, not past it")
	require.Greater(s.T(), maxInUse, 0, "the sampler actually sampled live claims (fixture sanity)")
	require.LessOrEqual(s.T(), maxInUse, slots, "the sampled maximum never exceeded the project's slots")
	s.Require().Greater(sampled, 0, "the sampler actually ran")

	// Truthful accounting: in_use == grants == the raw occupancy.
	inUse := s.slotsFor(s.healthNow(), p).InUse
	require.Equal(s.T(), grants, inUse, "every granted claim occupies a slot; every occupied slot is a granted claim")
	require.Equal(s.T(), grants, s.storyClaims(p), "in_use mirrors the ONE arithmetic (raw occupancy)")
	require.Equal(s.T(), grants, s.spawner.count(),
		"one fresh-worker spawn per mint — the storm minted no phantom workers")

	// The typed condition is loud and clean on the healthy side.
	h := s.healthNow()
	require.True(s.T(), h.SlotGate.OK, "a gated burst leaves the slot gate OK")
	require.Empty(s.T(), h.SlotGate.Violations, "no violations on a healthy board")
}

// TestSlotGate_PendingInputReleasesSlotAndReclaimsThroughTheGate — the
// user-wait ruling's default (a): the park RETAINS the claim (RC1 never
// wall-clock-reclaims a parked row) but RELEASES the slot the moment
// the flag sets; the freed slot serves the next story; the resume
// re-claims THROUGH the gate — at capacity it lands the backlog branch
// (the honest degrade), never a mint over a full project.
func (s *BoardSuite) TestSlotGate_PendingInputReleasesSlotAndReclaimsThroughTheGate() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1) // one slot — the release/contestation is unmissable
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "parked", nil, false)
	b := s.seedTask(e, "filler", nil, true)

	ca := s.claimOrFail(ws)
	require.Equal(s.T(), a.ID, ca.TaskID)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse, "the story claim occupies the slot")

	// The park: the claim-holder declares a user-wait.
	_, err := s.svc.DeclareWait(ctx, s.agent(ca.Assignee, ca.ClaimToken), a.ID, "",
		board.WaitOnUser, "need the owner's ruling on the API shape", "", "")
	require.NoError(s.T(), err)
	row := s.parkedPin(a.ID, board.StageInProgress, "worker")
	require.NotNil(s.T(), row.ClaimToken, "the claim is preserved logically — parked, never reclaimed out from under the wait")
	require.Equal(s.T(), 0, s.slotsFor(s.healthNow(), p).InUse,
		"the park RELEASED the slot (ruling default (a)) — the slot returns to the pool")
	require.Equal(s.T(), 0, s.storyClaims(p), "the gate arithmetic releases the parked row")
	require.True(s.T(), s.healthNow().SlotGate.OK)

	// An expired lease on a PARKED row: never counted, never reclaimed.
	s.expireLease(a.ID)
	res := s.sweep()
	require.Equal(s.T(), 0, res.Reclaims, "RC1 skips parked rows — the wait's claim cannot wall-clock-reclaim")
	parked := s.rawTask(a.ID)
	require.True(s.T(), parked.PendingInput)
	require.NotNil(s.T(), parked.ClaimToken, "the parked claim survives the lapsed lease")
	require.Equal(s.T(), 0, s.slotsFor(s.healthNow(), p).InUse,
		"a parked row with a lapsed lease is STILL not counted (expired leases never occupy)")

	// The freed slot serves the next story.
	cb := s.claimOrFail(ws)
	require.Equal(s.T(), b.ID, cb.TaskID)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse, "the fill story occupies the released slot")

	// The resume THROUGH the gate: the project is full (1/1) — the
	// re-claim DEFERS to the backlog branch (the admission-deferral's
	// own shape): the flag still clears, the row parks ready, no mint
	// over a full project.
	out, err := s.svc.MoveStage(ctx, s.agentManager(ws, "orchestrator-1"), "", a.ShortID, board.StageInProgress, "", "")
	require.NoError(s.T(), err, "the human exit lands — the gate defers the re-claim, never the un-park")
	require.Equal(s.T(), board.StageBacklog, out.Stage)
	row = s.rawTask(a.ID)
	require.False(s.T(), row.PendingInput, "the flag cleared with the exit")
	require.Nil(s.T(), row.ClaimToken, "the gate-deferred exit re-pooled — no claim minted over the full project")
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse, "no over-subscription through the resume")
	require.True(s.T(), s.healthNow().SlotGate.OK)

	// Free the slot (b completes), then the pool re-claims a.
	_, err = s.svc.MoveStage(ctx, s.agent(cb.Assignee, cb.ClaimToken), "", b.ShortID, board.StageDone, "https://evidence.example/b", "")
	require.NoError(s.T(), err)
	require.Equal(s.T(), 0, s.slotsFor(s.healthNow(), p).InUse)
	ca2 := s.claimOrFail(ws)
	require.Equal(s.T(), a.ID, ca2.TaskID, "the re-pooled row is claimable the moment a slot frees")
	row = s.rawTask(a.ID)
	require.NotNil(s.T(), row.ClaimToken)
	require.NotEqual(s.T(), ca.ClaimToken, *row.ClaimToken, "the resume re-claim is a FRESH claim (fresh token, fresh spawn)")
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse)
	require.Equal(s.T(), 1, s.storyClaims(p))
}

// TestSlotGate_ExpiredLeaseNeverCounted — a claim whose lease lapsed
// (not yet swept) frees its slot AT ONCE: in_use drops with the lapse,
// the freed slot serves a fresh claim, and the sweep then reclaims the
// dead claim exactly as RC1 always has.
func (s *BoardSuite) TestSlotGate_ExpiredLeaseNeverCounted() {
	// Only the explicit expireLease may lapse: under the suite's 200ms
	// LeaseDuration the LIVE claims (b, then c) lapsed on their own on a
	// stalled runner (1.13s run, in_use 1 at the cc assert).
	orig := s.cfg
	defer func() { s.cfg = orig }()
	s.cfg.LeaseDuration = time.Hour
	s.buildService()

	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "lapses", nil, false)
	b := s.seedTask(e, "holds", nil, false)
	c := s.seedTask(e, "waits", nil, false)

	ca := s.claimOrFail(ws)
	cb := s.claimOrFail(ws)
	require.Equal(s.T(), a.ID, ca.TaskID)
	require.Equal(s.T(), b.ID, cb.TaskID)
	require.Equal(s.T(), 2, s.slotsFor(s.healthNow(), p).InUse)

	// The lapse: a's lease passes (not yet swept).
	s.expireLease(a.ID)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse,
		"the lapsed claim's slot frees AT ONCE — never counted")
	require.Equal(s.T(), 1, s.storyClaims(p))
	require.True(s.T(), s.healthNow().SlotGate.OK)

	// The freed slot serves a fresh claim while a still holds its dead
	// token (RC1 reclaims it on the sweep cadence).
	cc := s.claimOrFail(ws)
	require.Equal(s.T(), c.ID, cc.TaskID, "the freed slot serves the next story")
	require.Equal(s.T(), 2, s.slotsFor(s.healthNow(), p).InUse)
	require.Equal(s.T(), 2, s.storyClaims(p))

	// The sweep reclaims the lapsed claim (RC1 unchanged).
	res := s.sweep()
	require.Equal(s.T(), 1, res.Reclaims, "RC1 reclaims the lapsed claim")
	require.Equal(s.T(), board.StageBacklog, s.reloadTask(a.ID).Stage)
	require.Equal(s.T(), 2, s.slotsFor(s.healthNow(), p).InUse)
}

// TestSlotGate_ReviewerClaimsAreNotProjectSlots — the DECIDED reviewer
// semantics (deliverable 3): a reviewer (in_review persona) claim does
// NOT consume a project worker slot — worker_slots dials STORY-worker
// concurrency; reviewers are WORKSPACE FLEET members (they consume the
// fleet cap, unchanged from design 0076's counting).
func (s *BoardSuite) TestSlotGate_ReviewerClaimsAreNotProjectSlots() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "reviewed", nil, false)
	b := s.seedTask(e, "second", nil, false)

	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	ca := s.claimOrFail(ws)
	require.Equal(s.T(), a.ID, ca.TaskID)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse)

	// Review entry: the implementer's claim ENDS, the reviewer's claim
	// mints (one lease, one token — the row is claimed again).
	_, err := s.svc.MoveStage(ctx, s.agent(ca.Assignee, ca.ClaimToken), "", a.ShortID, board.StageInReview, "", "")
	require.NoError(s.T(), err)
	row := s.rawTask(a.ID)
	require.Equal(s.T(), board.StageInReview, row.Stage)
	require.NotNil(s.T(), row.ClaimToken, "the reviewer HOLDS the claim")

	// THE DECISION: the reviewer claim is not a project slot.
	require.Equal(s.T(), 0, s.slotsFor(s.healthNow(), p).InUse,
		"the reviewer claim does not consume a project worker slot")
	require.Equal(s.T(), 0, s.storyClaims(p))
	require.Equal(s.T(), 1, s.fleetClaims(ws),
		"reviewers are WORKSPACE FLEET members — the fleet cap counts them")
	require.True(s.T(), s.healthNow().SlotGate.OK)

	// The freed slot serves the next story claim — the project now
	// holds TWO live claims (1 story + 1 reviewer) with in_use 1/1.
	cb := s.claimOrFail(ws)
	require.Equal(s.T(), b.ID, cb.TaskID)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse)
	require.Equal(s.T(), 2, s.fleetClaims(ws), "both live claims count toward the workspace fleet")
	require.True(s.T(), s.healthNow().SlotGate.OK, "in_use 1/1 — no violation (the reviewer is a fleet member, not a slot member)")
}

// TestSlotGate_BounceRespectsTheGate — the bounce re-claim is a
// story-claim mint: through the gate, and LOUDLY refused over a full
// project (the reviewer's directive is never silently swallowed; the
// row stays in_review with the reviewer claim intact).
func (s *BoardSuite) TestSlotGate_BounceRespectsTheGate() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	a := s.seedTask(e, "bounce-me", nil, false)
	b := s.seedTask(e, "holder", nil, true)

	s.setStagePersonas(s.svc, p, map[string]board.PersonaConfig{"in_review": reviewerCfg()})

	ca := s.claimOrFail(ws)
	_, err := s.svc.MoveStage(ctx, s.agent(ca.Assignee, ca.ClaimToken), "", a.ShortID, board.StageInReview, "", "")
	require.NoError(s.T(), err)

	// Fill the project's one slot.
	cb := s.claimOrFail(ws)
	require.Equal(s.T(), b.ID, cb.TaskID)
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse)

	// The bounce at capacity: LOUD refusal, the row keeps its reviewer
	// claim, nothing over-subscribes.
	_, err = s.svc.MoveStage(ctx, s.agentManager(ws, "reviewer-driver"), "", a.ShortID, board.StageInProgress, "", "")
	require.Error(s.T(), err, "the bounce re-claim passes the slot gate — a full project refuses loudly")
	var guard *board.GuardError
	require.ErrorAs(s.T(), err, &guard)
	require.Equal(s.T(), board.GuardBackpressure, guard.Code)
	row := s.rawTask(a.ID)
	require.Equal(s.T(), board.StageInReview, row.Stage, "the row stays in review")
	require.NotNil(s.T(), row.ClaimToken, "the reviewer claim survives the refused bounce")
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse)
	require.True(s.T(), s.healthNow().SlotGate.OK)

	// Free the slot: b completes, the bounce lands.
	_, err = s.svc.MoveStage(ctx, s.agent(cb.Assignee, cb.ClaimToken), "", b.ShortID, board.StageDone, "https://evidence.example/b", "")
	require.NoError(s.T(), err)
	out, err := s.svc.MoveStage(ctx, s.agentManager(ws, "reviewer-driver"), "", a.ShortID, board.StageInProgress, "", "")
	require.NoError(s.T(), err)
	require.Equal(s.T(), board.StageInProgress, out.Stage)
	row = s.rawTask(a.ID)
	require.NotNil(s.T(), row.ClaimToken, "the bounce re-claim minted through the gate")
	require.Equal(s.T(), 1, s.slotsFor(s.healthNow(), p).InUse)
}

// TestSlotGate_ViolationIsALoudTypedCondition — the surfacing pin: a
// slot-gate violation (in_use > worker_slots) is a TYPED board_health
// condition. The gate makes it impossible through the mint sites, so
// the fixture simulates the regression the detector must catch (the
// silent-accounting-drift class) by writing claims straight into
// storage — the health snapshot must report it LOUDLY.
func (s *BoardSuite) TestSlotGate_ViolationIsALoudTypedCondition() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 1)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "honest", nil, false)
	b := s.seedTask(e, "bypassed", nil, false)

	s.claimOrFail(ws)

	// The regression shape: a second live story claim written past the
	// gate (what a bypassing mint would produce).
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET stage='in_progress', stage_entered_at=now(),
			claim_token=gen_random_uuid(), lease_expires_at=now()+interval '30 minutes',
			pending_input=false, pending_origin=NULL
		WHERE id=$1`, b.ID)
	s.Require().NoError(err)

	h, err := s.svc.BoardHealth(ctx, testUser)
	require.NoError(s.T(), err)
	ps := s.slotsFor(h, p)
	require.Equal(s.T(), 2, ps.InUse)
	require.Equal(s.T(), 1, ps.WorkerSlots)
	require.False(s.T(), h.SlotGate.OK, "the violation is LOUD — not silent accounting drift")
	require.Len(s.T(), h.SlotGate.Violations, 1)
	v := h.SlotGate.Violations[0]
	require.Equal(s.T(), p.ID, v.ProjectID)
	require.Equal(s.T(), p.ShortID, v.ShortID)
	require.Equal(s.T(), 2, v.InUse)
	require.Equal(s.T(), 1, v.WorkerSlots)
}

// healthNow is the owner-perimeter health snapshot (the sampler's
// one-liner).
func (s *BoardSuite) healthNow() *board.Health {
	h, err := s.svc.BoardHealth(context.Background(), testUser)
	s.Require().NoError(err)
	return h
}

// reviewerCfg is the in_review persona fixture (the suite's two-role
// vocabulary resolves it).
func reviewerCfg() board.PersonaConfig {
	return board.PersonaConfig{RoleID: reviewerRole.ID}
}
