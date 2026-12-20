// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_evidence_class_pins_test.go — the 2026-12-20 pickup-starvation
// storm's verdict-class pins, production-adapter side (born-red). The
// storm: the spawn-death scan minted 64 spawn_failed events in 30 hours
// while the workers' turns ran and streamed (the live proof:
// ses_d6f790ad's index row held 112 messages against its
// zero_turn_evidence verdict). Two production adapters answered
// unreachability as a VERDICT:
//
//	boardTurnEvidence  absent row → (0, nil)  — "never indexed = never
//	                   turned" turned a lagging event-fed index into a
//	                   false stillborn declaration.
//	boardDeathSource   absent row → (true, nil) — "no record = provably
//	                   gone" turned a phrase-form ref (never a
//	                   session_id row) and an index lag into a false
//	                   record-gone declaration.
//
// The pins:
//
//	turns    absent → ErrTurnEvidenceUnknown; present+0 → (0, nil) (the
//	         STILLBORN TRIGGER — the indexed-but-quiet shape, the only
//	         zero the guard was designed for); present+N → (N, nil).
//	death    absent → ErrSessionRecordUnknown; soft-deleted → gone;
//	         live → not gone.
//	composition  the REAL adapters + the REAL engine + the REAL
//	         reconciler sweep: a phrase-form assignee whose registry
//	         row is live and turned mints NOTHING (born-red: the old
//	         adapters declared it record-gone), and a present row with
//	         message_count 0 still fires zero_turn_evidence (the true
//	         positive survives).

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

func TestPin_BoardTurnEvidence_AbsentRowIsUnknownNotZero(t *testing.T) {
	pool := phraseBouncePool(t)
	ctx := context.Background()
	src := &boardTurnEvidence{pool}

	// Absent: UNKNOWN — never zero (born-red: the old mapping answered
	// (0, nil), the stillborn trigger, for a consult it could not reach).
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE session_id=$1`, "ses_absent_turns_pin")
	require.NoError(t, err)
	n, err := src.SessionTurnEvidence(ctx, "ses_absent_turns_pin")
	require.ErrorIs(t, err, ErrTurnEvidenceUnknown, "absent row = unknown — never a zero verdict")
	require.Equal(t, 0, n)

	// Present + zero: the stillborn trigger — the ONLY zero the guard
	// was designed for (the indexed-but-quiet shape).
	ws := uuid.NewString()
	_, err = pool.Exec(ctx,
		`INSERT INTO session_index (workspace_id, session_id, message_count) VALUES ($1::uuid, $2, 0)`,
		ws, "ses_zero_turns_pin")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM session_index WHERE session_id=$1`, "ses_zero_turns_pin")
	})
	n, err = src.SessionTurnEvidence(ctx, "ses_zero_turns_pin")
	require.NoError(t, err)
	require.Equal(t, 0, n, "a PRESENT row with zero turns is the stillborn trigger")

	// Present + N: turned sessions refute the verdict.
	_, err = pool.Exec(ctx, `UPDATE session_index SET message_count=7 WHERE session_id=$1`, "ses_zero_turns_pin")
	require.NoError(t, err)
	n, err = src.SessionTurnEvidence(ctx, "ses_zero_turns_pin")
	require.NoError(t, err)
	require.Equal(t, 7, n)
}

func TestPin_BoardDeathSource_AbsentRowIsUnknownNotGone(t *testing.T) {
	pool := phraseBouncePool(t)
	ctx := context.Background()
	src := &boardDeathSource{pool}

	// Absent: UNKNOWN — never death (born-red: the old mapping answered
	// (true, nil) — the phrase storm's false record-gone verdicts).
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE session_id=$1`, "ses_absent_death_pin")
	require.NoError(t, err)
	gone, err := src.SessionRecordGone(ctx, "ses_absent_death_pin")
	require.ErrorIs(t, err, ErrSessionRecordUnknown, "absent row = unknown — never a death verdict")
	require.False(t, gone, "the safe direction: unknown is NOT dead")

	// Present + soft-deleted: PROVABLY gone (the escape's surviving arm).
	ws := uuid.NewString()
	_, err = pool.Exec(ctx,
		`INSERT INTO session_index (workspace_id, session_id, message_count, deleted_at)
		 VALUES ($1::uuid, $2, 0, now())`, ws, "ses_deleted_death_pin")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM session_index WHERE session_id=$1`, "ses_deleted_death_pin")
	})
	gone, err = src.SessionRecordGone(ctx, "ses_deleted_death_pin")
	require.NoError(t, err)
	require.True(t, gone, "a soft-deleted row is provably gone")

	// Present + live: not gone.
	_, err = pool.Exec(ctx, `UPDATE session_index SET deleted_at=NULL WHERE session_id=$1`, "ses_deleted_death_pin")
	require.NoError(t, err)
	gone, err = src.SessionRecordGone(ctx, "ses_deleted_death_pin")
	require.NoError(t, err)
	require.False(t, gone)
}

// TestPin_BoardEvidence_Composition_ScanNeverFiresOnUnknown — the whole
// storm chain through PRODUCTION code: the real adapters, the real
// engine, the real reconciler sweep. Phase 1 is the storm's exact shape
// (phrase-form assignee, live-and-turned registry row) — born-red: the
// old adapters minted session_record_gone for it. Phase 2 is the guard's
// true positive (a present row with zero turns) — the fix must not
// neuter it.
func TestPin_BoardEvidence_Composition_ScanNeverFiresOnUnknown(t *testing.T) {
	pool := phraseBouncePool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`, integTestUser, integTestUser+"@example.com")
	require.NoError(t, err)

	wsID := uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, 'default', now(), now())`, wsID, integTestUser, "ws-"+wsID[:8])
	require.NoError(t, err)

	spawner := &recordingSpawner{}
	owner := board.Actor{Kind: board.ActorUser, UserID: integTestUser, Surface: board.SurfaceREST}
	svc := board.NewService(pool, board.DefaultEngineConfig(),
		board.WithWorkerSpawner(spawner.Spawn),
	)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-evidence-class", TargetWorkspaceID: wsID, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "epic-evidence-class", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)

	newTask := func(title string) *board.Task {
		task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
			Title: title, Description: "seeded charter for " + title, Tags: []string{},
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}, {Text: "c2"}},
		}, "")
		require.NoError(t, err)
		return task
	}

	// PHASE 1 — the storm's shape: the stored assignee is the PHRASE;
	// the registry row is live and turned (message_count 2).
	phrase := "calm-anchor-resolves"
	raw := "ses_evidence_raw_1"
	_, err = pool.Exec(ctx,
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count)
		 VALUES ($1::uuid, $2, $3, 2)`, wsID, raw, phrase)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM session_index WHERE workspace_id=$1::uuid AND session_id=$2`, wsID, raw)
	})
	task1 := newTask("evidence-phrase-live")
	claim1, err := svc.ClaimNext(ctx, "worker-"+wsID, wsID)
	require.NoError(t, err)
	require.Equal(t, task1.ID, claim1.TaskID)
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task1.ID, phrase)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE tasks SET stage_entered_at = now() - interval '1 hour' WHERE id=$1`, task1.ID)
	require.NoError(t, err)

	recon := board.NewReconciler(pool, board.DefaultEngineConfig(),
		board.WithDeathSource(&boardDeathSource{pool}),
		board.WithTurnEvidenceSource(&boardTurnEvidence{pool}),
	)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	require.Len(t, scanFailedEvents(t, pool, task1.ID), 0,
		"born-red: the old adapters declared this live, turned session record-gone (the phrase was never a session_id row)")

	// PHASE 2 — the true positive through the production stack: a
	// PRESENT row with zero turns (indexed-but-quiet) fires.
	task2 := newTask("evidence-zero-true")
	claim2, err := svc.ClaimNext(ctx, "worker-"+wsID, wsID)
	require.NoError(t, err)
	require.Equal(t, task2.ID, claim2.TaskID)
	var assignee string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT assignee_session FROM tasks WHERE id=$1`, task2.ID).Scan(&assignee))
	require.NotEmpty(t, assignee, "the sync spawn-stamp landed")
	_, err = pool.Exec(ctx,
		`INSERT INTO session_index (workspace_id, session_id, message_count) VALUES ($1::uuid, $2, 0)`,
		wsID, assignee)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM session_index WHERE session_id=$1`, assignee)
	})
	_, err = pool.Exec(ctx, `UPDATE tasks SET stage_entered_at = now() - interval '1 hour' WHERE id=$1`, task2.ID)
	require.NoError(t, err)

	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	evts := scanFailedEvents(t, pool, task2.ID)
	require.Len(t, evts, 1, "the zero-turn true positive fires through the production stack")
	require.Equal(t, "zero_turn_evidence", evts[0]["reason"])
	require.Equal(t, assignee, evts[0]["consulted_id"], "the verdict carries the consulted id")
}

// scanFailedEvents reads the spawn_failed event payloads for one task.
func scanFailedEvents(t *testing.T, pool *pgxpool.Pool, taskID string) []map[string]any {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT payload FROM board_events WHERE action='spawn_failed' AND item_id=$1`, taskID)
	require.NoError(t, err)
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		require.NoError(t, rows.Scan(&raw))
		var p map[string]any
		require.NoError(t, json.Unmarshal(raw, &p))
		out = append(out, p)
	}
	require.NoError(t, rows.Err())
	return out
}
