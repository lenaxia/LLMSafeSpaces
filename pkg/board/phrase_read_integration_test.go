// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package board_test

// phrase_read_integration_test.go — #1922 red-first pins: the board's
// public read edge serves the #1756 PHRASE for assignee/actor session
// ids (read-time translation; the stored rows stay canonical), with the
// #1817/#1821 degraded posture (raw + deprecation flag) while the
// design-0066 registration seam has not yet observed the session.
//
// Born-RED on pristine main: every warm leg observes the raw harness id
// (scanTask copies t.assignee_session verbatim — the leak), so the
// phrase assertions fail until the read-edge translation lands.

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// jsonOf renders a row as its wire form (the pins assert the wire
// contract — no raw harness id, no *_deprecated field — through the
// JSON).
func jsonOf(s *BoardSuite, v any) string {
	b, err := json.Marshal(v)
	s.Require().NoError(err)
	return string(b)
}

// seedPhraseRow registers a session_index row (the design-0066 warm
// posture: the proxy observed the session and the phrase was minted).
func (s *BoardSuite) seedPhraseRow(wsID, sessionID, phrase string) {
	_, err := s.pool.Exec(context.Background(), `
		INSERT INTO session_index (workspace_id, session_id, short_id, title, message_count)
		VALUES ($1, $2, $3, 'phrase pin', 1)
		ON CONFLICT (workspace_id, session_id) DO UPDATE SET short_id = EXCLUDED.short_id`,
		wsID, sessionID, phrase)
	s.Require().NoError(err)
}

// claimWithAssignee claims the next task and stamps a canonical harness
// id as the assignee (the production spawn stamp, engine.go:487).
func (s *BoardSuite) claimWithAssignee(wsID string) (*board.Claim, string) {
	c := s.claimOrFail(wsID)
	raw := "ses_" + uuid.NewString()
	_, err := s.pool.Exec(context.Background(),
		`UPDATE tasks SET assignee_session=$1 WHERE id=$2`, raw, c.TaskID)
	s.Require().NoError(err)
	return c, raw
}

// managerActorOn builds the manager-grade actor — any in-workspace
// session post-repeal (ruling 2026-10-27 /
// tsk-copper-refectory-generates); the harness-attested SessionID
// attributes the audit row.
func (s *BoardSuite) managerActorOn(wsID, sessionID string) board.Actor {
	return board.Actor{Kind: board.ActorUser, UserID: testUser,
		Surface: board.SurfaceAgentManager, WorkspaceID: wsID, SessionID: sessionID}
}

// TestReads_AssigneePhraseTranslation pins the WARM posture: with the
// session_index row present (phrase minted), every task-bearing public
// read serves the phrase — never the raw harness id — without the
// deprecation flag, and the STORED row stays canonical.
func (s *BoardSuite) TestReads_AssigneePhraseTranslation() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "phrase pin work", nil, true)

	claim, raw := s.claimWithAssignee(ws)
	const phrase = "amber-falcon-glides"
	s.seedPhraseRow(ws, raw, phrase)
	s.seedPhraseRowCleanup(ws)

	// The drawer's read.
	got, err := s.svc.GetTask(ctx, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), phrase, got.AssigneeSession, "GetTask serves the phrase")
	assert.NotContains(s.T(), jsonOf(s, got), raw, "warm row carries no deprecation flag")
	assert.NotContains(s.T(), got.AssigneeSession, "ses_", "the raw harness id never leaves the read edge")

	// The project detail listing.
	tasks, err := s.svc.ListTasks(ctx, p.ID, "", "")
	require.NoError(s.T(), err)
	require.Len(s.T(), tasks, 1)
	assert.Equal(s.T(), phrase, tasks[0].AssigneeSession, "ListTasks serves the phrase")
	assert.NotContains(s.T(), jsonOf(s, tasks[0]), raw)

	// Board-wide search.
	res, err := s.svc.SearchTasks(ctx, testUser, "phrase pin", board.SearchFilters{})
	require.NoError(s.T(), err)
	require.Len(s.T(), res.Results, 1)
	assert.Equal(s.T(), phrase, res.Results[0].AssigneeSession, "SearchTasks serves the phrase")

	// Health leases — both perimeters.
	h, err := s.svc.BoardHealth(ctx, testUser)
	require.NoError(s.T(), err)
	require.Len(s.T(), h.ActiveLeases, 1)
	assert.Equal(s.T(), phrase, h.ActiveLeases[0].AssigneeSession, "BoardHealth lease serves the phrase")
	assert.NotContains(s.T(), jsonOf(s, h.ActiveLeases[0]), raw)

	hw, err := s.svc.BoardHealthInWorkspace(ctx, ws)
	require.NoError(s.T(), err)
	require.Len(s.T(), hw.ActiveLeases, 1)
	assert.Equal(s.T(), phrase, hw.ActiveLeases[0].AssigneeSession, "BoardHealthInWorkspace lease serves the phrase")

	// The agent-surface projections (manager board_list / worker
	// board_read ride these).
	wsTasks, _, err := s.svc.ListTasksInWorkspace(ctx, ws, p.ID, "", "", "")
	require.NoError(s.T(), err)
	require.Len(s.T(), wsTasks, 1)
	assert.Equal(s.T(), phrase, wsTasks[0].AssigneeSession, "ListTasksInWorkspace serves the phrase")

	wt, err := s.svc.GetTaskInWorkspace(ctx, ws, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), phrase, wt.AssigneeSession, "GetTaskInWorkspace serves the phrase")

	// Write echoes (the filing's stage-move echo class): the worker's
	// token-guarded in_progress→in_review move returns the task row.
	worker := board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceAgent,
		ClaimToken: claim.ClaimToken, WorkspaceID: ws}
	moved, err := s.svc.MoveStage(ctx, worker, t1.ID, "", board.StageInReview, "https://example.test/evidence", "")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), phrase, moved.AssigneeSession, "MoveStage echo serves the phrase")

	// Storage stays canonical: the stored row was NEVER rewritten.
	stored := s.rawTask(t1.ID)
	require.NotNil(s.T(), stored.Assignee)
	assert.Equal(s.T(), raw, *stored.Assignee, "the stored assignee_session stays the canonical harness id (read-time translation only)")
}

// seedPhraseRowCleanup keeps the suite's session_index seed isolated to
// this workspace (the harness truncates board tables only).
func (s *BoardSuite) seedPhraseRowCleanup(wsID string) {
	s.T().Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(),
			`DELETE FROM session_index WHERE workspace_id=$1`, wsID)
	})
}

// TestReads_AssigneePhraseColdDegrade pins the unknown-session posture
// (full session ids retired, owner decision 2026-12-31): while the
// registry has not registered the session the assignee field is OMITTED
// — never the raw harness id, never a *_deprecated flag — and the row
// CONVERGES to the phrase on the very next read once minted.
func (s *BoardSuite) TestReads_AssigneePhraseColdDegrade() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "cold degrade pin", nil, true)

	claim, raw := s.claimWithAssignee(ws)
	s.seedPhraseRowCleanup(ws)
	require.NotEmpty(s.T(), claim.ClaimToken)

	got, err := s.svc.GetTask(ctx, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Empty(s.T(), got.AssigneeSession, "an unregistered assignee is omitted (never the raw harness id)")
	assert.NotContains(s.T(), jsonOf(s, got), raw)
	assert.NotContains(s.T(), jsonOf(s, got), "_session_deprecated")

	h, err := s.svc.BoardHealth(ctx, testUser)
	require.NoError(s.T(), err)
	require.Len(s.T(), h.ActiveLeases, 1)
	assert.Empty(s.T(), h.ActiveLeases[0].AssigneeSession, "the health lease omits it too")
	assert.NotContains(s.T(), jsonOf(s, h), raw)

	// Convergence: once the seam registers the session, the next read
	// serves the phrase and clears the flag.
	s.seedPhraseRow(ws, raw, "quiet-harbor-drifts")
	got, err = s.svc.GetTask(ctx, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "quiet-harbor-drifts", got.AssigneeSession, "the read converges to the phrase once minted")
	assert.NotContains(s.T(), jsonOf(s, got), raw)
}

// TestReads_ImplementerSessionPhrase pins the 2026-10-29 owner ruling's
// read edge: implementer_session (#1959's bounce identity, captured at
// the in_progress→in_review forward exit) is EXPOSED on the public task
// reads with the same #1922 translation — the phrase once minted,
// omitted while unregistered — while the stored row stays canonical.
func (s *BoardSuite) TestReads_ImplementerSessionPhrase() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "implementer phrase pin", nil, true)
	s.seedPhraseRowCleanup(ws)

	claim, raw := s.claimWithAssignee(ws)
	worker := board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceAgent,
		ClaimToken: claim.ClaimToken, WorkspaceID: ws}

	// Cold window: the forward exit captures the RAW implementer and no
	// session_index row exists yet — the read omits it.
	_, err := s.svc.MoveStage(ctx, worker, t1.ID, "", board.StageInReview, "https://example.test/evidence", "")
	require.NoError(s.T(), err)

	got, err := s.svc.GetTask(ctx, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Empty(s.T(), got.ImplementerSession, "an unregistered implementer is omitted (never the raw harness id)")
	assert.NotContains(s.T(), jsonOf(s, got), raw)

	// The listing surface rides the same seam.
	tasks, err := s.svc.ListTasks(ctx, p.ID, "", "")
	require.NoError(s.T(), err)
	require.Len(s.T(), tasks, 1)
	assert.Empty(s.T(), tasks[0].ImplementerSession, "ListTasks omits the unregistered implementer")
	assert.NotContains(s.T(), jsonOf(s, tasks[0]), raw)

	// Convergence: mint the phrase — the next read serves it on BOTH
	// session fields, flag-free.
	s.seedPhraseRow(ws, raw, "amber-falcon-glides")
	got, err = s.svc.GetTask(ctx, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "amber-falcon-glides", got.AssigneeSession, "the assignee converges to the phrase")
	assert.Equal(s.T(), "amber-falcon-glides", got.ImplementerSession, "the implementer converges to the phrase (same consult)")
	assert.NotContains(s.T(), jsonOf(s, got), "_session_deprecated", "rows carry no *_deprecated field")
	assert.NotContains(s.T(), got.ImplementerSession, "ses_", "the raw harness id never leaves the read edge")

	wt, err := s.svc.GetTaskInWorkspace(ctx, ws, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "amber-falcon-glides", wt.ImplementerSession, "GetTaskInWorkspace (the MCP board_read surface) serves the implementer phrase")

	// Storage stays canonical: the forward exit wrote the raw harness
	// id into BOTH columns (read-time translation only).
	var storedAssignee, storedImplementer string
	require.NoError(s.T(), s.pool.QueryRow(ctx,
		`SELECT coalesce(assignee_session,''), coalesce(implementer_session,'') FROM tasks WHERE id=$1`, t1.ID).
		Scan(&storedAssignee, &storedImplementer))
	assert.Equal(s.T(), raw, storedAssignee, "the stored assignee_session stays the canonical harness id")
	assert.Equal(s.T(), raw, storedImplementer, "the stored implementer_session stays the canonical harness id")
}

// TestReads_TaskEventsPayloadSnapshots pins the events-read payload leg
// (review round 1, Finding 1): delete/cascade events embed the task's
// full snapshot (snapshotOf) in the payload, and since the 2026-10-29
// ruling put implementer_session on the wire the snapshot carries BOTH
// raw session fields — the REST task-events read must translate them
// exactly like the SSE emission edge does (phrase when minted; raw +
// the per-field deprecation flag in the cold window), never serving an
// unflagged raw id. The stored audit rows stay canonical.
//
// Routing note: a deleted task's own timeline is hidden behind
// TaskEvents' resolveTask gate (the row is gone — honest 404), so the
// pin copies the REAL delete-event payload bytes (delete.go's own
// writer) onto a LIVE sibling task's timeline and reads them through
// the genuine TaskEvents path — same project, same consult, same
// translation seam.
func (s *BoardSuite) TestReads_TaskEventsPayloadSnapshots() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedPhraseRowCleanup(ws)

	// The warm leg: claimed → in_review (the forward exit captures the
	// implementer), phrase minted, then deleted — the real delete event
	// carries the snapshot with both raw fields.
	t1 := s.seedTask(e, "warm snapshot pin", nil, true)
	c1, warmRaw := s.claimWithAssignee(ws)
	worker1 := board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceAgent,
		ClaimToken: c1.ClaimToken, WorkspaceID: ws}
	_, err := s.svc.MoveStage(ctx, worker1, t1.ID, "", board.StageInReview, "https://example.test/evidence", "")
	require.NoError(s.T(), err)
	s.seedPhraseRow(ws, warmRaw, "amber-falcon-glides")
	_, err = s.svc.DeleteTask(ctx, s.owner(), t1.ID, "", false, "")
	require.NoError(s.T(), err)

	// The cold leg: same lifecycle, but no session_index row — the
	// snapshot must degrade raw+flagged on BOTH fields.
	t2 := s.seedTask(e, "cold snapshot pin", nil, true)
	c2, coldRaw := s.claimWithAssignee(ws)
	worker2 := board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceAgent,
		ClaimToken: c2.ClaimToken, WorkspaceID: ws}
	_, err = s.svc.MoveStage(ctx, worker2, t2.ID, "", board.StageInReview, "https://example.test/evidence", "")
	require.NoError(s.T(), err)
	_, err = s.svc.DeleteTask(ctx, s.owner(), t2.ID, "", false, "")
	require.NoError(s.T(), err)

	// The reader: a LIVE task whose timeline carries copies of the two
	// real delete-event payloads (the resolver-gate routing above).
	reader := s.seedTask(e, "snapshot reader pin", nil, true)
	for i, deletedID := range []string{t1.ID, t2.ID} {
		var actor, payload []byte
		require.NoError(s.T(), s.pool.QueryRow(ctx,
			`SELECT actor, payload FROM board_events WHERE item_id=$1 AND action='delete_task' LIMIT 1`, deletedID).
			Scan(&actor, &payload))
		require.NotEmpty(s.T(), payload, "the delete event carries a payload snapshot")
		require.Contains(s.T(), string(payload), "implementer_session", "the snapshot embeds the implementer field")
		_, err := s.pool.Exec(ctx, `
			INSERT INTO board_events (id, project_id, item_kind, item_id, action, actor, payload)
			VALUES ($1, $2, 'task', $3, 'delete_task', $4, $5)`,
			fmt.Sprintf("pin-events-payload-%d", i), p.ID, reader.ID, actor, payload)
		require.NoError(s.T(), err)
	}

	evs, err := s.svc.TaskEvents(ctx, reader.ID, "", 50)
	require.NoError(s.T(), err)
	snapshots := map[string]map[string]any{}
	for _, ev := range evs {
		if ev.Action != "delete_task" {
			continue
		}
		var pl struct {
			Snapshot map[string]any `json:"snapshot"`
		}
		require.NoError(s.T(), json.Unmarshal(ev.Payload, &pl), "the delete payload stays a JSON object")
		require.NotNil(s.T(), pl.Snapshot, "the payload embeds the task snapshot")
		switch {
		case pl.Snapshot["assignee_session"] == "amber-falcon-glides" || pl.Snapshot["implementer_session"] == "amber-falcon-glides":
			snapshots["warm"] = pl.Snapshot
		default:
			snapshots["cold"] = pl.Snapshot
		}
	}
	require.Contains(s.T(), snapshots, "warm", "the warm delete snapshot rides the events read")
	require.Contains(s.T(), snapshots, "cold", "the cold delete snapshot rides the events read")

	warm := snapshots["warm"]
	assert.Equal(s.T(), "amber-falcon-glides", warm["assignee_session"],
		"the warm snapshot's assignee serves the phrase on the events read")
	assert.Equal(s.T(), "amber-falcon-glides", warm["implementer_session"],
		"the warm snapshot's implementer serves the phrase on the events read (Finding 1)")
	assert.Nil(s.T(), warm["assignee_session_deprecated"], "no *_deprecated field on the wire")
	assert.Nil(s.T(), warm["implementer_session_deprecated"], "no *_deprecated field on the wire")

	cold := snapshots["cold"]
	assert.Nil(s.T(), cold["assignee_session"], "the cold snapshot omits the unregistered assignee (never the raw id)")
	assert.Nil(s.T(), cold["implementer_session"], "the cold snapshot omits the unregistered implementer (never the raw id)")
	assert.Nil(s.T(), cold["assignee_session_deprecated"], "no *_deprecated field on the wire")
	assert.Nil(s.T(), cold["implementer_session_deprecated"], "no *_deprecated field on the wire")
	for _, ev := range evs {
		assert.NotContains(s.T(), string(ev.Payload), coldRaw, "no events-read payload carries the raw harness id")
	}

	// Storage immutability: the two REAL delete rows (and the pinned
	// copies) still hold the canonical raw ids — append-only evidence is
	// never rewritten.
	var rawCount int
	require.NoError(s.T(), s.pool.QueryRow(ctx,
		`SELECT count(*) FROM board_events WHERE project_id=$1 AND action='delete_task'
		 AND payload->'snapshot'->>'implementer_session' = ANY($2)`, p.ID, []string{warmRaw, coldRaw}).
		Scan(&rawCount))
	assert.EqualValues(s.T(), 4, rawCount, "every stored delete payload (2 real + 2 pinned copies) keeps the canonical raw implementer")
}

// TestReads_ActorSessionPhrase pins surface 2: board_events.actor's
// session_id is translated at READ time (the stored audit row is
// append-only, never rewritten) — phrase when the session is known,
// session_id OMITTED when it is not (full session ids are retired).
func (s *BoardSuite) TestReads_ActorSessionPhrase() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "actor phrase pin", nil, true)
	s.seedPhraseRowCleanup(ws)

	worker := func(token string) board.Actor {
		return board.Actor{Kind: board.ActorUser, UserID: testUser, Surface: board.SurfaceAgent,
			ClaimToken: token, WorkspaceID: ws}
	}

	// Warm manager exit: the actor's session_id is known to the index.
	c1, _ := s.claimWithAssignee(ws)
	warmRaw := "ses_" + uuid.NewString()
	s.seedPhraseRow(ws, warmRaw, "brave-osprey-lands")
	_, err := s.svc.MoveStage(ctx, worker(c1.ClaimToken), t1.ID, "", board.StagePendingInput, "", "")
	require.NoError(s.T(), err)
	_, err = s.svc.MoveStage(ctx, s.managerActorOn(ws, warmRaw), t1.ID, "", board.StageBacklog, "", "")
	require.NoError(s.T(), err)

	// Cold manager exit: no index row for this session.
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET stage='backlog', claim_token=NULL, lease_expires_at=NULL, assignee_session=NULL, attempts=0 WHERE id=$1`, t1.ID)
	require.NoError(s.T(), err)
	s.clearCooldowns(p, t1.ID)
	c2 := s.claimOrFail(ws)
	coldRaw := "ses_" + uuid.NewString()
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET assignee_session=$1 WHERE id=$2`, coldRaw, t1.ID)
	require.NoError(s.T(), err)
	_, err = s.svc.MoveStage(ctx, worker(c2.ClaimToken), t1.ID, "", board.StagePendingInput, "", "")
	require.NoError(s.T(), err)
	_, err = s.svc.MoveStage(ctx, s.managerActorOn(ws, coldRaw), t1.ID, "", board.StageBacklog, "", "")
	require.NoError(s.T(), err)

	evs, err := s.svc.TaskEvents(ctx, t1.ID, "", 50)
	require.NoError(s.T(), err)

	var warmSeen bool
	for _, ev := range evs {
		var actor struct {
			SessionID string `json:"session_id"`
		}
		require.NoError(s.T(), json.Unmarshal(ev.Actor, &actor), "actor stays a JSON object")
		assert.NotContains(s.T(), string(ev.Actor), "session_id_deprecated", "no deprecation flag on the wire")
		switch actor.SessionID {
		case "brave-osprey-lands":
			warmSeen = true
		case warmRaw:
			s.T().Errorf("TaskEvents served the RAW harness id %q for a warm session (actor translation missing)", warmRaw)
		case coldRaw:
			s.T().Errorf("TaskEvents served the RAW harness id %q for an unregistered session (must be omitted)", coldRaw)
		}
	}
	assert.True(s.T(), warmSeen, "the warm manager exit's actor carries the phrase")

	// Storage immutability: the stored audit rows still hold the CANONICAL
	// actor (append-only evidence is never rewritten).
	var storedCount int
	require.NoError(s.T(), s.pool.QueryRow(ctx,
		`SELECT count(*) FROM board_events WHERE item_id=$1 AND actor->>'session_id' IN ($2, $3)`,
		t1.ID, warmRaw, coldRaw).Scan(&storedCount))
	assert.EqualValues(s.T(), 2, storedCount, "the stored board_events.actor rows keep the canonical harness ids")
}

// TestReads_ReplayEchoPhraseTranslation pins the round-2 findings: a
// replayed requestId renders the ORIGINAL task's CURRENT row — claimed
// and spawn-stamped since — so the replay echo (CreateTask's outcome-id
// path, RearmTask's tail reload) must translate exactly like a fresh
// read. Born-RED on 850475f7 (both echoes served the raw id unflagged).
func (s *BoardSuite) TestReads_ReplayEchoPhraseTranslation() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	s.seedPhraseRowCleanup(ws)

	// --- CreateTask replay: original outcome's id → current row -----
	const createReq = "fix-1922-replay-create"
	in := board.TaskInput{Title: "replay create pin", Description: "replay-echo phrase pin charter: reproduce then fix, per lane protocol.", Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1", Met: true}}}
	created, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "", in, createReq)
	require.NoError(s.T(), err)

	claim, err := s.svc.ClaimNext(ctx, "replay-worker", ws)
	require.NoError(s.T(), err)
	require.Equal(s.T(), created.ID, claim.TaskID, "the created task is the claim candidate")
	raw := "ses_" + uuid.NewString()
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET assignee_session=$1 WHERE id=$2`, raw, created.ID)
	require.NoError(s.T(), err)
	s.seedPhraseRow(ws, raw, "amber-falcon-glides")

	echo, err := s.svc.CreateTask(ctx, s.owner(), e.ID, "", in, createReq)
	require.NoError(s.T(), err, "the replay renders 200-with-original, never an error")
	assert.Equal(s.T(), created.ID, echo.ID, "the replay resolves the ORIGINAL task's row")
	assert.Equal(s.T(), "amber-falcon-glides", echo.AssigneeSession,
		"the replay echo translates the (now claimed+stamped) original row")
	assert.NotContains(s.T(), jsonOf(s, echo), raw, "warm row — no deprecation flag")

	// --- RearmTask replay: tail reload of the re-claimed row ---------
	t2 := s.seedTask(e, "rearm replay pin", nil, true)
	_, err = s.pool.Exec(ctx,
		`UPDATE tasks SET stage='failed', pending_origin='escalated' WHERE id=$1`, t2.ID)
	require.NoError(s.T(), err)
	const rearmReq = "fix-1922-replay-rearm"
	_, err = s.svc.RearmTask(ctx, s.owner(), t2.ID, "", rearmReq)
	require.NoError(s.T(), err)

	c2 := s.claimOrFail(ws)
	require.Equal(s.T(), t2.ID, c2.TaskID, "the re-pooled task is the next candidate")
	raw2 := "ses_" + uuid.NewString()
	_, err = s.pool.Exec(ctx, `UPDATE tasks SET assignee_session=$1 WHERE id=$2`, raw2, t2.ID)
	require.NoError(s.T(), err)
	s.seedPhraseRow(ws, raw2, "brave-osprey-lands")

	echo2, err := s.svc.RearmTask(ctx, s.owner(), t2.ID, "", rearmReq)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "brave-osprey-lands", echo2.AssigneeSession,
		"the rearm replay echo translates the re-claimed row's current state")
	assert.NotContains(s.T(), jsonOf(s, echo2), raw)
}

// TestReads_TaskStartEchoPhrase pins the TaskStart echo's embedded task
// row: the copy resolves AFTER the spawn launch, so a (sync- or
// fast-async) spawner's stamp is already on the row — the echo must
// translate it. Born-RED on 850475f7 (the sync-spawn path determin-
// istically exposed the raw stamp). The Claim.Assignee field itself is
// the documented probabilistic window (see the PR body).
func (s *BoardSuite) TestReads_TaskStartEchoPhrase() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "task start echo pin", nil, true)
	s.seedPhraseRowCleanup(ws)

	// The suite's fake spawner returns "sess-" + ShortID — warm it
	// BEFORE the start so the stamp resolves to a phrase.
	spawnID := "sess-" + t1.ShortID
	s.seedPhraseRow(ws, spawnID, "quiet-harbor-drifts")

	c, err := s.svc.TaskStart(ctx, s.owner(), t1.ID, "", "")
	require.NoError(s.T(), err)
	require.False(s.T(), c.Escalated)
	require.NotNil(s.T(), c.Task, "the grant embeds the task row")
	assert.Equal(s.T(), "quiet-harbor-drifts", c.Task.AssigneeSession,
		"the TaskStart echo's task copy carries the phrase")
	assert.NotContains(s.T(), jsonOf(s, c.Task), spawnID)

	// Storage stays canonical.
	stored := s.rawTask(t1.ID)
	require.NotNil(s.T(), stored.Assignee)
	assert.Equal(s.T(), spawnID, *stored.Assignee, "the stored stamp stays canonical")
}

// observeRegistrar is the registry stand-in for the read edges' Observe
// leg: it "registers" (answers the phrase for) the sessions in known,
// and records every observed id.
type observeRegistrar struct {
	known    map[string]string
	observed []string
}

func (r *observeRegistrar) Adopt(context.Context, string, string) string { return "" }

func (r *observeRegistrar) Observe(_ context.Context, _, sessionID string) string {
	r.observed = append(r.observed, sessionID)
	return r.known[sessionID]
}

// TestReads_UnknownSessionObservedThroughRegistry — full session ids are
// retired (owner decision 2026-12-31): a read whose session the index
// lookup misses asks the session registry (Observe — the single writer's
// update-only read, which queues an unknown id for the adopter) and
// renders the phrase it answers; a session the registry cannot name is
// omitted. No raw harness id, no *_deprecated field, either way.
func (s *BoardSuite) TestReads_UnknownSessionObservedThroughRegistry() {
	ctx := context.Background()
	ws := s.seedWorkspace()
	p := s.seedProject(ws, 2)
	e := s.seedEpic(p, board.EpicActive)
	t1 := s.seedTask(e, "observe pin", nil, true)
	s.seedPhraseRowCleanup(ws)
	_, raw := s.claimWithAssignee(ws)

	reg := &observeRegistrar{known: map[string]string{}}
	svc := board.NewService(s.pool, s.cfg, board.WithSessionIndexRegistrar(reg))

	got, err := svc.GetTask(ctx, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Empty(s.T(), got.AssigneeSession, "the registry cannot name it: omitted")
	assert.Contains(s.T(), reg.observed, raw, "the miss is observed through the registry (queued for adoption)")
	assert.NotContains(s.T(), jsonOf(s, got), raw)

	reg.known[raw] = "quiet-harbor-drifts"
	got, err = svc.GetTask(ctx, t1.ID, "")
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "quiet-harbor-drifts", got.AssigneeSession, "the registry's phrase renders")
	assert.NotContains(s.T(), jsonOf(s, got), raw)
	assert.NotContains(s.T(), jsonOf(s, got), "_session_deprecated")
}
