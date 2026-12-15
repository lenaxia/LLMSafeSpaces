// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// model_hierarchy_end_to_end_integration_test.go — the #2307 ACCEPTANCE
// lane's end-to-end family (design 0077 §9 rows 4, 8–13, 17 at the
// chain level — the charter's integration job). The layer lanes pinned
// each level in isolation (storage round-trips, the pure chain walk,
// the app-level switch/spawn arms); THIS family drives the whole chain
// through the REAL service over real PostgreSQL in ONE narrative:
//
//	sessioned create-project (the R1 creator snapshot auto-captured)
//	  → claim  ⇒ the claim carries the CREATOR snapshot, source "creator"
//	  → set the project config key
//	  → claim  ⇒ the claim carries the PROJECT key, source "project"
//	  → set the epic model
//	  → claim  ⇒ the claim carries the EPIC model, source "epic"
//	  → override the story
//	  → claim  ⇒ the claim carries the STORY override, source "story"
//
// …asserting at every leg the THREE consumers of the design's §5/§7:
// the claim's attach (Model + ModelSource — engine.go's spawnAfter
// attach, the dispatch's input), the claim the SPAWNER receives (the
// app spawner's spec["model"] source — rows 8–11's input), and the
// GetTask read edge (resolvedModel + source — row 13's render), plus
// the precedence order proving the chain walk (story → epic → project
// → creator) end-to-end. The stale-fallback and no-drift arms get
// their own tests below (rows 12 and 5 at the claim level).

import (
	"context"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// mutableCatalogSource is the family's catalog seam: the entries are
// swappable mid-test so the stale arm can model "the provider was
// removed AFTER the ref was validated at set time" (the §6 stale
// class is a catalog CHANGE, never a set-time miss).
type mutableCatalogSource struct {
	mu      sync.Mutex
	entries []board.ModelCatalogEntry
	err     error
}

func (m *mutableCatalogSource) WorkspaceModelCatalog(context.Context, string) ([]board.ModelCatalogEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries, m.err
}

func (m *mutableCatalogSource) swap(entries []board.ModelCatalogEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = entries
}

// captureSpawner records the FULL claim at spawn time — the dispatch's
// exact input (the app spawner's spec["model"] is built from this).
type captureSpawner struct {
	mu     sync.Mutex
	claims []*board.Claim
}

func (c *captureSpawner) Spawn(_ context.Context, cl *board.Claim) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claims = append(c.claims, cl)
	return "sess-" + cl.ShortID, nil
}

func (c *captureSpawner) spawned() []*board.Claim {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*board.Claim, len(c.claims))
	copy(out, c.claims)
	return out
}

// mutableModelReader is the R1 capture seam: the session's CURRENT
// model answer, flippable mid-test (the no-drift arm moves it AFTER
// the snapshot's capture).
type mutableModelReader struct {
	mu  sync.Mutex
	ref *board.ModelRef
}

func (r *mutableModelReader) Read(context.Context, string, string) *board.ModelRef {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ref
}

func (r *mutableModelReader) set(ref *board.ModelRef) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ref = ref
}

// e2eCatalogV1 is the family's workspace vocabulary: every ref the
// narrative sets resolves at set time (the belt's qualified-hit arm).
func e2eCatalogV1() []board.ModelCatalogEntry {
	return []board.ModelCatalogEntry{
		{Provider: "thekaocloud", ID: "glm-5.3-flash"},
		{Provider: "thekaocloud", ID: "glm-5.3"},
		{Provider: "anthropic", ID: "claude-opus-4"},
		{Provider: "openai", ID: "gpt-5.5"},
	}
}

// TestModelHierarchyEndToEnd (§9 rows 4, 8–13 at the chain level): one
// narrative through all four levels — create-project captures the
// creator snapshot, then each level's claim carries THAT level's ref
// with the EXACT source vocabulary, the spawner receives the same
// attach, and the read edge renders the same resolved+source.
func (s *BoardSuite) TestModelHierarchyEndToEnd() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	catalog := &mutableCatalogSource{entries: e2eCatalogV1()}
	reader := &mutableModelReader{ref: &board.ModelRef{ID: "glm-5.3-flash", Provider: "thekaocloud"}}
	spawner := &captureSpawner{}
	e2e := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithModelCatalogSource(catalog),
		board.WithSessionModelReader(reader.Read))

	// The sessioned create: the creator snapshot auto-captures from
	// the reader (row 3's chain fact, in the narrative).
	actor := creatorModelActor("sess-e2e-creator", ws)
	p, err := e2e.CreateProject(ctx, actor,
		board.ProjectInput{Name: "e2e hierarchy", TargetWorkspaceID: ws, WorkerSlots: 8, Tags: []string{}}, "")
	s.Require().NoError(err)
	raw := s.rawCreatorModelRef(p.ID)
	s.Require().NotNil(raw, "the sessioned create captured the creator snapshot")
	s.Equal("thekaocloud/glm-5.3-flash", *raw)

	epic := s.seedEpic(p, board.EpicActive)

	// Leg 1 — CREATOR: no story/epic/project level exists yet, so the
	// chain bottoms out at the snapshot.
	story1, err := e2e.CreateTask(ctx, s.owner(), epic.ID, "",
		board.TaskInput{Title: "e2e creator leg", Description: "resolves the creator snapshot",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the snapshot applies"}}}, "")
	s.Require().NoError(err)
	c := s.e2eClaim(e2e, ws)
	s.Require().NotNil(c.Model, "the creator snapshot applies to the claim")
	s.Equal("thekaocloud/glm-5.3-flash", c.Model.String())
	s.Equal(board.ModelSourceCreator, c.ModelSource, "the source vocabulary names the level that supplied the APPLIED ref")
	s.e2eAssertLeg(spawner, story1.ShortID, "thekaocloud/glm-5.3-flash", board.ModelSourceCreator)

	// Leg 2 — PROJECT: the config key shadows the snapshot for every
	// story in the project (the chain's precedence, resolved at claim
	// time — never denormalized).
	_, err = e2e.SetProjectBoardConfig(ctx, s.owner(), p.ID, "",
		&board.BoardConfigOverride{Model: strVal("anthropic/claude-opus-4")})
	s.Require().NoError(err)
	story2, err := e2e.CreateTask(ctx, s.owner(), epic.ID, "",
		board.TaskInput{Title: "e2e project leg", Description: "resolves the project key",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the project key applies"}}}, "")
	s.Require().NoError(err)
	c = s.e2eClaim(e2e, ws)
	s.Require().NotNil(c.Model)
	s.Equal("anthropic/claude-opus-4", c.Model.String())
	s.Equal(board.ModelSourceProject, c.ModelSource)
	s.e2eAssertLeg(spawner, story2.ShortID, "anthropic/claude-opus-4", board.ModelSourceProject)

	// Leg 3 — EPIC: the epic's model shadows the project key for its
	// stories (the R2 retroactivity applies at the same resolve).
	_, err = e2e.UpdateEpic(ctx, s.owner(), epic.ID, "",
		board.EpicInput{Model: strVal("openai/gpt-5.5")}, "")
	s.Require().NoError(err)
	story3, err := e2e.CreateTask(ctx, s.owner(), epic.ID, "",
		board.TaskInput{Title: "e2e epic leg", Description: "resolves the epic model",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the epic model applies"}}}, "")
	s.Require().NoError(err)
	c = s.e2eClaim(e2e, ws)
	s.Require().NotNil(c.Model)
	s.Equal("openai/gpt-5.5", c.Model.String())
	s.Equal(board.ModelSourceEpic, c.ModelSource)
	s.e2eAssertLeg(spawner, story3.ShortID, "openai/gpt-5.5", board.ModelSourceEpic)

	// Leg 4 — STORY: the override wins over every level below it.
	story4, err := e2e.CreateTask(ctx, s.owner(), epic.ID, "",
		board.TaskInput{Title: "e2e story leg", Description: "carries its own override",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the override applies"}},
			Model:              strVal("thekaocloud/glm-5.3")}, "")
	s.Require().NoError(err)
	c = s.e2eClaim(e2e, ws)
	s.Require().NotNil(c.Model)
	s.Equal("thekaocloud/glm-5.3", c.Model.String())
	s.Equal(board.ModelSourceStory, c.ModelSource)
	s.e2eAssertLeg(spawner, story4.ShortID, "thekaocloud/glm-5.3", board.ModelSourceStory)

	// The dispatch sequence as a whole: the spawner saw exactly the
	// four claims, each carrying its level's ref — the app spawner's
	// spec["model"] input (rows 8–11) is fed by this attach.
	disp := spawner.spawned()
	s.Require().Len(disp, 4)
	sources := make([]string, 0, 4)
	for _, cl := range disp {
		s.Require().NotNil(cl.Model, "every dispatch carried a model: %s", cl.ShortID)
		sources = append(sources, cl.ModelSource)
	}
	s.Equal([]string{board.ModelSourceCreator, board.ModelSourceProject, board.ModelSourceEpic, board.ModelSourceStory},
		sources, "the chain precedence walked creator → project → epic → story as the levels landed")
}

// e2eClaim claims the workspace's next story through the family's
// service (the drive's FIFO path).
func (s *BoardSuite) e2eClaim(e2e *board.Service, ws string) *board.Claim {
	c, err := e2e.ClaimNext(context.Background(), "worker-e2e-"+ws, ws)
	s.Require().NoError(err)
	s.Require().NotNil(c.Task)
	s.Require().False(c.Escalated, "expected a grant")
	return c
}

// e2eAssertLeg pins ONE leg's three consumers: the claim the spawner
// received (dispatch input) and the GetTask read edge (resolved+source)
// for the story the claim minted for.
func (s *BoardSuite) e2eAssertLeg(spawner *captureSpawner, storyShortID, wantModel, wantSource string) {
	disp := spawner.spawned()
	s.Require().NotEmpty(disp)
	last := disp[len(disp)-1]
	s.Equal(storyShortID, last.Task.ShortID, "the spawner received the claim for THIS leg's story")
	s.Require().NotNil(last.Model)
	s.Equal(wantModel, last.Model.String(), "the dispatched claim carries the leg's model")
	s.Equal(wantSource, last.ModelSource)

	t, err := s.svc.GetTask(context.Background(), last.Task.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(t.ResolvedModel, "the read edge renders the resolved model")
	s.Equal(wantModel, t.ResolvedModel.Model.String())
	s.Equal(wantSource, t.ResolvedModel.Source, "the read edge's source names the same level the claim attached")
}

// TestModelHierarchyEndToEnd_StaleFallbackAtClaim (§9 row 12's claim
// arm): a ref VALID at set time goes STALE when the provider leaves the
// workspace catalog — the claim attach becomes (nil, "") (the dispatch
// carries NO model key: the harness default applies — never a silently
// dead model), and the read edge stamps model_stale on the story while
// the resolved render still names the (stale) ref and its source.
func (s *BoardSuite) TestModelHierarchyEndToEnd_StaleFallbackAtClaim() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	catalog := &mutableCatalogSource{entries: e2eCatalogV1()}
	spawner := &captureSpawner{}
	e2e := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithModelCatalogSource(catalog))

	p, err := e2e.CreateProject(ctx, s.owner(),
		board.ProjectInput{Name: "e2e stale", TargetWorkspaceID: ws, WorkerSlots: 4, Tags: []string{}}, "")
	s.Require().NoError(err)
	epic := s.seedEpic(p, board.EpicActive)

	// Set-time: thekaocloud is IN the catalog — the belt accepts and
	// stores the qualified ref.
	story, err := e2e.CreateTask(ctx, s.owner(), epic.ID, "",
		board.TaskInput{Title: "e2e stale leg", Description: "its provider vanishes after set",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the stale fallback applies"}},
			Model:              strVal("thekaocloud/glm-5.3-flash")}, "")
	s.Require().NoError(err)

	// The provider leaves the workspace catalog (the §6 stale class).
	catalog.swap([]board.ModelCatalogEntry{{Provider: "anthropic", ID: "claude-opus-4"}})
	// A fresh service: the read edge's TTL cache must not answer the
	// pre-swap vocabulary (the suite shares one process-wide cache per
	// service instance — a new instance is the honest clock).
	stale := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithModelCatalogSource(catalog))

	c := s.e2eClaim(stale, ws)
	s.Equal(story.ShortID, c.Task.ShortID)
	s.Nil(c.Model, "the stale ref falls back: the dispatch carries NO model key")
	s.Empty(c.ModelSource, "no source rides a nil attach")
	s.Empty(spawner.spawned()[len(spawner.spawned())-1].Model, "the spawned claim's dispatch input carries no model either")

	t, err := stale.GetTask(ctx, story.ID, "")
	s.Require().NoError(err)
	s.Require().NotNil(t.ResolvedModel, "the chain still renders the ref it would have applied")
	s.Equal("thekaocloud/glm-5.3-flash", t.ResolvedModel.Model.String())
	s.Equal(board.ModelSourceStory, t.ResolvedModel.Source)
	s.True(t.ModelStale, "the read edge stamps model_stale — the observable stale marker (never silent)")
}

// TestModelHierarchyEndToEnd_SnapshotNoDriftAtClaim (§9 row 5's claim
// arm — R1 at the application point): the creator session's LIVE model
// moving after the create never drifts the snapshot — a claim minted
// after the move still applies the CAPTURED ref, and the stored column
// never moved either.
func (s *BoardSuite) TestModelHierarchyEndToEnd_SnapshotNoDriftAtClaim() {
	ctx := context.Background()
	ws := s.seedWorkspace()

	catalog := &mutableCatalogSource{entries: e2eCatalogV1()}
	reader := &mutableModelReader{ref: &board.ModelRef{ID: "glm-5.3-flash", Provider: "thekaocloud"}}
	spawner := &captureSpawner{}
	e2e := board.NewService(s.pool, s.cfg,
		board.WithWorkerSpawner(spawner.Spawn),
		board.WithModelCatalogSource(catalog),
		board.WithSessionModelReader(reader.Read))

	actor := creatorModelActor("sess-e2e-drift", ws)
	p, err := e2e.CreateProject(ctx, actor,
		board.ProjectInput{Name: "e2e no-drift", TargetWorkspaceID: ws, WorkerSlots: 4, Tags: []string{}}, "")
	s.Require().NoError(err)

	// The creator session changes its model AFTER the create.
	reader.set(&board.ModelRef{ID: "claude-opus-4", Provider: "anthropic"})

	epic := s.seedEpic(p, board.EpicActive)
	story, err := e2e.CreateTask(ctx, s.owner(), epic.ID, "",
		board.TaskInput{Title: "e2e no-drift leg", Description: "claims after the creator moved",
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "the snapshot holds"}}}, "")
	s.Require().NoError(err)

	c := s.e2eClaim(e2e, ws)
	s.Equal(story.ShortID, c.Task.ShortID)
	s.Require().NotNil(c.Model, "the snapshot still applies")
	s.Equal("thekaocloud/glm-5.3-flash", c.Model.String(), "the CAPTURED ref — never the reader's new answer")
	s.Equal(board.ModelSourceCreator, c.ModelSource)

	raw := s.rawCreatorModelRef(p.ID)
	s.Require().NotNil(raw)
	s.Equal("thekaocloud/glm-5.3-flash", *raw, "the snapshot column never moved")
}
