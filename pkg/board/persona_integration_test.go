//go:build integration

package board_test

import (
	"context"
	"sync"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// persona_integration_test.go — the generalized stage-persona
// claim-then-spawn mechanism (owner directive 2026-10-24, the
// sub-orchestrator board test's claim-then-spawn-for-reviewers
// recommendation generalized to any stage + any persona). PG harness;
// skips without TEST_DATABASE_URL. BoardSuite methods (same harness
// pool, per-test service with capturing seams). Also carries the
// #1832 item 5 verdict-chain pins (absorbed from the retired
// review-assign suite).

// claimCapture records every spawn's full Claim envelope.
type claimCapture struct {
	mu     sync.Mutex
	claims []*board.Claim
}

func (c *claimCapture) Spawn(_ context.Context, cl *board.Claim) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claims = append(c.claims, cl)
	return "sess-" + cl.ShortID, nil
}

func strPtr(v string) *string { return &v }

func boolStr(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// countProjectEvents scopes the action count to ONE project (suite
// tests share one SetupTest truncate, so a global count would leak
// across projects seeded in the same test).
func (s *BoardSuite) countProjectEvents(projectID, action string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE project_id=$1 AND action=$2`, projectID, action).Scan(&n))
	return n
}

func (s *BoardSuite) setStagePersonas(svc *board.Service, p *board.Project, m map[string]board.PersonaConfig) {
	_, err := svc.SetProjectBoardConfig(context.Background(), s.owner(), p.ID, "",
		&board.BoardConfigOverride{StagePersonas: &m})
	s.Require().NoError(err)
}

// TestPersona_StageEntryClaimsThenSpawns — entering a persona-bearing
// stage CLAIMS the row (re-claim-class mint: token + lease, attempts
// UNCHANGED, provenance flag false) and spawns a fresh session whose
// charter envelope carries the configured persona.
func (s *BoardSuite) TestPersona_StageEntryClaimsThenSpawns() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "persona-entry", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{
		"in_review": {RoleID: reviewerRole.ID},
	})

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c.TaskID)
	workerAttempts := s.rawTask(task.ID).Attempts

	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)

	row := s.rawTask(task.ID)
	s.Require().NotNil(row.ClaimToken, "the persona entry mints a claim token")
	s.Require().NotNil(row.LeaseExp, "the persona entry mints a lease")
	s.Equal(workerAttempts, row.Attempts, "a persona mint is re-claim-class: attempts UNCHANGED")
	s.False(row.ClaimIncr, "provenance flag false — the throttle never rolls it back")

	// Spawn #2 (after the worker grant): the persona worker's charter.
	s.Require().Len(spawner.claims, 2, "worker grant + persona worker")
	pc := spawner.claims[1]
	require.NotNil(s.T(), pc.Persona, "the in_review spawn carries the persona")
	s.Equal(reviewerRole.ID, pc.Persona.RoleID, "the persona IS the canonicalized role reference")
	s.Equal(board.StageInReview, pc.Stage)
	s.Equal(*row.ClaimToken, pc.ClaimToken, "the charter carries the MINTED token (claim-before-spawn)")
	s.Equal(1, s.countProjectEvents(p.ID, "persona_claim"), "the mint records its audit event")
}

// TestPersona_ReviewerSpawnCarriesResolvedModel — the #2307 §5.1
// application lane across BOTH spawn legs. The 2026-12-21 live
// exercise caught the reviewer lane born model-less: spawnFor never
// attached the claim's resolved model, so every persona dispatch
// carried NO model key and the harness default applied (on a
// relay-configured pod: opencode-relay/big-pickle, whose exhausted
// free tier 429'd each reviewer's first turn; the reclaim loop burned
// the attempts into the failure terminus). The worker lane (spawnAfter)
// already attached — this pin holds BOTH legs so the asymmetry cannot
// return: a model-bearing story's persona spawn rides the SAME resolved
// ref the worker dispatch rode; a model-less story's persona spawn
// stays byte-identical (the honest-absence arm).
func (s *BoardSuite) TestPersona_ReviewerSpawnCarriesResolvedModel() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "model-attach", nil, false)
	// Stamp the story-level model (the chain's first level) on the row.
	s.Require().NoError(func() error {
		_, err := s.pool.Exec(ctx,
			`UPDATE tasks SET model_ref=$1 WHERE id=$2`, "thekaocloud/glm-5.3-flash", task.ID)
		return err
	}(), "stamp model_ref")

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{
		"in_review": {RoleID: reviewerRole.ID},
	})

	// Task 1 (model-bearing): the WORKER lane attached before this fix
	// (spawnAfter's §5.1 attach) — keep it green; the REVIEWER lane is
	// the born-red leg.
	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c.TaskID)
	s.Require().Len(spawner.claims, 1, "worker grant")
	s.Require().NotNil(spawner.claims[0].Model, "worker lane: the resolved model rides the dispatch (spawnAfter attach)")
	s.Equal("thekaocloud/glm-5.3-flash", spawner.claims[0].Model.String())
	s.Equal(board.ModelSourceStory, spawner.claims[0].ModelSource)

	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	s.Require().Len(spawner.claims, 2, "worker grant + reviewer spawn")
	pc := spawner.claims[1]
	s.Require().NotNil(pc.Persona, "the in_review spawn carries the persona")
	s.Require().NotNil(pc.Model, "reviewer lane: the persona spawn carries the claim's resolved model (spawnFor attach) — born-RED")
	s.Equal("thekaocloud/glm-5.3-flash", pc.Model.String())
	s.Equal(board.ModelSourceStory, pc.ModelSource)

	// Task 2 (model-less): the honest-absence arm — an empty chain
	// dispatches model-less on BOTH lanes (byte-identical back-compat).
	task2 := s.seedTask(e, "model-absent", nil, false)
	c2, err := svc.ClaimNext(ctx, "w2-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task2.ID, c2.TaskID)
	s.Require().Len(spawner.claims, 3, "second worker grant")
	s.Nil(spawner.claims[2].Model, "worker lane: an empty chain dispatches model-less")
	_, err = svc.MoveStage(ctx, s.agent(c2.Assignee, c2.ClaimToken), "", c2.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	s.Require().Len(spawner.claims, 4, "second reviewer spawn")
	s.Nil(spawner.claims[3].Model, "reviewer lane: an empty chain stays model-less (honest absence)")
}

// TestPersona_ExplicitOptOutIsByteIdenticalToday — the back-compat
// pin after the #1939 defaults flip: a project carrying the EXPLICIT
// stagePersonas opt-out ({}, the {}-owns-the-mapping semantics) sees
// →in_review byte-identical to the pre-persona engine — no token, no
// lease, no extra spawn, no persona_claim event.
func (s *BoardSuite) TestPersona_ExplicitOptOutIsByteIdenticalToday() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "opt-out", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(spawner.Spawn))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{}) // the explicit {} opt-out

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c.TaskID)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)

	row := s.rawTask(task.ID)
	s.Require().Nil(row.ClaimToken, "today's shape: the forward exit clears the token")
	s.Require().Nil(row.LeaseExp, "today's shape: the forward exit clears the lease")
	s.Require().Len(spawner.claims, 1, "exactly the worker grant's spawn — nothing else")
	s.Nil(spawner.claims[0].Persona, "the worker charter carries no persona")
	s.Equal(0, s.countProjectEvents(p.ID, "persona_claim"))
	// The dormant path's parallel event vocabulary is gone too: the
	// mechanism absorbed it (auto-review == a reviewer persona).
}

// TestPersona_FlippedDefaultFiresReviewerPersona — the #1939
// composition pin: with the flipped code defaults (reviewColumn=auto,
// autoAssignReviewer=true) and NO config written anywhere, entering
// in_review claims + spawns the reviewer persona through the ONE
// generalized mechanism (no parallel dispatch path exists).
func (s *BoardSuite) TestPersona_FlippedDefaultFiresReviewerPersona() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "flipped", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	// Deliberately NO config: the code default floor decides. Clear the
	// harness's isolation seed (the user-level stagePersonas opt-out)
	// so "no config anywhere" is literally true for this project's owner.
	_, err := s.pool.Exec(ctx, `DELETE FROM board_config_defaults WHERE user_id=$1`, testUser)
	s.Require().NoError(err)

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c.TaskID)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)

	s.Require().Len(spawner.claims, 2, "grant + the flipped-default reviewer")
	rc := spawner.claims[1]
	require.NotNil(s.T(), rc.Persona)
	s.Equal(reviewerRole.ID, rc.Persona.RoleID, "the flipped floor resolves the built-in reviewer role")
	s.Equal(board.StageInReview, rc.Stage)
	s.Require().NotNil(s.rawTask(task.ID).ClaimToken, "the reviewer HOLDS a claim (one lease, one token)")
}

// TestPersona_LegacyCompositionIsReviewerPersona — the legacy config
// composition (reviewColumn=auto AND autoAssignReviewer=true, tiers
// merged per A1) keeps its meaning: in_review gets the default
// REVIEWER persona — now via claim-then-spawn (one lease, one token).
func (s *BoardSuite) TestPersona_LegacyCompositionIsReviewerPersona() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "legacy", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	_, err := svc.SetUserBoardConfig(ctx, s.owner(), &board.BoardConfigOverride{
		ReviewColumn: strPtr("auto"),
	})
	s.Require().NoError(err)
	av := true
	_, err = svc.SetProjectBoardConfig(ctx, s.owner(), p.ID, "", &board.BoardConfigOverride{
		AutoAssignReviewer: &av,
	})
	s.Require().NoError(err)

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c.TaskID)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)

	s.Require().Len(spawner.claims, 2, "grant + reviewer")
	rc := spawner.claims[1]
	require.NotNil(s.T(), rc.Persona)
	s.Equal(reviewerRole.ID, rc.Persona.RoleID, "the composition resolves the built-in reviewer role")
	s.Equal(board.StageInReview, rc.Stage)
	s.Require().NotNil(s.rawTask(task.ID).ClaimToken, "the reviewer HOLDS a claim (one lease, one token)")

	// The non-firing legacy arms stay no-persona (matrix tail).
	for _, tc := range []struct {
		rc string
		av bool
	}{
		{"auto", false}, {"manual", true}, {"off", true},
	} {
		s.Run(tc.rc+"+"+boolStr(tc.av), func() {
			ctx := context.Background()
			ws2 := s.seedWorkspace()
			p2 := s.seedProject(ws2, 2)
			e2 := s.seedEpic(p2, board.EpicActive)
			t2 := s.seedTask(e2, "matrix-"+tc.rc, nil, false)
			sp2 := &claimCapture{}
			svc2 := board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(sp2.Spawn))
			_, err := svc2.SetUserBoardConfig(ctx, s.owner(), &board.BoardConfigOverride{
				ReviewColumn: &tc.rc,
			})
			s.Require().NoError(err)
			_, err = svc2.SetProjectBoardConfig(ctx, s.owner(), p2.ID, "", &board.BoardConfigOverride{
				AutoAssignReviewer: &tc.av,
			})
			s.Require().NoError(err)
			c2, err := svc2.ClaimNext(ctx, "w2-"+ws2, ws2)
			s.Require().NoError(err)
			s.Require().Equal(t2.ID, c2.TaskID)
			_, err = svc2.MoveStage(ctx, s.agent(c2.Assignee, c2.ClaimToken), "", c2.ShortID, board.StageInReview, "", "")
			s.Require().NoError(err)
			s.Len(sp2.claims, 1, "manual/off/auto-without-assign keep today's behavior: no dispatch")
			s.Require().Nil(s.rawTask(t2.ID).ClaimToken)
			s.Equal(0, s.countProjectEvents(p2.ID, "persona_claim"))
		})
	}
}

// TestPersona_DeadWorkerLeaseLapseFreshReclaim — the required
// dead-persona-worker path: a reviewer that never turns (stillborn —
// zero heartbeats; the #1832 WS4 guard has nothing to refuse because
// nothing asks) lapses its lease; the sweep marks the #1813 failure,
// and once the backoff cools a FRESH persona worker is re-claimed
// (fresh token + lease + persona spawn). Repeated death climbs the
// failure ledger to the attempts cap → pending_input/escalated (the
// human-only exit).
func (s *BoardSuite) TestPersona_DeadWorkerLeaseLapseFreshReclaim() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "dead-reviewer", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithRoleDirectory(personaRoleDirectory()),
	)
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})

	// The reconciler needs the spawner for the re-arm's fresh spawn
	// (and the directory — the re-arm's persona resolution shares the
	// spawn-time canonicalization).
	s.recon = board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
	)

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c.TaskID)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	s.Require().Len(spawner.claims, 2, "grant + reviewer spawn #1")
	attemptsAtEntry := s.rawTask(task.ID).Attempts

	// Death #1: the reviewer never turns; its lease lapses.
	s.expireLease(task.ID)
	res := s.sweep()
	s.Equal(0, res.Reclaims, "the persona row is in_review, not in_progress — RC1's in_progress pass does not own it")
	row := s.rawTask(task.ID)
	s.Require().Nil(row.ClaimToken, "the lapse cleared the dead claim")
	s.Require().Nil(row.LeaseExp)
	s.Equal(1, s.countProjectEvents(p.ID, "reclaim"))
	s.Equal(attemptsAtEntry, row.Attempts, "persona lapses never touch attempts")

	// Backoff elapsed → the re-arm pass claims a FRESH persona worker.
	s.clearTaskBackoff(task.ID)
	s.sweep()
	row = s.rawTask(task.ID)
	s.Require().NotNil(row.ClaimToken, "the re-arm minted a fresh claim")
	s.Require().NotNil(row.LeaseExp)
	s.Require().Len(spawner.claims, 3, "a FRESH persona worker spawned")
	fresh := spawner.claims[2]
	require.NotNil(s.T(), fresh.Persona)
	s.Equal(reviewerRole.ID, fresh.Persona.RoleID)
	s.Equal(board.StageInReview, fresh.Stage)
	s.Equal(*row.ClaimToken, fresh.ClaimToken)
	s.Equal(attemptsAtEntry, row.Attempts)

	// Death #2: lapse → failure_count=2 → backoff cools → re-arm #2
	// (a fresh live claim to kill).
	s.expireLease(task.ID)
	s.sweep()
	s.clearTaskBackoff(task.ID)
	s.sweep()
	s.Require().NotNil(s.rawTask(task.ID).ClaimToken, "re-arm #2 minted a live claim")

	// Death #3: the failure ledger climbs to the attempts cap (3) —
	// the next re-arm escalates instead of spinning.
	s.expireLease(task.ID)
	s.sweep()
	s.clearTaskBackoff(task.ID)
	s.sweep()
	row = s.rawTask(task.ID)
	s.Equal(board.StageFailed, row.Stage, "000050: failure_count at the cap escalates to the terminus — rearm arbitrates the loop")
	require.NotNil(s.T(), row.PendingOrigin)
	s.Equal("escalated", *row.PendingOrigin)
	s.Require().Nil(row.ClaimToken)
}

// TestPersona_RearmUnderPureFlippedDefault — round-2 blocking finding
// #1: with ZERO stored config rows (the #1939 shipped default posture)
// the healing loop must still work — the re-arm pass may not gate on
// config-row existence (the default fires with none).
func (s *BoardSuite) TestPersona_RearmUnderPureFlippedDefault() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "pure-default", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	// ZERO config rows anywhere: clear the harness's isolation seed.
	_, err := s.pool.Exec(ctx, `DELETE FROM board_config_defaults WHERE user_id=$1`, testUser)
	s.Require().NoError(err)

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c.TaskID)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	s.Require().Len(spawner.claims, 2, "the flipped default fired the reviewer persona on entry")

	s.recon = board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
	)

	// The reviewer dies; the healing loop must converge with NO config
	// rows: lapse → mark → cooldown → re-arm → fresh reviewer.
	s.expireLease(task.ID)
	s.sweep()
	s.Require().Nil(s.rawTask(task.ID).ClaimToken, "the lapse marked the dead claim")
	s.clearTaskBackoff(task.ID)
	s.sweep()
	row := s.rawTask(task.ID)
	s.Require().NotNil(row.ClaimToken, "the re-arm fires under the pure default posture (no config rows)")
	s.Require().Len(spawner.claims, 3, "a fresh default-posture reviewer spawned")
	require.NotNil(s.T(), spawner.claims[2].Persona)
	s.Equal(reviewerRole.ID, spawner.claims[2].Persona.RoleID)
}

// TestPersona_PausedRowRefusesRearm — round-2 blocking finding #3: the
// re-arm is a claim mint and respects #1747 (pause gates claiming and
// claim mints): a paused task's lapsed persona claim heals (the clear
// is reclaim-class, rc1 parity) but NO fresh persona worker is minted
// or spawned until resume.
func (s *BoardSuite) TestPersona_PausedRowRefusesRearm() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "paused", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})
	s.recon = board.NewReconciler(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithPRDriftSource(s.drift),
		board.WithPendingInputSource(s.pending),
		board.WithFailpoint(s.fps.fp),
		board.WithRoleDirectory(personaRoleDirectory()),
	)

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	s.Require().Len(spawner.claims, 2)

	// Pause, then the reviewer's lease lapses.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET paused=true WHERE id=$1`, task.ID)
	s.Require().NoError(err)
	s.expireLease(task.ID)
	s.sweep()
	s.clearTaskBackoff(task.ID)
	s.sweep()
	row := s.rawTask(task.ID)
	s.Require().Nil(row.ClaimToken, "the healing clear is reclaim-class (rc1 parity) and stays legal on a paused row")
	s.Require().Len(spawner.claims, 2, "NO fresh persona worker while paused — pause gates claim mints (#1747)")

	// Resume converges: the next sweep re-arms the fresh reviewer.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET paused=false WHERE id=$1`, task.ID)
	s.Require().NoError(err)
	s.sweep()
	s.Require().NotNil(s.rawTask(task.ID).ClaimToken, "resume converges — the re-arm mints the fresh persona claim")
	s.Require().Len(spawner.claims, 3, "the fresh persona worker spawns after resume")
	require.NotNil(s.T(), spawner.claims[2].Persona)
}

// TestPersona_HeartbeatOnReviewClaim — the persona worker renews under
// the SAME token + evidence rules (liveness = new progress evidence);
// an UNCLAIMED in_review row still refuses heartbeats (today's
// semantics for no-persona rows).
func (s *BoardSuite) TestPersona_HeartbeatOnReviewClaim() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "hb", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	row := s.rawTask(task.ID)
	reviewerToken := *row.ClaimToken

	// Item 6: the reviewer heartbeat is ADVISORY on in_review — the
	// nudge ladder observes/nudges in_progress rows only, so no nudge
	// slot ever arms here (the recorded consequence: reviewer claims
	// keep the 45m window + the re-arm pass; reviewer-side nudge
	// machinery is out of scope for this branch).
	hb, err := svc.Heartbeat(ctx, s.agent("sess", reviewerToken), "", task.ShortID, time.Now().Add(2*time.Second))
	s.Require().NoError(err)
	s.False(hb.Extended, "no nudge on an in_review claim — the periodic discipline is dead")
	s.NotEmpty(hb.Reason, "the advisory shape names why")

	// The WRONG token refuses.
	_, err = svc.Heartbeat(ctx, s.agent("sess", "wrong-token"), "", task.ShortID, time.Now())
	s.Require().Error(err)

	// An UNCLAIMED in_review row (the explicit opt-out) still refuses.
	ws2 := s.seedWorkspace()
	p2 := s.seedProject(ws2, 2)
	e2 := s.seedEpic(p2, board.EpicActive)
	t2 := s.seedTask(e2, "hb-nocfg", nil, false)
	svc2 := board.NewService(s.pool, s.cfg, board.WithWorkerSpawner((&claimCapture{}).Spawn))
	s.setStagePersonas(svc2, p2, map[string]board.PersonaConfig{}) // opt-out: unclaimed in_review
	c2, err := svc2.ClaimNext(ctx, "w2-"+ws2, ws2)
	s.Require().NoError(err)
	_, err = svc2.MoveStage(ctx, s.agent(c2.Assignee, c2.ClaimToken), "", c2.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	_, err = svc2.Heartbeat(ctx, s.agent("sess", c2.ClaimToken), "", t2.ShortID, time.Now())
	s.Require().Error(err, "an unclaimed in_review row holds no live claim")
	s.Require().Nil(s.rawTask(t2.ID).ClaimToken)
}

// TestPersona_ImplementerPersonaRidesGrant — an arbitrary in_progress
// persona (config-driven, nothing reviewer-specific) rides the EXISTING
// grant spawn's charter.
func (s *BoardSuite) TestPersona_ImplementerPersonaRidesGrant() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedTask(e, "impl-persona", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_progress": {RoleID: buildRole.ID}})

	_, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Len(spawner.claims, 1)
	require.NotNil(s.T(), spawner.claims[0].Persona, "the grant's charter carries the implementer persona")
	s.Equal(buildRole.ID, spawner.claims[0].Persona.RoleID)
	s.Equal(board.StageInProgress, spawner.claims[0].Stage)
}

// TestPersona_BounceAfterPersonaClaim — a fail verdict on a
// persona-claimed in_review row rides the EXISTING bounce: the mint
// preserved the recorded identity (the never-token-less rule), and the
// bounced implementer's spawn re-enters in_progress (with the
// configured implementer persona, when there is one).
func (s *BoardSuite) TestPersona_BounceAfterPersonaClaim() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "bounce", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{
		"in_review":   {RoleID: "reviewer"},
		"in_progress": {RoleID: buildRole.ID},
	})

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)
	s.Require().Len(spawner.claims, 2)

	out, v, err := svc.RecordVerdict(ctx, s.owner(), "", c.ShortID, board.VerdictInput{
		Verdict:  board.VerdictFail,
		Reviewer: "rev-persona",
		Findings: []board.VerdictFinding{{Severity: board.SeverityMajor, Pointer: "criterion 0: no evidence"}},
	}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied)
	s.Equal(board.StageInProgress, out.Stage)

	s.Require().Len(spawner.claims, 3, "the bounce's fresh implementer spawned")
	bounced := spawner.claims[2]
	s.Equal(board.StageInProgress, bounced.Stage)
	require.NotNil(s.T(), bounced.Persona)
	s.Equal(buildRole.ID, bounced.Persona.RoleID)
	require.NotEmpty(s.T(), bounced.VerdictChain, "the bounced implementer sees the verdict chain")

	// The persona review round's claim is consumed by the bounce.
	row := s.rawTask(task.ID)
	s.Require().NotNil(row.ClaimToken)
	s.Equal(*row.ClaimToken, bounced.ClaimToken)
}

// TestPersona_ApproveDoneOnPersonaClaim — the round-1 review's missing
// arm: an approve verdict on a persona-claimed in_review row rides the
// existing →done clear (persona claim consumed: token+lease NULL, the
// Done guard applies regardless of the claim).
func (s *BoardSuite) TestPersona_ApproveDoneOnPersonaClaim() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "approve", nil, true) // criteria pre-met for the Done guard

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithRoleDirectory(personaRoleDirectory()))
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{"in_review": {RoleID: "reviewer"}})

	c, err := svc.ClaimNext(ctx, "w-"+ws, ws)
	s.Require().NoError(err)
	_, err = svc.MoveStage(ctx, s.agent(c.Assignee, c.ClaimToken), "", c.ShortID, board.StageInReview, "https://example.org/evidence", "")
	s.Require().NoError(err)
	s.Require().NotNil(s.rawTask(task.ID).ClaimToken, "the reviewer holds the persona claim")

	out, v, err := svc.RecordVerdict(ctx, s.owner(), "", c.ShortID, board.VerdictInput{
		Verdict:     board.VerdictApprove,
		Reviewer:    "rev-approve",
		EvidenceURL: "https://example.org/evidence",
	}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied)
	s.Equal(board.StageDone, out.Stage)

	row := s.rawTask(task.ID)
	s.Require().Nil(row.ClaimToken, "the approve consumes the persona claim (token cleared)")
	s.Require().Nil(row.LeaseExp)
	s.Equal(1, row.Attempts, "one worker grant; the persona mint and the verdict never touch attempts")
}

// TestReview_1832_VerdictChainRidesNextClaim — the absorbed suite's
// verdict-chain pin (unchanged semantics: the chain rides EVERY spawn
// — the fresh claim, the fail-bounce's re-arm, the post-lapse
// re-claim).
func (s *BoardSuite) TestReview_1832_VerdictChainRidesNextClaim() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	task := s.seedTask(e, "chain", nil, false)

	spawner := &claimCapture{}
	svc := board.NewService(s.pool, s.cfg, board.WithWorkerSpawner(spawner.Spawn))
	// Explicit opt-out: isolate the CHAIN semantics from the #1939
	// flipped floor (whose default reviewer spawn would shift the
	// spawn indices this test pins).
	s.setStagePersonas(svc, p, map[string]board.PersonaConfig{})

	// Round 1: fresh claim — no verdicts yet.
	c1, err := svc.ClaimNext(ctx, "w1-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c1.TaskID)
	_, err = svc.MoveStage(ctx, s.agent(c1.Assignee, c1.ClaimToken), "", c1.ShortID, board.StageInReview, "", "")
	s.Require().NoError(err)

	// Fail verdict: findings land in the chain; the task bounces
	// in_progress (attempts unchanged — B1's pin).
	out, v, err := svc.RecordVerdict(ctx, s.owner(), "", c1.ShortID, board.VerdictInput{
		Verdict:  board.VerdictFail,
		Reviewer: "rev-chain",
		Findings: []board.VerdictFinding{{Severity: board.SeverityMajor, Pointer: "criterion 0: no evidence"}},
	}, "")
	s.Require().NoError(err)
	s.Require().True(v.Applied)
	s.Equal(board.StageInProgress, out.Stage)

	// Round 2: the bounced row's lease lapses; the sweep's #1813 path
	// returns it to backlog with a failure backoff (a lapsed lease IS a
	// failure event); the cooldown is cleared so the row re-enters the
	// claimable set NOW — then a FRESH claimant spawns, and its charter
	// carries the verdict chain (iteration history).
	s.expireLease(task.ID)
	s.sweep()
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET cooldown_until=NULL, attempts=0, last_attempt_failed=false WHERE id=$1`, task.ID)
	s.Require().NoError(err)
	c2, err := svc.ClaimNext(ctx, "w2-"+ws, ws)
	s.Require().NoError(err)
	s.Require().Equal(task.ID, c2.TaskID)
	// THREE spawns: the fresh claim, the fail-bounce's re-arm (a new
	// claim minted for the recorded assignee — spawn #2), and the
	// post-lapse re-claim (the fresh claimant — spawn #3, whose charter
	// carries the chain).
	require.Len(s.T(), spawner.claims, 3, "spawns: fresh + bounce re-arm + re-claim")
	third := spawner.claims[2]
	require.NotEmpty(s.T(), third.VerdictChain, "the next claimant sees prior verdicts")
	s.Equal(board.VerdictFail, third.VerdictChain[0].Verdict)
	s.Equal("rev-chain", third.VerdictChain[0].Reviewer)
	require.Len(s.T(), third.VerdictChain[0].Findings, 1)
	// And the FIRST claim carried nothing (no verdicts existed); the
	// bounce re-arm's charter carries the chain too (the bounced
	// assignee is the first to see the findings).
	require.Empty(s.T(), spawner.claims[0].VerdictChain)
	require.NotEmpty(s.T(), spawner.claims[1].VerdictChain, "the bounce re-arm's charter embeds the verdict chain")
}
