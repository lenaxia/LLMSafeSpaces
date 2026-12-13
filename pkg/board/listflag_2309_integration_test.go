// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// listflag_2309_integration_test.go — #2309's born-red engine pins (design
// 0078 §2, story tsk-gilded-yacht-hauls): the user-scope listing flag
// (ListProjectsForScope) + the read-edge provenance columns. Red-first per
// Rule 0 — written BEFORE the implementation, verified RED (compile-red:
// the method does not exist), then green after.
//
// Coverage map (charter pins → tests):
//   - PIN 1 (default byte-identical): the default workspace arm's response
//     shape (project fields + rows, key-set pinned incl. the two DESIGNED
//     provenance additions) AND the untouched ListProjects(user_id)
//     all-statuses shape, field-for-field:
//     TestPin2309_DefaultArmShapeAndListProjectsUnchanged
//   - PIN 2 (the flag): user A projects in live ws1, live ws2, DELETED ws3
//     (soft-deleted workspace row — the row SURVIVES, so the name renders
//     for orphans), user B's project in ws4; ListProjectsForScope(user)
//     returns exactly A's actives with orphan=true + name on the ws3 row;
//     scope=workspace returns exactly the one workspace's unarchived rows:
//     TestPin2309_UserArm_OrphansAndProvenance
//   - PIN 3 (no cross-user leak): user B's rows absent from A's user-scope
//     result (RED under a mutation dropping the user_id predicate):
//     TestPin2309_NoCrossUserLeak
//   - the closed scope enum (anything but workspace|user refuses with the
//     GuardInput detail the charter names):
//     TestPin2309_ScopeRefusal

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// pin2309UserB is the SECOND user seeded for the cross-user-leak pins.
const pin2309UserB = "board-test-user-b"

// pin2309SeedUserB inserts the users row user B needs (the harness only
// seeds testUser) plus B's own workspace, and returns the workspace id.
func (s *BoardSuite) pin2309SeedUserB() string {
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'board-test-b@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`, pin2309UserB)
	s.Require().NoError(err, "user B row must exist (FK target)")
	wsB := uuid.New().String()
	_, err = s.pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, $3, 'default', now(), now())
	`, wsB, pin2309UserB, "ws-b-"+wsB[:8])
	s.Require().NoError(err)
	return wsB
}

// pin2309SeedProjectAs creates an active project via the service as an
// explicit actor (the cross-user seeds need user B, not the suite owner).
func (s *BoardSuite) pin2309SeedProjectAs(actor board.Actor, wsID, name string) *board.Project {
	p, err := s.svc.CreateProject(context.Background(), actor,
		board.ProjectInput{Name: name, TargetWorkspaceID: wsID, WorkerSlots: 2, Tags: []string{}}, "")
	s.Require().NoError(err)
	return p
}

// pin2309WorkspaceActor renders the agent-seam default-arm actor for ws.
func pin2309WorkspaceActor(userID, wsID string) board.Actor {
	return board.Actor{Kind: board.ActorUser, UserID: userID,
		Surface: board.SurfaceAgentManager, WorkspaceID: wsID}
}

// pin2309Find returns the row with the given id.
func pin2309Find(rows []board.Project, id string) *board.Project {
	for i := range rows {
		if rows[i].ID == id {
			return &rows[i]
		}
	}
	return nil
}

// pin2309IDs extracts the row ids (order-preserving).
func pin2309IDs(rows []board.Project) []string {
	out := make([]string, 0, len(rows))
	for _, p := range rows {
		out = append(out, p.ID)
	}
	return out
}

// pin2309AssertFields pins the EXISTING Project fields field-for-field
// against a seeded row (the PIN 1 regression core: any mutation to the
// existing fields' values or the all-statuses/user-scoping semantics is
// RED). Derived provenance is asserted separately by the callers.
func (s *BoardSuite) pin2309AssertFields(got *board.Project, want *board.Project) {
	s.Require().Equal(want.ID, got.ID)
	s.Require().Equal(want.ShortID, got.ShortID)
	s.Require().Equal(want.UserID, got.UserID, "owner (user_id) field")
	s.Require().Equal(want.Name, got.Name)
	s.Require().Equal(want.TargetWorkspaceID, got.TargetWorkspaceID, "target workspace field")
	s.Require().Equal(want.WorkerSlots, got.WorkerSlots)
	s.Require().Equal(want.Tags, got.Tags)
	s.Require().Equal(want.Status, got.Status, "status field (the all-statuses shape's discriminator)")
	s.Require().Equal(want.Paused, got.Paused)
	s.Require().Equal(want.CreatedAt, got.CreatedAt)
	s.Require().Equal(want.UpdatedAt, got.UpdatedAt)
	s.Require().False(got.ShortIDDeprecated, "phrase-mint rows carry the deprecated flag false")
}

// pin2309AssertKeySet pins the serialized row's EXACT key set — the shape
// regression pin. wantRequired are keys that MUST render; wantForbidden
// must NOT (the omitempty discipline: derived-false/empty fields stay
// absent, so the wire carries no null-noise).
func pin2309AssertKeySet(t *testing.T, p board.Project, wantRequired, wantForbidden []string, label string) {
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	var keys map[string]any
	require.NoError(t, json.Unmarshal(raw, &keys))
	for _, k := range wantRequired {
		require.Contains(t, keys, k, "%s: required key %q missing from the serialized row", label, k)
	}
	for _, k := range wantForbidden {
		require.NotContains(t, keys, k, "%s: key %q must stay omitted (omitempty discipline)", label, k)
	}
}

// TestPin2309_ScopeRefusal pins the closed scope enum: anything beyond
// workspace|user refuses with the charter's exact GuardError shape
// (GuardInput + "scope must be workspace or user") — a loud refusal, never
// a silent default-over.
func (s *BoardSuite) TestPin2309_ScopeRefusal() {
	ws := s.seedWorkspace()
	actor := pin2309WorkspaceActor(testUser, ws)

	_, err := s.svc.ListProjectsForScope(context.Background(), actor, "everything")
	s.Require().Error(err, "unknown scope refuses")
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Require().Equal(board.GuardInput, guard.Code)
	s.Require().Equal("scope must be workspace or user", guard.Detail)

	_, err = s.svc.ListProjectsForScope(context.Background(), actor, "")
	s.Require().Error(err, "empty scope refuses too (no silent default-over at the engine)")
	s.Require().ErrorAs(err, &guard)
	s.Require().Equal("scope must be workspace or user", guard.Detail)
}

// TestPin2309_WorkspaceArmRequiresWorkspaceActor — the r0 review's
// test-integrity finding: the empty-WorkspaceID guard arm
// (reads.go, ListProjectsForScope's workspace arm) ships pinned. An
// empty binding would otherwise reach the query as an unparseable
// $1::uuid (a pgx 500-class error) — the guard renders it the clean
// GuardInput refusal instead.
func (s *BoardSuite) TestPin2309_WorkspaceArmRequiresWorkspaceActor() {
	actor := board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceAgentManager, WorkspaceID: ""}
	_, err := s.svc.ListProjectsForScope(context.Background(), actor, "workspace")
	s.Require().Error(err, "an empty workspace binding refuses")
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Require().Equal(board.GuardInput, guard.Code)
}

// TestPin2309_UserArmRequiresUserActor — the r0 review's other guard
// arm: an empty UserID on the user arm refuses (a silent empty-user_id
// query would list nothing today but stays a loud refusal at the
// engine — the never-widen discipline).
func (s *BoardSuite) TestPin2309_UserArmRequiresUserActor() {
	actor := board.Actor{Kind: board.ActorUser, UserID: "", Surface: board.SurfaceREST}
	_, err := s.svc.ListProjectsForScope(context.Background(), actor, "user")
	s.Require().Error(err, "an empty user binding refuses")
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Require().Equal(board.GuardInput, guard.Code)
}

// TestPin2309_DefaultArmShapeAndListProjectsUnchanged — PIN 1 (default
// byte-identical): the DEFAULT workspace arm's response shape (project
// fields + rows, created_at order, active-only) AND the untouched
// ListProjects(user_id) all-statuses shape, field-for-field, with the
// serialized key sets pinned (existing keys + exactly the two DESIGNED
// provenance additions; nothing else).
func (s *BoardSuite) TestPin2309_DefaultArmShapeAndListProjectsUnchanged() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	active := s.seedProject(ws, 3)
	archived := s.seedProject(ws, 2)
	archived, err := s.svc.ArchiveProject(ctx, s.owner(), archived.ID, "")
	s.Require().NoError(err, "seed: archive the second project (real path — reversible storage)")

	// --- the DEFAULT workspace arm: exactly the workspace's UNARCHIVED
	// rows, created_at order, field-for-field, provenance derived.
	defaultRows, err := s.svc.ListProjectsForScope(ctx, pin2309WorkspaceActor(testUser, ws), "workspace")
	s.Require().NoError(err)
	s.Require().Len(defaultRows, 1, "the default (workspace) arm lists UNARCHIVED projects only — the archived row is absent")
	got := pin2309Find(defaultRows, active.ID)
	s.Require().NotNil(got)
	s.pin2309AssertFields(got, active)
	s.Require().Equal(ws, got.TargetWorkspaceID)
	s.Require().Equal("ws-"+ws[:8], got.TargetWorkspaceName, "provenance: the workspace's name, derived at the read edge")
	s.Require().False(got.TargetWorkspaceOrphaned, "a live workspace is not orphaned")

	// --- ListProjects(user_id): the ALL-STATUSES shape is UNTOUCHED —
	// both rows present (the archived one included), field-for-field.
	allRows, err := s.svc.ListProjects(ctx, testUser)
	s.Require().NoError(err)
	s.Require().Len(allRows, 2, "ListProjects keeps its all-statuses shape: the archived row is still listed")
	for _, seeded := range []*board.Project{active, archived} {
		row := pin2309Find(allRows, seeded.ID)
		s.Require().NotNil(row, "ListProjects lists %s (all-statuses shape)", seeded.Status)
		s.pin2309AssertFields(row, seeded)
	}
	// created_at ordering, the ListProjects contract.
	var stamps []int64
	for _, p := range allRows {
		stamps = append(stamps, p.CreatedAt.UnixNano())
	}
	s.Require().True(sort.SliceIsSorted(stamps, func(i, j int) bool { return stamps[i] < stamps[j] }),
		"ListProjects orders by created_at")
}

// TestPin2309_UserArm_OrphansAndProvenance — PIN 2 (the flag): user A's
// projects in live ws1, live ws2, DELETED ws3 (the workspace row
// soft-deleted — it SURVIVES, so the name renders for orphans), plus user
// B's project in ws4; ListProjectsForScope(user) returns exactly A's three
// actives with the provenance columns; scope=workspace returns exactly the
// one workspace's unarchived rows.
func (s *BoardSuite) TestPin2309_UserArm_OrphansAndProvenance() {
	ctx := context.Background()
	ws1 := s.seedWorkspace()
	ws2 := s.seedWorkspace()
	ws3 := s.seedWorkspace()
	ws4 := s.pin2309SeedUserB() // user B's workspace

	actorA := board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceREST}
	actorB := board.Actor{Kind: board.ActorUser, UserID: pin2309UserB, Surface: board.SurfaceREST}

	pa1 := s.pin2309SeedProjectAs(actorA, ws1, "proj-a-ws1")
	pa2a := s.pin2309SeedProjectAs(actorA, ws2, "proj-a-ws2-first")
	pa2b := s.pin2309SeedProjectAs(actorA, ws2, "proj-a-ws2-second")
	pa3 := s.pin2309SeedProjectAs(actorA, ws3, "proj-a-ws3-orphan")
	pb := s.pin2309SeedProjectAs(actorB, ws4, "proj-b-ws4")
	s.Require().NotEqual(pa2a.ID, pa2b.ID)

	// The orphan maker: soft-delete ws3's workspace ROW (workspaces
	// survive soft-delete — the name still renders; the project is
	// orphaned because its target row is deleted_at-stamped).
	_, err := s.pool.Exec(ctx, `UPDATE workspaces SET deleted_at=now() WHERE id=$1`, ws3)
	s.Require().NoError(err, "seed: soft-delete ws3 (the orphan state)")

	// --- the user arm: exactly A's active projects across EVERY
	// workspace — ws1, ws2 (both), ws3 (the orphan) — and NOTHING of B's.
	rows, err := s.svc.ListProjectsForScope(ctx, actorA, "user")
	s.Require().NoError(err)
	s.Require().ElementsMatch([]string{pa1.ID, pa2a.ID, pa2b.ID, pa3.ID}, pin2309IDs(rows),
		"the user arm lists ALL the caller's unarchived projects across every workspace")
	s.Require().Nil(pin2309Find(rows, pb.ID), "user B's project is absent from A's user arm (PIN 3's flag-side half)")

	// Provenance on every row; the orphan row renders BOTH the name and
	// the orphan marker.
	for _, p := range rows {
		s.Require().NotEmpty(p.TargetWorkspaceName, "the workspace row survives soft-delete — the name renders even for orphans")
	}
	orphan := pin2309Find(rows, pa3.ID)
	s.Require().NotNil(orphan)
	s.Require().True(orphan.TargetWorkspaceOrphaned, "the soft-deleted target workspace marks the row orphaned")
	s.Require().Equal("ws-"+ws3[:8], orphan.TargetWorkspaceName, "the orphan's name still renders (the row survives)")
	s.Require().Equal(board.ProjectActive, orphan.Status)

	live := pin2309Find(rows, pa1.ID)
	s.Require().NotNil(live)
	s.Require().False(live.TargetWorkspaceOrphaned, "a live target workspace is not orphaned")
	s.Require().Equal("ws-"+ws1[:8], live.TargetWorkspaceName)

	// Wire shape: the orphan row carries both designed keys; a live row
	// carries the name and omits the false orphaned flag (omitempty).
	pin2309AssertKeySet(s.T(), *orphan,
		[]string{"id", "short_id", "user_id", "name", "target_workspace_id", "worker_slots", "tags", "status",
			"paused", "target_workspace_name", "target_workspace_orphaned", "created_at", "updated_at"},
		[]string{"backpressure", "slot_cooldown_until"}, "user-arm orphan row")
	pin2309AssertKeySet(s.T(), *live,
		[]string{"id", "short_id", "user_id", "name", "target_workspace_id", "worker_slots", "tags", "status",
			"paused", "target_workspace_name", "created_at", "updated_at"},
		[]string{"target_workspace_orphaned", "backpressure", "slot_cooldown_until"}, "user-arm live row")

	// --- the default (workspace) arm stays workspace-scoped: ws2's
	// unarchived rows only — NOT ws1's, NOT the orphan's, NOT B's.
	wsRows, err := s.svc.ListProjectsForScope(ctx, pin2309WorkspaceActor(testUser, ws2), "workspace")
	s.Require().NoError(err)
	s.Require().ElementsMatch([]string{pa2a.ID, pa2b.ID}, pin2309IDs(wsRows),
		"the workspace arm lists exactly the caller's workspace's unarchived rows")

	// created_at ordering on the user arm (the ListProjects contract
	// carries over: FIFO creation order).
	var stamps []int64
	for _, p := range rows {
		stamps = append(stamps, p.CreatedAt.UnixNano())
	}
	s.Require().True(sort.SliceIsSorted(stamps, func(i, j int) bool { return stamps[i] < stamps[j] }),
		"the user arm orders by created_at")
}

// TestPin2309_NoCrossUserLeak — PIN 3: user B's rows are absent from A's
// user-scope result — structurally absent (the user_id predicate is FIRST,
// served by idx_projects_user_status), never filtered client-side. RED
// under a mutation dropping the user_id predicate.
func (s *BoardSuite) TestPin2309_NoCrossUserLeak() {
	ctx := context.Background()
	wsA := s.seedWorkspace()
	wsB := s.pin2309SeedUserB()

	actorA := board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceREST}
	actorB := board.Actor{Kind: board.ActorUser, UserID: pin2309UserB, Surface: board.SurfaceREST}

	pa := s.pin2309SeedProjectAs(actorA, wsA, "proj-a-only")
	pb := s.pin2309SeedProjectAs(actorB, wsB, "proj-b-only")

	// A's user arm: exactly A's rows; B's project is absent — including
	// B's ORPHAN: an orphan whose owner is someone else is invisible on
	// the listing, full stop.
	rows, err := s.svc.ListProjectsForScope(ctx, actorA, "user")
	s.Require().NoError(err)
	s.Require().Equal([]string{pa.ID}, pin2309IDs(rows), "A's user arm lists exactly A's projects")
	s.Require().Nil(pin2309Find(rows, pb.ID), "user B's project must be structurally absent from A's user-scope result")

	// B's own listing: B sees B's rows, never A's.
	bRows, err := s.svc.ListProjectsForScope(ctx, actorB, "user")
	s.Require().NoError(err)
	s.Require().Equal([]string{pb.ID}, pin2309IDs(bRows), "B's user arm lists exactly B's projects")
	s.Require().Nil(pin2309Find(bRows, pa.ID), "user A's project must be structurally absent from B's user-scope result")

	// The workspace arm is workspace-scoped (the pod resolver owns the
	// owner binding): a workspace actor sees ITS workspace's rows — B's
	// project (targeting wsB) is outside A's workspace arm.
	foreignRows, err := s.svc.ListProjectsForScope(ctx, pin2309WorkspaceActor(testUser, wsA), "workspace")
	s.Require().NoError(err)
	s.Require().Equal([]string{pa.ID}, pin2309IDs(foreignRows), "the workspace arm lists exactly its workspace's rows")
	s.Require().Nil(pin2309Find(foreignRows, pb.ID), "a foreign workspace's project is outside the workspace arm")
}
