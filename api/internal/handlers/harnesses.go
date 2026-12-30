// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/client-go/kubernetes"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// harnesses.go — the harness catalog read + the enabled-set write
// (tsk-torrid-sapling-kicks). Before this the only way to offer pi on
// an instance was a hand-issued PUT /api/v1/admin/settings/harness.enabled:
// no UI, no MCP tool, no read surface a non-admin (or an agent) could
// use to see what the instance offers.
//
//	GET /api/v1/harnesses                 any authenticated user — the catalog
//	GET /internal/v1/harnesses            pod identity (agentd harness_list)
//	PUT /internal/v1/harnesses/enabled    pod identity, the OWNER must be a
//	                                      platform admin (agentd harness_enabled_set)
//
// The write deliberately has no second validation or persistence path:
// it goes through the same settings.InstanceService.Set the generic
// admin PUT uses (Normalize keeps opencode, Validate rejects ids outside
// the harness registry), so the admin UI, the platform MCP tool (which
// calls the admin PUT itself) and the in-workspace agent tool can never
// disagree about what a valid enabled set is.

// harnessCatalogSource is the workspace service's catalog computation
// (the one EnabledHarnesses rides — picker offer and catalog cannot
// drift).
type harnessCatalogSource interface {
	HarnessCatalog(ctx context.Context) types.HarnessCatalog
}

// harnessSettingWriter is the instance-settings write seam
// (*settings.InstanceService in production).
type harnessSettingWriter interface {
	Set(ctx context.Context, key string, value any) error
}

// harnessOwnerLookup resolves a workspace owner's platform role (the
// DB service in production).
type harnessOwnerLookup interface {
	GetUser(ctx context.Context, userID string) (*types.User, error)
}

// HarnessesHandler serves the harness catalog and the pod-identity
// enabled-set write.
type HarnessesHandler struct {
	catalog harnessCatalogSource
	writer  harnessSettingWriter
	logger  interfaces.LoggerInterface

	// Pod-identity half (nil until SetPodIdentity — the internal routes
	// only register when it is wired).
	tokenReviewer     TokenReviewer
	lookup            bootstrapWorkspaceLookup
	users             harnessOwnerLookup
	expectedNamespace string
}

// NewHarnessesHandler builds the handler over the catalog and the
// settings writer.
func NewHarnessesHandler(catalog harnessCatalogSource, writer harnessSettingWriter) *HarnessesHandler {
	return &HarnessesHandler{catalog: catalog, writer: writer}
}

// SetLogger installs the failure-path logger.
func (h *HarnessesHandler) SetLogger(l interfaces.LoggerInterface) { h.logger = l }

// SetPodIdentity wires the pod-identity auth (TokenReview + the SA
// principal ↔ workspace binding, the PodWorkspaceRenameHandler
// contract) and the owner-role lookup the admin-only write needs.
func (h *HarnessesHandler) SetPodIdentity(reviewer TokenReviewer, lookup bootstrapWorkspaceLookup, users harnessOwnerLookup, expectedNamespace string) {
	h.tokenReviewer = reviewer
	h.lookup = lookup
	h.users = users
	h.expectedNamespace = expectedNamespace
}

// SetPodIdentityFromClientset is the production form of SetPodIdentity.
func (h *HarnessesHandler) SetPodIdentityFromClientset(clientset kubernetes.Interface, lookup bootstrapWorkspaceLookup, users harnessOwnerLookup, expectedNamespace string) {
	h.SetPodIdentity(&k8sTokenReviewer{clientset: clientset}, lookup, users, expectedNamespace)
}

// HasPodIdentity reports whether the internal routes can serve.
func (h *HarnessesHandler) HasPodIdentity() bool {
	return h != nil && h.tokenReviewer != nil && h.lookup != nil && h.users != nil
}

// List handles GET /api/v1/harnesses.
func (h *HarnessesHandler) List(c *gin.Context) {
	c.JSON(http.StatusOK, h.catalog.HarnessCatalog(c.Request.Context()))
}

// PodList handles GET /internal/v1/harnesses?workspaceID=.
func (h *HarnessesHandler) PodList(c *gin.Context) {
	if _, ok := h.resolvePod(c, c.Query("workspaceID")); !ok {
		return
	}
	h.List(c)
}

// PodSetEnabled handles PUT /internal/v1/harnesses/enabled with body
// {"workspaceID": "...", "enabled": ["opencode", "pi"]} — the FULL
// desired list (not a delta). The pod's owner must be a platform admin.
func (h *HarnessesHandler) PodSetEnabled(c *gin.Context) {
	var req struct {
		WorkspaceID string    `json:"workspaceID"`
		Enabled     *[]string `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "body must be {\"workspaceID\": string, \"enabled\": [harness ids]}"})
		return
	}
	ownerID, ok := h.resolvePod(c, req.WorkspaceID)
	if !ok {
		return
	}
	owner, err := h.users.GetUser(c.Request.Context(), ownerID)
	if err != nil {
		h.logError("harnesses: owner lookup failed", err, "userID", ownerID)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "owner lookup failed"})
		return
	}
	if owner == nil || owner.Status == types.UserStatusSuspended || !strings.EqualFold(owner.Role, "admin") {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"error": "harness_enabled_set requires the platform admin role: this workspace's owner is not a platform admin (harness_list stays available to every user)",
		})
		return
	}
	if req.Enabled == nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"error":          "enabled is required: the FULL desired list of harness ids (opencode is always kept)",
			"validHarnesses": agent.HarnessTypeNames(),
		})
		return
	}
	h.applyEnabled(c, *req.Enabled)
}

// applyEnabled validates and writes the full desired list through the
// settings service, then answers with the effective catalog.
func (h *HarnessesHandler) applyEnabled(c *gin.Context, desired []string) {
	if err := ValidateHarnessEnabledList(desired); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"error":          err.Error(),
			"validHarnesses": agent.HarnessTypeNames(),
		})
		return
	}
	if err := h.writer.Set(c.Request.Context(), settings.KeyHarnessEnabled.Name(), desired); err != nil {
		if errors.Is(err, settings.ErrReadOnly) {
			c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "setting is managed by Helm; edit the Helm values and upgrade"})
			return
		}
		// 2026-12-27 57d76dfa: the save-time validator refuses enabling a
		// harness the controller cannot build — a 422 naming the
		// missing prerequisite, the same verdict the settings PUT gives.
		if errors.Is(err, settings.ErrValueRejected) {
			c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, settings.ErrValidatorUnavailable) {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
			return
		}
		h.logError("harnesses: enabled-set write failed", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to save harness.enabled: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, h.catalog.HarnessCatalog(c.Request.Context()))
}

// ValidateHarnessEnabledList runs the schema's own Normalize+Validate
// for harness.enabled — the exact check InstanceService.Set applies —
// so a caller can classify a bad list (400) before the write.
func ValidateHarnessEnabledList(desired []string) error {
	def, ok := settings.InstanceSettingIndex()[settings.KeyHarnessEnabled.Name()]
	if !ok {
		return fmt.Errorf("harness.enabled is not in the instance settings schema")
	}
	return settings.Validate(def, settings.Normalize(def, desired))
}

// resolvePod authenticates the pod (TokenReview → SA principal bound to
// workspaceID in the expected namespace) and returns the workspace
// owner. Writes the failure response itself.
func (h *HarnessesHandler) resolvePod(c *gin.Context, workspaceID string) (string, bool) {
	if !h.HasPodIdentity() {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "harness pod-identity surface not wired"})
		return "", false
	}
	token := extractBearerToken(c.GetHeader("Authorization"))
	if token == "" {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing authorization"})
		return "", false
	}
	username, err := h.tokenReviewer.Review(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, errTokenNotAuthenticated) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token not authenticated"})
			return "", false
		}
		h.logError("harnesses: token review failed", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "token review failed"})
		return "", false
	}
	if exp, hasExp := unverifiedJWTExp(token); hasExp && time.Now().After(exp.Add(jwtExpiryLeeway)) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token expired"})
		return "", false
	}
	if workspaceID == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "workspaceID required"})
		return "", false
	}
	saNamespace, saWorkspaceID, principalOK := parseSAPrincipal(username)
	if !principalOK || saWorkspaceID != workspaceID || saNamespace != h.expectedNamespace {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "workspace identity mismatch"})
		return "", false
	}
	ws, err := h.lookup.GetWorkspace(c.Request.Context(), workspaceID)
	if err != nil {
		h.logError("harnesses: workspace lookup failed", err, "workspaceID", workspaceID)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "workspace lookup failed"})
		return "", false
	}
	if ws == nil {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "workspace not found"})
		return "", false
	}
	return ws.UserID, true
}

func (h *HarnessesHandler) logError(msg string, err error, kv ...any) {
	if h.logger != nil {
		h.logger.Error(msg, err, kv...)
	}
}
