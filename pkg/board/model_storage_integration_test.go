// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// model_storage_integration_test.go — the #2307 STORAGE lane's born-red
// pins (design 0077 §2): the story/epic `model_ref` column round-trip
// through the storage layer (set at create, update-replace,
// update-clear, absent-key untouched), and the creator snapshot
// (`projects.creator_model_ref`) — auto-captured ONCE at project create
// from the caller session's current model via the SessionModelReader
// seam, never a caller input, never live-followed (§1.1 R1: snapshot,
// not drift).
//
// RED until the storage lane lands: the new surface (board.ModelRef,
// board.WithSessionModelReader, TaskInput/EpicInput.Model, Task.Model,
// Epic.Model, Project.CreatorModelRef) does not compile on main — the
// new-surface compile-red class (config_test.go's header records the
// same discipline).

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// creatorModelActor renders the manager-surface actor the capture rule
// keys on: SessionID + WorkspaceID both stamped (the pod seam's
// managerActor discipline — the snapshot rides the CALLER identity).
func creatorModelActor(sessionID, wsID string) board.Actor {
	return board.Actor{
		Kind:        board.ActorUser,
		UserID:      testUser,
		Surface:     board.SurfaceAgentManager,
		SessionID:   sessionID,
		WorkspaceID: wsID,
	}
}

// rawTaskModelRef reads the tasks.model_ref column DIRECTLY — the
// storage pins assert the stored fact, not just the wire shape.
func (s *BoardSuite) rawTaskModelRef(taskID string) *string {
	var raw *string
	err := s.pool.QueryRow(context.Background(),
		`SELECT model_ref FROM tasks WHERE id=$1`, taskID).Scan(&raw)
	s.Require().NoError(err)
	return raw
}

// rawEpicModelRef reads the epics.model_ref column directly.
func (s *BoardSuite) rawEpicModelRef(epicID string) *string {
	var raw *string
	err := s.pool.QueryRow(context.Background(),
		`SELECT model_ref FROM epics WHERE id=$1`, epicID).Scan(&raw)
	s.Require().NoError(err)
	return raw
}

// rawCreatorModelRef reads the projects.creator_model_ref column
// directly (the R1 snapshot's stored fact).
func (s *BoardSuite) rawCreatorModelRef(projectID string) *string {
	var raw *string
	err := s.pool.QueryRow(context.Background(),
		`SELECT creator_model_ref FROM projects WHERE id=$1`, projectID).Scan(&raw)
	s.Require().NoError(err)
	return raw
}

// TestTaskModelRefRoundTrip (§9 pin 1): the story-level model override
// round-trips through the storage layer — set at create, replace on
// update, clear on the explicit empty string, untouched when the key is
// absent (nil never rides the write).
func (s *BoardSuite) TestTaskModelRefRoundTrip() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)

	// Set at create (Description + criteria are the #1849 seed contract
	// — create-only; patches pass empty).
	t, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "",
		board.TaskInput{Title: "modeled story", Description: "seeded charter",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
			Model:              strVal("thekaocloud/glm-5.3-flash")}, "")
	s.Require().NoError(err)
	s.Equal("thekaocloud/glm-5.3-flash", t.Model, "the create echo renders the stored override")
	raw := s.rawTaskModelRef(t.ID)
	s.Require().NotNil(raw)
	s.Equal("thekaocloud/glm-5.3-flash", *raw, "the column stores the override verbatim")

	// Update-replace.
	upd, err := s.svc.UpdateTask(ctx, s.owner(), t.ID, "",
		board.TaskInput{Model: strVal("thekaocloud/other-model")}, "")
	s.Require().NoError(err)
	s.Equal("thekaocloud/other-model", upd.Model)
	raw = s.rawTaskModelRef(t.ID)
	s.Require().NotNil(raw)
	s.Equal("thekaocloud/other-model", *raw)

	// Absent key untouched (nil = no write to the column).
	upd, err = s.svc.UpdateTask(ctx, s.owner(), t.ID, "",
		board.TaskInput{Description: "bump the charter"}, "")
	s.Require().NoError(err)
	s.Equal("thekaocloud/other-model", upd.Model, "a nil Model leaves the override untouched")

	// Update-clear ("" clears the override; the column stores NULL).
	upd, err = s.svc.UpdateTask(ctx, s.owner(), t.ID, "",
		board.TaskInput{Model: strVal("")}, "")
	s.Require().NoError(err)
	s.Empty(upd.Model, "the cleared override renders empty on the wire")
	raw = s.rawTaskModelRef(t.ID)
	s.Nil(raw, "the clear writes NULL, never the empty string")

	// Fresh create with no model: the column stays NULL.
	t2, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "",
		board.TaskInput{Title: "plain story", Description: "seeded charter",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}}}, "")
	s.Require().NoError(err)
	s.Nil(s.rawTaskModelRef(t2.ID), "an absent create key stores NULL")
}

// TestEpicModelRefRoundTrip (§9 pin 1, epic arm): the epic-level model
// override round-trips identically.
func (s *BoardSuite) TestEpicModelRefRoundTrip() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)

	// Set at create.
	e, err := s.svc.CreateEpic(ctx, s.owner(), p.ID, "",
		board.EpicInput{Title: "modeled epic", Model: strVal("thekaocloud/glm-5.3-flash")}, "")
	s.Require().NoError(err)
	s.Equal("thekaocloud/glm-5.3-flash", e.Model)
	raw := s.rawEpicModelRef(e.ID)
	s.Require().NotNil(raw)
	s.Equal("thekaocloud/glm-5.3-flash", *raw)

	// Update-replace.
	upd, err := s.svc.UpdateEpic(ctx, s.owner(), e.ID, "",
		board.EpicInput{Title: "modeled epic", Model: strVal("thekaocloud/other-model")}, "")
	s.Require().NoError(err)
	s.Equal("thekaocloud/other-model", upd.Model)
	raw = s.rawEpicModelRef(e.ID)
	s.Require().NotNil(raw)
	s.Equal("thekaocloud/other-model", *raw)

	// Absent key untouched.
	upd, err = s.svc.UpdateEpic(ctx, s.owner(), e.ID, "",
		board.EpicInput{Title: "modeled epic renamed"}, "")
	s.Require().NoError(err)
	s.Equal("thekaocloud/other-model", upd.Model, "a nil Model leaves the override untouched")

	// Update-clear.
	upd, err = s.svc.UpdateEpic(ctx, s.owner(), e.ID, "",
		board.EpicInput{Title: "modeled epic", Model: strVal("")}, "")
	s.Require().NoError(err)
	s.Empty(upd.Model)
	s.Nil(s.rawEpicModelRef(e.ID), "the clear writes NULL, never the empty string")
}

// TestTaskModelRefTextGuard (the ModelRefMax discipline on the row
// columns): the service write path refuses malformed model text on both
// create and update — whitespace-only and over-cap refs never land.
func (s *BoardSuite) TestTaskModelRefTextGuard() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)

	over := make([]byte, board.ModelRefMax+1)
	for i := range over {
		over[i] = 'm'
	}

	_, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "",
		board.TaskInput{Title: "bad model", Description: "the charter for the guard pin",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the model ref pins hold"}},
			Model:              strVal("   ")}, "")
	s.Require().Error(err, "a whitespace-only model ref refuses at create")
	// The over-cap pin rides a REAL task row: the stored-text guard
	// (validateModelRefText) is what refuses — not a resolveTask miss.
	g, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "",
		board.TaskInput{Title: "guarded story", Description: "the charter for the over-cap pin",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the over-cap ref refuses"}}}, "")
	s.Require().NoError(err)
	_, err = s.svc.UpdateTask(ctx, s.owner(), g.ID, "",
		board.TaskInput{Model: strVal(string(over))}, "")
	s.Require().Error(err, "an over-cap model ref refuses at update")
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard, "the refusal is the input guard, not a lookup miss")
	s.Equal(board.GuardInput, guard.Code)
	_, err = s.svc.CreateEpic(ctx, s.owner(), p.ID, "",
		board.EpicInput{Title: "bad epic model", Model: strVal("   ")}, "")
	s.Require().Error(err, "a whitespace-only epic model ref refuses at create")
}

// TestCreateProjectCapturesCreatorModel (§9 pin 3, capture half): the
// manager-surface create (SessionID + WorkspaceID stamped) snapshots the
// caller session's current model into projects.creator_model_ref via
// the SessionModelReader seam — the ONE writer (ProjectInput carries no
// creator field, so the snapshot is never an input).
func (s *BoardSuite) TestCreateProjectCapturesCreatorModel() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	reader := func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
		return &board.ModelRef{ID: "glm-5.3-flash", Provider: "thekaocloud"}
	}
	svc := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(reader))

	actor := creatorModelActor("sess-creator", ws)
	p, err := svc.CreateProject(ctx, actor,
		board.ProjectInput{Name: "snapshot proj", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)

	raw := s.rawCreatorModelRef(p.ID)
	s.Require().NotNil(raw, "a sessioned create with a readable model stores the snapshot")
	s.Equal("thekaocloud/glm-5.3-flash", *raw, "the ref renders in the qualified persisted-selection form")
	s.Equal("thekaocloud/glm-5.3-flash", p.CreatorModelRef, "the row shape carries it (snake_case family)")

	// A BARE flat model stores flat (qualification is resolution-time).
	flatReader := func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
		return &board.ModelRef{ID: "glm-5.3-flash"}
	}
	flat := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(flatReader))
	p2, err := flat.CreateProject(ctx, creatorModelActor("sess-creator", ws),
		board.ProjectInput{Name: "snapshot flat", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)
	raw = s.rawCreatorModelRef(p2.ID)
	s.Require().NotNil(raw)
	s.Equal("glm-5.3-flash", *raw, "a bare flat model stores bare — the catalog may be unreachable at capture")

	// The capture-site guard (review round 2, major 1): the reader's
	// answer is user-configurable harness naming, so it rides the SAME
	// stored-text guard as every other model ref — an over-cap or
	// whitespace-shaped answer stores NULL (the honest-absence posture;
	// the snapshot is best-effort context, never a create blocker,
	// never a raw malformed string into the unbounded text column).
	over := strings.Repeat("m", board.ModelRefMax+1)
	bad := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(
		func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
			return &board.ModelRef{ID: over, Provider: "thekaocloud"}
		}))
	p3, err := bad.CreateProject(ctx, creatorModelActor("sess-creator", ws),
		board.ProjectInput{Name: "snapshot over-cap", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err, "a malformed CAPTURED ref never blocks the create")
	s.Nil(s.rawCreatorModelRef(p3.ID), "an over-cap reader answer stores NULL, never a raw over-cap string")

	whitespace := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(
		func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
			return &board.ModelRef{ID: " glm-5.3-flash "}
		}))
	p4, err := whitespace.CreateProject(ctx, creatorModelActor("sess-creator", ws),
		board.ProjectInput{Name: "snapshot whitespace", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)
	s.Nil(s.rawCreatorModelRef(p4.ID), "a whitespace-shaped reader answer stores NULL")
}

// TestCreateProjectSnapshotNullShapes (§9 pin 3's null arms): every
// non-sessioned / cold-reader shape stores NULL — REST-created projects,
// a sessioned caller over a nil seam, a reader that answers absence, and
// a reader answering an empty id (an unreadable session's honest nil).
func (s *BoardSuite) TestCreateProjectSnapshotNullShapes() {
	ctx := context.Background()

	// REST shape: no SessionID ⇒ no snapshot, even with a reader.
	ws := s.seedWorkspace()
	reading := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(
		func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
			return &board.ModelRef{ID: "glm-5.3-flash", Provider: "thekaocloud"}
		}))
	p, err := reading.CreateProject(ctx, s.owner(),
		board.ProjectInput{Name: "rest proj", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)
	s.Nil(s.rawCreatorModelRef(p.ID), "a REST create (no caller session) stores NULL")

	// Sessioned caller, nil seam (the suite's default service — the
	// nil-inert posture): NULL.
	p2, err := s.svc.CreateProject(ctx, creatorModelActor("sess-creator", ws),
		board.ProjectInput{Name: "no seam", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)
	s.Nil(s.rawCreatorModelRef(p2.ID), "a sessioned create over a nil seam stores NULL")

	// Cold reader (the session's model is unreadable ⇒ nil): NULL.
	cold := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(
		func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
			return nil
		}))
	p3, err := cold.CreateProject(ctx, creatorModelActor("sess-creator", ws),
		board.ProjectInput{Name: "cold reader", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)
	s.Nil(s.rawCreatorModelRef(p3.ID), "a nil reader answer stores NULL (honest absence)")

	// Empty-id answer (a degenerate ref shape): NULL, never "".
	empty := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(
		func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
			return &board.ModelRef{}
		}))
	p4, err := empty.CreateProject(ctx, creatorModelActor("sess-creator", ws),
		board.ProjectInput{Name: "empty id", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)
	s.Nil(s.rawCreatorModelRef(p4.ID), "an empty-id answer stores NULL")
}

// TestCreateProjectCreatorModelNotAnInput (§9 pin 3, smuggle half): a
// payload carrying creatorModelRef NEVER lands — ProjectInput decodes
// with no such field (the unknown-key drop), and the column stays
// exactly what the capture rule computed (NULL on the REST shape).
func (s *BoardSuite) TestCreateProjectCreatorModelNotAnInput() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	// The REST payload smuggles the field; the typed ProjectInput
	// carries nothing to land it in.
	body := []byte(`{"name":"smuggled","targetWorkspaceId":"` + ws + `","creatorModelRef":"evil/attacker-model"}`)
	var in board.ProjectInput
	s.Require().NoError(json.Unmarshal(body, &in))
	s.Equal("smuggled", in.Name, "the payload decodes normally")

	p, err := s.svc.CreateProject(ctx, s.owner(), in, "")
	s.Require().NoError(err)
	s.Nil(s.rawCreatorModelRef(p.ID), "the smuggled creatorModelRef never lands (REST shape ⇒ NULL)")

	// Even a sessioned create over a reader ignores the smuggle: the
	// column holds the CAPTURED value, never the caller's.
	reading := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(
		func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
			return &board.ModelRef{ID: "glm-5.3-flash", Provider: "thekaocloud"}
		}))
	p2, err := reading.CreateProject(ctx, creatorModelActor("sess-creator", ws), in, "")
	s.Require().NoError(err)
	raw := s.rawCreatorModelRef(p2.ID)
	s.Require().NotNil(raw)
	s.Equal("thekaocloud/glm-5.3-flash", *raw, "the snapshot is the captured value — the smuggled field is not an input")
}

// TestCreatorModelChangeDoesNotDrift (§9 pin 5, storage half — R1
// snapshot, not live-follow): the reader moving its answer AFTER create
// does not drift the stored column.
func (s *BoardSuite) TestCreatorModelChangeDoesNotDrift() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	answer := &board.ModelRef{ID: "glm-5.3-flash", Provider: "thekaocloud"}
	moving := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(
		func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
			return answer
		}))

	actor := creatorModelActor("sess-creator", ws)
	p, err := moving.CreateProject(ctx, actor,
		board.ProjectInput{Name: "no-drift proj", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)
	raw := s.rawCreatorModelRef(p.ID)
	s.Require().NotNil(raw)
	s.Equal("thekaocloud/glm-5.3-flash", *raw)

	// The creator session moves its model after the create.
	answer.ID = "new-hotness"
	answer.Provider = "other-provider"

	raw = s.rawCreatorModelRef(p.ID)
	s.Require().NotNil(raw)
	s.Equal("thekaocloud/glm-5.3-flash", *raw, "the snapshot is captured ONCE — a later reader answer never rewrites the column")
}
