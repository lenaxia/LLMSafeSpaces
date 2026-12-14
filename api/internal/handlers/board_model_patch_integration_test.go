// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package handlers

// board_model_patch_integration_test.go — the #2343 born-red LIVE-shaped
// pins: the delegation-shaped dispatch end to end — the agentd's REST
// body shape ({"model": ...} on the manager PATCH) → the REAL
// BoardUpdateEpic/BoardUpdateTask handlers → the REAL BoardService over
// Postgres → the REAL resolution read edge.
//
// RED on main (the live v0.44.45 defect, issue #2343):
//
//   - TestIntegrationBoardModelPatchDelegation — the manager PATCH
//     binding drops the model key (the binding structs carry no model
//     field), so the row's model never persists and the resolution keeps
//     serving the project tier (resolvedModel source stays "project").
//   - TestIntegrationBoardModelPatchAbsentFieldsSurvive — the same
//     {model}-only patch CLEARS the epic's absent fields (outcome resets
//     to "" and tags wipe — the PATCH behaved as a full-replace on the
//     wire; a data-loss hazard). This is its OWN test (not a downstream
//     assert inside the delegation flow) so its red is independently
//     observable on main: the model-persistence failure above must not
//     mask it.
//
// The working boundary rides untouched: the config-tier model
// (SetProjectBoardConfig) persists and the read edge serves it — the
// delegation pin sets that boundary FIRST so the flip it asserts is the
// PATCH path's, not the config path's.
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

// modelPatchCatalogSource is the readable workspace catalog stub — the
// §4 write belt qualifies against it and the read edge renders the
// qualified ref. The refs the pins use all live here (a MISS would
// refuse the write — the belt working is not these pins' subject).
type modelPatchCatalogSource struct{}

func (modelPatchCatalogSource) WorkspaceModelCatalog(context.Context, string) ([]board.ModelCatalogEntry, error) {
	return []board.ModelCatalogEntry{
		{Provider: "thekaocloud", ID: "glm-5.3-flash"},
		{Provider: "thekaocloud", ID: "glm-5.3"},
		{Provider: "thekaocloud", ID: "glm-4"},
	}, nil
}

// modelPatchRig is the shared LIVE-shaped delegation rig: the REAL
// PodAutomationHandler manager seam over the REAL BoardService over the
// migrated Postgres schema. No fakes on the action path.
type modelPatchRig struct {
	ctx  context.Context
	pool *pgxpool.Pool
	svc  *board.Service
	call func(method, path, body string) *httptest.ResponseRecorder
}

func newModelPatchRig(t *testing.T) *modelPatchRig {
	t.Helper()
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
	t.Cleanup(pool.Close)

	ctx := context.Background()
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('user-7', 'user-7', 'board2343@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err, "users row must exist (FK target)")
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, 'user-7', 'ws-pod', 'default', now(), now())
		ON CONFLICT (id) DO NOTHING
	`, wsPod)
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
		// The readable catalog: the §4 belt qualifies the PATCH's model
		// against it (a real deployment serves the workspace catalog).
		board.WithModelCatalogSource(modelPatchCatalogSource{}),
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
	b.PATCH("/epics/:id", h.BoardUpdateEpic) // the LIVE defect's surface
	b.PATCH("/tasks/:id", h.BoardUpdateTask) // the LIVE defect's surface
	b.GET("/tasks/:id", h.BoardTaskGet)      // the story read edge
	b.PUT("/config", h.BoardSetConfig)       // the working boundary (config tier)

	rig := &modelPatchRig{ctx: ctx, pool: pool, svc: svc}
	rig.call = func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer whatever-the-reviewer-accepts")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	return rig
}

// TestIntegrationBoardModelPatchDelegation — the #2343 born-red LIVE
// pin (fix 1): a {model}-only manager PATCH — exactly the agentd's
// delegated wire shape — persists the row's model and FLIPS the
// resolution source on the read edge: the epic's override wins for the
// epic (source "epic"), the story inherits it (source "epic"), and the
// story's own patch flips it to "story".
func TestIntegrationBoardModelPatchDelegation(t *testing.T) {
	rig := newModelPatchRig(t)

	// --- 0: the rows, on the manager seam ----------------------------------------
	const sess = "ses_model-patch-2343"
	w := rig.call(http.MethodPost, "/internal/v1/automation/board/projects",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"name":"Model Patch","workerSlots":2}`, wsPod, sess))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var proj board.Project
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &proj))

	const epicOutcome = "ship the delegation pin — the #2343 absent-field survival value"
	w = rig.call(http.MethodPost, "/internal/v1/automation/board/projects/"+proj.ID+"/epics",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"title":"E1","outcome":%q}`, wsPod, sess, epicOutcome))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var epic board.Epic
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &epic))

	w = rig.call(http.MethodPost, "/internal/v1/automation/board/epics/"+epic.ID+"/tasks",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"title":"S1","description":"the story under the epic","acceptanceCriteria":[{"text":"c1","met":false}]}`, wsPod, sess))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var story board.Task
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &story))

	// --- 1: the working boundary — the project-tier config model ---------------
	// SetProjectBoardConfig persists (the path that WORKS on the fleet);
	// the read edge serves it: the story resolves {flash, "project"}
	// before any PATCH rides.
	mgrActor := board.Actor{Kind: board.ActorUser, UserID: "user-7", Surface: board.SurfaceAgentManager,
		SessionID: sess, WorkspaceID: wsPod}
	flash := "thekaocloud/glm-5.3-flash"
	_, err := rig.svc.SetProjectBoardConfig(rig.ctx, mgrActor, proj.ID, "", &board.BoardConfigOverride{Model: &flash})
	require.NoError(t, err, "the config-tier model persists — the working boundary this pin builds on")

	w = rig.call(http.MethodGet, "/internal/v1/automation/board/tasks/"+story.ID+"?workspaceID="+wsPod, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var preStory board.Task
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &preStory))
	require.NotNil(t, preStory.ResolvedModel, "the read edge renders the resolution")
	assert.Equal(t, board.ModelSourceProject, preStory.ResolvedModel.Source, "the project tier serves before any row override")
	assert.Equal(t, "thekaocloud", preStory.ResolvedModel.Model.Provider)
	assert.Equal(t, "glm-5.3-flash", preStory.ResolvedModel.Model.ID)

	// --- 2: THE PIN — the epic {model}-only PATCH through the live path --------
	// Exactly the agentd's delegated wire shape (board_update_epic with a
	// {model}-only patch file): no outcome, no tags, no title.
	patchModel := "thekaocloud/glm-5.3"
	w = rig.call(http.MethodPatch, "/internal/v1/automation/board/epics/"+epic.ID,
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"model":%q}`, wsPod, sess, patchModel))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String(), "the {model}-only epic PATCH must apply")
	// The echo embeds the row FLAT (epicEchoResponse embeds board.Epic).
	var patchedEpicResp struct {
		board.Epic
		ContentEchoDiff []string `json:"content_echo_diff"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &patchedEpicResp), w.Body.String())
	patchedEpic := patchedEpicResp.Epic

	// The row's model PERSISTS (the #2343 live drop made this nil).
	var storedModelRef *string
	require.NoError(t, rig.pool.QueryRow(rig.ctx, `SELECT model_ref FROM epics WHERE id=$1`, epic.ID).Scan(&storedModelRef))
	require.NotNil(t, storedModelRef, "the epic's model_ref column must persist the PATCH — nil here is the #2343 live drop (updated_at bumped, model silently gone)")
	assert.Equal(t, "thekaocloud/glm-5.3", *storedModelRef, "the stored ref is the qualified patch value")

	// The EPIC read edge: source flips to "epic".
	require.NotNil(t, patchedEpic.ResolvedModel, "the epic read edge renders the resolution")
	assert.Equal(t, board.ModelSourceEpic, patchedEpic.ResolvedModel.Source,
		"the epic's own override wins the chain — source flips from project to epic (design 0077 §3)")
	assert.Equal(t, "glm-5.3", patchedEpic.ResolvedModel.Model.ID)

	// The absent-field SURVIVAL rides this flow too (its independent red
	// lives in TestIntegrationBoardModelPatchAbsentFieldsSurvive — the
	// model-persistence failure above must never mask it).
	assert.Equal(t, epicOutcome, patchedEpic.Outcome,
		"a {model}-only PATCH must NEVER clear absent fields — the epic's outcome survives byte-identical (issue #2343 fix 2)")

	// --- 3: the STORY's resolution inherits the epic tier ----------------------
	w = rig.call(http.MethodGet, "/internal/v1/automation/board/tasks/"+story.ID+"?workspaceID="+wsPod, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var afterStory board.Task
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &afterStory))
	require.NotNil(t, afterStory.ResolvedModel)
	assert.Equal(t, board.ModelSourceEpic, afterStory.ResolvedModel.Source,
		"the story's resolvedModel source flips to epic — the epic override is now the serving tier")
	assert.Equal(t, "glm-5.3", afterStory.ResolvedModel.Model.ID, "the story serves the epic's model value")

	// --- 4: the STORY's own {model}-only PATCH — source flips to story --------
	storyModel := "thekaocloud/glm-4"
	w = rig.call(http.MethodPatch, "/internal/v1/automation/board/tasks/"+story.ID,
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"model":%q}`, wsPod, sess, storyModel))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String(), "the {model}-only story PATCH must apply")
	require.NoError(t, rig.pool.QueryRow(rig.ctx, `SELECT model_ref FROM tasks WHERE id=$1`, story.ID).Scan(&storedModelRef))
	require.NotNil(t, storedModelRef, "the story's model_ref column must persist the PATCH (the #2343 story drop)")
	assert.Equal(t, "thekaocloud/glm-4", *storedModelRef)

	w = rig.call(http.MethodGet, "/internal/v1/automation/board/tasks/"+story.ID+"?workspaceID="+wsPod, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var finalStory board.Task
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &finalStory))
	require.NotNil(t, finalStory.ResolvedModel)
	assert.Equal(t, board.ModelSourceStory, finalStory.ResolvedModel.Source,
		"the story's own override is the chain's first winner — source flips to story")
	assert.Equal(t, "glm-4", finalStory.ResolvedModel.Model.ID)
}

// TestIntegrationBoardModelPatchAbsentFieldsSurvive — the #2343 born-red
// LIVE pin (fix 2): PATCH semantics — absent fields NEVER clear. An epic
// carrying a stored outcome AND stored tags receives a {model}-only
// patch (the live repro shape); the outcome and tags come back
// BYTE-IDENTICAL on both the echo and the stored row.
//
// RED on main: the manager binding drops the model (silent), and the
// engine's REPLACE-unconditional outcome/tags arms wipe both fields to
// their empties — the PATCH answered 200 with updated_at bumped while
// the row's content shrank (the full-replace-on-the-wire hazard).
func TestIntegrationBoardModelPatchAbsentFieldsSurvive(t *testing.T) {
	rig := newModelPatchRig(t)

	const sess = "ses_model-patch-absent-2343"
	w := rig.call(http.MethodPost, "/internal/v1/automation/board/projects",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"name":"Absent Fields","workerSlots":1}`, wsPod, sess))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var proj board.Project
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &proj))

	const outcome = "the human's steering wheel — the #2343 byte-identity value\nwith a second line"
	tags := []string{"steering", "patch-safe"}
	w = rig.call(http.MethodPost, "/internal/v1/automation/board/projects/"+proj.ID+"/epics",
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"title":"E1","outcome":%q,"tags":["steering","patch-safe"]}`,
			wsPod, sess, outcome))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var createdResp struct {
		board.Epic
		ContentEchoDiff []string `json:"content_echo_diff"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &createdResp), w.Body.String())
	created := createdResp.Epic
	require.Equal(t, outcome, created.Outcome, "the create echo carries the outcome (rig sanity)")
	require.Equal(t, tags, created.Tags, "the create echo carries the tags (rig sanity)")

	// THE PATCH: the live repro's exact shape — model only. No title, no
	// outcome, no tags, no wrapUpReview.
	w = rig.call(http.MethodPatch, "/internal/v1/automation/board/epics/"+created.ID,
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"model":"thekaocloud/glm-5.3"}`, wsPod, sess))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String(), "the {model}-only epic PATCH must apply")
	var patchedResp struct {
		board.Epic
		ContentEchoDiff []string `json:"content_echo_diff"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &patchedResp), w.Body.String())
	patched := patchedResp.Epic

	// The echo: outcome and tags BYTE-IDENTICAL.
	assert.Equal(t, outcome, patched.Outcome,
		"a {model}-only PATCH must NEVER clear the absent outcome — the echo's outcome survives byte-identical (issue #2343 fix 2; the live repro reset it to \"\")")
	assert.Equal(t, tags, patched.Tags,
		"a {model}-only PATCH must NEVER wipe the absent tags — the echo's tags survive byte-identical (the same REPLACE-unconditional arm)")

	// The stored row: byte-identical through a direct read too (the echo
	// could theoretically re-derive; the row is the truth the next read
	// edge serves).
	var storedOutcome string
	var storedTags []string
	require.NoError(t, rig.pool.QueryRow(rig.ctx,
		`SELECT outcome, tags FROM epics WHERE id=$1`, created.ID).Scan(&storedOutcome, &storedTags))
	assert.Equal(t, outcome, storedOutcome, "the stored outcome survives the {model}-only patch byte-identical")
	assert.Equal(t, tags, storedTags, "the stored tags survive the {model}-only patch byte-identical")

	// The model override rode the same patch (the two fixes are one
	// patch shape — both must hold together on the live path).
	var storedModelRef *string
	require.NoError(t, rig.pool.QueryRow(rig.ctx, `SELECT model_ref FROM epics WHERE id=$1`, created.ID).Scan(&storedModelRef))
	require.NotNil(t, storedModelRef, "the same patch's model persists (the binding half of #2343)")

	// --- THE EXPLICIT ARMS (review round 0, test-integrity): the
	// patch-safe disciplines CLAIMED for the rewritten UPDATE, pinned at
	// the live tier through the same manager surface.
	// (1) explicit non-empty outcome REPLACES.
	const replacement = "the replaced steering text"
	w = rig.call(http.MethodPatch, "/internal/v1/automation/board/epics/"+created.ID,
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"outcome":%q}`, wsPod, sess, replacement))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String(), w.Body.String())
	require.NoError(t, rig.pool.QueryRow(rig.ctx, `SELECT outcome, tags, model_ref FROM epics WHERE id=$1`, created.ID).Scan(&storedOutcome, &storedTags, &storedModelRef))
	assert.Equal(t, replacement, storedOutcome, "an explicit outcome REPLACES the stored text")
	assert.Equal(t, tags, storedTags, "an outcome-only patch keeps the tags (absent tags never clear)")
	require.NotNil(t, storedModelRef, "an outcome-only patch keeps the model override (absent model never clears)")
	// (2) explicit EMPTY outcome KEEPS (the empty bind is the keep arm —
	// the only observable difference from the pre-fix REPLACE arm: main
	// cleared here, the fix keeps).
	w = rig.call(http.MethodPatch, "/internal/v1/automation/board/epics/"+created.ID,
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"outcome":""}`, wsPod, sess))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String(), w.Body.String())
	require.NoError(t, rig.pool.QueryRow(rig.ctx, `SELECT outcome FROM epics WHERE id=$1`, created.ID).Scan(&storedOutcome))
	assert.Equal(t, replacement, storedOutcome, "an explicit \"\" outcome KEEPS the stored text (the empty bind is the keep arm — main's REPLACE arm cleared here, which is the born-red)")
	// (3) a tags set REPLACES; (4) an explicit [] CLEARS (present-empty
	// is the tags discipline — send the full set).
	w = rig.call(http.MethodPatch, "/internal/v1/automation/board/epics/"+created.ID,
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"tags":["solo"]}`, wsPod, sess))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String(), w.Body.String())
	require.NoError(t, rig.pool.QueryRow(rig.ctx, `SELECT tags FROM epics WHERE id=$1`, created.ID).Scan(&storedTags))
	assert.Equal(t, []string{"solo"}, storedTags, "an explicit tags set REPLACES")
	w = rig.call(http.MethodPatch, "/internal/v1/automation/board/epics/"+created.ID,
		fmt.Sprintf(`{"workspaceID":%q,"sessionId":%q,"tags":[]}`, wsPod, sess))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String(), w.Body.String())
	var storedTagsText string
	require.NoError(t, rig.pool.QueryRow(rig.ctx, `SELECT tags::text FROM epics WHERE id=$1`, created.ID).Scan(&storedTagsText))
	assert.Equal(t, "{}", storedTagsText, "an explicit [] CLEARS the tags — the column stores the empty SET '{}', never NULL (absent keeps, [] clears)")
}
