// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package handlers

// board_manager_semantics_integration_test.go — #1747 r2 (the review's
// integration-gap fix), re-pinned by ruling 2026-10-27 /
// tsk-copper-refectory-generates: the manager seam pinned END-TO-END —
// the REAL BoardService (Postgres arbitration, no fakes on the action
// path) behind the REAL pod-identity seam (resolve: TokenReview → SA
// principal → workspace pin → delegated owner) — the manager-surface
// mirror of TestIntegrationBoardWorkerSemantics. Pinned:
//
//   - a manager route creates real rows (project → epic → task) and
//     the audit trail attributes every row to the creating SESSION
//     (board_events.actor.session_id lands through the real wiring —
//     the actorViewOf embedding the fake tier could not observe)
//   - the workspace binding: a foreign-workspace project refuses with
//     the 403 class through the real guards
//   - the #1747 §5 grant belt is REPEALED: a session holding a LIVE
//     board worker role (real claimed assignee) reaches the manager
//     routes — its identity still attributes the audit trail
//   - the REGRESSION for tonight's live failure: the session that
//     CREATED the board can RE-ARM its own attempts-exhausted parked
//     task through the manager seam (the old §5 gate refused it and
//     stranded the row at pending_input)
//
// Runs against TEST_DATABASE_URL (skips when unreachable); the schema
// is expected to exist (migrations applied by the CI job).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func TestIntegrationBoardManagerSemantics(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}

	ctx := context.Background()
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('user-7', 'user-7', 'board1747@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err, "users row must exist (FK target)")
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, 'user-7', 'ws-pod', 'default', now(), now())
		ON CONFLICT (id) DO NOTHING
	`, wsPod)
	require.NoError(t, err)
	// Hermeticity (r8): the foreign workspace row too — the
	// cross-workspace arm must not depend on a sibling test having
	// seeded it (standalone-fresh DB is the proof bar).
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, 'user-7', 'ws-foreign', 'default', now(), now())
		ON CONFLICT (id) DO NOTHING
	`, wsForeign)
	require.NoError(t, err)

	cfg := board.EngineConfig{
		AttemptsCap:     3,
		LeaseDuration:   15 * time.Minute,
		ThrottleBackoff: time.Hour,
		DRRQuantum:      1,
		SweepInterval:   time.Second,
	}
	svc := board.NewService(pool, cfg,
		board.WithWorkerSpawner(func(_ context.Context, c *board.Claim) (string, error) {
			return "sess-worker-" + c.ShortID, nil
		}),
	)

	h := &PodAutomationHandler{
		tokenReviewer: &fakeTokenReviewer{
			username: "system:serviceaccount:" + testRenameNamespace + ":workspace-" + wsPod,
		},
		lookup:            &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: wsPod, UserID: "user-7"}},
		expectedNamespace: testRenameNamespace,
		board:             svc,
		boardEngine:       svc.Config(),
		boardMgr:          svc,
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	b := r.Group("/internal/v1/automation/board")
	b.POST("/projects", h.BoardCreateProject)
	b.POST("/projects/:id/epics", h.BoardCreateEpic)
	b.POST("/epics/:id/tasks", h.BoardCreateTask)
	b.POST("/epics/:id/activate", h.BoardEpicActivate)
	b.POST("/tasks/:id/pause", h.BoardPauseTask)
	b.POST("/tasks/:id/rearm", h.BoardRearmTask)
	b.POST("/tasks/:id/depose", h.BoardDeposeTask)

	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer whatever-the-reviewer-accepts")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// --- 1: the collaboration-to-execution loop on real rows ----------------------
	// A collaborator session creates a project, an epic, a task — and
	// every row's audit event carries the CREATING SESSION's identity.
	const sess = "ses_collab-author-1747"
	w := call(http.MethodPost, "/internal/v1/automation/board/projects",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"name":"Loop","workerSlots":2}`, wsPod, sess))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var proj board.Project
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &proj))

	w = call(http.MethodPost, "/internal/v1/automation/board/projects/"+proj.ID+"/epics",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"title":"E1","outcome":"ship"}`, wsPod, sess))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var epic board.Epic
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &epic))

	w = call(http.MethodPost, "/internal/v1/automation/board/epics/"+epic.ID+"/tasks",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"title":"T1","description":"charter","acceptanceCriteria":[{"text":"c1","met":false}]}`, wsPod, sess))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var task board.Task
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &task))
	assert.Equal(t, board.StageBacklog, task.Stage)

	// Session attribution landed in the AUDIT TRAIL through the real
	// wiring (actorViewOf's embedding — the gap the review flagged).
	var n int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM board_events
		WHERE project_id = $1 AND actor->>'session_id' = $2`,
		proj.ID, sess).Scan(&n))
	assert.Equal(t, 3, n, "create_project + create_epic + create_task all attribute to the creating session")
	// The surface marker rides the same actor object. #1832 WS2: the
	// pod seam's manager projection stamps the MANAGER-GRADE agent
	// surface ('agent_manager') — a distinct audit vocabulary from the
	// worker projection's 'agent'.
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM board_events
		WHERE project_id = $1 AND actor->>'surface' = 'agent_manager'`,
		proj.ID).Scan(&n))
	assert.Equal(t, 3, n)

	// --- 2: the workspace binding on real guards -----------------------------------
	// A foreign-workspace project (same owner) refuses the agent surface.
	foreign, err := svc.CreateProject(ctx, board.Actor{Kind: board.ActorUser, UserID: "user-7", Surface: board.SurfaceREST},
		board.ProjectInput{Name: "Foreign", TargetWorkspaceID: wsForeign}, "")
	require.NoError(t, err)
	_, _ = svc.CreateEpic(ctx, board.Actor{Kind: board.ActorUser, UserID: "user-7", Surface: board.SurfaceREST},
		foreign.ID, "", board.EpicInput{Title: "FE"}, "")
	w = call(http.MethodPost, "/internal/v1/automation/board/projects/"+foreign.ID+"/epics",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"title":"nope"}`, wsPod, sess))
	assert.Equal(t, http.StatusForbidden, w.Code, "requireManagerAction: the pod's workspace is not the project's target")
	assert.Contains(t, w.Body.String(), board.GuardWorkspaceBinding)

	// --- 3: the grant belt's repeal against a REAL live assignee -------------------
	// The collaboration-to-execution loop's publish lever: the
	// collaborator activates the epic through the seam (draft → active;
	// candidateSQL requires active — the r2.1 fix), THEN the engine
	// claims: collaboration-to-execution end to end.
	w = call(http.MethodPost, "/internal/v1/automation/board/epics/"+epic.ID+"/activate",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q}`, wsPod, sess))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Claim the task through the engine (a spawned worker exists),
	// then make a manager call AS that worker's session: the #1747 §5
	// belt is REPEALED (ruling 2026-10-27 /
	// tsk-copper-refectory-generates) — a live worker session reaches
	// the manager routes like any other, and its identity still
	// attributes the audit trail.
	claim, err := svc.ClaimNext(ctx, "worker-integration", wsPod)
	require.NoError(t, err)
	require.False(t, claim.Escalated)
	require.Equal(t, task.ID, claim.TaskID)

	w = call(http.MethodPost, "/internal/v1/automation/board/epics/"+epic.ID+"/tasks",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"title":"worker session open",`+
			`"description":"d","acceptanceCriteria":[{"text":"c","met":false}]}`, wsPod, claim.Assignee))
	require.Equal(t, http.StatusCreated, w.Code, "the repealed belt: a live worker session reaches the manager routes")
	var workerTask board.Task
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &workerTask))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM board_events
		WHERE item_kind = 'task' AND item_id = $1 AND actor->>'session_id' = $2`,
		workerTask.ID, claim.Assignee).Scan(&n))
	assert.Equal(t, 1, n, "the worker session's identity still attributes its manager writes")

	// --- 4: the REGRESSION for tonight's live failure (#1747 §5 repeal) ----------
	// The creating session parked an attempts-exhausted row; the old
	// gate refused ITS re-arm ("spawned workers and unidentified
	// callers hold no manager grant") and stranded the row at
	// pending_input. 000050 re-pin: the exhaustion terminus is FAILED
	// + origin=escalated (the flag form no longer carries it). The
	// creating session re-arms its own task through the manager seam:
	// backlog, attempts reset, audit attributed.
	_, err = pool.Exec(ctx, `
		UPDATE tasks SET stage='failed', stage_entered_at=now(),
			pending_input=false, pending_origin='escalated', attempts=$2, claim_token=NULL, lease_expires_at=NULL
		WHERE id=$1`, task.ID, cfg.AttemptsCap)
	require.NoError(t, err)

	w = call(http.MethodPost, "/internal/v1/automation/board/tasks/"+task.ID+"/rearm",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q}`, wsPod, sess))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var rearmed board.Task
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rearmed))
	assert.Equal(t, board.StageBacklog, rearmed.Stage, "re-pooled by the creating session")
	assert.Zero(t, rearmed.Attempts, "the fresh-judgment ledger reset")
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM board_events
		WHERE project_id = $1 AND action = 'rearm' AND actor->>'session_id' = $2`,
		proj.ID, sess).Scan(&n))
	assert.Equal(t, 1, n, "the re-arm attributes to the creating session")

	// Pause the claimed row's sibling via the manager route (any
	// session can) and verify the flag lands on the real row.
	w = call(http.MethodPost, "/internal/v1/automation/board/tasks/"+workerTask.ID+"/pause",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q}`, wsPod, sess))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var paused board.Task
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &paused))
	assert.True(t, paused.Paused)
}

// TestIntegrationBoardCreateProjectCreatorModelRestArm — the #2307
// storage lane's §9 pin-3 wire arm (design 0077): the creator snapshot
// is NEVER an input. A manager-route payload carrying `creatorModelRef`
// (a field the DTO does not declare) never lands — the column holds
// exactly what the capture rule computed: the SessionModelReader's
// answer for the CALLER's stamped identity on a sessioned create, NULL
// on a sessionless create (the §1.1 REST-era posture). Runs against
// TEST_DATABASE_URL (skips when unreachable).
func TestIntegrationBoardCreateProjectCreatorModelRestArm(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}

	ctx := context.Background()
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps,
			board_subscriptions, tasks, epics, projects,
			board_config_defaults, board_project_config_overrides, session_presence, presence_channels
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('user-7', 'user-7', 'board1747@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err, "users row must exist (FK target)")
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, 'user-7', 'ws-pod', 'default', now(), now())
		ON CONFLICT (id) DO NOTHING
	`, wsPod)
	require.NoError(t, err)

	// The reader records the identity it was consulted for — the capture
	// must ride the CALLER's stamped (workspace, session) pair.
	var readFor [][2]string
	svc := board.NewService(pool, board.EngineConfig{AttemptsCap: 3, LeaseDuration: 15 * time.Minute},
		board.WithSessionModelReader(func(_ context.Context, workspaceID, sessionID string) *board.ModelRef {
			readFor = append(readFor, [2]string{workspaceID, sessionID})
			return &board.ModelRef{ID: "glm-5.3-flash", Provider: "thekaocloud"}
		}))

	h := &PodAutomationHandler{
		tokenReviewer: &fakeTokenReviewer{
			username: "system:serviceaccount:" + testRenameNamespace + ":workspace-" + wsPod,
		},
		lookup:            &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: wsPod, UserID: "user-7"}},
		expectedNamespace: testRenameNamespace,
		board:             svc,
		boardEngine:       svc.Config(),
		boardMgr:          svc,
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/internal/v1/automation/board/projects", h.BoardCreateProject)

	call := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/internal/v1/automation/board/projects", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer whatever-the-reviewer-accepts")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	creatorRefOf := func(projectID string) *string {
		t.Helper()
		var raw *string
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT creator_model_ref FROM projects WHERE id=$1`, projectID).Scan(&raw))
		return raw
	}

	const sess = "ses_creator-2307"

	// 1: the sessioned create — the smuggled creatorModelRef never
	// lands; the column holds the CAPTURED value.
	w := call(fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"name":"Smuggled","creatorModelRef":"evil/attacker-model"}`, wsPod, sess))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var proj board.Project
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &proj))
	ref := creatorRefOf(proj.ID)
	require.NotNil(t, ref, "a sessioned create over a wired reader captures the snapshot")
	assert.Equal(t, "thekaocloud/glm-5.3-flash", *ref, "the captured value — never the smuggled creatorModelRef")
	require.Len(t, readFor, 1, "the reader was consulted exactly once, for the caller's identity")
	assert.Equal(t, wsPod, readFor[0][0], "the capture consults the caller's WORKSPACE")
	assert.Equal(t, sess, readFor[0][1], "the capture consults the caller's SESSION")

	// 2: the sessionless create (no sessionId in the payload) — NULL
	// even with the reader wired (the §1.1 REST-era posture; there is
	// no caller session to snapshot).
	w = call(fmt.Sprintf(`{"workspaceID":%q,"name":"Sessionless","creatorModelRef":"evil/attacker-model"}`, wsPod))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var proj2 board.Project
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &proj2))
	assert.Nil(t, creatorRefOf(proj2.ID), "a sessionless create stores NULL — no caller session, no snapshot")
	assert.Len(t, readFor, 1, "the reader is never consulted for a sessionless caller")
}
