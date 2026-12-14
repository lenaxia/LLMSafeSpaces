// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// reads_model_integration_test.go — the #2307 RESOLUTION lane's born-red
// READ-rendering pins (design 0077 §7.1/§7.3, §9 pin 13): GetTask /
// GetEpic / the lists render resolvedModel {id, provider, source} at the
// read edge for every chain source; the chain-empty read renders the
// field ABSENT; the bare winner qualifies through the workspace catalog
// when it is readable (§2.3) and renders as-stored when it is not; the
// lists batch (one catalog consult per workspace per call); the board
// config view renders the project tier's model sources
// (project_override | creator_snapshot) with the user tier never listing
// the key.

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/stretchr/testify/assert"
)

// countingCatalogSource is the ModelCatalogSource fake that COUNTS its
// consults (the batching pins) and answers per-workspace catalogs (the
// workspace-scoping pins).
type countingCatalogSource struct {
	calls    atomic.Int64
	catalogs map[string][]board.ModelCatalogEntry
}

func (c *countingCatalogSource) WorkspaceModelCatalog(ctx context.Context, workspaceID string) ([]board.ModelCatalogEntry, error) {
	c.calls.Add(1)
	return c.catalogs[workspaceID], nil
}

// wireJSON marshals the read model and answers the resolvedModel wire
// object (absent ⇒ nil) — the omitempty contract is the pin: an empty
// chain renders NO resolvedModel key at all.
func wireJSON(s *BoardSuite, v any) map[string]any {
	b, err := json.Marshal(v)
	s.Require().NoError(err)
	var m map[string]any
	s.Require().NoError(json.Unmarshal(b, &m))
	return m
}

// TestGetTaskRendersResolvedModelAndSource (§9 pin 13): every chain
// source renders resolvedModel {id, provider, source} at the read edge;
// the chain-empty read renders the field ABSENT.
func (s *BoardSuite) TestGetTaskRendersResolvedModelAndSource() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	// story: the task's OWN override.
	pStory := s.seedProject(ws, 2)
	eStory := s.seedEpic(pStory, "")
	tStory, err := s.svc.CreateTask(ctx, s.owner(), eStory.ID, "",
		board.TaskInput{Title: "story source", Description: "the story's own override wins",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}},
			Model:              strVal("openai/gpt-5.5")}, "")
	s.Require().NoError(err)

	// epic: the epic's override, the story bare.
	pEpic := s.seedProject(ws, 2)
	eEpic := s.seedEpic(pEpic, "")
	_, err = s.svc.UpdateEpic(ctx, s.owner(), eEpic.ID, "",
		board.EpicInput{Model: strVal("anthropic/claude-opus-4")}, "")
	s.Require().NoError(err)
	tEpic := s.seedTask(eEpic, "epic source", nil, false)

	// project: the config key, neither level below carrying a value.
	pProj := s.seedProject(ws, 2)
	eProj := s.seedEpic(pProj, "")
	tProj := s.seedTask(eProj, "project source", nil, false)
	_, err = s.svc.SetProjectBoardConfig(ctx, s.owner(), pProj.ID, "",
		&board.BoardConfigOverride{Model: strVal("thekaocloud/glm-5.3")})
	s.Require().NoError(err)

	// creator: the snapshot, no key.
	pCreator := s.seedProject(ws, 2)
	eCreator := s.seedEpic(pCreator, "")
	tCreator := s.seedTask(eCreator, "creator source", nil, false)
	_, err = s.pool.Exec(ctx, `UPDATE projects SET creator_model_ref=$1 WHERE id=$2`,
		"thekaocloud/glm-5.3-flash", pCreator.ID)
	s.Require().NoError(err)

	// chain-empty: no level carries anything.
	pEmpty := s.seedProject(ws, 2)
	eEmpty := s.seedEpic(pEmpty, "")
	tEmpty := s.seedTask(eEmpty, "empty chain", nil, false)

	got, err := s.svc.GetTask(ctx, tStory.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel, "the story source renders")
	s.Equal("openai", got.ResolvedModel.Model.Provider)
	s.Equal("gpt-5.5", got.ResolvedModel.Model.ID)
	s.Equal(board.ModelSourceStory, got.ResolvedModel.Source)
	wire := wireJSON(s, got)
	s.Require().Contains(wire, "resolvedModel")
	s.Equal("story", wire["resolvedModel"].(map[string]any)["source"])
	s.Equal("openai/gpt-5.5", wire["model"], "the story's OWN stored override rides the model field")

	got, err = s.svc.GetTask(ctx, tEpic.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel)
	s.Equal("anthropic/claude-opus-4", got.ResolvedModel.Model.String())
	s.Equal(board.ModelSourceEpic, got.ResolvedModel.Source)

	got, err = s.svc.GetTask(ctx, tProj.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel)
	s.Equal("thekaocloud/glm-5.3", got.ResolvedModel.Model.String())
	s.Equal(board.ModelSourceProject, got.ResolvedModel.Source)

	got, err = s.svc.GetTask(ctx, tCreator.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel)
	s.Equal("thekaocloud/glm-5.3-flash", got.ResolvedModel.Model.String())
	s.Equal(board.ModelSourceCreator, got.ResolvedModel.Source)

	got, err = s.svc.GetTask(ctx, tEmpty.ID, "")
	s.Require().NoError(err)
	s.Nil(got.ResolvedModel, "an empty chain resolves nothing")
	wire = wireJSON(s, got)
	s.NotContains(wire, "resolvedModel", "the chain-empty read renders the field ABSENT (omitempty)")
	s.NotContains(wire, "model", "no own override ⇒ no model field either")
}

// TestGetTaskRendersBareWinnerQualifiedThroughCatalog (§2.3 —
// qualification happens at RESOLUTION): a bare stored winner renders
// QUALIFIED through a readable workspace catalog, and as-stored when
// the catalog is unreadable (the honest unknown — never fabricated).
func (s *BoardSuite) TestGetTaskRendersBareWinnerQualifiedThroughCatalog() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "")
	t1 := s.seedTask(e, "bare winner", nil, false)
	_, err := s.pool.Exec(ctx, `UPDATE projects SET creator_model_ref=$1 WHERE id=$2`,
		"glm-5.3-flash", p.ID)
	s.Require().NoError(err)

	// nil seam (the suite's default service): the bare winner renders
	// as-stored — no provider, never a fabricated one.
	got, err := s.svc.GetTask(ctx, t1.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel)
	s.Equal("", got.ResolvedModel.Model.Provider, "no catalog ⇒ no fabricated provider")
	s.Equal("glm-5.3-flash", got.ResolvedModel.Model.ID)

	// readable catalog: the bare winner qualifies through the
	// first-claiming provider.
	src := &countingCatalogSource{catalogs: map[string][]board.ModelCatalogEntry{
		ws: {{Provider: "thekaocloud", ID: "glm-5.3-flash"}},
	}}
	qsvc := board.NewService(s.pool, s.cfg, board.WithModelCatalogSource(src))
	got, err = qsvc.GetTask(ctx, t1.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel)
	s.Equal("thekaocloud", got.ResolvedModel.Model.Provider)
	s.Equal("glm-5.3-flash", got.ResolvedModel.Model.ID)

	// readable catalog, NO claim for the bare id: renders as-stored
	// (the miss is the stale class — the stamp's pin lives in
	// model_stale_unit_test.go).
	src2 := &countingCatalogSource{catalogs: map[string][]board.ModelCatalogEntry{
		ws: {{Provider: "openai", ID: "gpt-5.5"}},
	}}
	qsvc2 := board.NewService(s.pool, s.cfg, board.WithModelCatalogSource(src2))
	got, err = qsvc2.GetTask(ctx, t1.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel)
	s.Equal("", got.ResolvedModel.Model.Provider, "an unclaimed bare id renders bare — qualification never fabricates")
	s.Equal("glm-5.3-flash", got.ResolvedModel.Model.ID)
}

// TestListTasksModelResolutionBatches (§3's load discipline): a list
// resolves every row's chain with ONE catalog consult per workspace per
// call and ONE epic resolve per DISTINCT epic — never per-row N+1.
func (s *BoardSuite) TestListTasksModelResolutionBatches() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e1 := s.seedEpic(p, "")
	e2 := s.seedEpic(p, "")
	for i := 0; i < 3; i++ {
		epic := e1
		if i == 2 {
			epic = e2
		}
		_, err := s.svc.CreateTask(ctx, s.owner(), epic.ID, "",
			board.TaskInput{Title: "batch story", Description: "the batching pin",
				AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}}}, "")
		s.Require().NoError(err)
	}
	_, err := s.svc.UpdateEpic(ctx, s.owner(), e1.ID, "",
		board.EpicInput{Model: strVal("openai/gpt-5.5")}, "")
	s.Require().NoError(err)

	src := &countingCatalogSource{catalogs: map[string][]board.ModelCatalogEntry{
		ws: {{Provider: "thekaocloud", ID: "glm-5.3-flash"}},
	}}
	qsvc := board.NewService(s.pool, s.cfg, board.WithModelCatalogSource(src))

	rows, err := qsvc.ListTasks(ctx, p.ID, "", "")
	s.Require().NoError(err)
	s.Require().Len(rows, 3)
	s.EqualValues(1, src.calls.Load(), "ONE catalog consult per workspace per list call")
	// The two e1 rows resolve through the epic; the e2 row carries no
	// epic/project/creator value, so its chain resolves NOTHING
	// (absent — the honest-empty render).
	s.Require().NotNil(rows[0].ResolvedModel)
	s.Equal(board.ModelSourceEpic, rows[0].ResolvedModel.Source)
	s.Require().NotNil(rows[1].ResolvedModel)
	s.Equal(board.ModelSourceEpic, rows[1].ResolvedModel.Source)
	assert.Nil(s.T(), rows[2].ResolvedModel, "the second epic's story has an empty chain")

	// A second list within the TTL window costs ZERO further consults.
	_, err = qsvc.ListTasks(ctx, p.ID, "", "")
	s.Require().NoError(err)
	s.EqualValues(1, src.calls.Load(), "the TTL cache serves the window")
}

// TestGetEpicRendersResolvedModel (§7.1): an epic read renders its own
// chain (source epic | project | creator) at the read edge — and the
// list batches the same rendering.
func (s *BoardSuite) TestGetEpicRendersResolvedModel() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	// epic source.
	pEpic := s.seedProject(ws, 2)
	eEpic := s.seedEpic(pEpic, "")
	_, err := s.svc.UpdateEpic(ctx, s.owner(), eEpic.ID, "",
		board.EpicInput{Model: strVal("anthropic/claude-opus-4")}, "")
	s.Require().NoError(err)

	// creator source (no key).
	pCreator := s.seedProject(ws, 2)
	eCreator := s.seedEpic(pCreator, "")
	_, err = s.pool.Exec(ctx, `UPDATE projects SET creator_model_ref=$1 WHERE id=$2`,
		"thekaocloud/glm-5.3-flash", pCreator.ID)
	s.Require().NoError(err)

	got, err := s.svc.GetEpic(ctx, eEpic.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel, "the epic source renders")
	s.Equal("anthropic/claude-opus-4", got.ResolvedModel.Model.String())
	s.Equal(board.ModelSourceEpic, got.ResolvedModel.Source)

	got, err = s.svc.GetEpic(ctx, eCreator.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(got.ResolvedModel)
	s.Equal("thekaocloud/glm-5.3-flash", got.ResolvedModel.Model.String())
	s.Equal(board.ModelSourceCreator, got.ResolvedModel.Source)

	// The list renders the same walk (one project decode per list).
	list, err := s.svc.ListEpics(ctx, pCreator.ID)
	s.Require().NoError(err)
	s.Require().Len(list, 1)
	s.Require().NotNil(list[0].ResolvedModel)
	s.Equal(board.ModelSourceCreator, list[0].ResolvedModel.Source)

	// The epic-OVERRIDE list arm (review round 1's blocker): the
	// list edge carries e.model_ref (the inline SELECT's positional
	// scan mirrors epicColumns/scanEpic), so a row whose OWN override
	// is set renders source=epic on the LIST exactly like GetEpic
	// renders it — a list edge that drops the column would derive
	// project|creator (or nothing) for the same row and desync the
	// two read paths.
	listOwn, err := s.svc.ListEpics(ctx, pEpic.ID)
	s.Require().NoError(err)
	s.Require().Len(listOwn, 1)
	s.Equal("anthropic/claude-opus-4", listOwn[0].Model, "the epic's OWN override lands on the list edge")
	s.Require().NotNil(listOwn[0].ResolvedModel)
	s.Equal(board.ModelSourceEpic, listOwn[0].ResolvedModel.Source, "the list and the per-epic read agree on the source")
}

// TestBoardConfigViewModelTierSources (§7.3): the project tier's config
// view renders sources["model"] ∈ project_override | creator_snapshot
// (the NEW source value) with the effective row's model = the resolved
// PROJECT default; neither override nor snapshot ⇒ the key is ABSENT
// from sources; the user tier NEVER lists the key (it refuses it on
// write — no level feeds a user-tier model).
func (s *BoardSuite) TestBoardConfigViewModelTierSources() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	// Key set: project_override + the effective row = the key.
	pKey := s.seedProject(ws, 2)
	_, err := s.svc.SetProjectBoardConfig(ctx, s.owner(), pKey.ID, "",
		&board.BoardConfigOverride{Model: strVal("thekaocloud/glm-5.3")})
	s.Require().NoError(err)
	view, err := s.svc.GetBoardConfigView(ctx, s.owner(), pKey.ID, "")
	s.Require().NoError(err)
	s.Equal(board.ConfigSourceProjectOverride, view.Sources[board.ConfigKeyModel])
	s.Require().NotNil(view.Effective.Model)
	s.Equal("thekaocloud/glm-5.3", *view.Effective.Model, "the effective row's model = the override")

	// Key unset + snapshot: creator_snapshot + the effective row = the
	// snapshot.
	pSnap := s.seedProject(ws, 2)
	_, err = s.pool.Exec(ctx, `UPDATE projects SET creator_model_ref=$1 WHERE id=$2`,
		"thekaocloud/glm-5.3-flash", pSnap.ID)
	s.Require().NoError(err)
	view, err = s.svc.GetBoardConfigView(ctx, s.owner(), pSnap.ID, "")
	s.Require().NoError(err)
	s.Equal(board.ConfigSourceCreatorSnapshot, view.Sources[board.ConfigKeyModel],
		"the key unset renders the snapshot as the project default's source")
	s.Require().NotNil(view.Effective.Model)
	s.Equal("thekaocloud/glm-5.3-flash", *view.Effective.Model, "the effective row's model = the snapshot")

	// Neither: the key is ABSENT from sources (honest absence — there
	// is no code default for model).
	pNone := s.seedProject(ws, 2)
	view, err = s.svc.GetBoardConfigView(ctx, s.owner(), pNone.ID, "")
	s.Require().NoError(err)
	_, listed := view.Sources[board.ConfigKeyModel]
	s.False(listed, "no override and no snapshot ⇒ the key is not listed at all")
	s.Nil(view.Effective.Model)

	// The user tier NEVER lists the key.
	uview, err := s.svc.GetBoardConfigView(ctx, s.owner(), "", "")
	s.Require().NoError(err)
	_, listed = uview.Sources[board.ConfigKeyModel]
	s.False(listed, "the user tier never lists the model key")
	s.Nil(uview.Effective.Model, "the user tier has no model level to render")
}
