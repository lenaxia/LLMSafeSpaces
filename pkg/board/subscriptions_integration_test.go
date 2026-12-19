// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// subscriptions_integration_test.go — design 0076 §4/§5's REGISTRY pins
// against a real Postgres (the BoardSuite harness): the admission
// guards (terminal refusal, closed vocabulary, cap, idempotent
// upsert), the matcher's consult (ONE indexed statement resolving the
// direct entity's edges AND the parent epic's), the terminal/delete
// edge drops, the drain predicate, and the lazy sweep.

import (
	"context"
	"fmt"
	"sync"

	"github.com/google/uuid"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func (s *BoardSuite) subStore() *board.SubscriptionStore {
	return board.NewSubscriptionStore(s.pool)
}

func (s *BoardSuite) TestSubscriptions_SubscribeGuardsAndIdempotence() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")
	t1 := s.seedTask(e, "story one", nil, true)

	// A live story admits; a re-subscribe updates the events set and
	// returns the SAME row (the upsert).
	row, err := st.Subscribe(ctx, board.SubscribeInput{
		EntityKind: "task", EntityID: t1.ID, Subscriber: "ses-alpha",
		Events: []string{"failed"},
	})
	s.Require().NoError(err)
	s.Equal(t1.ID, row.EntityID)
	s.Equal("ses-alpha", row.Subscriber)
	s.Equal([]string{"failed"}, row.Events)

	row2, err := st.Subscribe(ctx, board.SubscribeInput{
		EntityKind: "task", EntityID: t1.ShortID, Subscriber: "ses-alpha",
		Events: []string{"done"},
	})
	s.Require().NoError(err)
	s.Equal(row.ID, row2.ID, "re-subscribe is an upsert on (entity, subscriber)")
	s.Equal([]string{"done"}, row2.Events, "the events set updates")

	// Short-id admission resolves canonically.
	row3, err := st.Subscribe(ctx, board.SubscribeInput{
		EntityKind: "task", EntityID: t1.ShortID, Subscriber: "ses-beta", Events: nil,
	})
	s.Require().NoError(err)
	s.Equal(t1.ID, row3.EntityID)
	s.Empty(row3.Events, "nil events = the all-events default (stored empty)")

	// Unknown ids refuse loudly (the #1663 near-miss machinery).
	_, err = st.Subscribe(ctx, board.SubscribeInput{
		EntityKind: "task", EntityID: "tsk-nonexistent-phrase", Subscriber: "ses-x"})
	s.Require().Error(err)
	var nf *board.NotFoundError
	s.Require().ErrorAs(err, &nf, "an unresolvable entity is the 404 class")

	// The closed vocabulary refuses unknown event names.
	_, err = st.Subscribe(ctx, board.SubscribeInput{
		EntityKind: "task", EntityID: t1.ID, Subscriber: "ses-x",
		Events: []string{"gaps"}}) // gaps is an EPIC/PROJECT term — story edges see their own failed/question/done only
	s.Require().Error(err)
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Equal(board.GuardInput, guard.Code)

	// The RETIRED names refuse loudly everywhere (the vocabulary
	// replacement — stage_changed and drained are progress, never
	// wakes).
	_, err = st.Subscribe(ctx, board.SubscribeInput{
		EntityKind: "task", EntityID: t1.ID, Subscriber: "ses-x",
		Events: []string{"stage_changed"}})
	s.Require().Error(err)
	s.Require().ErrorAs(err, &guard)
	_, err = st.Subscribe(ctx, board.SubscribeInput{
		EntityKind: "epic", EntityID: e.ID, Subscriber: "ses-x",
		Events: []string{"drained"}})
	s.Require().Error(err)
	s.Require().ErrorAs(err, &guard)

	// An EPIC edge admits the exception and terminal names (the wake
	// vocabulary is ONE set; the admission set is what that kind can
	// receive).
	_, err = st.Subscribe(ctx, board.SubscribeInput{
		EntityKind: "epic", EntityID: e.ID, Subscriber: "ses-epic-alpha",
		Events: []string{"failed", "question", "gaps", "completed"}})
	s.Require().NoError(err)

	// Unknown kinds refuse.
	_, err = st.Subscribe(ctx, board.SubscribeInput{EntityKind: "tag", EntityID: t1.ID, Subscriber: "ses-x"})
	s.Require().ErrorAs(err, &guard)
	s.Equal(board.GuardSubscriptionKind, guard.Code)
}

func (s *BoardSuite) TestSubscriptions_TerminalEntityRefuses() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")
	done := s.seedTask(e, "done story", nil, true)
	s.seedStage(done, board.StageDone)

	_, err := st.Subscribe(ctx, board.SubscribeInput{EntityKind: "task", EntityID: done.ID, Subscriber: "ses-alpha"})
	s.Require().Error(err)
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Equal(board.GuardEntityTerminal, guard.Code, "a done story has nothing left to watch")

	// Epic completed and project archived refuse with the terminal reason.
	_, err = s.pool.Exec(ctx, `UPDATE epics SET status='completed' WHERE id=$1`, e.ID)
	s.Require().NoError(err)
	_, err = st.Subscribe(ctx, board.SubscribeInput{EntityKind: "epic", EntityID: e.ID, Subscriber: "ses-alpha"})
	s.Require().ErrorAs(err, &guard)
	s.Equal(board.GuardEntityTerminal, guard.Code)
}

func (s *BoardSuite) TestSubscriptions_TheCap() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")
	t1 := s.seedTask(e, "capped story", nil, true)
	for i := 0; i < 32; i++ {
		_, err := st.Subscribe(ctx, board.SubscribeInput{
			EntityKind: "task", EntityID: t1.ID, Subscriber: fmt.Sprintf("ses-%02d", i)})
		s.Require().NoError(err)
	}
	_, err := st.Subscribe(ctx, board.SubscribeInput{EntityKind: "task", EntityID: t1.ID, Subscriber: "ses-overflow"})
	s.Require().Error(err)
	var guard *board.GuardError
	s.Require().ErrorAs(err, &guard)
	s.Equal(board.GuardSubscriptionCap, guard.Code, "≤ 32 subscribers per entity")

	// An EXISTING subscriber re-subscribes past the cap (upsert, not a new edge).
	_, err = st.Subscribe(ctx, board.SubscribeInput{EntityKind: "task", EntityID: t1.ID, Subscriber: "ses-00"})
	s.Require().NoError(err)
}

func (s *BoardSuite) TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")
	t1 := s.seedTask(e, "watched story", nil, true)
	t2 := s.seedTask(e, "unwatched sibling", nil, true)

	_, err := st.Subscribe(ctx, board.SubscribeInput{EntityKind: "task", EntityID: t1.ID, Subscriber: "ses-story"})
	s.Require().NoError(err)
	_, err = st.Subscribe(ctx, board.SubscribeInput{EntityKind: "epic", EntityID: e.ID, Subscriber: "ses-epic"})
	s.Require().NoError(err)
	_, err = st.Subscribe(ctx, board.SubscribeInput{EntityKind: "project", EntityID: p.ID, Subscriber: "ses-project"})
	s.Require().NoError(err)

	// ONE consult for a task event resolves the task's edges, the
	// parent epic's AND the containing project's (the derived flips
	// fire to epic watchers; the story vocabulary propagates
	// hierarchically to the containing epic's AND project's
	// subscribers — 2026-12-13's fan-out).
	edges, err := st.EdgesForEntity(ctx, t1.ID, "")
	s.Require().NoError(err)
	s.Len(edges, 3)
	kinds := map[string]string{}
	for _, edge := range edges {
		kinds[edge.Subscriber] = edge.EntityKind
	}
	s.Equal("task", kinds["ses-story"])
	s.Equal("epic", kinds["ses-epic"])
	s.Equal("project", kinds["ses-project"])

	// The unwatched sibling consults its epic's AND its project's edges
	// too (the flip triggers evaluate on ANY story's events; the story
	// vocabulary propagates for ANY story's events).
	edges, err = st.EdgesForEntity(ctx, t2.ID, "")
	s.Require().NoError(err)
	s.Len(edges, 2)
	kinds2 := map[string]string{}
	for _, edge := range edges {
		kinds2[edge.Subscriber] = edge.EntityKind
	}
	s.Equal("epic", kinds2["ses-epic"])
	s.Equal("project", kinds2["ses-project"])

	// The epicHint path (delete_task: the row is gone post-commit) —
	// the snapshot's epic resolves without the tasks read, and the
	// project arm (keyed off the gone task row's project_id) resolves
	// nothing: DELETION WAKES NOBODY.
	//
	// Live-row shape, asserted honestly first: the story's own edges
	// are dropped; the epic's and the project's still resolve (the row
	// is alive, so the project arm fires).
	_, err = st.DeleteEntityEdges(ctx, t1.ID)
	s.Require().NoError(err)
	edges, err = st.EdgesForEntity(ctx, t1.ID, "")
	s.Require().NoError(err)
	s.Len(edges, 2, "the LIVE task row consults its epic's AND its project's edges (its own are dropped)")
	kindsLive := map[string]string{}
	for _, edge := range edges {
		kindsLive[edge.Subscriber] = edge.EntityKind
	}
	s.Equal("epic", kindsLive["ses-epic"])
	s.Equal("project", kindsLive["ses-project"])

	// Now make the row ACTUALLY gone (the delete_task commit removes it;
	// the subscription edges survive the row's removal — the sweep owns
	// strays) and consult via the hint: the epic's edges ride the hint,
	// the project arm finds no task row and resolves nothing.
	_, err = s.svc.DeleteTask(ctx, s.owner(), t1.ID, "", false, "")
	s.Require().NoError(err)
	edges, err = st.EdgesForEntity(ctx, t1.ID, e.ID)
	s.Require().NoError(err)
	s.Len(edges, 1, "the GONE task's project arm resolves nothing — the epic's edges ride the hint alone")
	for _, edge := range edges {
		s.Equal("epic", edge.EntityKind, "a deleted task's consult carries its epic only (deletion wakes nobody)")
	}

	// No subscriber of ANY kind: zero edges, one indexed miss.
	_, err = st.DeleteEntityEdges(ctx, e.ID)
	s.Require().NoError(err)
	_, err = st.DeleteEntityEdges(ctx, p.ID)
	s.Require().NoError(err)
	edges, err = st.EdgesForEntity(ctx, t1.ID, "")
	s.Require().NoError(err)
	s.Empty(edges)
}

// TestSubscriptions_ConsultResolvesProjectEdgesForEpicEvents pins the
// 2026-12-13 amendment's EPIC arm: an EPIC event's consult resolves the
// epic's own edges AND the containing project's (the epic's gaps
// question and completed terminal reach project subscribers) — one
// indexed statement, the same consult.
func (s *BoardSuite) TestSubscriptions_ConsultResolvesProjectEdgesForEpicEvents() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")
	// The unwatched sibling: seedEpic's argument is a STATUS — the
	// sibling's name is irrelevant, only its zero edges matter.
	other := s.seedEpic(p, "active")

	_, err := st.Subscribe(ctx, board.SubscribeInput{EntityKind: "epic", EntityID: e.ID, Subscriber: "ses-epic"})
	s.Require().NoError(err)
	_, err = st.Subscribe(ctx, board.SubscribeInput{EntityKind: "project", EntityID: p.ID, Subscriber: "ses-project"})
	s.Require().NoError(err)

	// The epic's consult carries the epic's AND the project's edges.
	edges, err := st.EdgesForEntity(ctx, e.ID, "")
	s.Require().NoError(err)
	s.Len(edges, 2)
	kinds := map[string]string{}
	for _, edge := range edges {
		kinds[edge.Subscriber] = edge.EntityKind
	}
	s.Equal("epic", kinds["ses-epic"])
	s.Equal("project", kinds["ses-project"])

	// The unwatched sibling epic consults the project's edges too (a
	// project watch is a watch of every epic inside it).
	edges, err = st.EdgesForEntity(ctx, other.ID, "")
	s.Require().NoError(err)
	s.Len(edges, 1)
	s.Equal("project", edges[0].EntityKind)

	// A project event consults its own edges only — the epic arm is
	// inert for projects, exactly as the project arm is for epic rows
	// resolving OTHER projects.
	edges, err = st.EdgesForEntity(ctx, p.ID, "")
	s.Require().NoError(err)
	s.Len(edges, 1)
	s.Equal("project", edges[0].EntityKind)
}

func (s *BoardSuite) TestSubscriptions_EpicFlipStateDrainPredicate() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")
	story := s.seedTask(e, "story", nil, true)
	s.seedWrapupTask(e) // the engine-shaped wrap-up row (born in_review)

	// Not drained: a non-done story exists (kind='story' only — the
	// wrap-up row never counts, the design's §5 predicate).
	state, err := st.EpicFlipState(ctx, e.ID)
	s.Require().NoError(err)
	s.False(state.Drained)
	s.Equal("active", state.Status)

	// story → done, wrap-up row stays in_review: DRAINED (the
	// wrapup row is excluded from the predicate).
	s.seedStage(story, board.StageDone)
	state, err = st.EpicFlipState(ctx, e.ID)
	s.Require().NoError(err)
	s.True(state.Drained, "no non-done kind='story' task remains — the epic is drained")

	// The project status read.
	status, err := st.ProjectStatusOf(ctx, p.ID)
	s.Require().NoError(err)
	s.Equal("active", status)
}

func (s *BoardSuite) TestSubscriptions_UnsubscribeAndSubscriberSweep() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")
	t1 := s.seedTask(e, "story", nil, true)

	_, err := st.Subscribe(ctx, board.SubscribeInput{EntityKind: "task", EntityID: t1.ID, Subscriber: "ses-alpha"})
	s.Require().NoError(err)
	_, err = st.Subscribe(ctx, board.SubscribeInput{EntityKind: "epic", EntityID: e.ID, Subscriber: "ses-alpha"})
	s.Require().NoError(err)

	// Unsubscribe is idempotent (short id and uuid both address).
	removed, err := st.Unsubscribe(ctx, "task", t1.ShortID, "ses-alpha")
	s.Require().NoError(err)
	s.True(removed)
	removed, err = st.Unsubscribe(ctx, "task", t1.ShortID, "ses-alpha")
	s.Require().NoError(err)
	s.False(removed, "the absent edge is a no-op success")

	// The dead-subscriber drop takes EVERY edge.
	n, err := st.DeleteSubscriberEdges(ctx, "ses-alpha")
	s.Require().NoError(err)
	s.Equal(int64(1), n)
	edges, err := st.EdgesForEntity(ctx, e.ID, "")
	s.Require().NoError(err)
	s.Empty(edges)
}

func (s *BoardSuite) TestSubscriptions_LazySweepDropsOrphansAndArchived() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")
	live := s.seedTask(e, "live story", nil, true)
	dead := s.seedTask(e, "deleted story", nil, true)
	done := s.seedTask(e, "done story", nil, true)
	s.seedStage(done, board.StageDone)

	_, err := st.Subscribe(ctx, board.SubscribeInput{EntityKind: "task", EntityID: live.ID, Subscriber: "ses-live"})
	s.Require().NoError(err)
	// The terminal-ENTITY guard refuses subscribing to a done story —
	// so the done-task edge (the state whose terminal-event delete was
	// missed: the sweep's reason to exist) is inserted directly, as is
	// the deleted-task edge's row.
	s.seedEdgeDirect(dead.ID, "ses-dead")
	s.seedEdgeDirect(done.ID, "ses-done")

	// Entity deletion: the row goes, the sweep drops its edge.
	_, err = s.pool.Exec(ctx, `DELETE FROM tasks WHERE id=$1`, dead.ID)
	s.Require().NoError(err)

	// Project archive: EVERY edge under the project drops (archived
	// projects stop ALL wakes).
	archivedWs := s.seedWorkspace()
	archivedP := s.seedProject(archivedWs, 2)
	archivedE := s.seedEpic(archivedP, "active")
	archivedT := s.seedTask(archivedE, "frozen story", nil, true)
	_, err = st.Subscribe(ctx, board.SubscribeInput{EntityKind: "task", EntityID: archivedT.ID, Subscriber: "ses-frozen"})
	s.Require().NoError(err)
	_, err = s.pool.Exec(ctx, `UPDATE projects SET status='archived' WHERE id=$1`, archivedP.ID)
	s.Require().NoError(err)

	n, err := st.SweepOrphanEdges(ctx)
	s.Require().NoError(err)
	s.Equal(int64(3), n, "the deleted row's edge, the done task's edge, and the archived project's edge")

	// The live story's edge survives.
	edges, err := st.EdgesForEntity(ctx, live.ID, "")
	s.Require().NoError(err)
	s.Len(edges, 1)
}

// seedEdgeDirect inserts one registry row without the admission guards
// (the sweep's input states: an edge on an entity that terminalized or
// vanished between the event and the sweep — exactly the litter the
// lazy sweep exists to converge).
func (s *BoardSuite) seedEdgeDirect(entityID, subscriber string) {
	_, err := s.pool.Exec(context.Background(), `
		INSERT INTO board_subscriptions (project_id, entity_kind, entity_id, subscriber, events)
		SELECT t.project_id, 'task', t.id, $2, '{}' FROM tasks t WHERE t.id = $1`,
		entityID, subscriber)
	s.Require().NoError(err)
}

// seedStage force-sets a task's stage (the suite's direct-write shape —
// these pins are about the REGISTRY, not the stage machine).
func (s *BoardSuite) seedStage(t *board.Task, stage string) {
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET stage=$2 WHERE id=$1`, t.ID, stage)
	s.Require().NoError(err)
}

// seedWrapupTask inserts an engine-shaped wrap-up row (kind='wrapup',
// born in_review — wrapup.go's mint column set) — the drain
// predicate's exclusion class.
func (s *BoardSuite) seedWrapupTask(e *board.Epic) *board.Task {
	ctx := context.Background()
	id := uuid.NewString()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO tasks (id, project_id, epic_id, short_id, title, description,
		                   stage, kind, project_name, epic_name, tags, acceptance_criteria)
		VALUES ($1, $2, $3, $4, $5, '', 'in_review', 'wrapup', $6, $7, '{wrapup}', '[]')`,
		id, e.ProjectID, e.ID, "tsk-w"+id[:7], "wrap-up "+e.Title, e.ProjectName, e.Title)
	s.Require().NoError(err)
	return &board.Task{ID: id, ProjectID: e.ProjectID, EpicID: e.ID, Stage: "in_review", Kind: "wrapup"}
}

// --- review round 0: the cap's atomic admission ----------------------------------

// TestSubscriptions_CapConcurrentAdmissions pins the advisory-lock
// admission: subscriptionCap+8 DISTINCT subscribers race for the
// entity's slots from concurrent goroutines (the two-replica shape —
// the count-then-insert TOCTOU let both final-slot admissions land).
// The lock serializes admissions per entity: exactly the cap's worth
// of edges commit, every overflow is the loud cap guard, and the
// final count never overshoots the storm backstop.
func (s *BoardSuite) TestSubscriptions_CapConcurrentAdmissions() {
	ctx := context.Background()
	st := s.subStore()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, "active")

	const racers = 40 // subscriptionCap (32) + 8 overflows
	type outcome struct {
		err error
	}
	outcomes := make(chan outcome, racers)
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := st.Subscribe(ctx, board.SubscribeInput{
				EntityKind: "epic", EntityID: e.ID, Subscriber: fmt.Sprintf("ses-race-%02d", i)})
			outcomes <- outcome{err: err}
		}(i)
	}
	wg.Wait()
	close(outcomes)

	admitted, refused := 0, 0
	for o := range outcomes {
		if o.err == nil {
			admitted++
			continue
		}
		var guard *board.GuardError
		s.Require().ErrorAs(o.err, &guard, "every refusal is the cap guard, never a raw error")
		s.Equal(board.GuardSubscriptionCap, guard.Code)
		refused++
	}
	s.Equal(32, admitted, "exactly the cap's worth of edges commit")
	s.Equal(racers-32, refused, "every overflow is refused loudly")
	s.Equal(32, s.subscriptionRowCount(e.ID), "the storm backstop never overshoots under concurrency")
}

// subscriptionRowCount counts one entity's committed edges (the cap
// pin's read-back).
func (s *BoardSuite) subscriptionRowCount(entityID string) int {
	var n int
	s.Require().NoError(s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM board_subscriptions WHERE entity_id=$1`, entityID).Scan(&n))
	return n
}
