// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// model_resolve_integration_test.go — the #2307 RESOLUTION lane's
// born-red chain pins over the REAL walk (design 0077 §3, §9 pins 5
// and 6): the retroactive epic change (R2 — resolve at read, never
// denormalize) and the creator-snapshot's no-drift resolution half
// (R1), plus the project-key/snapshot shadowing consequence — and the
// write belt's WIRING pins (§4: the belt refuses at set time at every
// write site, nothing partial lands; a bare hit stores QUALIFIED; the
// optimistic arm lands verbatim). The pure level pins live in
// model_resolve_unit_test.go; the belt's error classes in
// model_validation_unit_test.go.

import (
	"context"
	"errors"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// unreadableCatalogSource is the suite's DEFAULT service catalog seam:
// always unreadable (the belt's optimistic arm — model-bearing writes
// land verbatim, the storage-lane pins keep their byte-identical
// values). The belt's refusal/qualification arms construct their own
// service over a readable fake.
func unreadableCatalogSource() board.ModelCatalogSource {
	return failingCatalogSource{}
}

// failingCatalogSource answers the degraded verdict for every read.
type failingCatalogSource struct{}

func (failingCatalogSource) WorkspaceModelCatalog(context.Context, string) ([]board.ModelCatalogEntry, error) {
	return nil, errors.New("suite fixture: workspace catalog unreadable (the optimistic arm)")
}

// readWriteCatalogSource is the belt's readable fake: the entries are
// the workspace's whole vocabulary (the first-claiming-provider order
// is the slice order; workspace-scoped by construction).
type readWriteCatalogSource struct {
	entries []board.ModelCatalogEntry
}

func (r readWriteCatalogSource) WorkspaceModelCatalog(context.Context, string) ([]board.ModelCatalogEntry, error) {
	return r.entries, nil
}

// beltReadableSvc builds a service whose belt reads a real catalog.
func (s *BoardSuite) beltReadableSvc(entries ...board.ModelCatalogEntry) *board.Service {
	return board.NewService(s.pool, s.cfg,
		board.WithModelCatalogSource(readWriteCatalogSource{entries: entries}))
}

// TestRetroactiveEpicModelAppliesToNonOverridingStories (§9 pin 6, R2):
// the chain resolves at READ time — a retroactive epic model change
// applies to every non-overriding story under it on the NEXT
// resolution, with no write fan-out; an overriding story keeps its own;
// the follower's stored model_ref stays NULL (no write-time
// denormalization).
func (s *BoardSuite) TestRetroactiveEpicModelAppliesToNonOverridingStories() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "")

	follower, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "",
		board.TaskInput{Title: "follower", Description: "resolves whatever the epic says",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the chain applies"}}}, "")
	s.Require().NoError(err)
	overrider, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "",
		board.TaskInput{Title: "overrider", Description: "keeps its own model",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the override pins"}},
			Model:              strVal("openai/gpt-5.5")}, "")
	s.Require().NoError(err)

	// Before the epic carries a model: an empty chain (no key, no
	// snapshot) resolves nothing — honest absence.
	s.Nil(s.svc.ResolveTaskModel(ctx, s.reloadTask(follower.ID)), "an empty chain resolves nothing")

	// The retroactive change: one UPDATE on the epic.
	_, err = s.svc.UpdateEpic(ctx, s.owner(), e.ID, "",
		board.EpicInput{Model: strVal("thekaocloud/glm-5.3")}, "")
	s.Require().NoError(err)

	rm := s.svc.ResolveTaskModel(ctx, s.reloadTask(follower.ID))
	s.Require().NotNil(rm, "the retroactive epic model resolves for the follower")
	s.Equal("thekaocloud/glm-5.3", rm.Model.String())
	s.Equal(board.ModelSourceEpic, rm.Source)

	rm = s.svc.ResolveTaskModel(ctx, s.reloadTask(overrider.ID))
	s.Require().NotNil(rm)
	s.Equal("openai/gpt-5.5", rm.Model.String(), "an overriding story keeps its own")
	s.Equal(board.ModelSourceStory, rm.Source)

	// No write-time denormalization (R2): the follower's stored column
	// is still NULL — the change rode the EPIC's row alone; the
	// overrider's column holds its OWN override, untouched by
	// resolution.
	s.Nil(s.rawTaskModelRef(follower.ID), "the epic change never rewrites the follower's own model_ref")
	s.Require().NotNil(s.rawTaskModelRef(overrider.ID))
	s.Equal("openai/gpt-5.5", *s.rawTaskModelRef(overrider.ID), "the overrider's own column is its own override, never resolution's output")

	// The epic's own chain renders the same value with source "epic"
	// (an epic's walk never consults a task level).
	rmE := s.svc.ResolveEpicModel(ctx, s.reloadEpic(e.ID))
	s.Require().NotNil(rmE)
	s.Equal("thekaocloud/glm-5.3", rmE.Model.String())
	s.Equal(board.ModelSourceEpic, rmE.Source)
}

// TestCreatorModelChangeDoesNotDriftResolution (§9 pin 5's RESOLUTION
// half — R1): the creator snapshot is captured ONCE; the live reader's
// answer moving after the create never drifts the RESOLVED model —
// resolution reads the snapshot column, never the live session.
func (s *BoardSuite) TestCreatorModelChangeDoesNotDriftResolution() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	answer := &board.ModelRef{ID: "glm-5.3-flash", Provider: "thekaocloud"}
	moving := board.NewService(s.pool, s.cfg, board.WithSessionModelReader(
		func(ctx context.Context, workspaceID, sessionID string) *board.ModelRef {
			return answer
		}))

	actor := creatorModelActor("sess-creator", ws)
	p, err := moving.CreateProject(ctx, actor,
		board.ProjectInput{Name: "resolve-no-drift", TargetWorkspaceID: ws}, "")
	s.Require().NoError(err)
	e, err := moving.CreateEpic(ctx, actor, p.ID, "",
		board.EpicInput{Title: "no-drift epic"}, "")
	s.Require().NoError(err)
	t1, err := moving.CreateTask(ctx, actor, e.ID, "",
		board.TaskInput{Title: "no-drift story", Description: "the resolution half of R1",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "no drift"}}}, "")
	s.Require().NoError(err)

	rm := moving.ResolveTaskModel(ctx, t1)
	s.Require().NotNil(rm, "the captured snapshot resolves")
	s.Equal("thekaocloud/glm-5.3-flash", rm.Model.String())
	s.Equal(board.ModelSourceCreator, rm.Source)

	// The creator session moves its model after the create (the live
	// reader's answer changes).
	answer.ID = "new-hotness"
	answer.Provider = "other-provider"

	rm = moving.ResolveTaskModel(ctx, s.reloadTask(t1.ID))
	s.Require().NotNil(rm)
	s.Equal("thekaocloud/glm-5.3-flash", rm.Model.String(),
		"resolution reads the SNAPSHOT — the live reader's new answer never drifts it")
	s.Equal(board.ModelSourceCreator, rm.Source)

	rmE := moving.ResolveEpicModel(ctx, s.reloadEpic(e.ID))
	s.Require().NotNil(rmE)
	s.Equal("thekaocloud/glm-5.3-flash", rmE.Model.String(), "the epic's chain reads the same snapshot")
	s.Equal(board.ModelSourceCreator, rmE.Source)
}

// TestProjectModelKeyShadowsCreatorSnapshot (§1.2's consequence): the
// project config key shadows the snapshot for every story in the
// project; removing the key (REPLACE semantics) re-exposes it.
func (s *BoardSuite) TestProjectModelKeyShadowsCreatorSnapshot() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "")
	t1 := s.seedTask(e, "shadowed", nil, false)

	// Seed the R1 snapshot directly (the capture is the storage lane's
	// pin; this pin's subject is the shadowing order).
	_, err := s.pool.Exec(ctx, `UPDATE projects SET creator_model_ref=$1 WHERE id=$2`,
		"legacy/old-model", p.ID)
	s.Require().NoError(err)

	rm := s.svc.ResolveTaskModel(ctx, s.reloadTask(t1.ID))
	s.Require().NotNil(rm)
	s.Equal("legacy/old-model", rm.Model.String())
	s.Equal(board.ModelSourceCreator, rm.Source)

	// Setting the project key shadows the snapshot at the next
	// resolution — no write fan-out, no denormalization.
	_, err = s.svc.SetProjectBoardConfig(ctx, s.owner(), p.ID, "",
		&board.BoardConfigOverride{Model: strVal("thekaocloud/glm-5.3")})
	s.Require().NoError(err)

	rm = s.svc.ResolveTaskModel(ctx, s.reloadTask(t1.ID))
	s.Require().NotNil(rm)
	s.Equal("thekaocloud/glm-5.3", rm.Model.String(), "the key shadows the snapshot")
	s.Equal(board.ModelSourceProject, rm.Source)

	// Removing the key (REPLACE: absent keys revert) re-exposes the
	// snapshot.
	_, err = s.svc.SetProjectBoardConfig(ctx, s.owner(), p.ID, "",
		&board.BoardConfigOverride{})
	s.Require().NoError(err)

	rm = s.svc.ResolveTaskModel(ctx, s.reloadTask(t1.ID))
	s.Require().NotNil(rm)
	s.Equal("legacy/old-model", rm.Model.String(), "the removed key re-exposes the snapshot")
	s.Equal(board.ModelSourceCreator, rm.Source)
}

// TestWriteBeltRefusesUnresolvableAtSetTime (§4's wiring, §9 pin 7's
// integration half): the belt rides EVERY write site BEFORE any write —
// story create/update, epic create/update, the project config key. An
// unresolvable ref refuses the WHOLE write (GuardInput); nothing
// partial lands (the row is absent / the stored value unchanged / the
// key row absent).
func (s *BoardSuite) TestWriteBeltRefusesUnresolvableAtSetTime() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "")

	entries := []board.ModelCatalogEntry{
		{Provider: "thekaocloud", ID: "glm-5.3"},
		{Provider: "openai", ID: "gpt-5.5"},
	}
	svc := s.beltReadableSvc(entries...)
	actor := s.owner()

	t0, err := svc.CreateTask(ctx, actor, e.ID, "",
		board.TaskInput{Title: "anchor", Description: "the belt's refusal anchor",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}}}, "")
	s.Require().NoError(err)

	// Story CREATE: a ghost ref refuses; the row never lands.
	_, err = svc.CreateTask(ctx, actor, e.ID, "",
		board.TaskInput{Title: "ghost story", Description: "refused",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}},
			Model:              strVal("openai/ghost-model")}, "")
	s.Require().Error(err, "an unresolvable story ref refuses at create")
	guard, ok := err.(*board.GuardError)
	s.Require().True(ok, "the refusal renders GuardInput, got %T", err)
	s.Equal(board.GuardInput, guard.Code)
	var n int
	s.Require().NoError(s.pool.QueryRow(ctx,
		`SELECT count(*) FROM tasks WHERE title='ghost story'`).Scan(&n))
	s.Equal(0, n, "nothing partial lands — the refused row is absent")

	// Story UPDATE: the ghost ref refuses; the stored value is
	// unchanged (the whole write refuses, never a partial landing).
	_, err = svc.UpdateTask(ctx, actor, t0.ID, "",
		board.TaskInput{Model: strVal("openai/ghost-model")}, "")
	s.Require().Error(err)
	s.Nil(s.rawTaskModelRef(t0.ID), "the refused update never lands")

	// Epic CREATE / UPDATE: same refusal classes.
	_, err = svc.CreateEpic(ctx, actor, p.ID, "",
		board.EpicInput{Title: "ghost epic", Model: strVal("openai/ghost-model")}, "")
	s.Require().Error(err, "an unresolvable epic ref refuses at create")
	_, err = svc.UpdateEpic(ctx, actor, e.ID, "",
		board.EpicInput{Model: strVal("openai/ghost-model")}, "")
	s.Require().Error(err)
	s.Nil(s.rawEpicModelRef(e.ID), "the refused epic update never lands")

	// The project config KEY: a ghost ref refuses; the key row is
	// absent (board_get_config renders no model key).
	_, err = svc.SetProjectBoardConfig(ctx, actor, p.ID, "",
		&board.BoardConfigOverride{Model: strVal("openai/ghost-model")})
	s.Require().Error(err, "an unresolvable project key refuses")
	cfg, err := svc.GetProjectBoardConfig(ctx, actor, p.ID, "")
	s.Require().NoError(err)
	s.Nil(cfg.Overrides.Model, "the refused key never lands")

	// A RESOLVABLE ref is accepted (the pin's contrast arm).
	_, err = svc.CreateTask(ctx, actor, e.ID, "",
		board.TaskInput{Title: "resolvable", Description: "accepted",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}},
			Model:              strVal("openai/gpt-5.5")}, "")
	s.Require().NoError(err, "a resolvable ref is accepted at set time")
}

// TestWriteBeltStoresQualified (§4's class 4): a bare flat id the
// catalog claims stores QUALIFIED (the first-claiming provider) at
// every write site — flat storage would push the ambiguity to every
// read. A qualified ref stores as-is.
func (s *BoardSuite) TestWriteBeltStoresQualified() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)

	entries := []board.ModelCatalogEntry{
		{Provider: "thekaocloud", ID: "glm-5.3"},
		{Provider: "openai", ID: "glm-5.3"}, // the second claimer
	}
	svc := s.beltReadableSvc(entries...)
	actor := s.owner()

	e, err := svc.CreateEpic(ctx, actor, p.ID, "",
		board.EpicInput{Title: "qualification epic", Model: strVal("glm-5.3")}, "")
	s.Require().NoError(err)
	s.Require().NotNil(s.rawEpicModelRef(e.ID))
	s.Equal("thekaocloud/glm-5.3", *s.rawEpicModelRef(e.ID), "the epic's bare ref stores QUALIFIED via the first-claiming provider")

	t0, err := svc.CreateTask(ctx, actor, e.ID, "",
		board.TaskInput{Title: "qualification story", Description: "bare stores qualified",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}},
			Model:              strVal("glm-5.3")}, "")
	s.Require().NoError(err)
	s.Require().NotNil(s.rawTaskModelRef(t0.ID))
	s.Equal("thekaocloud/glm-5.3", *s.rawTaskModelRef(t0.ID))

	_, err = svc.SetProjectBoardConfig(ctx, actor, p.ID, "",
		&board.BoardConfigOverride{Model: strVal("glm-5.3")})
	s.Require().NoError(err)
	cfg, err := svc.GetProjectBoardConfig(ctx, actor, p.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(cfg.Overrides.Model)
	s.Equal("thekaocloud/glm-5.3", *cfg.Overrides.Model, "the project key stores QUALIFIED too")
}

// TestWriteBeltOptimisticLandsOnUnreadableCatalog (§4's class 3, the
// integration arm): a catalog READ ERROR lands the value verbatim —
// never a 400 against a catalog we could not read; the suite default
// service rides this arm (the harness note).
func (s *BoardSuite) TestWriteBeltOptimisticLandsOnUnreadableCatalog() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "")

	t0, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "",
		board.TaskInput{Title: "optimistic story", Description: "lands unvalidated",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}},
			Model:              strVal("openai/anything-at-all")}, "")
	s.Require().NoError(err, "never a 400 against a catalog we could not read")
	s.Require().NotNil(s.rawTaskModelRef(t0.ID))
	s.Equal("openai/anything-at-all", *s.rawTaskModelRef(t0.ID), "the parsed value lands verbatim")
}
