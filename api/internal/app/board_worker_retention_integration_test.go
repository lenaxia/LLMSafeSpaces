// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package app

// board_worker_retention_integration_test.go — design 0082 §12 Q8
// condition 2 end to end on real Postgres: the production store (the
// worker listing and re-verification), the production retainer at its
// production defaults (cap 50, grace 1h), and board task rows written by
// the real board service.
//
// The 2026-12-30 chain: a reviewer idled on CI for more than the 1h
// grace, the retainer hard-deleted its session (the oldest past the
// cap), the session_index row went with it, and the phantom reap struck
// the claim. Expected here: past the cap the retainer evicts the oldest
// UNREFERENCED workers and keeps every session a non-terminal task names
// (assignee_session, or implementer_session in the #1756 phrase form),
// however old; a session only a done task names is evictable.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

func TestIntegration_WorkerRetentionNeverDeletesClaimReferencedSession(t *testing.T) {
	h := testharness.New(t)
	require.NoError(t, h.Reset())
	pool := h.Pool()
	ctx := context.Background()
	store := wf.NewStore(pool)

	const owner = "user-retention-claim-shield"
	_, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`, owner, owner+"@example.com")
	require.NoError(t, err)
	ws := uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, 'ws-retention-claim', 'default', now(), now())`, ws, owner)
	require.NoError(t, err)

	// 55 worker sessions, all past the grace floor, oldest first by index.
	// The cap is 50, so the prune must delete exactly 5.
	const total = 55
	const phrase = "amber-falcon-waits"
	sid := func(i int) string { return fmt.Sprintf("ses_ret_%02d", i) }
	for i := 0; i < total; i++ {
		at := time.Now().UTC().Add(-time.Duration(200-i) * time.Hour)
		var short *string
		if i == 1 {
			p := phrase
			short = &p
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO session_index (workspace_id, session_id, short_id, title, message_count, created_at, updated_at, last_message_at)
			VALUES ($1, $2, $3, 't', 2, $4, $4, $4)`, ws, sid(i), short, at)
		require.NoError(t, err)
		require.NoError(t, store.RecordSessionOrigin(ctx, &wf.SessionOriginRow{
			SessionID: sid(i), WorkspaceID: ws, Origin: "worker", Kind: "session", Title: "t", CreatedAt: at,
		}))
	}

	// The board rows. A: a live implementer claim held by the OLDEST
	// session (raw id). B: an in_review reviewer claim whose
	// implementer_session is the second-oldest session's PHRASE. C: a done
	// task naming the third-oldest (terminal: no shield).
	spawner := &recordingSpawner{}
	svc := board.NewService(pool, board.DefaultEngineConfig(), board.WithWorkerSpawner(spawner.Spawn))
	actor := board.Actor{Kind: board.ActorUser, UserID: owner, Surface: board.SurfaceREST}
	p, err := svc.CreateProject(ctx, actor, board.ProjectInput{
		Name: "proj-retention-claim", TargetWorkspaceID: ws, WorkerSlots: 4, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, actor, p.ID, "", board.EpicInput{Title: "epic-retention-claim", Outcome: "ship"}, "")
	require.NoError(t, err)
	task := func(title string) string {
		tk, err := svc.CreateTask(ctx, actor, e.ID, "", board.TaskInput{
			Title: title, Description: "charter", Tags: []string{},
			AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
		}, "")
		require.NoError(t, err)
		return tk.ID
	}
	taskA, taskB, taskC := task("implementer-on-ci"), task("reviewer-on-ci"), task("done-story")
	_, err = pool.Exec(ctx, `UPDATE tasks SET stage='in_progress', claim_token=gen_random_uuid(),
		lease_expires_at=now()+interval '1 hour', assignee_session=$2 WHERE id=$1`, taskA, sid(0))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE tasks SET stage='in_review', claim_token=gen_random_uuid(),
		lease_expires_at=now()+interval '1 hour', assignee_session='ses_reviewer_elsewhere',
		implementer_session=$2 WHERE id=$1`, taskB, phrase)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE tasks SET stage='done', implementer_session=$2 WHERE id=$1`, taskC, sid(2))
	require.NoError(t, err)

	// The listing carries the shield signal; the re-verification refuses it.
	rows, err := store.ListWorkerSessions(ctx, ws)
	require.NoError(t, err)
	require.Len(t, rows, total, "shielded rows still list (they count toward the cap)")
	shielded := map[string]bool{}
	for _, r := range rows {
		if r.ClaimReferenced {
			shielded[r.SessionID] = true
		}
	}
	require.Equal(t, map[string]bool{sid(0): true, sid(1): true}, shielded,
		"exactly the sessions a non-terminal task names (raw id and phrase form) are claim-referenced")
	for i, want := range map[int]bool{0: false, 1: false, 2: true, 3: true} {
		ok, err := store.IsWorkerSession(ctx, ws, sid(i))
		require.NoError(t, err)
		require.Equal(t, want, ok, "re-verification of %s", sid(i))
	}

	var deleted []string
	retainer := newBoardWorkerRetainer(store, func(ctx context.Context, workspaceID, podIP, sessionID string) bool {
		if _, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1 AND session_id = $2`, workspaceID, sessionID); err != nil {
			return false
		}
		if err := store.DeleteSessionOrigin(ctx, sessionID); err != nil {
			return false
		}
		deleted = append(deleted, sessionID)
		return true
	}, 0, 0) // the production defaults: cap 50, grace 1h
	require.Equal(t, defaultWorkerSessionCap, retainer.cap)

	retainer.prune(ctx, ws, "10.0.0.1", "")

	require.Equal(t, []string{sid(2), sid(3), sid(4), sid(5), sid(6)}, deleted,
		"the five oldest UNREFERENCED workers go, oldest first; the done task's session is not shielded")
	for _, keep := range []string{sid(0), sid(1)} {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM session_index WHERE workspace_id = $1 AND session_id = $2)`,
			ws, keep).Scan(&exists))
		require.True(t, exists, "%s is named by a live claim row and must survive retention whatever its age", keep)
	}
	c, err := store.CountSessionClasses(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, defaultWorkerSessionCap, c.RetainedWorkers, "the prune returns the workspace to the cap")

	// The claim ends (the story goes terminal): the shield lifts and the
	// next prune may take the session once the set is over the cap again.
	_, err = pool.Exec(ctx, `UPDATE tasks SET stage='done', claim_token=NULL, lease_expires_at=NULL WHERE id=$1`, taskA)
	require.NoError(t, err)
	ok, err := store.IsWorkerSession(ctx, ws, sid(0))
	require.NoError(t, err)
	require.True(t, ok, "a terminal task no longer shields its session")
}
