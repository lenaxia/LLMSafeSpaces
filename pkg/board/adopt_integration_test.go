// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// adopt_integration_test.go — design 0078 §3–§7 (issue #2309): the
// adoption verb's born-red pins. Adoption rebinds an ORPHANED project
// (source workspace soft-deleted) into a live workspace the caller
// owns — the #1747 amendment's ONE legal retarget path. The guards,
// the C2 claim posture, the audit event, the TOCTOU serialization, and
// the engine re-homing proof are pinned here against the real
// Postgres arbitration (the PG harness; skips without
// TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// adoptSuspendFixture scripts the suspended-source consult's fixture
// host (design 0078 §3 state table: suspended ≠ deleted — the DB row
// still exists, so the workspace is NOT adoptable; the consult only
// flavors the refusal's message). Positive evidence only, mirroring
// the engine's own consult hygiene.
type adoptSuspendFixture struct {
	set map[string]bool
}

func (f *adoptSuspendFixture) SuspendedWorkspaces(_ context.Context) map[string]bool {
	if f == nil || f.set == nil {
		return nil
	}
	return f.set
}

// deleteWorkspaceRow is the soft-delete the production path performs
// (MarkWorkspaceDeleted's one-UPDATE shape): the row survives, the pod
// is gone — the orphan's source state. No board rows are touched (the
// deletion path's proven posture, design 0078 §1/§6).
func (s *BoardSuite) deleteWorkspaceRow(wsID string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE workspaces SET deleted_at=now() WHERE id=$1 AND deleted_at IS NULL`, wsID)
	s.Require().NoError(err)
}

// seedForeignUserAndWorkspace mints a second tenant (user + live
// workspace) for the cross-user pins.
func (s *BoardSuite) seedForeignUserAndWorkspace() (string, string) {
	uid := "foreign-user-" + uuid.NewString()[:8]
	_, err := s.pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1::text, $1::text, $2::text, 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, uid, uid+"@board-adopt-foreign.test")
	s.Require().NoError(err, "foreign users row must exist (FK target)")
	ws := uuid.New().String()
	_, err = s.pool.Exec(context.Background(),
		`INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		 VALUES ($1, $2, $3, 'default', now(), now())`, ws, uid, "ws-foreign-"+ws[:8])
	s.Require().NoError(err)
	return uid, ws
}

// foreignActor is user B's REST actor (the cross-user pins' caller).
func foreignActor(userID string) board.Actor {
	return board.Actor{Kind: board.ActorUser, UserID: userID, Surface: board.SurfaceREST}
}

// adoptEventPayload returns the single adopt_project event's payload
// (assertions key on the from/to pair + cleared_claims).
func (s *BoardSuite) adoptEventPayload() map[string]any {
	var raw []byte
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT payload FROM board_events WHERE action='adopt_project'`).Scan(&raw),
		"exactly one adopt_project event is expected at this point")
	var m map[string]any
	s.Require().NoError(json.Unmarshal(raw, &m))
	return m
}

// projectTarget reads the authoritative target_workspace_id off the row.
func (s *BoardSuite) projectTarget(projectID string) string {
	var tgt *string
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT target_workspace_id FROM projects WHERE id=$1`, projectID).Scan(&tgt))
	if tgt == nil {
		return ""
	}
	return *tgt
}

// KILL-TEST adopt-1 (design 0078 §9 pin 4, arm 1 — the acceptance
// criterion's born-red core): adoption of a project whose source
// workspace still EXISTS is refused with a loud, actionable error —
// live boards are not adoptable (a live adoption would be a
// cross-workspace hijack). Nothing changes on refusal: the binding
// stays, no audit event lands.
func (s *BoardSuite) TestAdopt_LiveSourceRefused() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)

	_, err := s.svc.AdoptProject(context.Background(), s.owner(), p.ID, s.seedWorkspace(), "")
	s.Require().Error(err)
	var ge *board.GuardError
	require.ErrorAs(s.T(), err, &ge)
	s.Equal(board.GuardWorkspaceBinding, ge.Code)
	s.Contains(ge.Detail, "the source workspace still exists",
		"the refusal names the state, loudly")
	s.Contains(ge.Detail, "ruling #1747 amended 2026-12-13",
		"the amended ruling is cited where every ruling-carrying guard cites it")

	// Nothing changed: the binding holds, the audit trail is silent.
	s.Equal(ws, s.projectTarget(p.ID), "a refused adoption never rebinds")
	s.Equal(0, s.countEvents("adopt_project"), "refusal mints no audit event")
}

// KILL-TEST adopt-2 (pin 4, arm 2): a SUSPENDED source workspace still
// exists (the DB row is live; suspension is CRD-phase truth) — the
// refusal stays, and the message names the suspension so the caller
// knows the two ways out (activate or delete first).
func (s *BoardSuite) TestAdopt_SuspendedSourceDistinctMessage() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)

	svc := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(s.spawner.Spawn),
		board.WithWorkerAborter(s.aborter.Abort),
		board.WithSuspendSource(&adoptSuspendFixture{set: map[string]bool{ws: true}}),
	)
	_, err := svc.AdoptProject(context.Background(), s.owner(), p.ID, s.seedWorkspace(), "")
	s.Require().Error(err)
	var ge *board.GuardError
	require.ErrorAs(s.T(), err, &ge)
	s.Equal(board.GuardWorkspaceBinding, ge.Code)
	s.Contains(ge.Detail, "the source workspace still exists", "the guard's predicate stays the DB row")
	s.Contains(ge.Detail, "the workspace is suspended — activate or delete it first",
		"the suspension is named, not conflated with deletion")
}

// KILL-TEST adopt-3 (pin 5 — the acceptance criterion's happy path):
// adoption of an ORPHAN (source workspace deleted) rebinds the project
// into the adopting workspace; epics/stories become claimable THERE
// (claimOnce binds the adopting workspace — the engine predicates key
// on the row's current target_workspace_id, zero engine changes).
// Config, epics, tasks, cooldowns, slots: everything carries, nothing
// resets (design 0078 §6–§7).
func (s *BoardSuite) TestAdopt_OrphanRebindsAndServes() {
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	e := s.seedEpic(p, board.EpicActive)
	story := s.seedTask(e, "imported-story", nil, false)

	// §7 carry-everything arms: a project config override (project-keyed,
	// 000042) and a task cooldown (mid-backoff) must survive verbatim.
	_, err := s.pool.Exec(context.Background(),
		`INSERT INTO board_project_config_overrides (project_id, key, value) VALUES ($1, 'reviewColumn', '"in-review"'::jsonb)
		 ON CONFLICT (project_id, key) DO UPDATE SET value=EXCLUDED.value`, p.ID)
	s.Require().NoError(err)
	_, err = s.pool.Exec(context.Background(),
		`UPDATE tasks SET cooldown_until=now()+interval '1 hour' WHERE id=$1`, story.ID)
	s.Require().NoError(err)
	var cooldownBefore time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT cooldown_until FROM tasks WHERE id=$1`, story.ID).Scan(&cooldownBefore))

	s.deleteWorkspaceRow(wsSource)

	adopted, err := s.svc.AdoptProject(context.Background(), s.owner(), p.ID, wsDest, "adopt-req-1")
	s.Require().NoError(err)
	s.Equal(wsDest, adopted.TargetWorkspaceID, "the rebind is the verb's whole write")
	s.Equal(wsDest, s.projectTarget(p.ID), "the row is authoritative")

	// §7: config carries — the override row is untouched.
	var overrides int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_project_config_overrides WHERE project_id=$1 AND key='reviewColumn'`, p.ID).Scan(&overrides))
	s.Equal(1, overrides, "project-keyed config carries verbatim (reset nothing)")

	// §6: the mid-backoff cooldown carries (an orphan keeps its backoff).
	var cooldownAfter time.Time
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT cooldown_until FROM tasks WHERE id=$1`, story.ID).Scan(&cooldownAfter))
	s.True(cooldownAfter.After(time.Now()), "the cooldown survives")
	s.True(cooldownAfter.Equal(cooldownBefore), "the cooldown is untouched, not reset")

	// The audit event: from/to pair + actor, exactly one.
	s.Equal(1, s.countEvents("adopt_project"))
	payload := s.adoptEventPayload()
	s.Equal(wsSource, payload["from_workspace_id"], "the audit records the before")
	s.Equal(wsDest, payload["to_workspace_id"], "…and the after")
	s.Equal(float64(0), payload["cleared_claims"], "no claims existed to clear")

	// Idempotent replay (same request_id): the original outcome again —
	// the (project_id, id) PK replay, never a duplicate event.
	replayed, err := s.svc.AdoptProject(context.Background(), s.owner(), p.ID, wsDest, "adopt-req-1")
	s.Require().NoError(err)
	s.Equal(wsDest, replayed.TargetWorkspaceID)
	s.Equal(1, s.countEvents("adopt_project"), "a replayed request_id mints no second event")

	// The cooldown carried — it THROTTLES: the story is not claimable
	// until it clears (the mid-backoff orphan keeps its backoff in the
	// adopting workspace, exactly the design's intent). Clear it to let
	// the claim leg run.
	_, err = s.pool.Exec(context.Background(),
		`UPDATE tasks SET cooldown_until=NULL WHERE id=$1`, story.ID)
	s.Require().NoError(err)

	// The engine proof (eligibleProjectsSQL evidence): the adopted
	// project's backlog story is claimable in the ADOPTING workspace,
	// and the claim binds THERE (claimOnce, engine.go:423-439).
	c := s.claimWith(s.svc, wsDest)
	s.Equal(story.ID, c.TaskID, "the imported backlog story is served")
	s.Equal(p.ID, c.ProjectID)
	s.Equal(wsDest, c.WorkspaceID, "claimOnce binds the adopting workspace")

	// Post-adoption, re-adoption is refused: the project's source is NOW
	// the adopting workspace — live, therefore not adoptable (the guard
	// reads the row's CURRENT target). A board can never be re-hijacked
	// through the adoption verb itself.
	_, err = s.svc.AdoptProject(context.Background(), s.owner(), p.ID, wsSource, "")
	s.Require().Error(err)
	var ge *board.GuardError
	require.ErrorAs(s.T(), err, &ge)
	s.Equal(board.GuardWorkspaceBinding, ge.Code)
	s.Contains(ge.Detail, "the source workspace still exists")
}

// KILL-TEST adopt-4 (pin 3 — ownership): a project the caller does not
// own is INVISIBLE, not merely refused — the plain 404 a miss renders
// (the resolveProject perimeter), no did-you-mean across users, no
// existence disclosure, no audit event.
func (s *BoardSuite) TestAdopt_ForeignProjectPlain404() {
	wsA := s.seedWorkspace()
	foreignUID, wsB := s.seedForeignUserAndWorkspace()
	actorB := foreignActor(foreignUID)
	pB, err := s.svc.CreateProject(context.Background(), actorB,
		board.ProjectInput{Name: "foreign-orphan", TargetWorkspaceID: wsB, Tags: []string{}}, "")
	s.Require().NoError(err)
	s.deleteWorkspaceRow(wsB) // B's orphan — adoptable for B, invisible to A

	_, err = s.svc.AdoptProject(context.Background(), s.owner(), pB.ID, wsA, "")
	s.Require().Error(err)
	var nfe *board.NotFoundError
	require.ErrorAs(s.T(), err, &nfe)
	s.Empty(nfe.Suggestions, "no did-you-mean across the ownership boundary")
	s.NotContains(nfe.Error(), pB.ShortID, "the foreign row's identity is never disclosed")
	s.Equal(0, s.countEvents("adopt_project"), "a 404 mints no audit event")

	// Contrast: B adopts their own orphan — the state was adoptable; the
	// refusal was the perimeter, not the row.
	_, err = s.svc.AdoptProject(context.Background(), actorB, pB.ID, s.seedWorkspaceFor(foreignUID), "")
	s.Require().NoError(err, "the owner can adopt their own orphan")
}

// KILL-TEST adopt-5 (pin 5's destination arm): the destination must be
// a LIVE workspace the caller owns — foreign, deleted, and
// nonexistent destinations all refuse with the same guard.
func (s *BoardSuite) TestAdopt_ForeignDestinationRefused() {
	wsSource := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	s.deleteWorkspaceRow(wsSource)

	_, wsB := s.seedForeignUserAndWorkspace()
	ownDeleted := s.seedWorkspaceFor(testUser)
	s.deleteWorkspaceRow(ownDeleted)
	nonexistent := uuid.NewString()

	for name, dest := range map[string]string{
		"foreign-live": wsB,
		"own-deleted":  ownDeleted,
		"nonexistent":  nonexistent,
	} {
		_, err := s.svc.AdoptProject(context.Background(), s.owner(), p.ID, dest, "")
		s.Require().Error(err, "destination %q must refuse", name)
		var ge *board.GuardError
		require.ErrorAs(s.T(), err, &ge)
		s.Equal(board.GuardWorkspaceBinding, ge.Code, "destination %q: the binding guard", name)
		s.Contains(ge.Detail, "destination must be a live workspace you own", "destination %q", name)
	}
	s.Equal(wsSource, s.projectTarget(p.ID), "a refused destination never rebinds")
	s.Equal(0, s.countEvents("adopt_project"))
}

// KILL-TEST adopt-6: a project with NO target workspace refuses
// (strict — no production path mints it; the verb rebinds a target,
// so a targetless row is out of its domain).
func (s *BoardSuite) TestAdopt_NoTargetWorkspaceRefused() {
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 4)
	dest := s.seedWorkspace()
	_, err := s.pool.Exec(context.Background(),
		`UPDATE projects SET target_workspace_id=NULL WHERE id=$1`, p.ID)
	s.Require().NoError(err)

	_, err = s.svc.AdoptProject(context.Background(), s.owner(), p.ID, dest, "")
	s.Require().Error(err)
	var ge *board.GuardError
	require.ErrorAs(s.T(), err, &ge)
	s.Equal(board.GuardWorkspaceBinding, ge.Code)
	s.Contains(ge.Detail, "project has no target workspace")
}

// KILL-TEST adopt-7 (C2, the live arm): adoption refuses while an
// UNexpired claim is in flight — the delete_epic guard's precedent,
// naming the rows by short id. The refused adoption leaves the claim
// and the binding untouched.
func (s *BoardSuite) TestAdopt_UnexpiredClaimRefused() {
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	e := s.seedEpic(p, board.EpicActive)
	story := s.seedTask(e, "claimed-live", nil, false)

	// A long lease for a stable unexpired window (the suite default is
	// 200ms — this pin needs a claim that outlives the assertions).
	cfg := s.cfg
	cfg.LeaseDuration = 30 * time.Second
	svc := board.NewService(s.pool, cfg, board.WithWorkerSpawner(s.spawner.Spawn))
	c := s.claimWith(svc, wsSource)
	s.Equal(story.ID, c.TaskID)
	s.deleteWorkspaceRow(wsSource) // the orphan state; the LIVE claim is the guard under test

	_, err := svc.AdoptProject(context.Background(), s.owner(), p.ID, wsDest, "")
	s.Require().Error(err)
	var ge *board.GuardError
	require.ErrorAs(s.T(), err, &ge)
	s.Equal(board.GuardClaimLive, ge.Code)
	s.Contains(ge.Detail, story.ShortID, "the refusal names the live rows by short id")

	// The refused adoption is a full no-op: claim intact, binding
	// intact, no audit event.
	row := s.reloadTask(story.ID)
	s.Equal(board.StageInProgress, row.Stage)
	s.NotEmpty(row.ClaimToken)
	s.Equal(wsSource, s.projectTarget(p.ID))
	s.Equal(0, s.countEvents("adopt_project"))
}

// KILL-TEST adopt-8 (C2, the expired arm): EXPIRED claims are
// force-cleared IN the adoption transaction — stage→backlog,
// claim_token/assignee NULL, attempts UNCHANGED, NO failure overlay
// (the S5 depose philosophy: the workspace's deletion is not the
// worker's failure) — and the count rides the event payload.
func (s *BoardSuite) TestAdopt_ExpiredClaimForceCleared() {
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	e := s.seedEpic(p, board.EpicActive)
	story := s.seedTask(e, "claimed-expired", nil, false)

	c := s.claimWith(s.svc, wsSource)
	s.Equal(story.ID, c.TaskID)
	var attemptsBefore int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT attempts FROM tasks WHERE id=$1`, story.ID).Scan(&attemptsBefore))
	s.Require().Positive(attemptsBefore, "the claim incremented attempts (the engine's one increment site)")

	// Prove the claim dead: the source pod is gone, the lease lapses.
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, story.ID)
	s.Require().NoError(err)
	s.deleteWorkspaceRow(wsSource) // the orphan state; the EXPIRED claim is what must clear

	_, err = s.svc.AdoptProject(context.Background(), s.owner(), p.ID, wsDest, "adopt-req-expired")
	s.Require().NoError(err, "an expired claim does not block adoption — it is force-cleared")

	row := s.reloadTask(story.ID)
	s.Equal(board.StageBacklog, row.Stage, "the expired claim's row returns to backlog")
	s.Empty(row.ClaimToken, "the dead claim token is cleared")
	s.Empty(row.AssigneeSession, "the dead assignee is cleared")
	var attemptsAfter int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT attempts FROM tasks WHERE id=$1`, story.ID).Scan(&attemptsAfter))
	s.Equal(attemptsBefore, attemptsAfter, "attempts are UNCHANGED — no failure overlay")

	var failureRows int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND (action LIKE 'fail%' OR action LIKE 'exhaust%')`,
		story.ID).Scan(&failureRows))
	s.Equal(0, failureRows, "no failure event minted — the workspace's deletion is not the worker's failure")

	payload := s.adoptEventPayload()
	s.Equal(float64(1), payload["cleared_claims"], "the clear count rides the audit payload")

	// The cleared story is claimable in the adopting workspace.
	c2 := s.claimWith(s.svc, wsDest)
	s.Equal(story.ID, c2.TaskID)
	s.Equal(wsDest, c2.WorkspaceID)
}

// KILL-TEST adopt-8b (C2's expired arm, the full release —
// tsk-solvent-hammer-upholds): the force-clear is the shared
// claimReleaseSQL, not a three-column subset. A dead claim that carried
// an event-wait, a persona provenance stamp, an armed nudge and an
// attempts-increment flag leaves an unclaimed backlog row with every
// claim-episode column NULL (the pre-fix write left the lease, the
// wait, the persona and the nudge on the row) and stage_entered_at
// stamped by the move.
func (s *BoardSuite) TestAdopt_ExpiredClaimReleasesEveryClaimColumn() {
	ctx := context.Background()
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	e := s.seedEpic(p, board.EpicActive)
	story := s.seedTask(e, "claimed-expired-dressed", nil, false)

	c := s.claimWith(s.svc, wsSource)
	s.Equal(story.ID, c.TaskID)
	var attemptsBefore int
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT attempts FROM tasks WHERE id=$1`, story.ID).Scan(&attemptsBefore))

	// Dress the dead claim with every episode column a release owns.
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET lease_expires_at=now()-interval '1 second',
			wait_on='event', wait_reason='PR 1 merge',
			claim_persona='reviewer', claim_incremented_attempts=true,
			nudge_id='nudge-dead', nudged_at=now()-interval '1 minute', last_heartbeat_at=now()-interval '2 minutes',
			busy_renews=2, no_advance_renews=1, implementer_session='ses-dead-implementer',
			stage_entered_at=now()-interval '1 hour'
		WHERE id=$1`, story.ID)
	s.Require().NoError(err)
	s.deleteWorkspaceRow(wsSource)

	_, err = s.svc.AdoptProject(ctx, s.owner(), p.ID, wsDest, "adopt-req-expired-dressed")
	s.Require().NoError(err)

	var (
		stage                                              string
		token, lease, assignee, implementer, persona       *string
		waitOn, waitReason, nudgeID, nudgedAt, heartbeatAt *string
		incremented                                        bool
		busy, noAdvance, attempts                          int
		enteredRecently                                    bool
	)
	s.Require().NoError(s.pool.QueryRow(ctx, `
		SELECT stage, claim_token::text, lease_expires_at::text, assignee_session, implementer_session, claim_persona,
			wait_on, wait_reason, nudge_id, nudged_at::text, last_heartbeat_at::text,
			claim_incremented_attempts, busy_renews, no_advance_renews, attempts,
			stage_entered_at > now()-interval '1 minute'
		FROM tasks WHERE id=$1`, story.ID).Scan(&stage, &token, &lease, &assignee, &implementer, &persona,
		&waitOn, &waitReason, &nudgeID, &nudgedAt, &heartbeatAt,
		&incremented, &busy, &noAdvance, &attempts, &enteredRecently))
	s.Equal(board.StageBacklog, stage)
	s.Nil(token, "claim_token cleared")
	s.Nil(lease, "lease_expires_at cleared — an unclaimed row carries no lease")
	s.Nil(assignee, "assignee_session cleared")
	s.Nil(implementer, "implementer_session cleared (backlog: no review affinity to keep)")
	s.Nil(persona, "claim_persona cleared — every token-clearing write NULLs it")
	s.Nil(waitOn, "wait_on cleared — an event-wait never survives onto an unclaimed row")
	s.Nil(waitReason, "wait_reason cleared")
	s.Nil(nudgeID, "nudge_id cleared")
	s.Nil(nudgedAt, "nudged_at cleared")
	s.Nil(heartbeatAt, "last_heartbeat_at cleared")
	s.False(incremented, "claim_incremented_attempts reset")
	s.Zero(busy)
	s.Zero(noAdvance)
	s.Equal(attemptsBefore, attempts, "attempts UNCHANGED — still no failure overlay")
	s.True(enteredRecently, "stage_entered_at stamped by the move to backlog")
	s.Equal(float64(1), s.adoptEventPayload()["cleared_claims"])
}

// KILL-TEST adopt-7b (C2, the reviewer arm — tsk-solvent-hammer-upholds):
// design 0078 §C2 refuses ANY unexpired claim. An in_review row carrying
// a live reviewer-persona claim refuses adoption (GuardClaimLive, the
// row named) exactly as a live in_progress claim does — the pre-fix
// guard only looked at in_progress and adopted straight past it.
func (s *BoardSuite) TestAdopt_LiveReviewerClaimRefused() {
	ctx := context.Background()
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	e := s.seedEpic(p, board.EpicActive)
	story := s.seedTask(e, "under-review-live", nil, false)
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET stage='in_review', stage_entered_at=now(),
			claim_token=gen_random_uuid(), lease_expires_at=now()+interval '1 hour',
			claim_persona='reviewer', assignee_session='ses-reviewer', implementer_session='ses-implementer'
		WHERE id=$1`, story.ID)
	s.Require().NoError(err)
	s.deleteWorkspaceRow(wsSource)

	_, err = s.svc.AdoptProject(ctx, s.owner(), p.ID, wsDest, "")
	s.Require().Error(err)
	var ge *board.GuardError
	require.ErrorAs(s.T(), err, &ge)
	s.Equal(board.GuardClaimLive, ge.Code)
	s.Contains(ge.Detail, story.ShortID, "the refusal names the live reviewer row by short id")

	row := s.reloadTask(story.ID)
	s.Equal(board.StageInReview, row.Stage)
	s.NotEmpty(row.ClaimToken, "the refused adoption is a no-op: the reviewer claim is intact")
	s.Equal(wsSource, s.projectTarget(p.ID))
	s.Equal(0, s.countEvents("adopt_project"))
}

// KILL-TEST adopt-8c (C2's expired arm on in_review): a DEAD reviewer
// claim clears in place — the row stays in_review UNCLAIMED (the
// reconciler's unclaimed-in_review pass re-mints the reviewer) with the
// implementer kept (the bounce's affinity input), and counts as cleared.
func (s *BoardSuite) TestAdopt_ExpiredReviewerClaimClearedInPlace() {
	ctx := context.Background()
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	e := s.seedEpic(p, board.EpicActive)
	story := s.seedTask(e, "under-review-dead", nil, false)
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET stage='in_review', stage_entered_at=now(),
			claim_token=gen_random_uuid(), lease_expires_at=now()-interval '1 second',
			claim_persona='reviewer', assignee_session='ses-reviewer', implementer_session='ses-implementer',
			nudge_id='nudge-dead', nudged_at=now()
		WHERE id=$1`, story.ID)
	s.Require().NoError(err)
	s.deleteWorkspaceRow(wsSource)

	_, err = s.svc.AdoptProject(ctx, s.owner(), p.ID, wsDest, "")
	s.Require().NoError(err)

	var stage string
	var token, lease, persona, assignee, implementer, nudgeID *string
	s.Require().NoError(s.pool.QueryRow(ctx, `
		SELECT stage, claim_token::text, lease_expires_at::text, claim_persona, assignee_session, implementer_session, nudge_id
		FROM tasks WHERE id=$1`, story.ID).Scan(&stage, &token, &lease, &persona, &assignee, &implementer, &nudgeID))
	s.Equal(board.StageInReview, stage, "a dead reviewer claim does not move the row")
	s.Nil(token)
	s.Nil(lease)
	s.Nil(persona)
	s.Nil(assignee)
	s.Nil(nudgeID)
	s.Require().NotNil(implementer, "implementer_session kept — the bounce's re-dispatch target")
	s.Equal("ses-implementer", *implementer)
	s.Equal(float64(1), s.adoptEventPayload()["cleared_claims"])
}

// KILL-TEST adopt-8d (C2's expired arm, the human-wait carve-out): a
// pending_input row keeps its token by design (000050) — its exits are
// the manager moves — so an expired-lease flagged row carries through
// adoption untouched and is not counted as cleared. The pre-fix write
// moved it to backlog with pending_input still true.
func (s *BoardSuite) TestAdopt_PendingInputRowCarriesThrough() {
	ctx := context.Background()
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	e := s.seedEpic(p, board.EpicActive)
	story := s.seedTask(e, "flagged-expired", nil, false)

	c := s.claimWith(s.svc, wsSource)
	s.Equal(story.ID, c.TaskID)
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET lease_expires_at=now()-interval '1 second',
			pending_input=true, pending_origin='worker',
			wait_on='user', wait_reason='which schema?'
		WHERE id=$1`, story.ID)
	s.Require().NoError(err)
	s.deleteWorkspaceRow(wsSource)

	_, err = s.svc.AdoptProject(ctx, s.owner(), p.ID, wsDest, "adopt-req-flagged")
	s.Require().NoError(err)

	var (
		stage         string
		token, waitOn *string
		origin        *string
		pending       bool
	)
	s.Require().NoError(s.pool.QueryRow(ctx, `
		SELECT stage, claim_token::text, pending_input, pending_origin, wait_on
		FROM tasks WHERE id=$1`, story.ID).Scan(&stage, &token, &pending, &origin, &waitOn))
	s.Equal(board.StageInProgress, stage, "a human-wait row is not requeued by adoption")
	s.Require().NotNil(token, "the flagged row keeps its token (000050)")
	s.Equal(c.ClaimToken, *token)
	s.True(pending, "pending_input untouched")
	s.Require().NotNil(origin)
	s.Equal("worker", *origin)
	s.Require().NotNil(waitOn)
	s.Equal("user", *waitOn)
	s.Equal(wsDest, s.projectTarget(p.ID), "adoption itself proceeds")
	s.Equal(float64(0), s.adoptEventPayload()["cleared_claims"])
}

// KILL-TEST adopt-9 (pin 6, the interleaving arm): the existence check
// and the rebind are SERIALIZED against the only concurrent
// deleted_at writer. While the workspace row is locked (the same row
// MarkWorkspaceDeleted's UPDATE takes), the adoption's guard CANNOT
// have read pre-deletion state: the adopt completes only after the
// concurrent delete commits, and then sees the deleted row and
// SUCCEEDS. A plain-SELECT guard (the mutation this pin kills) would
// have completed the rebind before the delete even committed.
func (s *BoardSuite) TestAdopt_DeleteDuringAdopt_SerializedByRowLock() {
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	s.seedEpic(p, board.EpicActive)

	ctx := context.Background()
	txOuter, err := s.pool.Begin(ctx)
	s.Require().NoError(err)
	defer func() { _ = txOuter.Rollback(ctx) }()
	// Hold the source workspace row — the writer side of the race.
	_, err = txOuter.Exec(ctx, `SELECT user_id, deleted_at FROM workspaces WHERE id=$1 FOR UPDATE`, wsSource)
	s.Require().NoError(err)

	type adoptResult struct {
		ws  string
		err error
	}
	done := make(chan adoptResult, 1)
	go func() {
		adopted, aerr := s.svc.AdoptProject(ctx, s.owner(), p.ID, wsDest, "")
		done <- adoptResult{ws: adoptedTarget(adopted), err: aerr}
	}()

	// Bounded watch: the adoption must NOT complete while the row lock
	// is held — the guard serializes behind it (a mutant with a plain
	// SELECT sails through here and fails the pin).
	select {
	case res := <-done:
		s.Require().NoError(res.err)
		s.FailNow("the adoption completed while the source workspace row was locked — "+
			"the FOR UPDATE serialization is broken (target after the fact: %s)", res.ws)
	case <-time.After(2 * time.Second):
		// Still blocked — the serialization holds. Proceed with the
		// concurrent delete (MarkWorkspaceDeleted's exact shape) and
		// commit; the adopt must then see the deleted row and succeed.
	}
	_, err = txOuter.Exec(ctx,
		`UPDATE workspaces SET deleted_at=now() WHERE id=$1 AND deleted_at IS NULL`, wsSource)
	s.Require().NoError(err)
	s.Require().NoError(txOuter.Commit(ctx))

	res := <-done // the adopt unblocks post-commit; no more waiting
	s.Require().NoError(res.err, "the locked delete committed first; the adopt reads the orphan state")
	s.Equal(wsDest, res.ws)
	s.Equal(1, s.countEvents("adopt_project"))
}

// adoptedTarget extracts the rebound workspace (nil-safe for the
// goroutine's error arm).
func adoptedTarget(p *board.Project) string {
	if p == nil {
		return ""
	}
	return p.TargetWorkspaceID
}

// KILL-TEST adopt-10 (pin 6, the atomicity arm): a FAILED adoption
// transaction leaves NO partial state — the rebind, the claim clear,
// and the audit marker are one commit (the .effect failpoint kills the
// tx after the effect; nothing lands).
func (s *BoardSuite) TestAdopt_TxFailureLeavesNoPartialState() {
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	e := s.seedEpic(p, board.EpicActive)
	story := s.seedTask(e, "mid-claim", nil, false)
	c := s.claimWith(s.svc, wsSource)
	s.Equal(story.ID, c.TaskID)
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, story.ID)
	s.Require().NoError(err)

	s.fps.armAt("adopt_project.effect", fmt.Errorf("injected crash at adopt_project.effect"))
	defer s.fps.disarm("adopt_project.effect")

	_, err = s.svc.AdoptProject(context.Background(), s.owner(), p.ID, wsDest, "")
	s.Require().Error(err, "the failpoint must fail the adoption transaction")

	s.Equal(wsSource, s.projectTarget(p.ID), "the rebind never landed")
	row := s.reloadTask(story.ID)
	s.NotEmpty(row.ClaimToken, "the expired claim is untouched (the clear never landed)")
	s.Equal(0, s.countEvents("adopt_project"), "the audit marker never landed")
}

// KILL-TEST adopt-11 (the harness's second-pool arm for the
// adopt-first direction): a live-source refusal is retry-safe — the
// workspace deleted between a refusal and the next attempt just makes
// the retry succeed. No lock gymnastics on the refusal path (design
// 0078 §3): refuse → delete → retry succeeds, in order.
func (s *BoardSuite) TestAdopt_LiveRefusalThenDeleteThenRetrySucceeds() {
	wsSource := s.seedWorkspace()
	wsDest := s.seedWorkspace()
	p := s.seedProject(wsSource, 4)
	s.seedEpic(p, board.EpicActive)

	_, err := s.svc.AdoptProject(context.Background(), s.owner(), p.ID, wsDest, "")
	s.Require().Error(err, "live source: refused")

	s.deleteWorkspaceRow(wsSource)
	_, err = s.svc.AdoptProject(context.Background(), s.owner(), p.ID, wsDest, "")
	s.Require().NoError(err, "the deleted-between refusal direction is retry-safe, never a corruption vector")
	s.Equal(wsDest, s.projectTarget(p.ID))
}
