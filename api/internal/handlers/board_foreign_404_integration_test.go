// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package handlers

// board_foreign_404_integration_test.go — authz matrix finding
// (coverage S5, PR #2644): every /api/v1/me board route that takes a
// project/epic/task id answers a FOREIGN id with the same 404 a missing
// id gets. Pre-fix the epic/task mutations answered 403 (GuardAuthz),
// EpicActivate could answer 409 on a foreign epic before the owner
// check, TaskStart revealed a wrap-up row's kind, add-dependency's
// cross-workspace 409 confirmed a foreign prerequisite, and the read
// perimeter rendered a body distinct from a miss. Real wiring:
// BoardHandler → board.Service → Postgres (CI's migrated-PG lane).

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
)

// mountBoardREST mirrors router.go's /api/v1/me board groups (the auth
// middleware is replaced by an X-Test-User → userID stamp).
func mountBoardREST(b *BoardHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	auth := func(c *gin.Context) { c.Set("userID", c.GetHeader("X-Test-User")); c.Next() }
	p := r.Group("/api/v1/me/projects", auth)
	p.GET("/:id", b.GetProject)
	p.PATCH("/:id", b.UpdateProject)
	p.POST("/:id/adopt", b.AdoptProject)
	p.POST("/:id/archive", b.ArchiveProject)
	p.POST("/:id/unarchive", b.UnarchiveProject)
	p.POST("/:id/pause", b.PauseProject)
	p.POST("/:id/resume", b.ResumeProject)
	p.GET("/:id/tasks", b.ListProjectTasks)
	p.POST("/:id/epics", b.CreateEpic)
	p.POST("/:id/import-plan", b.ImportPlan)
	p.GET("/:id/epics", b.ListProjectEpics)
	p.GET("/:id/config", b.GetProjectBoardConfig)
	p.PUT("/:id/config", b.SetProjectBoardConfig)
	e := r.Group("/api/v1/me/epics", auth)
	e.GET("/:id", b.GetEpic)
	e.PATCH("/:id", b.UpdateEpic)
	e.POST("/:id/activate", b.ActivateEpic)
	e.POST("/:id/ack-wrapup", b.AckEpicWrapUp)
	e.POST("/:id/pause", b.PauseEpic)
	e.POST("/:id/archive", b.ArchiveEpic)
	e.POST("/:id/unarchive", b.UnarchiveEpic)
	e.DELETE("/:id", b.DeleteEpic)
	e.POST("/:id/tasks", b.CreateEpicTask)
	k := r.Group("/api/v1/me/tasks", auth)
	k.GET("/:id", b.GetTask)
	k.GET("/:id/events", b.TaskEvents)
	k.PATCH("/:id", b.UpdateTask)
	k.POST("/:id/move-stage", b.MoveStageTask)
	k.POST("/:id/verdict", b.RecordTaskVerdict)
	k.POST("/:id/wrapup-verdict", b.RecordTaskWrapUpVerdict)
	k.GET("/:id/verdicts", b.ListTaskVerdicts)
	k.POST("/:id/start", b.StartTask)
	k.POST("/:id/rearm", b.RearmTask)
	k.POST("/:id/depose", b.DeposeTask)
	k.POST("/:id/pause", b.PauseTask)
	k.POST("/:id/resume", b.ResumeTask)
	k.DELETE("/:id", b.DeleteTask)
	k.POST("/:id/dependencies", b.AddDependency)
	k.DELETE("/:id/dependencies/:dependsOnId", b.RemoveDependency)
	return r
}

func boardDo(r *gin.Engine, user, method, path, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Test-User", user)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// missBody is the engine's unscoped-miss body (empty suggestion list).
func missBody(item, ref string) string {
	b, _ := json.Marshal(map[string]any{"error": fmt.Sprintf("board: %s %q not found", item, ref), "suggestions": []string{}})
	return string(b)
}

func TestIntegrationBoardForeignIDs404(t *testing.T) {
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
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects,
			board_config_defaults, board_project_config_overrides
		CASCADE`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('user-own404', 'user-own404', 'own404@example.com', 'hash', true, 'user'),
		       ('user-foe404', 'user-foe404', 'foe404@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)
	mkWS := func(user, name string) string {
		var id string
		require.NoError(t, pool.QueryRow(ctx, `
			INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
			VALUES (gen_random_uuid(), $1, $2, 'default', now(), now()) RETURNING id`, user, name).Scan(&id))
		return id
	}
	wsOwn, wsFoe := mkWS("user-own404", "ws-own404"), mkWS("user-foe404", "ws-foe404")

	svc := board.NewService(pool, board.EngineConfig{AttemptsCap: 3, LeaseDuration: 15 * time.Minute, ThrottleBackoff: time.Hour, DRRQuantum: 1, SweepInterval: time.Second})
	own := board.Actor{Kind: board.ActorUser, UserID: "user-own404", Surface: board.SurfaceREST}
	foe := board.Actor{Kind: board.ActorUser, UserID: "user-foe404", Surface: board.SurfaceREST}

	p, err := svc.CreateProject(ctx, own, board.ProjectInput{Name: "own-board", TargetWorkspaceID: wsOwn}, "")
	require.NoError(t, err)
	ep, err := svc.CreateEpic(ctx, own, p.ID, "", board.EpicInput{Title: "own epic", Outcome: "o"}, "")
	require.NoError(t, err)
	tk, err := svc.CreateTask(ctx, own, ep.ID, "", board.TaskInput{Title: "own task", Description: "d", AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}}}, "")
	require.NoError(t, err)
	// An inactive-dependency edge so EpicActivate's 409 branch is live
	// (pre-fix it answered a foreign caller before the owner check).
	ep2, err := svc.CreateEpic(ctx, own, p.ID, "", board.EpicInput{Title: "own epic 2", Outcome: "o"}, "")
	require.NoError(t, err)
	tk2, err := svc.CreateTask(ctx, own, ep2.ID, "", board.TaskInput{Title: "dep task", Description: "d", AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}}}, "")
	require.NoError(t, err)
	require.NoError(t, svc.AddDependency(ctx, own, tk.ID, "", tk2.ID, ""))

	// The foe's own board (the add-dependency source for the foreign
	// prerequisite probe).
	fp, err := svc.CreateProject(ctx, foe, board.ProjectInput{Name: "foe-board", TargetWorkspaceID: wsFoe}, "")
	require.NoError(t, err)
	fe, err := svc.CreateEpic(ctx, foe, fp.ID, "", board.EpicInput{Title: "foe epic", Outcome: "o"}, "")
	require.NoError(t, err)
	ft, err := svc.CreateTask(ctx, foe, fe.ID, "", board.TaskInput{Title: "foe task", Description: "d", AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c"}}}, "")
	require.NoError(t, err)

	r := mountBoardREST(NewBoardHandler(svc))
	P, E, T := p.ShortID, ep.ShortID, tk.ShortID
	cases := []struct {
		method, path, body, item, ref string
	}{
		{"GET", "/api/v1/me/projects/" + P, "", "project", P},
		{"PATCH", "/api/v1/me/projects/" + P, `{"name":"x"}`, "project", P},
		{"POST", "/api/v1/me/projects/" + P + "/adopt", `{"targetWorkspaceId":"` + wsFoe + `"}`, "project", P},
		{"POST", "/api/v1/me/projects/" + P + "/archive", "", "project", P},
		{"POST", "/api/v1/me/projects/" + P + "/unarchive", "", "project", P},
		{"POST", "/api/v1/me/projects/" + P + "/pause", "", "project", P},
		{"POST", "/api/v1/me/projects/" + P + "/resume", "", "project", P},
		{"GET", "/api/v1/me/projects/" + P + "/tasks", "", "project", P},
		{"GET", "/api/v1/me/projects/" + P + "/epics", "", "project", P},
		{"POST", "/api/v1/me/projects/" + P + "/epics", `{"title":"x","outcome":"o"}`, "project", P},
		{"POST", "/api/v1/me/projects/" + P + "/import-plan", `{"epics":[]}`, "project", P},
		{"GET", "/api/v1/me/projects/" + P + "/config", "", "project", P},
		{"PUT", "/api/v1/me/projects/" + P + "/config", `{}`, "project", P},

		{"GET", "/api/v1/me/epics/" + E, "", "epic", E},
		{"PATCH", "/api/v1/me/epics/" + E, `{"title":"x"}`, "epic", E},
		{"POST", "/api/v1/me/epics/" + E + "/activate", "", "epic", E},
		{"POST", "/api/v1/me/epics/" + E + "/ack-wrapup", "", "epic", E},
		{"POST", "/api/v1/me/epics/" + E + "/pause", "", "epic", E},
		{"POST", "/api/v1/me/epics/" + E + "/archive", "", "epic", E},
		{"POST", "/api/v1/me/epics/" + E + "/unarchive", "", "epic", E},
		{"DELETE", "/api/v1/me/epics/" + E, "", "epic", E},
		{"POST", "/api/v1/me/epics/" + E + "/tasks", `{"title":"x","description":"d","acceptanceCriteria":[{"text":"c"}]}`, "epic", E},

		{"GET", "/api/v1/me/tasks/" + T, "", "task", T},
		{"GET", "/api/v1/me/tasks/" + T + "/events", "", "task", T},
		{"PATCH", "/api/v1/me/tasks/" + T, `{"title":"x"}`, "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/move-stage", `{"toStage":"in_progress"}`, "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/verdict", `{"verdict":"approve","reviewer":"r"}`, "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/wrapup-verdict", `{"verdict":"pass","reviewer":"r","reportUrl":"https://x"}`, "task", T},
		{"GET", "/api/v1/me/tasks/" + T + "/verdicts", "", "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/start", "", "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/rearm", "", "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/depose", `{"note":"n"}`, "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/pause", "", "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/resume", "", "task", T},
		{"DELETE", "/api/v1/me/tasks/" + T, "", "task", T},
		{"POST", "/api/v1/me/tasks/" + T + "/dependencies", `{"dependsOn":"` + tk2.ShortID + `"}`, "task", T},
		{"DELETE", "/api/v1/me/tasks/" + T + "/dependencies/" + tk2.ShortID, "", "task", T},

		// Body-borne foreign id: the foe's OWN task naming the owner's
		// task as prerequisite — the miss of the prerequisite ref, never
		// the cross-workspace 409.
		{"POST", "/api/v1/me/tasks/" + ft.ShortID + "/dependencies", `{"dependsOn":"` + T + `"}`, "task", T},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := boardDo(r, "user-foe404", tc.method, tc.path, tc.body)
			assert.Equal(t, http.StatusNotFound, w.Code, "foreign id must be a 404, body: %s", w.Body.String())
			assert.JSONEq(t, missBody(tc.item, tc.ref), w.Body.String(), "foreign body must equal the miss body")
		})
	}

	// The miss body really is what a nonexistent id renders (the
	// comparison above is against the engine's own miss shape).
	for _, m := range []struct{ path, item, ref string }{
		{"/api/v1/me/projects/prj-nope-nope-nope", "project", "prj-nope-nope-nope"},
		{"/api/v1/me/epics/epc-nope-nope-nope", "epic", "epc-nope-nope-nope"},
		{"/api/v1/me/tasks/tsk-nope-nope-nope", "task", "tsk-nope-nope-nope"},
	} {
		w := boardDo(r, "user-foe404", "GET", m.path, "")
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		assert.JSONEq(t, missBody(m.item, m.ref), w.Body.String())
	}

	// Nothing the foe sent mutated the owner's board.
	got, err := svc.GetTask(ctx, "", tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "own task", got.Title)
	assert.Equal(t, board.StageBacklog, got.Stage)
	gotE, err := svc.GetEpic(ctx, ep.ID, "")
	require.NoError(t, err)
	assert.Equal(t, board.EpicDraft, gotE.Status)

	// The owner's own flows still work through the same routes.
	w := boardDo(r, "user-own404", "GET", "/api/v1/me/tasks/"+T, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = boardDo(r, "user-own404", "PATCH", "/api/v1/me/epics/"+E, `{"title":"renamed"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = boardDo(r, "user-own404", "POST", "/api/v1/me/epics/"+E+"/activate", "")
	assert.Equal(t, http.StatusConflict, w.Code, "the owner still gets the inactive-deps 409: %s", w.Body.String())
}
