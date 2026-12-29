// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Epic 64: Workflow CRUD handlers (user | org scope).
//
// One file covers both scopes because the logic differs only in
// (ownerType, ownerID) resolution. Authz is enforced by the router's
// middleware chain (OrgAdminGuard / auth).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// workflowStore is the narrow DB interface the handler depends on.
type workflowStore interface {
	CreateWorkflow(ctx context.Context, row *wf.WorkflowRow) error
	ListWorkflows(ctx context.Context, ownerType, ownerID string) ([]*wf.WorkflowRow, error)
	GetWorkflow(ctx context.Context, ownerType, ownerID, workflowID string) (*wf.WorkflowRow, error)
	UpdateWorkflow(ctx context.Context, ownerType, ownerID, workflowID string, upd *wf.WorkflowUpdate) (*wf.WorkflowRow, error)
	DeleteWorkflow(ctx context.Context, ownerType, ownerID, workflowID string) error
	CountWorkflowsByOwner(ctx context.Context, ownerType, ownerID string) (int, error)
	CreateWorkflowRun(ctx context.Context, row *wf.WorkflowRunRow) error
	GetWorkflowRun(ctx context.Context, runID string) (*wf.WorkflowRunRow, error)
	UpdateWorkflowRunStatus(ctx context.Context, runID, status string, errorCode *string, errMsg json.RawMessage, output json.RawMessage) error
	ListWorkflowRuns(ctx context.Context, workflowID string, limit, offset int) ([]*wf.WorkflowRunRow, error)
	ListNodeRuns(ctx context.Context, workflowRunID string) ([]*wf.WorkflowNodeRunRow, error)
	ListWorkflowRunsByWorkspace(ctx context.Context, workspaceID string) ([]*wf.WorkflowRunRow, error)
	ListSessionOrigins(ctx context.Context, workspaceID string) ([]*wf.SessionOriginRow, error)
	// UpdateTriggerFireResult is the run-outcome fire mirror's verb on the
	// handler side too (tsk-suave-corridor-loses, review round 0):
	// CancelRun lands the fire's terminal status for a user-canceled run
	// — a queued trigger-minted run is never claimed by the reconciler
	// (ClaimQueuedRuns claims queued runs; the cancel removes it from
	// that path), so without this write its fire row would stay "fired"
	// forever while the run row reads canceled. Satisfied by the same
	// store verb the engine seams carry (terminal-sticky, exactly-once).
	UpdateTriggerFireResult(ctx context.Context, fireID string, result json.RawMessage, status string) error
	// GetWorkflowPolicy is the unscoped owner lookup the /me/runs/:runId
	// routes authorize through (authorizeRun): a run row carries only its
	// workflow id, so the owner (user or org) is resolved from the
	// workflow before any run read or mutation.
	GetWorkflowPolicy(ctx context.Context, workflowID string) (onMissing, ownerType, ownerID string, err error)
}

// runOrgAdminChecker backs the org leg of authorizeRun: an org-owned
// run is visible to exactly the callers the org workflow routes admit
// (OrgAdminGuard → IsOrgAdmin). Satisfied by *OrgsHandler and
// *database.PgOrgStore.
type runOrgAdminChecker interface {
	IsOrgAdmin(ctx context.Context, orgID, userID string) (bool, error)
}

// workflowQuotaChecker reads instance settings for quota enforcement.
type workflowQuotaChecker interface {
	GetInt(ctx context.Context, key string) (int, error)
}

// workflowAuditLogger is the audit interface for workflow CRUD events.
type workflowAuditLogger interface {
	LogAuditEvent(ctx context.Context, domain, actorID, action, targetID string, orgID *string, metadata map[string]any) error
	LogOrgEvent(ctx context.Context, orgID, actorID, action, targetID string, metadata map[string]any) error
}

// WorkflowsHandler handles workflow CRUD for both user and org scopes.
type WorkflowsHandler struct {
	store workflowStore
	quota workflowQuotaChecker
	audit workflowAuditLogger
	// wsExistencer backs the targetWorkspaceId create contract (the
	// parent-id audit): nil skips the check (legacy construction, tests).
	wsExistencer workspaceExistencer
	// wsOwnership backs the shared workspace-target predicate
	// (apiwf.AuthorizeWorkspaceTarget — authz matrix finding, PR #2644):
	// a targetWorkspaceId / run workspaceId the owner may not target is
	// a 404 at write time. Nil falls back to the existence check
	// (legacy construction, tests); the engine backstop still refuses.
	wsOwnership apiwf.WorkspaceOwnershipChecker
	// orgAdmins backs the org leg of the run-id routes' owner check. nil
	// fails closed: org-owned runs answer 404 on /me/runs/:runId.
	orgAdmins runOrgAdminChecker
}

// SetWorkspaceOwnershipAuthorizer wires the shared target predicate.
func (h *WorkflowsHandler) SetWorkspaceOwnershipAuthorizer(a apiwf.WorkspaceOwnershipChecker) {
	h.wsOwnership = a
}

// authorizeTarget runs the shared target predicate when wired; the bool
// pair is (handled, ok): handled=false means no ownership seam (the
// caller falls back to its existence check).
func (h *WorkflowsHandler) authorizeTarget(c *gin.Context, ownerType, ownerID, actor, workspaceID string) (handled, ok bool) {
	if h.wsOwnership == nil {
		return false, true
	}
	return true, renderTargetAuthz(c, h.wsOwnership, ownerType, ownerID, actor, workspaceID, func(error) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to check target workspace"})
	})
}

// SetOrgAdminChecker wires the org-admin check the run-id routes use to
// admit an org-owned run (deferred injection: the org store is built
// after the workflow handlers).
func (h *WorkflowsHandler) SetOrgAdminChecker(o runOrgAdminChecker) { h.orgAdmins = o }

// workspaceExistencer is the unscoped existence primitive the FK
// semantics define (implemented by (*workflows.Store).WorkspaceExistsByID,
// pkg/workflows/store.go).
type workspaceExistencer interface {
	WorkspaceExistsByID(ctx context.Context, workspaceID string) (bool, error)
}

// SetWorkspaceExistencer wires the target-workspace existence check
// (deferred injection, like SetAudit).
func (h *WorkflowsHandler) SetWorkspaceExistencer(w workspaceExistencer) { h.wsExistencer = w }

// NewUserWorkflowsHandler constructs a handler for user-scope workflows.
func NewUserWorkflowsHandler(store workflowStore, quota workflowQuotaChecker) *WorkflowsHandler {
	return &WorkflowsHandler{store: store, quota: quota}
}

// NewOrgWorkflowsHandler constructs a handler for org-scope workflows.
func NewOrgWorkflowsHandler(store workflowStore, quota workflowQuotaChecker) *WorkflowsHandler {
	return &WorkflowsHandler{store: store, quota: quota}
}

// SetAudit wires the audit logger (deferred injection — may be nil at construction).
func (h *WorkflowsHandler) SetAudit(a workflowAuditLogger) { h.audit = a }

// GetWorkflowRow exposes the owner-scoped workflow lookup to co-located
// handlers: pod automation's DAG-trigger creation uses it to enforce the
// pod-scoping rule (a workflow-targeted trigger must reference a workflow
// whose target workspace is THIS pod's workspace).
func (h *WorkflowsHandler) GetWorkflowRow(ctx context.Context, ownerType, ownerID, workflowID string) (*wf.WorkflowRow, error) {
	return h.store.GetWorkflow(ctx, ownerType, ownerID, workflowID)
}

// ListSessionOrigins returns session origin mappings for a workspace.
func (h *WorkflowsHandler) ListSessionOrigins(c *gin.Context) {
	workspaceID := c.Param("id")
	if workspaceID == "" {
		workspaceID = c.Param("workspaceId")
	}
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspaceId required"})
		return
	}
	origins, err := h.store.ListSessionOrigins(c.Request.Context(), workspaceID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list origins"})
		return
	}
	type originResponse struct {
		SessionID   string `json:"sessionId"`
		WorkspaceID string `json:"workspaceId,omitempty"`
		Origin      string `json:"origin"`
		TriggerID   string `json:"triggerId,omitempty"`
		Title       string `json:"title,omitempty"`
	}
	out := make([]originResponse, 0, len(origins))
	for _, o := range origins {
		resp := originResponse{
			SessionID: o.SessionID, WorkspaceID: o.WorkspaceID,
			Origin: o.Origin, Title: o.Title,
		}
		if o.TriggerID != nil {
			resp.TriggerID = *o.TriggerID
		}
		out = append(out, resp)
	}
	c.JSON(http.StatusOK, gin.H{"origins": out})
}

// --- User (personal) endpoints ---

func (h *WorkflowsHandler) UserList(c *gin.Context) {
	userID := c.GetString("userID")
	h.list(c, types.WorkflowOwnerUser, userID)
}

func (h *WorkflowsHandler) UserCreate(c *gin.Context) {
	userID := c.GetString("userID")

	if err := h.checkQuota(c, types.WorkflowOwnerUser, userID, "workflows.maxPerUser"); err != nil {
		return
	}

	h.create(c, types.WorkflowOwnerUser, userID)
}

func (h *WorkflowsHandler) UserGet(c *gin.Context) {
	userID := c.GetString("userID")
	h.get(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

func (h *WorkflowsHandler) UserUpdate(c *gin.Context) {
	userID := c.GetString("userID")
	h.update(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

func (h *WorkflowsHandler) UserDelete(c *gin.Context) {
	userID := c.GetString("userID")
	h.del(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

// --- Org endpoints ---

func (h *WorkflowsHandler) OrgList(c *gin.Context) {
	orgID := c.Param("id")
	h.list(c, types.WorkflowOwnerOrg, orgID)
}

func (h *WorkflowsHandler) OrgCreate(c *gin.Context) {
	orgID := c.Param("id")

	if err := h.checkQuota(c, types.WorkflowOwnerOrg, orgID, "workflows.maxPerOrg"); err != nil {
		return
	}

	actorID := c.GetString("userID")
	h.createWithAudit(c, types.WorkflowOwnerOrg, orgID, actorID)
}

func (h *WorkflowsHandler) OrgGet(c *gin.Context) {
	orgID := c.Param("id")
	h.get(c, types.WorkflowOwnerOrg, orgID, c.Param("workflowId"))
}

func (h *WorkflowsHandler) OrgUpdate(c *gin.Context) {
	orgID := c.Param("id")
	h.update(c, types.WorkflowOwnerOrg, orgID, c.Param("workflowId"))
}

func (h *WorkflowsHandler) OrgDelete(c *gin.Context) {
	orgID := c.Param("id")
	h.del(c, types.WorkflowOwnerOrg, orgID, c.Param("workflowId"))
}

// --- shared CRUD ---

func (h *WorkflowsHandler) list(c *gin.Context, ownerType, ownerID string) {
	rows, err := h.store.ListWorkflows(c.Request.Context(), ownerType, ownerID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list workflows"})
		return
	}
	out := make([]types.WorkflowResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, workflowRowToResponse(r))
	}
	c.JSON(http.StatusOK, gin.H{"workflows": out})
}

func (h *WorkflowsHandler) create(c *gin.Context, ownerType, ownerID string) {
	h.createWithAudit(c, ownerType, ownerID, c.GetString("userID"))
}

func (h *WorkflowsHandler) createWithAudit(c *gin.Context, ownerType, ownerID, actorID string) {
	var req types.CreateWorkflowRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !types.ValidWorkflowName(req.Name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid workflow name"})
		return
	}

	slug := req.Slug
	if slug == "" {
		slug = slugify(req.Name)
	}
	if !types.ValidWorkflowSlug(slug) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid workflow slug"})
		return
	}

	status := req.Status
	if status == "" {
		status = types.WorkflowStatusDraft
	}
	if !types.ValidWorkflowStatus(status) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid workflow status"})
		return
	}

	specJSON, err := extractSpecJSON(req.SpecYAML)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	spec, err := wf.ParseSpec(json.RawMessage(specJSON))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid workflow spec: %v", err)})
		return
	}

	var defaults wf.DefaultsBlock
	if len(req.Defaults) > 0 {
		if err := json.Unmarshal(req.Defaults, &defaults); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid defaults block: %v", err)})
			return
		}
	}

	valErrs := wf.ValidateSpec(spec, nil, defaults)
	if len(valErrs) > 0 {
		details := make([]string, len(valErrs))
		for i, e := range valErrs {
			details[i] = e.Error()
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "workflow spec validation failed", "details": details})
		return
	}

	// A declared inputSchema must compile AND root at type "object"
	// (#1413/#1433) — a string-rooted schema compiles but no run input
	// can ever satisfy it, so every subsequent run would 400. An
	// explicit JSON null means schema-less, same as an absent field.
	if err := wf.ValidateInputSchema(req.InputSchema); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	validatedJSON, err := json.Marshal(spec)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to marshal validated spec"})
		return
	}

	var targetWS *string
	if req.TargetWorkspaceID != "" {
		// The parent-id create contract (run 35617684178's finding): a
		// nonexistent targetWorkspaceId previously fell through to the
		// store insert and surfaced as an opaque 500 (FK shape, 9.3ms).
		// Ordered after spec and schema validation so malformed specs
		// keep their specific errors. With the ownership seam wired the
		// shared target predicate answers (missing or foreign → the same
		// 404; PR #2644 finding — pre-fix this was existence-only and no
		// fire-time check existed); otherwise the legacy existence 400.
		if handled, ok := h.authorizeTarget(c, ownerType, ownerID, actorID, req.TargetWorkspaceID); handled {
			if !ok {
				return
			}
		} else if h.wsExistencer != nil {
			exists, err := h.wsExistencer.WorkspaceExistsByID(c.Request.Context(), req.TargetWorkspaceID)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to check target workspace"})
				return
			}
			if !exists {
				c.JSON(http.StatusBadRequest, gin.H{"error": "target workspace not found"})
				return
			}
		}
		targetWS = &req.TargetWorkspaceID
	}

	onMissing := req.OnMissingWorkspace
	if onMissing == "" {
		onMissing = types.OnMissingAbort
	}
	if !types.ValidOnMissingWorkspace(onMissing) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid onMissingWorkspace (must be 'abort' or 'create')"})
		return
	}

	now := time.Now().UTC()
	row := &wf.WorkflowRow{
		ID: uuid.New().String(), OwnerType: ownerType, OwnerID: ownerID,
		Name: req.Name, Slug: slug, Description: req.Description,
		SpecYAML: req.SpecYAML, SpecJSON: validatedJSON,
		// Null normalizes to absent (#1433): a literal jsonb null row is
		// never written; schema-less is schema-less.
		InputSchema:        wf.NormalizeInputSchema(req.InputSchema),
		TargetWorkspaceID:  targetWS,
		OnMissingWorkspace: onMissing,
		Status:             status, Defaults: req.Defaults,
		CreatedAt: now, UpdatedAt: now,
	}

	if err := h.store.CreateWorkflow(c.Request.Context(), row); err != nil {
		if isWorkflowUniqueViolation(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "a workflow with this name or slug already exists"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create workflow"})
		return
	}

	h.logCreate(c, ownerType, ownerID, actorID, row.ID, req.Name)
	c.JSON(http.StatusCreated, workflowRowToResponse(row))
}

func (h *WorkflowsHandler) get(c *gin.Context, ownerType, ownerID, workflowID string) {
	row, err := h.store.GetWorkflow(c.Request.Context(), ownerType, ownerID, workflowID)
	if err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "workflow not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get workflow"})
		return
	}
	c.JSON(http.StatusOK, workflowRowToResponse(row))
}

func (h *WorkflowsHandler) update(c *gin.Context, ownerType, ownerID, workflowID string) {
	var req types.UpdateWorkflowRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	upd := &wf.WorkflowUpdate{
		Name: req.Name, Slug: req.Slug, Description: req.Description,
		SpecYAML: req.SpecYAML,
		// The DTO's InputSchema is a non-pointer RawMessage, so an
		// explicit JSON null binds to the raw bytes "null" — collapse it
		// to absent so the store keeps the existing schema, exactly like
		// an omitted field (#1433).
		InputSchema:       wf.NormalizeInputSchema(req.InputSchema),
		TargetWorkspaceID: req.TargetWorkspaceID, OnMissingWorkspace: req.OnMissingWorkspace,
		Status: req.Status, Defaults: req.Defaults,
	}

	if req.Name != nil {
		if !types.ValidWorkflowName(*req.Name) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid workflow name"})
			return
		}
	}
	if req.Slug != nil {
		if !types.ValidWorkflowSlug(*req.Slug) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid workflow slug"})
			return
		}
	}
	if req.Status != nil {
		if !types.ValidWorkflowStatus(*req.Status) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid workflow status"})
			return
		}
	}
	if req.OnMissingWorkspace != nil {
		if !types.ValidOnMissingWorkspace(*req.OnMissingWorkspace) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid onMissingWorkspace (must be 'abort' or 'create')"})
			return
		}
	}
	if req.InputSchema != nil {
		// Non-nil covers the null literal too ("null" bytes, #1433) —
		// ValidateInputSchema itself treats it as schema-less.
		if err := wf.ValidateInputSchema(req.InputSchema); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}

	// Re-validate spec if it changed.
	if req.SpecYAML != nil {
		existing, err := h.store.GetWorkflow(c.Request.Context(), ownerType, ownerID, workflowID)
		if err != nil {
			if errors.Is(err, wf.ErrNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "workflow not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch existing workflow"})
			return
		}
		updateSpecJSON, err := extractSpecJSON(*req.SpecYAML)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		spec, err := wf.ParseSpec(json.RawMessage(updateSpecJSON))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid workflow spec: %v", err)})
			return
		}
		var defaults wf.DefaultsBlock
		if len(req.Defaults) > 0 {
			_ = json.Unmarshal(req.Defaults, &defaults)
		} else if len(existing.Defaults) > 0 {
			_ = json.Unmarshal(existing.Defaults, &defaults)
		}
		valErrs := wf.ValidateSpec(spec, nil, defaults)
		if len(valErrs) > 0 {
			details := make([]string, len(valErrs))
			for i, e := range valErrs {
				details[i] = e.Error()
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": "workflow spec validation failed", "details": details})
			return
		}
		specJSON, err := json.Marshal(spec)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to marshal validated spec"})
			return
		}
		upd.SpecJSON = specJSON
	}

	// The parent-id audit's UPDATE arm (review r1's third instance): a
	// PATCHED targetWorkspaceId must exist — the FK previously answered
	// nonexistent targets with the opaque-500 class. Scoped to the
	// PATCHED value only (stored targets are FK-anchored); existence
	// only without the ownership seam; with it, the shared target
	// predicate (missing or foreign → 404, PR #2644 finding).
	if req.TargetWorkspaceID != nil && *req.TargetWorkspaceID != "" && h.wsOwnership != nil {
		if _, ok := h.authorizeTarget(c, ownerType, ownerID, c.GetString("userID"), *req.TargetWorkspaceID); !ok {
			return
		}
	} else if req.TargetWorkspaceID != nil && *req.TargetWorkspaceID != "" && h.wsExistencer != nil {
		exists, err := h.wsExistencer.WorkspaceExistsByID(c.Request.Context(), *req.TargetWorkspaceID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to check target workspace"})
			return
		}
		if !exists {
			c.JSON(http.StatusBadRequest, gin.H{"error": "target workspace not found"})
			return
		}
	}

	row, err := h.store.UpdateWorkflow(c.Request.Context(), ownerType, ownerID, workflowID, upd)
	if err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "workflow not found"})
			return
		}
		if isWorkflowUniqueViolation(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "a workflow with this name or slug already exists"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update workflow"})
		return
	}

	c.JSON(http.StatusOK, workflowRowToResponse(row))
}

func (h *WorkflowsHandler) del(c *gin.Context, ownerType, ownerID, workflowID string) {
	if err := h.store.DeleteWorkflow(c.Request.Context(), ownerType, ownerID, workflowID); err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "workflow not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete workflow"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}

// --- quota ---

func (h *WorkflowsHandler) checkQuota(c *gin.Context, ownerType, ownerID, settingKey string) error {
	if h.quota == nil {
		return nil
	}
	maxCount, err := h.quota.GetInt(c.Request.Context(), settingKey)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to check workflow quota"})
		return err
	}
	if maxCount == 0 {
		return nil
	}
	count, err := h.store.CountWorkflowsByOwner(c.Request.Context(), ownerType, ownerID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to count workflows"})
		return err
	}
	if count >= maxCount {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("workflow limit reached (%d/%d)", count, maxCount)})
		return fmt.Errorf("quota exceeded")
	}
	return nil
}

// --- audit ---

func (h *WorkflowsHandler) logCreate(c *gin.Context, ownerType, ownerID, actorID, workflowID, name string) {
	if h.audit == nil {
		return
	}
	meta := map[string]any{"name": name, "ownerType": ownerType}
	if ownerType == types.WorkflowOwnerOrg {
		_ = h.audit.LogOrgEvent(c.Request.Context(), ownerID, actorID, "workflow.create", workflowID, meta)
	} else {
		_ = h.audit.LogAuditEvent(c.Request.Context(), "workflows", actorID, "workflow.create", workflowID, nil, meta)
	}
}

// --- helpers ---

func workflowRowToResponse(r *wf.WorkflowRow) types.WorkflowResponse {
	resp := types.WorkflowResponse{
		ID:                 r.ID,
		OwnerType:          r.OwnerType,
		Name:               r.Name,
		Slug:               r.Slug,
		Description:        r.Description,
		SpecYAML:           r.SpecYAML,
		InputSchema:        r.InputSchema,
		OnMissingWorkspace: r.OnMissingWorkspace,
		Status:             r.Status,
		Defaults:           r.Defaults,
		CreatedAt:          r.CreatedAt,
		UpdatedAt:          r.UpdatedAt,
	}
	if r.OwnerID != "" && r.OwnerID != "_platform" {
		resp.OwnerID = r.OwnerID
	}
	if r.TargetWorkspaceID != nil {
		resp.TargetWorkspaceID = *r.TargetWorkspaceID
	}
	return resp
}

var slugNonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = slugNonAlnum.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		s = "workflow"
	}
	return s
}

// extractSpecJSON normalizes the specYaml field for ParseSpec (#1418).
// Valid JSON passes through untouched (canonical stays canonical).
// Anything else is parsed as YAML — block OR flow style — and emitted
// as the equivalent JSON so both dialects feed the validator the same
// shape. Exactly one document is required: multi-document YAML is a
// spec-authoring error and is rejected rather than silently truncated
// to its first document.
func extractSpecJSON(specYAML string) (string, error) {
	trimmed := strings.TrimSpace(specYAML)
	if trimmed == "" {
		return "{}", nil
	}
	if json.Valid([]byte(trimmed)) {
		return trimmed, nil
	}
	// #1418: the field is named specYaml — honor it. Convert YAML to
	// JSON so ParseSpec sees the same shape either dialect produces.
	// Flow-style YAML ({nodes: ...}) also lands here: it starts with {
	// but is not valid JSON, and must NOT fall back to the old
	// misleading JSON-parse error.
	dec := yaml.NewDecoder(bytes.NewReader([]byte(trimmed)))
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("spec is neither JSON nor YAML: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err == nil || !errors.Is(err, io.EOF) {
		// A second decodable document, OR a MALFORMED one (any non-EOF
		// error) — both are multi-document input, both rejected; treating
		// a parse error as end-of-stream silently truncated.
		return "", fmt.Errorf("spec must be a single document (multi-document or trailing YAML rejected)")
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("cannot normalize YAML spec: %v", err)
	}
	return string(out), nil
}

func isWorkflowUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate") || strings.Contains(msg, "violates unique constraint")
}

// --- Run management endpoints ---

// UserRunWorkflow starts a manual run for a user-scope workflow.
func (h *WorkflowsHandler) UserRunWorkflow(c *gin.Context) {
	userID := c.GetString("userID")
	h.runWorkflow(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

func (h *WorkflowsHandler) OrgRunWorkflow(c *gin.Context) {
	orgID := c.Param("id")
	h.runWorkflow(c, types.WorkflowOwnerOrg, orgID, c.Param("workflowId"))
}

func (h *WorkflowsHandler) runWorkflow(c *gin.Context, ownerType, ownerID, workflowID string) {
	var req types.CreateWorkflowRunRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		if err.Error() != "EOF" {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}

	wfRow, err := h.store.GetWorkflow(c.Request.Context(), ownerType, ownerID, workflowID)
	if err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "workflow not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get workflow"})
		return
	}

	// Run input must satisfy the workflow's declared inputSchema (#1413) —
	// before this check, missing required fields sailed through and only
	// surfaced as opaque node failures deep in the DAG.
	if verr := wf.ValidateRunInput(wfRow.InputSchema, req.Input); verr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("input does not satisfy the workflow's inputSchema: %v", verr)})
		return
	}

	workspaceID := ""
	if req.WorkspaceID != "" {
		// The parent-id audit's fourth instance (review r3): a
		// user-supplied workspaceId override reached the FK unvalidated
		// (opaque 500 on a nonexistent id). Named 400, matching every
		// other surface; the workflow's STORED target stays untouched
		// (FK-anchored at create time). With the ownership seam wired
		// the override must pass the shared target predicate (PR #2644
		// finding: a foreign override executed in that pod) — 404.
		if handled, ok := h.authorizeTarget(c, ownerType, ownerID, c.GetString("userID"), req.WorkspaceID); handled {
			if !ok {
				return
			}
		} else if h.wsExistencer != nil {
			exists, err := h.wsExistencer.WorkspaceExistsByID(c.Request.Context(), req.WorkspaceID)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to check target workspace"})
				return
			}
			if !exists {
				c.JSON(http.StatusBadRequest, gin.H{"error": "target workspace not found"})
				return
			}
		}
		workspaceID = req.WorkspaceID
	} else if wfRow.TargetWorkspaceID != nil {
		workspaceID = *wfRow.TargetWorkspaceID
	}
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace_id is required (no target_workspace_id set on workflow)"})
		return
	}

	now := time.Now().UTC()
	run := &wf.WorkflowRunRow{
		ID: uuid.New().String(), WorkflowID: workflowID,
		SpecSnapshot: wfRow.SpecJSON, Input: req.Input,
		Status: types.RunStatusQueued, WorkspaceID: workspaceID,
		CreatedAt: now, UpdatedAt: now,
	}

	if err := h.store.CreateWorkflowRun(c.Request.Context(), run); err != nil {
		if errors.Is(err, wf.ErrConcurrentRun) {
			// Ledger item 5 (2026-12-12 sweep): keep the already_running
			// code and name the in-flight run so a polling caller can watch
			// it directly instead of guessing. A store that cannot resolve
			// the active run degrades to the bare code shape.
			c.Header("Retry-After", "30")
			body := gin.H{"error": "already_running"}
			var cre *wf.ConcurrentRunError
			if errors.As(err, &cre) && cre.ActiveRunID != "" {
				body["runId"] = cre.ActiveRunID
				body["hint"] = "wait for the active run to finish or poll workflow_runs"
			}
			c.JSON(http.StatusConflict, body)
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create run"})
		return
	}

	c.JSON(http.StatusAccepted, workflowRunRowToResponse(run))
}

// authorizeRun loads the run named by :runId and admits it only when the
// caller may see its workflow: a user-owned workflow must be the
// caller's own (the /me/workflows scope), an org-owned one requires the
// caller to be an admin of that org (the /orgs/:id/workflows scope,
// OrgAdminGuard). Every other case — missing run, missing workflow,
// foreign owner, no org checker wired — answers the same 404, so a
// foreign run id is indistinguishable from a nonexistent one. On false
// the response has been written.
//
// Every /me/runs/:runId route (read or mutation) goes through here; run
// ids are no longer treated as bearer credentials.
func (h *WorkflowsHandler) authorizeRun(c *gin.Context) (*wf.WorkflowRunRow, bool) {
	ctx := c.Request.Context()
	notFound := func() (*wf.WorkflowRunRow, bool) {
		c.JSON(http.StatusNotFound, gin.H{"error": "run not found"})
		return nil, false
	}
	userID := c.GetString("userID")
	if userID == "" {
		return notFound()
	}
	run, err := h.store.GetWorkflowRun(ctx, c.Param("runId"))
	if err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			return notFound()
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get run"})
		return nil, false
	}
	_, ownerType, ownerID, err := h.store.GetWorkflowPolicy(ctx, run.WorkflowID)
	if err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			return notFound()
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get run"})
		return nil, false
	}
	switch ownerType {
	case types.WorkflowOwnerUser:
		if ownerID != userID {
			return notFound()
		}
	case types.WorkflowOwnerOrg:
		if h.orgAdmins == nil || ownerID == "" {
			return notFound()
		}
		ok, err := h.orgAdmins.IsOrgAdmin(ctx, ownerID, userID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get run"})
			return nil, false
		}
		if !ok {
			return notFound()
		}
	default:
		return notFound()
	}
	return run, true
}

// GetRun returns a single run by ID (GET /runs/:runId), scoped to the
// caller (authorizeRun).
func (h *WorkflowsHandler) GetRun(c *gin.Context) {
	run, ok := h.authorizeRun(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, workflowRunRowToResponse(run))
}

// GetRunNodes returns per-node status for a run (GET /runs/:runId/nodes),
// scoped to the caller (authorizeRun).
func (h *WorkflowsHandler) GetRunNodes(c *gin.Context) {
	run, ok := h.authorizeRun(c)
	if !ok {
		return
	}
	nodes, err := h.store.ListNodeRuns(c.Request.Context(), run.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list nodes"})
		return
	}
	out := make([]types.WorkflowNodeRunResponse, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, nodeRunRowToResponse(n))
	}
	c.JSON(http.StatusOK, gin.H{"nodes": out})
}

// CancelRun cancels a running workflow (POST /runs/:runId/cancel). A run
// the caller does not own answers 404 and is left untouched
// (authorizeRun).
func (h *WorkflowsHandler) CancelRun(c *gin.Context) {
	run, ok := h.authorizeRun(c)
	if !ok {
		return
	}
	runID := run.ID
	if types.IsTerminalRunStatus(run.Status) {
		c.JSON(http.StatusConflict, gin.H{"error": "run is already in terminal state: " + run.Status})
		return
	}
	ec := types.RunErrorCodeCanceled
	if err := h.store.UpdateWorkflowRunStatus(c.Request.Context(), runID, types.RunStatusCanceled, &ec, nil, nil); err != nil {
		// The read above is advisory: the run can go terminal between it
		// and this write (audit L1). The store's guarded UPDATE is the
		// authority, so a lost race is the same 409 as the fast path.
		if errors.Is(err, wf.ErrRunTerminal) {
			c.JSON(http.StatusConflict, gin.H{"error": "run is already in terminal state"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to cancel run"})
		return
	}
	// The fire-status mirror's cancel leg (tsk-suave-corridor-loses,
	// review round 0): the run's fire row must reach a terminal status
	// here too — the queued-run shape never reaches the reconciler's
	// mirror legs (a canceled run is never claimed; the routine drain
	// sweeps routine fires only), so without this write the fire stays
	// "fired" forever while the run reads canceled — the exact
	// stuck-fire audit state the story eliminates. Skipped (absorbing,
	// not failing — no auto-disable accounting for a user decision),
	// the reason in result — the #1834 disabled-cancel shape. Best-effort
	// (every fire-mirror leg is): the run is already canceled — a mirror
	// write failure must not misreport it. A fire that already went
	// terminal (the engine failed the run mid-flight) is guarded sticky
	// by the store and keeps its status.
	if run.TriggerFireID != nil && *run.TriggerFireID != "" {
		reason, _ := json.Marshal(map[string]string{
			"reason": "canceled_by_user",
			"hint":   "canceled via the runs cancel API while the run was non-terminal",
		})
		_ = h.store.UpdateTriggerFireResult(c.Request.Context(), *run.TriggerFireID, reason, types.TriggerFireSkipped)
	}
	c.JSON(http.StatusOK, gin.H{"canceled": true})
}

// ListActiveRunsByWorkspace returns non-terminal runs for a workspace.
// GET /api/v1/workspaces/:workspaceId/runs/active
func (h *WorkflowsHandler) ListActiveRunsByWorkspace(c *gin.Context) {
	workspaceID := c.Param("id")
	if workspaceID == "" {
		workspaceID = c.Param("workspaceId")
	}
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspaceId required"})
		return
	}
	runs, err := h.store.ListWorkflowRunsByWorkspace(c.Request.Context(), workspaceID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list active runs"})
		return
	}
	out := make([]types.WorkflowRunResponse, 0, len(runs))
	for _, r := range runs {
		out = append(out, workflowRunRowToResponse(r))
	}
	c.JSON(http.StatusOK, gin.H{"runs": out})
}

// UserListRuns lists runs for a user-scope workflow.
func (h *WorkflowsHandler) UserListRuns(c *gin.Context) {
	userID := c.GetString("userID")
	h.listRuns(c, types.WorkflowOwnerUser, userID, c.Param("id"))
}

func (h *WorkflowsHandler) OrgListRuns(c *gin.Context) {
	orgID := c.Param("id")
	h.listRuns(c, types.WorkflowOwnerOrg, orgID, c.Param("workflowId"))
}

func (h *WorkflowsHandler) listRuns(c *gin.Context, ownerType, ownerID, workflowID string) {
	// Owner-scope the workflow first: ListWorkflowRuns is keyed by the
	// workflow id alone, so without this a caller could list another
	// owner's runs (and learn their run ids) by naming the workflow.
	if _, err := h.store.GetWorkflow(c.Request.Context(), ownerType, ownerID, workflowID); err != nil {
		if errors.Is(err, wf.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "workflow not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get workflow"})
		return
	}
	limit := 20
	offset := 0
	runs, err := h.store.ListWorkflowRuns(c.Request.Context(), workflowID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list runs"})
		return
	}
	out := make([]types.WorkflowRunResponse, 0, len(runs))
	for _, r := range runs {
		out = append(out, workflowRunRowToResponse(r))
	}
	c.JSON(http.StatusOK, gin.H{"runs": out})
}

func workflowRunRowToResponse(r *wf.WorkflowRunRow) types.WorkflowRunResponse {
	resp := types.WorkflowRunResponse{
		ID: r.ID, WorkflowID: r.WorkflowID, SpecSnapshot: r.SpecSnapshot,
		Input: r.Input, Output: r.Output, Status: r.Status,
		WorkspaceID: r.WorkspaceID,
		StartedAt:   r.StartedAt, FinishedAt: r.FinishedAt,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	if r.ErrorCode != nil {
		resp.ErrorCode = *r.ErrorCode
	}
	if r.Error != nil {
		resp.Error = r.Error
	}
	if r.TriggerID != nil {
		resp.TriggerID = *r.TriggerID
	}
	if r.TriggerFireID != nil {
		resp.TriggerFireID = *r.TriggerFireID
	}
	return resp
}

func nodeRunRowToResponse(n *wf.WorkflowNodeRunRow) types.WorkflowNodeRunResponse {
	resp := types.WorkflowNodeRunResponse{
		ID: n.ID, WorkflowRunID: n.WorkflowRunID, NodeID: n.NodeID,
		NodeType: n.NodeType, Status: n.Status, Attempt: n.Attempt,
		Input: n.Input, Output: n.Output,
		StartedAt: n.StartedAt, FinishedAt: n.FinishedAt,
	}
	if n.Branch != nil {
		resp.Branch = *n.Branch
	}
	if n.ErrorCode != nil {
		resp.ErrorCode = *n.ErrorCode
	}
	if n.Error != nil {
		resp.Error = n.Error
	}
	return resp
}
