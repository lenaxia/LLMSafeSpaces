// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/client-go/kubernetes"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/interfaces"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// PodAutomationHandler exposes the owner's trigger + workflow CRUD to
// THIS workspace's agent (the agentd automation MCP tools) over the
// pod-identity auth contract — identical to PodWorkspaceRenameHandler:
// TokenReview, SA name/namespace bound to the workspace, owner resolved
// server-side. The pod is the user's own agent acting on the user's own
// automation; a compromised pod gains nothing it didn't already have as
// its owner's agent.
//
// Delegation, not duplication: every request injects the resolved owner
// as `userID` into the gin context and calls the EXISTING
// TriggersHandler/WorkflowsHandler user methods — all validation, quota
// checks, encryption, and audit flow through unchanged. The
// automation-specific rules live here: trigger creation forces
// `workspaceId` to this pod's workspace (a pod schedules routines that
// run in ITS workspace), with #1729's owner-scoped exception — a
// targetWorkspaceId routine target passes through for the delegated
// create's creator-or-org-admin ownership gate on the NAMED workspace.
type PodAutomationHandler struct {
	tokenReviewer     TokenReviewer
	lookup            bootstrapWorkspaceLookup
	triggers          *TriggersHandler
	workflows         *WorkflowsHandler
	expectedNamespace string
	logger            interfaces.LoggerInterface

	// board is the Task Board's canonical action layer (design 0067
	// §4.3c): installed via SetBoardService alongside the board routes;
	// nil until Lane 1's app wiring (the routes register only with it).
	board       boardService
	boardEngine board.EngineConfig
	// boardMgr is the #1747 manager half of the seam (the same
	// *board.Service, widened to the manager projection the REST adapter
	// uses — the seam's manager routes speak it with pod identity).
	boardMgr boardManager
	// presence is the design-0073 lane-1 presence store (the ground-truth
	// publisher's landing surface — BoardPresencePublish upserts through
	// it; installed via SetPresenceStore beside the board service).
	presence *board.PresenceStore
	// generation is the empty-turn circuit breaker's store (the 2026-12-13
	// incident arm — the claim-holder parking; installed via
	// SetGenerationStore beside the board service).
	generation *board.GenerationStore
	// boardSubs is design 0076 §9's subscription registry seam + the
	// subscriber identity consult (the internal automation twins —
	// installed via SetBoardSubscriptions beside the board service;
	// nil = the routes register but answer 503 unwired).
	boardSubs      boardSubscriptions
	boardSubProber subscriberProber
	// refresher is the workspace self-refresh delegation surface
	// (pod_automation_workspace_refresh.go — the agentd refresh_
	// workspace tool's fire target; installed via SetWorkspace-
	// Refresher; nil = the route registers but answers 503 unwired,
	// the boardSubs posture).
	refresher podWorkspaceRefresher
	// activity refreshes the workspace's idle clock on the pod's tool
	// calls (SetActivityRecorder; nil = no recording).
	activity ActivityRecorder
}

// SetActivityRecorder makes the pod's authenticated automation calls (the
// agentd board_/trigger_/workflow_ MCP tools) count as workspace activity
// for the idle auto-suspend (tsk-visioned-toybox-restricts: an
// orchestrator working only through tools never touched the user-proxy
// clock). agentd's periodic telemetry routes are excluded
// (podActivityExcludedRoutes) — they beat whether or not anyone works.
func (h *PodAutomationHandler) SetActivityRecorder(r ActivityRecorder) { h.activity = r }

// podActivityExcludedRoutes are the automation routes agentd posts on a
// timer or on its own detection, not on an agent's tool call: counting
// them would keep every running pod awake forever.
var podActivityExcludedRoutes = map[string]bool{
	"/internal/v1/automation/board/presence":          true,
	"/internal/v1/automation/board/resource-pressure": true,
	"/internal/v1/automation/board/generation-health": true,
}

// recordPodActivity records an authenticated tool call against the pod's
// own workspace (resolve's identity check has passed).
func (h *PodAutomationHandler) recordPodActivity(c *gin.Context, workspaceID string) {
	if h.activity == nil || podActivityExcludedRoutes[c.FullPath()] {
		return
	}
	h.activity.RecordActivity(workspaceID)
}

// NewPodAutomationHandlerFromClientset is the production constructor
// (shares the TokenReview clientset with the pod-bootstrap family).
func NewPodAutomationHandlerFromClientset(clientset kubernetes.Interface, lookup bootstrapWorkspaceLookup, triggers *TriggersHandler, workflows *WorkflowsHandler, expectedNamespace string) *PodAutomationHandler {
	return &PodAutomationHandler{
		tokenReviewer:     &k8sTokenReviewer{clientset: clientset},
		lookup:            lookup,
		triggers:          triggers,
		workflows:         workflows,
		expectedNamespace: expectedNamespace,
	}
}

// SetLogger installs the failure-path logger (the pod-bootstrap #407
// precedent; app wiring is test-enforced).
func (h *PodAutomationHandler) SetLogger(l interfaces.LoggerInterface) { h.logger = l }

// HasLogger reports logger wiring (app-level guard).
func (h *PodAutomationHandler) HasLogger() bool { return h.logger != nil }

// captureBody drains the request body ONCE, up front, so every later
// reader (the workspaceID sniff in resolve, the delegated handler's
// bind) works from the same bytes instead of a consumed stream. Returns
// nil for body-less requests.
func captureBody(c *gin.Context) []byte {
	if c.Request == nil || c.Request.Body == nil || c.Request.ContentLength == 0 {
		return nil
	}
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil && len(raw) == 0 {
		return nil // delegated bind (if any) reports; resolve falls back to query
	}
	return raw
}

// resolve authenticates the pod (bearer SA token → TokenReview → SA
// principal bound to this workspace+namespace) and returns the captured
// request body plus the owner userID. The workspace arrives in-query on
// reads/updates/deletes/runs or in-body on creates (the seam stamps
// it); patches and run-inputs stay clean — they carry only their own
// fields. Writes the auth-failure response itself; returns ok=false.
func (h *PodAutomationHandler) resolve(c *gin.Context) (raw []byte, workspaceID, ownerID string, ok bool) {
	token := extractBearerToken(c.GetHeader("Authorization"))
	if token == "" {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing authorization"})
		return nil, "", "", false
	}
	username, err := h.tokenReviewer.Review(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, errTokenNotAuthenticated) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token not authenticated"})
			return nil, "", "", false
		}
		if h.logger != nil {
			h.logger.Error("automation: token review failed", err)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "token review failed"})
		return nil, "", "", false
	}
	if exp, hasExp := unverifiedJWTExp(token); hasExp && time.Now().After(exp.Add(jwtExpiryLeeway)) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token expired"})
		return nil, "", "", false
	}

	raw = captureBody(c)
	resolved := c.Query("workspaceID")
	if resolved == "" && len(raw) > 0 {
		// Exact-key read: the resolver spelling must not be folded with
		// the DTO's "workspaceId" by the decoder's case-insensitive
		// matching — a caller-supplied DTO value must never satisfy
		// (or trip) the identity check.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err == nil {
			if v, ok := fields["workspaceID"]; ok {
				_ = json.Unmarshal(v, &resolved)
			}
		}
	}
	if resolved == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "workspaceID required (query or body)"})
		return nil, "", "", false
	}

	saNamespace, saWorkspaceID, principalOK := parseSAPrincipal(username)
	if !principalOK || saWorkspaceID != resolved || saNamespace != h.expectedNamespace {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "workspace identity mismatch"})
		return nil, "", "", false
	}

	ws, err := h.lookup.GetWorkspace(c.Request.Context(), resolved)
	if err != nil {
		if h.logger != nil {
			h.logger.Error("automation: lookup failed", err, "workspaceID", resolved)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "workspace lookup failed"})
		return nil, "", "", false
	}
	if ws == nil {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "workspace not found"})
		return nil, "", "", false
	}
	h.recordPodActivity(c, resolved)
	return raw, resolved, ws.UserID, true
}

// delegate re-binds the request as the resolved owner and invokes fn,
// replaying the captured body (if any) onto a fresh reader.
func (h *PodAutomationHandler) delegate(c *gin.Context, ownerID string, replay []byte, fn func(*gin.Context)) {
	if replay != nil {
		c.Request.Body = io.NopCloser(bytes.NewReader(replay))
		c.Request.ContentLength = int64(len(replay))
	}
	c.Set("userID", ownerID)
	fn(c)
}

// triggerTargetKeys is the shared parse of a trigger body's target keys
// for the create and update scoping paths: the normalized field map
// plus what was seen, with the workflow and cross-workspace target keys
// folded onto their canonical spellings and EVERY caller-supplied
// workspace key stripped.
type triggerTargetKeys struct {
	fields map[string]json.RawMessage
	// workflowID is the folded workflow target ("" when absent/cleared).
	workflowID string
	// targetWorkspaceID is the folded #1729 cross-workspace routine
	// target ("" when absent).
	targetWorkspaceID string
	hasWorkflowKey    bool
	hasTargetWSKey    bool
	hadWorkspaceKey   bool
}

// normalizeTriggerTargetKeys performs the shared body normalization for
// the create and update scoping paths: rejects non-object/`null` bodies,
// folds the workflow target key — the snake_case alias AND every
// case-variant of workflowId (Go's decoder binds DTO fields
// case-insensitively, so a "WorkflowId" variant would bind the DTO while
// escaping this seam's gate entirely) — onto the canonical spelling,
// rejects contradictory duplicates and JSON null explicitly, folds the
// #1729 targetWorkspaceId key the same way (it must SURVIVE to bind the
// delegated DTO — never stripped), and strips EVERY caller-supplied
// workspace key case-insensitively (map keys marshal in sorted order, so
// any case variant of workspaceId left in the body would deterministically
// override a forced stamp). Reports key presence so the update path can
// distinguish "caller tried to change the target" from an unrelated patch.
func normalizeTriggerTargetKeys(replay []byte) (*triggerTargetKeys, error) {
	out := &triggerTargetKeys{}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(replay, &fields); err != nil {
		return nil, fmt.Errorf("trigger body must be a JSON object: %w", err)
	}
	// A JSON `null` body unmarshals into a nil map WITHOUT error — guard
	// before any stamp writes into it (nil-map assignment panics, and Gin
	// recovery would turn it into an opaque 500).
	if fields == nil {
		return nil, fmt.Errorf("trigger body must be a JSON object")
	}
	// The snake_case aliases are forgiveness only — the decoder cannot
	// bind them, so no escape is possible at those spellings.
	if alias, ok := fields["workflow_id"]; ok {
		if _, exists := fields["workflowId"]; exists {
			var aliasVal, canonicalVal string
			_ = json.Unmarshal(alias, &aliasVal)
			_ = json.Unmarshal(fields["workflowId"], &canonicalVal)
			if aliasVal != canonicalVal {
				return nil, fmt.Errorf("workflow_id and workflowId both present with different values")
			}
		} else {
			fields["workflowId"] = alias
		}
		delete(fields, "workflow_id")
	}
	// Fold every case-variant of the DTO spelling onto one canonical key.
	// Sorted iteration keeps contradiction reporting deterministic.
	variants := make([]string, 0, 2)
	for k := range fields {
		if strings.EqualFold(k, "workflowId") {
			variants = append(variants, k)
		}
	}
	sort.Strings(variants)
	if len(variants) > 0 {
		out.hasWorkflowKey = true
		canonical := fields[variants[0]]
		for _, v := range variants {
			if string(fields[v]) != string(canonical) {
				return nil, fmt.Errorf("workflowId specified multiple times with different values")
			}
			delete(fields, v)
		}
		// JSON null is neither set nor clear: the delegated DTO would bind
		// it as "absent" (preserve the existing target) while this seam's
		// update semantics treat "" as clear — refuse rather than guess.
		if string(canonical) == "null" {
			return nil, fmt.Errorf(`workflowId must be a string (use "" to clear the target)`)
		}
		if uerr := json.Unmarshal(canonical, &out.workflowID); uerr != nil {
			return nil, fmt.Errorf("workflowId must be a string")
		}
		fields["workflowId"] = canonical
	}
	// #1729: the cross-workspace routine target folds the same way (alias
	// + every case-variant of targetWorkspaceId) — same bypass class: a
	// "TargetWorkspaceId" variant would bind the DTO while escaping the
	// seam's both-set rejection. The key is NEVER stripped: the delegated
	// create binds it and runs the ownership gate.
	if alias, ok := fields["target_workspace_id"]; ok {
		if _, exists := fields["targetWorkspaceId"]; exists {
			var aliasVal, canonicalVal string
			_ = json.Unmarshal(alias, &aliasVal)
			_ = json.Unmarshal(fields["targetWorkspaceId"], &canonicalVal)
			if aliasVal != canonicalVal {
				return nil, fmt.Errorf("target_workspace_id and targetWorkspaceId both present with different values")
			}
		} else {
			fields["targetWorkspaceId"] = alias
		}
		delete(fields, "target_workspace_id")
	}
	variants = variants[:0]
	for k := range fields {
		if strings.EqualFold(k, "targetWorkspaceId") {
			variants = append(variants, k)
		}
	}
	sort.Strings(variants)
	if len(variants) > 0 {
		out.hasTargetWSKey = true
		canonical := fields[variants[0]]
		for _, v := range variants {
			if string(fields[v]) != string(canonical) {
				return nil, fmt.Errorf("targetWorkspaceId specified multiple times with different values")
			}
			delete(fields, v)
		}
		if string(canonical) == "null" {
			return nil, fmt.Errorf(`targetWorkspaceId must be a string (omit it to target this workspace)`)
		}
		if uerr := json.Unmarshal(canonical, &out.targetWorkspaceID); uerr != nil {
			return nil, fmt.Errorf("targetWorkspaceId must be a string")
		}
		fields["targetWorkspaceId"] = canonical
	}
	for k := range fields {
		if strings.EqualFold(k, "workspaceId") {
			delete(fields, k)
			out.hadWorkspaceKey = true
		}
	}
	out.fields = fields
	return out, nil
}

// scopeTriggerCreateBody applies the automation scoping rule to a trigger
// create body (#1412, #1729). Routine triggers get `workspaceId`
// force-stamped to this pod's workspace — UNLESS the caller names a
// #1729 targetWorkspaceId (routine only), which passes through WITHOUT
// the stamp for the delegated create's ownership gate: the resolved
// owner must hold creator-or-org-admin rights on the target. Workflow-
// targeted triggers (workflowId present — the snake_case workflow_id
// alias is normalized) pass through WITHOUT the stamp: the create DTO
// rejects workflowId+workspaceId together, which previously made DAG
// triggers impossible to create from this surface. The returned
// workflowID lets the caller enforce that the referenced workflow
// targets this workspace; workflowId and targetWorkspaceId together are
// rejected here (workflow-targeting rules are unchanged by #1729).
// All other fields pass through as raw JSON — no re-formatting, no
// float64 round-trips. Non-object bodies are an error (the seam always
// sends an object).
func scopeTriggerCreateBody(replay []byte, workspaceID string) (body []byte, workflowID string, err error) {
	keys, err := normalizeTriggerTargetKeys(replay)
	if err != nil {
		return nil, "", err
	}
	if keys.workflowID != "" && keys.targetWorkspaceID != "" {
		return nil, "", fmt.Errorf("cannot set both workflowId and targetWorkspaceId")
	}
	if keys.workflowID != "" {
		out, err := json.Marshal(keys.fields)
		return out, keys.workflowID, err
	}
	if keys.targetWorkspaceID != "" {
		// r1 review: the caller does not need the target back — the
		// delegated create re-derives it from the body the DTO binds.
		out, err := json.Marshal(keys.fields)
		return out, "", err
	}
	stamped, err := json.Marshal(workspaceID)
	if err != nil {
		return nil, "", err
	}
	keys.fields["workspaceId"] = stamped
	out, err := json.Marshal(keys.fields)
	return out, "", err
}

// scopeTriggerUpdateBody applies the same scoping rule to a trigger
// UPDATE patch (#1426 — the rule was create-only, so a caller could
// retarget a trigger to another workspace or a cross-workflow DAG via the
// update path):
//   - a non-empty workflowId (any case-variant spelling, folded onto the
//     canonical key) passes through for the caller's
//     existence/ownership/target gating (404/403) — never stamped. A
//     workspace key riding alongside it is dropped: the workflow target
//     wins in the engine (fireWorkflowTarget), and the workflow itself is
//     gated to this workspace, so the dropped value cannot smuggle a
//     cross-workspace escape;
//   - any attempt to set workspaceId is forced to THIS pod's workspace;
//   - clearing workflowId ("") without naming a workspace stamps this
//     workspace, so the trigger becomes a routine HERE instead of a
//     targetless zombie (JSON null is rejected — the delegated DTO would
//     bind it as "absent"/preserve, which contradicts the clear path);
//   - targetWorkspaceId is CREATE-ONLY (#1729): a patch carrying it (any
//     spelling, including an empty value) is rejected loudly — a silent
//     ignore would tell the caller a retarget happened that did not
//     (#1426 keeps workspace retargeting forced to this workspace);
//   - a patch that touches none of these keys passes through verbatim.
func scopeTriggerUpdateBody(replay []byte, workspaceID string) (body []byte, workflowID string, err error) {
	keys, err := normalizeTriggerTargetKeys(replay)
	if err != nil {
		return nil, "", err
	}
	if keys.hasTargetWSKey {
		return nil, "", errors.New(errTriggerTargetCreateOnly)
	}
	switch {
	case keys.hasWorkflowKey && keys.workflowID != "":
		// Target switch to another DAG — caller gates it.
	case keys.hasWorkflowKey || keys.hadWorkspaceKey:
		// Clearing the DAG target and/or trying to change the workspace:
		// the routine target is forced HERE (nil-map guard already
		// passed; fields is non-nil).
		stamped, merr := json.Marshal(workspaceID)
		if merr != nil {
			return nil, "", merr
		}
		keys.fields["workspaceId"] = stamped
	}
	out, err := json.Marshal(keys.fields)
	return out, keys.workflowID, err
}

// --- Trigger routes -------------------------------------------------------

func (h *PodAutomationHandler) TriggerList(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.triggers.UserList)
	}
}

// gateWorkflowTarget enforces the pod-scoping rule for workflow-targeted
// triggers on both the create and update paths: the workflow must exist,
// belong to the resolved owner, and target THIS pod's workspace. Writes
// the auth-failure response itself; returns ok=false.
func (h *PodAutomationHandler) gateWorkflowTarget(c *gin.Context, owner, ws, workflowID string) bool {
	wfRow, gerr := h.workflows.GetWorkflowRow(c.Request.Context(), "user", owner, workflowID)
	if gerr != nil {
		if errors.Is(gerr, wf.ErrNotFound) {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "workflow not found"})
			return false
		}
		if h.logger != nil {
			h.logger.Error("automation: workflow lookup failed", gerr, "workflowID", workflowID)
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "workflow lookup failed"})
		return false
	}
	if wfRow.TargetWorkspaceID == nil || *wfRow.TargetWorkspaceID != ws {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "workflow does not target this workspace"})
		return false
	}
	return true
}

// TriggerCreate delegates trigger creation as the resolved owner. Routine
// triggers are workspace-stamped; a #1729 targetWorkspaceId (routine
// only) instead passes through unstamped for the delegated create's
// ownership gate — the OWNER must hold creator-or-org-admin rights on
// the target (403) and the target must exist (404). Workflow-targeted
// triggers additionally require the referenced workflow to exist, belong
// to the owner, and target THIS pod's workspace (the DAG equivalent of
// the routine scoping rule — a pod must not schedule DAGs that run in
// other workspaces). The creating pod's workspace rides the gin context
// so the trigger.create audit event records both ends (#1729).
func (h *PodAutomationHandler) TriggerCreate(c *gin.Context) {
	raw, ws, owner, ok := h.resolve(c)
	if !ok {
		return
	}
	forced, workflowID, err := scopeTriggerCreateBody(raw, ws)
	if err != nil {
		// Surface the specific scoping error (non-string workflowId,
		// contradictory aliases, non-object body) — a generic message
		// here misleads exactly the agents this surface serves.
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if workflowID != "" && !h.gateWorkflowTarget(c, owner, ws, workflowID) {
		return
	}
	c.Set(creatingWorkspaceCtxKey, ws)
	h.delegate(c, owner, forced, h.triggers.UserCreate)
}

func (h *PodAutomationHandler) TriggerGet(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.triggers.UserGet)
	}
}

// TriggerUpdate delegates trigger updates as the resolved owner, under
// the same scoping rule as create (#1426 — the rule was previously
// create-only, so the update path could retarget a trigger to another
// workspace or a cross-workspace DAG): workspace changes are forced to
// THIS pod's workspace, workflow-target changes are gated on the
// workflow existing, belonging to the owner, and targeting this
// workspace, and patches touching neither key pass through verbatim.
func (h *PodAutomationHandler) TriggerUpdate(c *gin.Context) {
	raw, ws, owner, ok := h.resolve(c)
	if !ok {
		return
	}
	scoped, workflowID, err := scopeTriggerUpdateBody(raw, ws)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if workflowID != "" && !h.gateWorkflowTarget(c, owner, ws, workflowID) {
		return
	}
	h.delegate(c, owner, scoped, h.triggers.UserUpdate)
}

func (h *PodAutomationHandler) TriggerDelete(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.triggers.UserDelete)
	}
}

func (h *PodAutomationHandler) TriggerFires(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.triggers.UserListFires)
	}
}

// TriggerRotateWebhookSecret rotates a webhook trigger's HMAC secret and
// returns {webhookSecret, webhookUrl} to the pod's agent — the owner's
// own credential, delivered to the owner's own agent (the same secret
// the owner would see rotating via the user API).
func (h *PodAutomationHandler) TriggerRotateWebhookSecret(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.triggers.UserRotateWebhookSecret)
	}
}

// --- Workflow routes ------------------------------------------------------

func (h *PodAutomationHandler) WorkflowList(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.workflows.UserList)
	}
}

func (h *PodAutomationHandler) WorkflowCreate(c *gin.Context) {
	if raw, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, raw, h.workflows.UserCreate)
	}
}

func (h *PodAutomationHandler) WorkflowGet(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.workflows.UserGet)
	}
}

func (h *PodAutomationHandler) WorkflowUpdate(c *gin.Context) {
	if raw, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, raw, h.workflows.UserUpdate)
	}
}

func (h *PodAutomationHandler) WorkflowDelete(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.workflows.UserDelete)
	}
}

func (h *PodAutomationHandler) WorkflowRun(c *gin.Context) {
	if raw, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, raw, h.workflows.UserRunWorkflow)
	}
}

func (h *PodAutomationHandler) WorkflowRuns(c *gin.Context) {
	if _, _, owner, ok := h.resolve(c); ok {
		h.delegate(c, owner, nil, h.workflows.UserListRuns)
	}
}
