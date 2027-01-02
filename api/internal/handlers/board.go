// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// board.go — the Task Board's REST projection (design 0067 §4.3a,
// issue #1699 Lane 2): the owner's manager surface at /api/v1/me/*,
// user-level only (ruling R7 — no org routes, no scope switcher).
//
// A thin adapter in the §4.2 sense: authenticate (AuthMiddleware, mounted
// by the router), resolve the actor (JWT user, surface=rest), translate
// transport to one BoardService call, render the engine's rows verbatim
// (snake_case short_id — the same canonical encoding the internal
// automation seam ships). No business rules live here — guards,
// validation, idempotency, and audit are the service's (pkg/board).
// Error classes map to HTTP through the same renderBoardError the
// internal automation seam uses, so the parity matrix (§4.3) sees
// identical outcomes per class. The board_read projections this file
// once omitted (epic listing, search, health) landed with the #1699
// seam closings; board-wide search + health ride /api/v1/me/board.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// boardManager is the narrow seam the REST adapter needs (§4.2: a
// projection is a thin adapter). Satisfied by *board.Service; narrowed
// for handler testability.
type boardManager interface {
	ListProjects(ctx context.Context, userID string) ([]board.Project, error)
	// ListProjectsForScope is the #2309 listing flag (design 0078 §2):
	// the closed scope enum — "workspace" (the agent seam's default
	// arm) or "user" (all the actor's unarchived projects across every
	// workspace, including orphans). The actor is the SA-resolved owner;
	// the engine refuses any other scope value.
	ListProjectsForScope(ctx context.Context, actor board.Actor, scope string) ([]board.Project, error)
	GetProject(ctx context.Context, projectID, shortIDOrID string) (*board.Project, error)
	CreateProject(ctx context.Context, actor board.Actor, in board.ProjectInput, requestID string) (*board.Project, error)
	UpdateProject(ctx context.Context, actor board.Actor, projectID, shortIDOrID string, in board.ProjectInput, requestID string) (*board.Project, error)
	// AdoptProject is the #1747 amendment's ONE legal retarget path
	// (design 0078 §4): orphan-only rebind into a live workspace the
	// caller owns; the destination rides the wire on the owner surface
	// (no ambient workspace here) and is STAMPED on the pod seam.
	AdoptProject(ctx context.Context, actor board.Actor, projectID, destWorkspaceID, requestID string) (*board.Project, error)
	ArchiveProject(ctx context.Context, actor board.Actor, projectID, requestID string) (*board.Project, error)
	UnarchiveProject(ctx context.Context, actor board.Actor, projectID, requestID string) (*board.Project, error)
	PauseProject(ctx context.Context, actor board.Actor, projectID, shortIDOrID, requestID string) (*board.Project, error)
	ResumeProject(ctx context.Context, actor board.Actor, projectID, shortIDOrID, requestID string) (*board.Project, error)

	GetEpic(ctx context.Context, epicID, shortIDOrID string) (*board.Epic, error)
	CreateEpic(ctx context.Context, actor board.Actor, projectID, shortIDOrID string, in board.EpicInput, requestID string) (*board.Epic, error)
	UpdateEpic(ctx context.Context, actor board.Actor, epicID, shortIDOrID string, in board.EpicInput, requestID string) (*board.Epic, error)
	EpicActivate(ctx context.Context, actor board.Actor, epicID, shortIDOrID string, ackInactiveDeps bool, requestID string) (*board.Epic, error)
	EpicPause(ctx context.Context, actor board.Actor, epicID, shortIDOrID, requestID string) (*board.Epic, error)
	EpicArchive(ctx context.Context, actor board.Actor, epicID, shortIDOrID, requestID string) (*board.Epic, error)
	EpicUnarchive(ctx context.Context, actor board.Actor, epicID, shortIDOrID, requestID string) (*board.Epic, error)
	EpicInitialReadySet(ctx context.Context, epicID string) ([]string, error)
	DeleteEpic(ctx context.Context, actor board.Actor, epicID, shortIDOrID string, force bool, requestID string) (*board.DeleteResult, error)

	GetTask(ctx context.Context, taskID, shortIDOrID string) (*board.Task, error)
	ListTasks(ctx context.Context, projectID string, stage, failed string) ([]board.Task, error)
	ListEpics(ctx context.Context, projectID string) ([]board.Epic, error)
	TaskEvents(ctx context.Context, taskID, shortIDOrID string, limit int) ([]board.Event, error)
	// TaskEventsTombstone is the gone-row arm (#2107): the audit trail
	// for a task whose row no longer exists + the project the trail
	// names (the ownership anchor when there is no row).
	TaskEventsTombstone(ctx context.Context, userID, idOrShort string, limit int) ([]board.Event, *board.Project, error)
	SearchTasks(ctx context.Context, userID, q string, filters board.SearchFilters) (*board.SearchResult, error)
	BoardHealth(ctx context.Context, userID string) (*board.Health, error)
	// #1837 P2a: the agent surface's workspace-scoped projections.
	ListTasksInWorkspace(ctx context.Context, workspaceID, projectID, shortIDOrID, stage, failed string) ([]board.Task, *board.Project, error)
	BoardHealthInWorkspace(ctx context.Context, workspaceID string) (*board.Health, error)
	CreateTask(ctx context.Context, actor board.Actor, epicID, shortIDOrID string, in board.TaskInput, requestID string) (*board.Task, error)
	UpdateTask(ctx context.Context, actor board.Actor, taskID, shortIDOrID string, in board.TaskInput, requestID string) (*board.Task, error)
	MoveStage(ctx context.Context, actor board.Actor, taskID, shortIDOrID, toStage, evidenceURL, requestID string) (*board.Task, error)
	RecordVerdict(ctx context.Context, actor board.Actor, taskID, shortIDOrID string, in board.VerdictInput, requestID string) (*board.Task, *board.Verdict, error)
	// RecordWrapUpVerdict is the epic wrap-up review's close verb (the
	// engine-owned schema: pass|gaps, reportUrl both, gapRefs iff gaps;
	// the live claim token rides the actor on every surface).
	RecordWrapUpVerdict(ctx context.Context, actor board.Actor, taskID, shortIDOrID string, in board.WrapUpVerdictInput, requestID string) (*board.Task, *board.Epic, error)
	// AckWrapUp is board_ack_epic_wrapup: the wrap-up recursion cap's
	// human exit (manager verb) — reset the ledger, clear the flag and
	// any parked pointer, re-drain.
	AckWrapUp(ctx context.Context, actor board.Actor, epicID, shortIDOrID, requestID string) (*board.Epic, error)
	TaskVerdicts(ctx context.Context, actor board.Actor, taskID, shortIDOrID string) ([]board.Verdict, error)
	TaskStart(ctx context.Context, actor board.Actor, taskID, shortIDOrID, requestID string) (*board.Claim, error)
	RearmTask(ctx context.Context, actor board.Actor, taskID, shortIDOrID, requestID string) (*board.Task, error)
	// DeposeTask is S5's DEPOSED directive: depose a LAPSED claim,
	// recording the salvage pointer (branch/PR/state) on the row for the
	// next claim's charter.
	DeposeTask(ctx context.Context, actor board.Actor, taskID, shortIDOrID string, ptr board.SalvagePointer, requestID string) (*board.Task, error)
	DeleteTask(ctx context.Context, actor board.Actor, taskID, shortIDOrID string, reconnect bool, requestID string) (*board.DeleteResult, error)
	PauseTask(ctx context.Context, actor board.Actor, taskID, shortIDOrID, requestID string) (*board.Task, error)
	ResumeTask(ctx context.Context, actor board.Actor, taskID, shortIDOrID, requestID string, opts board.ResumeOptions) (*board.Task, error)
	AddDependency(ctx context.Context, actor board.Actor, taskID, shortIDOrID, dependsOnID, requestID string) error
	RemoveDependency(ctx context.Context, actor board.Actor, taskID, shortIDOrID, dependsOnID, requestID string) error

	// #1836: the bulk claim/complete batches — per-item result arrays,
	// partial failures included (the engine owns every per-item write;
	// the adapters render the envelope).
	BulkTaskStart(ctx context.Context, actor board.Actor, refs []string, requestID string) ([]board.BulkItemResult, error)
	BulkMoveStage(ctx context.Context, actor board.Actor, refs []string, toStage, evidenceURL, requestID string) ([]board.BulkItemResult, error)
	BulkDeleteTasks(ctx context.Context, actor board.Actor, refs []string, reconnect bool, requestID string) ([]board.BulkItemResult, error)

	ImportPlan(ctx context.Context, actor board.Actor, projectID, shortIDOrID string, in board.PlanInput, dryRun bool, requestID string) (*board.ImportResult, error)

	GetUserBoardConfig(ctx context.Context, actor board.Actor) (*board.BoardConfig, error)
	SetUserBoardConfig(ctx context.Context, actor board.Actor, in *board.BoardConfigOverride) (*board.BoardConfig, error)
	GetProjectBoardConfig(ctx context.Context, actor board.Actor, projectID, shortIDOrID string) (*board.ProjectBoardConfig, error)
	SetProjectBoardConfig(ctx context.Context, actor board.Actor, projectID, shortIDOrID string, in *board.BoardConfigOverride) (*board.ProjectBoardConfig, error)
	// GetBoardConfigView is board_get_config's source-annotated read
	// (the agent seam's config surface, either tier).
	GetBoardConfigView(ctx context.Context, actor board.Actor, projectID, shortIDOrID string) (*board.BoardConfigView, error)
}

// BoardHandler renders the owner's board over REST (user-level, R7).
type BoardHandler struct {
	board boardManager
	// boardSubs is design 0076 §9's subscription registry seam + the
	// subscriber identity consult (installed via SetBoardSubscriptions;
	// nil = the routes register but answer 503 unwired — construction
	// and route registration move together in app.go).
	boardSubs      boardSubscriptions
	boardSubProber subscriberProber
}

// NewBoardHandler constructs the REST projection adapter. The seam is
// satisfied by *board.Service (app wiring); tests install a fake.
func NewBoardHandler(svc boardManager) *BoardHandler {
	return &BoardHandler{board: svc}
}

// boardActor stamps the REST projection: the JWT user (AuthMiddleware),
// user kind, REST surface, no claim token (manager surface — the two
// named token overrides, cancel and pending_input exits, carry none by
// design; in-flight writes fail the token guard and snap back).
func (h *BoardHandler) boardActor(c *gin.Context) board.Actor {
	return board.Actor{Kind: board.ActorUser, UserID: c.GetString("userID"), Surface: board.SurfaceREST}
}

// boardStages is the WIRE stage set (000050): the five storable stages
// (backlog, in_progress, in_review, done, failed) plus the pending_input
// flag-op alias — surfaces still SEND the literal (filter = flagged rows,
// move = set the flag) and the engine maps it; board.StageInVocabulary
// is the same set's single source.
func boardStages() map[string]bool {
	return map[string]bool{
		board.StageBacklog: true, board.StageInProgress: true, board.StageInReview: true,
		board.StageDone: true, board.StageFailed: true, board.StagePendingInput: true,
	}
}

// ownerProject is the read perimeter: resolves a project and enforces
// R7 ownership at the edge — a foreign row renders the SAME 404 an
// unscoped miss of the caller's ref renders (renderBoardError over a
// suggestion-less NotFoundError — unscoped misses never suggest), so the
// body cannot tell "exists, not yours" from "does not exist" (authz
// matrix finding, PR #2644: the foreign arm previously answered a
// distinct body).
func (h *BoardHandler) ownerProject(c *gin.Context, idOrShort string) (*board.Project, bool) {
	p, err := h.board.GetProject(c.Request.Context(), "", idOrShort)
	if err != nil {
		renderBoardError(c, err)
		return nil, false
	}
	if p.UserID != c.GetString("userID") {
		renderBoardError(c, board.ForeignNotFound("project", idOrShort))
		return nil, false
	}
	return p, true
}

// ownedThrough enforces ownership of an epic/task through its project,
// rendering a foreign row as the miss of the item the CALLER addressed
// (item + their ref) — never the project it resolved through, which
// would name the foreign project's id.
func (h *BoardHandler) ownedThrough(c *gin.Context, projectID, item, ref string) bool {
	p, err := h.board.GetProject(c.Request.Context(), "", projectID)
	if err != nil {
		if _, nf := err.(*board.NotFoundError); nf {
			renderBoardError(c, board.ForeignNotFound(item, ref))
			return false
		}
		renderBoardError(c, err)
		return false
	}
	if p.UserID != c.GetString("userID") {
		renderBoardError(c, board.ForeignNotFound(item, ref))
		return false
	}
	return true
}

// ownerEpic resolves an epic and enforces ownership through its project.
func (h *BoardHandler) ownerEpic(c *gin.Context, idOrShort string) (*board.Epic, bool) {
	e, err := h.board.GetEpic(c.Request.Context(), "", idOrShort)
	if err != nil {
		renderBoardError(c, err)
		return nil, false
	}
	if !h.ownedThrough(c, e.ProjectID, "epic", idOrShort) {
		return nil, false
	}
	// Re-render the row: GetEpic carries the derived progress.
	c.JSON(http.StatusOK, e)
	return e, true
}

// ownerTask resolves a task and enforces ownership through its project.
// Renders nothing (silent mode) when render=false — the mutation paths
// delegate to the service, whose own guards own the outcomes.
func (h *BoardHandler) ownerTask(c *gin.Context, idOrShort string, render bool) (*board.Task, bool) {
	t, err := h.board.GetTask(c.Request.Context(), "", idOrShort)
	if err != nil {
		renderBoardError(c, err)
		return nil, false
	}
	if !h.ownedThrough(c, t.ProjectID, "task", idOrShort) {
		return nil, false
	}
	if render {
		c.JSON(http.StatusOK, t)
	}
	return t, true
}

// --- Projects -----------------------------------------------------------------

// GetProject resolves a project by UUID or short id (case-insensitive,
// design 0066 resolution) — the read perimeter applies.
func (h *BoardHandler) GetProject(c *gin.Context) {
	if p, ok := h.ownerProject(c, c.Param("id")); ok {
		c.JSON(http.StatusOK, p)
	}
}

// ListProjects renders the caller's boards (user-level, R7).
func (h *BoardHandler) ListProjects(c *gin.Context) {
	projects, err := h.board.ListProjects(c.Request.Context(), c.GetString("userID"))
	if err != nil {
		renderBoardError(c, err)
		return
	}
	if projects == nil {
		projects = []board.Project{}
	}
	c.JSON(http.StatusOK, gin.H{"projects": projects})
}

type boardProjectRequest struct {
	Name              string   `json:"name"`
	TargetWorkspaceID string   `json:"targetWorkspaceId"`
	WorkerSlots       int      `json:"workerSlots"`
	Tags              []string `json:"tags"`
	RequestID         string   `json:"requestId"`
}

// CreateProject creates a board (name + one target workspace, R7/R8).
func (h *BoardHandler) CreateProject(c *gin.Context) {
	var req boardProjectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	if req.Name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "project name is required"})
		return
	}
	if req.TargetWorkspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "targetWorkspaceId is required (single target workspace per project, ruling R8)"})
		return
	}
	p, err := h.board.CreateProject(c.Request.Context(), h.boardActor(c),
		board.ProjectInput{Name: req.Name, TargetWorkspaceID: req.TargetWorkspaceID, WorkerSlots: req.WorkerSlots, Tags: req.Tags},
		req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusCreated, projectEchoResponse{Project: *p, ContentEchoDiff: projectEchoDiff(req.Name, p)})
}

// boardLifecycleRequest is the pause/resume family's optional body
// (requestId only; an absent body is fine).
type boardLifecycleRequest struct {
	RequestID string `json:"requestId"`
}

func bindBoardLifecycleBody(c *gin.Context) string {
	var req boardLifecycleRequest
	if c.Request.Body == nil {
		return ""
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		return "" // absent/empty body: both fields optional (the StartTask discipline)
	}
	return req.RequestID
}

// PauseProject parks the project (#1747): claim candidacy off for every
// task under it, halt directives to in-flight workers, leases untouched.
func (h *BoardHandler) PauseProject(c *gin.Context) {
	p, err := h.board.PauseProject(c.Request.Context(), h.boardActor(c), "", c.Param("id"), bindBoardLifecycleBody(c))
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// ResumeProject clears the pause and cascades resume directives.
func (h *BoardHandler) ResumeProject(c *gin.Context) {
	p, err := h.board.ResumeProject(c.Request.Context(), h.boardActor(c), "", c.Param("id"), bindBoardLifecycleBody(c))
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// UpdateProject patches a project (rename cascades the materialized
// display inheritance inside the service; tags REPLACE — send the full
// set, the engine writes them wholesale).
func (h *BoardHandler) UpdateProject(c *gin.Context) {
	var req boardProjectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	p, err := h.board.UpdateProject(c.Request.Context(), h.boardActor(c), "", c.Param("id"),
		board.ProjectInput{Name: req.Name, TargetWorkspaceID: req.TargetWorkspaceID, WorkerSlots: req.WorkerSlots, Tags: req.Tags},
		req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, projectEchoResponse{Project: *p, ContentEchoDiff: projectEchoDiff(req.Name, p)})
}

// AdoptProject rebinds an orphaned project (source workspace deleted)
// into a live workspace the caller owns — the #1747 amendment's ONE
// legal retarget path (design 0078 §4, issue #2309). The destination
// rides the body (the owner surface has no ambient workspace);
// guard outcomes render through the shared renderBoardError (live
// source 403, foreign project plain 404, live claim 409, duplicate
// request_id 200-with-original).
func (h *BoardHandler) AdoptProject(c *gin.Context) {
	raw, err := c.GetRawData()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	var req struct {
		TargetWorkspaceID string `json:"targetWorkspaceId"`
		RequestID         string `json:"requestId"`
	}
	if len(raw) > 0 && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
		// The design's §4 spelling ({target_workspace_id, request_id})
		// is accepted as the one alias — the /me family's wire
		// vocabulary stays camelCase.
		if req.TargetWorkspaceID == "" || req.RequestID == "" {
			var snake struct {
				TargetWorkspaceID string `json:"target_workspace_id"`
				RequestID         string `json:"request_id"`
			}
			if json.Unmarshal(raw, &snake) == nil {
				if req.TargetWorkspaceID == "" {
					req.TargetWorkspaceID = snake.TargetWorkspaceID
				}
				if req.RequestID == "" {
					req.RequestID = snake.RequestID
				}
			}
		}
	}
	if req.TargetWorkspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "targetWorkspaceId is required — the live workspace you own to adopt the project into"})
		return
	}
	p, err := h.board.AdoptProject(c.Request.Context(), h.boardActor(c), c.Param("id"), req.TargetWorkspaceID, req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// boardOptionalRequestID binds the optional {requestId} body on actions
// whose payloads are otherwise empty (lifecycle posts): an absent body,
// an empty body, and a chunked ContentLength −1 are all fine — only
// malformed JSON is a 400 (the StartTask r1-4 discipline).
func boardOptionalRequestID(c *gin.Context) (string, bool) {
	var req struct {
		RequestID string `json:"requestId"`
	}
	if c.Request.Body == nil {
		return "", true
	}
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return "", false
	}
	return req.RequestID, true
}

// ArchiveProject is reversible storage; it stops all claims into the
// project (the engine's p CTE predicate).
func (h *BoardHandler) ArchiveProject(c *gin.Context) {
	requestID, ok := boardOptionalRequestID(c)
	if !ok {
		return
	}
	p, err := h.board.ArchiveProject(c.Request.Context(), h.boardActor(c), c.Param("id"), requestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// UnarchiveProject restores active.
func (h *BoardHandler) UnarchiveProject(c *gin.Context) {
	requestID, ok := boardOptionalRequestID(c)
	if !ok {
		return
	}
	p, err := h.board.UnarchiveProject(c.Request.Context(), h.boardActor(c), c.Param("id"), requestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// ListProjectTasks lists a project's tasks, optionally filtered by one
// of the wire stages (000050: the five storable stages plus the
// pending_input flag filter — flagged rows wherever they sit; the
// adapter validates the filter; the engine owns everything else).
func (h *BoardHandler) ListProjectTasks(c *gin.Context) {
	p, ok := h.ownerProject(c, c.Param("id"))
	if !ok {
		return
	}
	stage := c.Query("stage")
	if stage != "" && !boardStages()[stage] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "stage filter must be one of backlog, in_progress, in_review, done, failed, pending_input (pending_input = the flag filter: rows awaiting input wherever they sit)"})
		return
	}
	// #1813: the failed-state overlay filter — tri-state boolean.
	failed := c.Query("failed")
	if failed != "" && failed != "true" && failed != "false" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed filter must be true or false"})
		return
	}
	tasks, err := h.board.ListTasks(c.Request.Context(), p.ID, stage, failed)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	if tasks == nil {
		tasks = []board.Task{}
	}
	c.JSON(http.StatusOK, gin.H{"tasks": tasks})
}

// ListProjectEpics lists a project's epics with derived progress (the
// #1699 engine seam).
func (h *BoardHandler) ListProjectEpics(c *gin.Context) {
	p, ok := h.ownerProject(c, c.Param("id"))
	if !ok {
		return
	}
	epics, err := h.board.ListEpics(c.Request.Context(), p.ID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	if epics == nil {
		epics = []board.Epic{}
	}
	c.JSON(http.StatusOK, gin.H{"epics": epics})
}

// BoardSearch searches the caller's board (short ID exact or title
// match, §4.8's search box); zero-hit near-misses carry did-you-mean
// suggestions. The perimeter lives in the seam (foreign rows never
// match, never suggest). Query-shape validation is the seam's (§4.2);
// presence is the adapter's (the search box never sends an empty q).
func (h *BoardHandler) BoardSearch(c *gin.Context) {
	q := c.Query("q")
	if q == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "q is required"})
		return
	}
	stage := c.Query("stage")
	if stage != "" && !boardStages()[stage] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "stage filter must be one of the wire stages: backlog, in_progress, in_review, done, failed, pending_input (pending_input = the flag filter)"})
		return
	}
	res, err := h.board.SearchTasks(c.Request.Context(), c.GetString("userID"), q, board.SearchFilters{
		Project: c.Query("project"),
		Epic:    c.Query("epic"),
		Stage:   stage,
		Tags:    c.QueryArray("tag"),
	})
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// BoardHealth renders the caller's board health snapshot (§4.8's health
// panel).
func (h *BoardHandler) BoardHealth(c *gin.Context) {
	h_, err := h.board.BoardHealth(c.Request.Context(), c.GetString("userID"))
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, h_)
}

// CreateEpic creates a draft epic in a project (ruling R2's default).
// Resolution + ownership ride the service (scoped to the actor; a
// foreign or missing project is the engine's 404 class).
func (h *BoardHandler) CreateEpic(c *gin.Context) {
	var req boardEpicRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	if req.Title == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "epic title is required"})
		return
	}
	e, err := h.board.CreateEpic(c.Request.Context(), h.boardActor(c), c.Param("id"), "",
		board.EpicInput{Title: req.Title, Outcome: req.Outcome, Tags: req.Tags, Model: req.Model, WrapUpReview: req.WrapUpReview},
		req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusCreated, epicEchoResponse{Epic: *e, ContentEchoDiff: epicEchoDiff(req.Title, req.Outcome, e)})
}

type boardEpicRequest struct {
	Title   string   `json:"title"`
	Outcome string   `json:"outcome"`
	Tags    []string `json:"tags"`
	// Model is the epic's OWN model override (design 0077 §2.4 — the
	// tri-state write discipline): nil = untouched, "" = clear, a
	// value = set. NEVER a creator-snapshot input (§2.3 — the snapshot
	// has exactly one writer, the service's CreateProject capture).
	Model *string `json:"model,omitempty"`
	// WrapUpReview is the epic wrap-up review on/off flag (nil = keep).
	WrapUpReview *bool  `json:"wrapUpReview,omitempty"`
	RequestID    string `json:"requestId"`
}

// GetEpic resolves an epic with its DERIVED progress (ruling R2 —
// never stored; a zero denominator renders no-progress).
func (h *BoardHandler) GetEpic(c *gin.Context) {
	h.ownerEpic(c, c.Param("id"))
}

// UpdateEpic patches an epic (outcome is the human's steering wheel —
// send the new text to replace it; absent or empty KEEPS the stored
// outcome, the #2343 patch-safe discipline; tags REPLACE when present —
// absent keeps, [] clears).
func (h *BoardHandler) UpdateEpic(c *gin.Context) {
	var req boardEpicRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	e, err := h.board.UpdateEpic(c.Request.Context(), h.boardActor(c), "", c.Param("id"),
		board.EpicInput{Title: req.Title, Outcome: req.Outcome, Tags: req.Tags, Model: req.Model, WrapUpReview: req.WrapUpReview},
		req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, epicEchoResponse{Epic: *e, ContentEchoDiff: epicEchoDiff(req.Title, req.Outcome, e)})
}

func (h *BoardHandler) epicLifecycle(c *gin.Context, call func(ctx context.Context, actor board.Actor, epicID, shortIDOrID, requestID string) (*board.Epic, error)) {
	requestID, ok := boardOptionalRequestID(c)
	if !ok {
		return
	}
	e, err := call(c.Request.Context(), h.boardActor(c), c.Param("id"), "", requestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, e)
}

type boardActivateRequest struct {
	AcknowledgeInactiveDeps bool   `json:"acknowledgeInactiveDeps"`
	RequestID               string `json:"requestId"`
}

// ActivateEpic starts feeding work to fresh workers (§4.4 dispatch
// drive). #1747: refuses cross-epic deps into inactive epics unless
// acknowledged, and reports the initial ready set.
func (h *BoardHandler) ActivateEpic(c *gin.Context) {
	var req boardActivateRequest
	if c.Request.Body != nil {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}
	e, err := h.board.EpicActivate(c.Request.Context(), h.boardActor(c), c.Param("id"), "",
		req.AcknowledgeInactiveDeps, req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	ready, rerr := h.board.EpicInitialReadySet(c.Request.Context(), e.ID)
	if rerr != nil {
		ready = nil // informational — activation already succeeded
	}
	c.JSON(http.StatusOK, gin.H{"epic": e, "initial_ready_set": ready})
}

// PauseEpic stops new claims, never interrupts in-flight leases —
// and cascades halt directives to the epic's in-flight workers (#1747).
func (h *BoardHandler) PauseEpic(c *gin.Context) {
	h.epicLifecycle(c, h.board.EpicPause)
}

// ArchiveEpic is reversible storage.
func (h *BoardHandler) ArchiveEpic(c *gin.Context) {
	h.epicLifecycle(c, h.board.EpicArchive)
}

// UnarchiveEpic always restores active (the resumable default).
func (h *BoardHandler) UnarchiveEpic(c *gin.Context) {
	h.epicLifecycle(c, h.board.EpicUnarchive)
}

// DeleteEpic destructively removes the epic and its tasks (#1747: cancel
// is eliminated — delete replaces it; every removed row keeps its
// snapshot in the audit log). force is required while claims are
// in-flight (the delete commits, then in-flight workers are aborted —
// post-commit).
func (h *BoardHandler) DeleteEpic(c *gin.Context) {
	force := c.Query("force") == "true"
	out, err := h.board.DeleteEpic(c.Request.Context(), h.boardActor(c), c.Param("id"), "", force, "")
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// ImportPlan materializes (or, with dryRun=true, validates) an entire
// plan — one epic + tasks + edges, all-or-nothing (#1747: the user's
// plan-approval moment). The unified plan document (design 0070 §1a)
// alternatively attaches tasks to an EXISTING epic (epicId); the
// exactly-one-of arm validation lives in the canonical BoardService.
func (h *BoardHandler) ImportPlan(c *gin.Context) {
	var req boardPlanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	in := board.PlanInput{
		Epic: req.Epic, EpicID: req.EpicID,
		EpicTitle: req.EpicTitle, Outcome: req.Outcome, Tags: req.Tags,
	}
	in.Tasks = req.Tasks
	out, err := h.board.ImportPlan(c.Request.Context(), h.boardActor(c), c.Param("id"), "",
		in, req.DryRun, req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

type boardPlanRequest struct {
	// Unified plan document (design 0070 §1a): the epic object (create
	// a new epic) or epicId (attach to an existing one) — exactly one
	// epic arm per payload, validated in the service.
	Epic      *board.PlanEpicSpec   `json:"epic"`
	EpicID    string                `json:"epicId"`
	EpicTitle string                `json:"epicTitle"`
	Outcome   string                `json:"outcome"`
	Tags      []string              `json:"tags"`
	DryRun    bool                  `json:"dryRun"`
	Tasks     []board.PlanTaskInput `json:"tasks"`
	RequestID string                `json:"requestId"`
}

// --- Tasks ---------------------------------------------------------------------

type boardTaskRequest struct {
	Title              string                      `json:"title"`
	Description        string                      `json:"description"`
	Tags               []string                    `json:"tags"`
	AcceptanceCriteria []board.AcceptanceCriterion `json:"acceptanceCriteria"`
	SetCriteriaMet     *board.CriteriaCheck        `json:"setCriteriaMet"`
	// Model is the story's OWN model override (design 0077 §2.4 — the
	// tri-state write discipline): nil = untouched, "" = clear, a
	// value = set. Binds at BOTH the create and the update site.
	Model *string `json:"model,omitempty"`
	// DependsOn (create only, #1747): prerequisite task refs (tsk-… or
	// UUID); the edges are added in the create's own transaction.
	DependsOn []string `json:"dependsOn"`
	// ForgiveStrike (update only, manager-only, rides alone —
	// tsk-fuzzy-rodeo-pricks): forgive ONE recorded strike, audited.
	ForgiveStrike *board.StrikeForgiveness `json:"forgiveStrike,omitempty"`
	RequestID     string                   `json:"requestId"`
}

// CreateEpicTask creates a backlog task in an epic. Task tags may carry
// the explicit `pr:N` anchor (owner ruling OR4 — pattern ^pr:[1-9][0-9]*$,
// the only PR-drift form the reconciler consumes; never free-text) and
// the `review-of:<subject-short-id>` anchor (#1832 — a delegated review
// task whose subject's done transition settles it: complete when its
// criteria are ALL met, park pending_input/drift_review when unmet;
// malformed anchors are inert, never guessed).
func (h *BoardHandler) CreateEpicTask(c *gin.Context) {
	var req boardTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	if req.Title == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "task title is required"})
		return
	}
	// #1837 P2b: create never had criteria check-off — a create payload
	// carrying setCriteriaMet is refused loudly, never silently dropped.
	if req.SetCriteriaMet != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "setCriteriaMet applies to task UPDATES only — create accepts criteria with explicit met flags", "code": board.GuardInput})
		return
	}
	if req.ForgiveStrike != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "forgiveStrike applies to task UPDATES only", "code": board.GuardInput})
		return
	}
	t, err := h.board.CreateTask(c.Request.Context(), h.boardActor(c), c.Param("id"), "",
		board.TaskInput{
			Title: req.Title, Description: req.Description,
			Tags: req.Tags, AcceptanceCriteria: req.AcceptanceCriteria, DependsOn: req.DependsOn,
			Model: req.Model,
		}, req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusCreated, taskEchoResponse{Task: *t, ContentEchoDiff: taskEchoDiff(req.Title, req.Description, t)})
}

// GetTask resolves a task with its blocked-by derivation.
func (h *BoardHandler) GetTask(c *gin.Context) {
	h.ownerTask(c, c.Param("id"), true)
}

// taskEventsLimitBounds are the read's window bounds (mirrors the
// service's knobs; the adapter rejects an unusable ?limit= outright —
// never a silent default).
const (
	taskEventsLimitMax = 500
)

// TaskEvents renders the task's FULL audit timeline (#1832 item 4):
// every board_events row scoped to the task — stage transitions,
// claims (who/when), review verdicts when present, dependency-graph
// changes, orphan/unblock events — in chronological order behind the
// same owner perimeter as GetTask (foreign rows are plain 404s). The
// optional ?limit=N keeps the newest N rows (default 200, max 500).
//
// The gone-row fallback (issue #2107, the 2026-11 row-loss class): a
// deleted task's trail still exists (delete events embed the row
// snapshot — "remove the object, not the history"); the perimeter then
// anchors on the project the trail itself names, so an investigation
// can read WHO deleted WHAT long after the row left the table.
func (h *BoardHandler) TaskEvents(c *gin.Context) {
	limit := 0
	if v := c.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be a positive integer"})
			return
		}
		if n > taskEventsLimitMax {
			n = taskEventsLimitMax
		}
		limit = n
	}
	if t, err := h.board.GetTask(c.Request.Context(), "", c.Param("id")); err == nil {
		if !h.ownedThrough(c, t.ProjectID, "task", c.Param("id")) {
			return
		}
		events, err := h.board.TaskEvents(c.Request.Context(), "", c.Param("id"), limit)
		if err != nil {
			renderBoardError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"events": events})
		return
	}
	// No live row: the tombstone trail (kept 404 when no trail exists
	// either — never-existed and below-store losses stay distinguishable).
	events, proj, err := h.board.TaskEventsTombstone(c.Request.Context(), c.GetString("userID"), c.Param("id"), limit)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	if !h.ownedThrough(c, proj.ID, "task", c.Param("id")) {
		return
	}
	c.JSON(http.StatusOK, gin.H{"events": events})
}

// UpdateTask patches a task: title/description/tags, criteria
// edits, and criteria check-off (setCriteriaMet — the reviewer's Done
// preparation; the engine's Done guard consumes the flags). Tags and
// criteria REPLACE when present; omitted fields keep existing values.
func (h *BoardHandler) UpdateTask(c *gin.Context) {
	var req boardTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	t, err := h.board.UpdateTask(c.Request.Context(), h.boardActor(c), "", c.Param("id"),
		board.TaskInput{
			Title: req.Title, Description: req.Description,
			Tags: req.Tags, AcceptanceCriteria: req.AcceptanceCriteria, SetCriteriaMet: req.SetCriteriaMet,
			Model: req.Model, ForgiveStrike: req.ForgiveStrike,
		}, req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, taskEchoResponse{Task: *t, ContentEchoDiff: taskEchoDiff(req.Title, req.Description, t), MutatedCriterion: mutatedCriterion(req.SetCriteriaMet, t)})
}

// PauseTask parks the task (#1747): claim candidacy off, forward writes
// refused, halt directive to the in-flight worker, lease untouched.
func (h *BoardHandler) PauseTask(c *gin.Context) {
	t, err := h.board.PauseTask(c.Request.Context(), h.boardActor(c), "", c.Param("id"), bindBoardLifecycleBody(c))
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

// boardResumeRequest is the resume body: the lifecycle requestId plus
// the explicit re-run lever (a merged recorded PR holds the story
// paused unless rerun is true — resume_merged.go).
type boardResumeRequest struct {
	RequestID string `json:"requestId"`
	Rerun     bool   `json:"rerun"`
}

// bindBoardResumeBody binds the optional resume body. An absent or empty
// body is every field's default; a malformed one is a 400 (the pod
// seam's bindBoardBody answer) — rerun changes the outcome, so a
// payload that fails to bind is never silently read as rerun=false.
func bindBoardResumeBody(c *gin.Context) (boardResumeRequest, bool) {
	var req boardResumeRequest
	if c.Request.Body == nil {
		return req, true
	}
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return req, false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return req, true
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	if err := c.ShouldBindJSON(&req); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return boardResumeRequest{}, false
	}
	return req, true
}

// ResumeTask clears the pause and delivers the resume directive; a
// lapsed lease re-enters the FIFO pool. A merged recorded PR refuses
// 409 already_merged (the story stays paused) unless rerun is set.
func (h *BoardHandler) ResumeTask(c *gin.Context) {
	req, ok := bindBoardResumeBody(c)
	if !ok {
		return
	}
	t, err := h.board.ResumeTask(c.Request.Context(), h.boardActor(c), "", c.Param("id"), req.RequestID, board.ResumeOptions{Rerun: req.Rerun})
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

type boardMoveStageRequest struct {
	ToStage     string `json:"toStage"`
	EvidenceURL string `json:"evidenceUrl"`
	RequestID   string `json:"requestId"`
}

// MoveStageTask is the server-arbitrated stage write (optimistic UI,
// authoritative server): a drag that loses a race — item claimed,
// terminal-cancel, or lease-held — returns the guard error and the UI
// snaps back. done requires ALL acceptance criteria met + evidenceUrl (R2).
func (h *BoardHandler) MoveStageTask(c *gin.Context) {
	var req boardMoveStageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	if req.ToStage == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "toStage is required"})
		return
	}
	t, err := h.board.MoveStage(c.Request.Context(), h.boardActor(c), "", c.Param("id"), req.ToStage, req.EvidenceURL, req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

type boardStartRequest struct {
	RequestID string `json:"requestId"`
}

// StartTask is the manual one-off dispatch (task_start): claim + fresh
// spawn into the project's target workspace (R9), explicitly allowed in
// draft epics; paused/completed/archived epics and archived projects
// refuse it. Renders the engine's Claim (escalated: true when the
// attempts cap withheld the grant).
func (h *BoardHandler) StartTask(c *gin.Context) {
	var req boardStartRequest
	// An absent body is fine (both requestId fields optional); a
	// present-but-empty one (chunked transfer, ContentLength -1, or a
	// bare 0-length body) is equally fine — only malformed JSON is a
	// 400. Binding EOF on an empty body must never 400 (r1-4).
	if c.Request.Body != nil {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}
	claim, err := h.board.TaskStart(c.Request.Context(), h.boardActor(c), c.Param("id"), "", req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, claim)
}

// RearmTask is the attempts-exhaustion re-pool (#1832 WS3): an
// escalated pending_input row returns to backlog with attempts reset
// (a fresh-judgment ledger; the pre-reset count rides the rearm audit
// event). Escalated rows only.
func (h *BoardHandler) RearmTask(c *gin.Context) {
	var req boardStartRequest
	if c.Request.Body != nil {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}
	t, err := h.board.RearmTask(c.Request.Context(), h.boardActor(c), c.Param("id"), "", req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

// boardDeposeRequest is the DEPOSED directive's body (S5): the salvage
// pointer the row records — at least one field non-empty (the service
// validates).
type boardDeposeRequest struct {
	Branch    string `json:"branch"`
	PR        string `json:"pr"`
	Head      string `json:"head"`
	State     string `json:"state"`
	Note      string `json:"note"`
	RequestID string `json:"requestId"`
}

// DeposeTask is S5's DEPOSED directive: depose a LAPSED claim, record
// the salvage pointer (branch/PR/last known state) on the row, deliver
// the deposed directive to the stale session, and hand the pointer to
// the next claim's charter (inherit, don't restart). A live healthy
// claim refuses (409 claim_live); every deposition is audit-logged.
func (h *BoardHandler) DeposeTask(c *gin.Context) {
	var req boardDeposeRequest
	if c.Request.Body != nil {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}
	ptr := board.SalvagePointer{Branch: req.Branch, PR: req.PR, Head: req.Head, State: req.State, Note: req.Note}
	t, err := h.board.DeposeTask(c.Request.Context(), h.boardActor(c), c.Param("id"), "", ptr, req.RequestID)
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

// DeleteTask is the destructive replacement for the eliminated cancel
// (#1747): an idle row goes straight; an in-flight row's worker is
// aborted AFTER the delete commits (post-commit). Edges cascade;
// orphaned dependents are listed and each
// gets an unblocked_by_delete audit event. reconnect=true lets orphans
// inherit the deleted node's direct upstream edges (deduplicated,
// cycle-guarded) — default off (no implicit graph rewrites).
func (h *BoardHandler) DeleteTask(c *gin.Context) {
	reconnect := c.Query("reconnect") == "true"
	out, err := h.board.DeleteTask(c.Request.Context(), h.boardActor(c), c.Param("id"), "", reconnect, "")
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

type boardDependencyRequest struct {
	DependsOn string `json:"dependsOn"`
	RequestID string `json:"requestId"`
}

// AddDependency adds a structural edge (rulings R3/R4 as amended by
// #1747 — the ONLY blocking mechanism): N-ary task→task within a
// WORKSPACE (cross-epic allowed, never cross-workspace), cycle-free by
// construction, duplicate edges idempotent no-ops, edges-per-node capped;
// violations render the 409 class with did-you-mean suggestions (R4a).
// Renders the re-derived task (is_blocked converges in the same read).
func (h *BoardHandler) AddDependency(c *gin.Context) {
	var req boardDependencyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	if req.DependsOn == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "dependsOn is required"})
		return
	}
	if err := h.board.AddDependency(c.Request.Context(), h.boardActor(c), c.Param("id"), "", req.DependsOn, req.RequestID); err != nil {
		renderBoardError(c, err)
		return
	}
	t, err := h.board.GetTask(c.Request.Context(), "", c.Param("id"))
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"task": t})
}

// RemoveDependency removes an edge — one of the pending_input
// resolutions (removing an abandoned prerequisite's edge unblocks the
// row; the human re-queue stays a move-stage write). DELETE carries no
// body: the optional replay key rides a query parameter.
func (h *BoardHandler) RemoveDependency(c *gin.Context) {
	if err := h.board.RemoveDependency(c.Request.Context(), h.boardActor(c), c.Param("id"), "", c.Param("dependsOnId"), c.Query("requestId")); err != nil {
		renderBoardError(c, err)
		return
	}
	t, err := h.board.GetTask(c.Request.Context(), "", c.Param("id"))
	if err != nil {
		renderBoardError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"task": t})
}
