// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/services/policy"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// policyStore is the data-access surface for the policy CRUD endpoints.
type policyStore interface {
	GetOrgPolicies(ctx context.Context, orgID string) ([]*types.OrgPolicy, error)
	SetOrgPolicy(ctx context.Context, orgID string, key types.OrgPolicyKey, value json.RawMessage, updatedBy string) error
	DeleteOrgPolicy(ctx context.Context, orgID string, key types.OrgPolicyKey) error
	LogOrgEvent(ctx context.Context, orgID, actorID, action, targetID string, metadata map[string]any) error
}

// PolicyHandler handles GET/PUT/DELETE /api/v1/orgs/:id/policies (admin-only).
type PolicyHandler struct {
	store   policyStore
	svc     *policy.Service
	authSvc orgAuthService
	logger  policyLogger

	// bedrockModels is optional (nil in tests that don't care about
	// Bedrock) — see SetBedrockModelSource.
	bedrockModels BedrockModelSource
}

type policyLogger interface {
	Warn(msg string, args ...any)
}

// BedrockModelSource returns the real, currently-invokable Bedrock model
// IDs — the CDK/IAM-derived allowlist (resolveBedrockInvokeModelIDs in
// api/internal/app/secrets_adapters.go), not a second hand-maintained
// copy. Defined here (rather than importing app, which already imports
// handlers) to avoid an import cycle; app.New supplies the real
// function via SetBedrockModelSource.
type BedrockModelSource func() []string

// NewPolicyHandler constructs the handler. svc is used for cache invalidation
// after mutations. logger is used to surface audit emission failures.
func NewPolicyHandler(store policyStore, svc *policy.Service, authSvc orgAuthService, logger policyLogger) *PolicyHandler {
	return &PolicyHandler{store: store, svc: svc, authSvc: authSvc, logger: logger}
}

// SetBedrockModelSource wires the CDK-derived Bedrock model allowlist so
// Put can validate allowed_models/allowed_providers writes that
// reference Bedrock model IDs against it (see isBedrockModelID and
// validateBedrockSubset below). Optional — a handler with no source
// configured skips the Bedrock-specific check entirely and falls back
// to the pre-existing shape-only validation, so this is purely
// additive to isValidValue's existing behavior.
func (h *PolicyHandler) SetBedrockModelSource(src BedrockModelSource) {
	h.bedrockModels = src
}

// Get handles GET /api/v1/orgs/:id/policies. Returns all configured policies.
func (h *PolicyHandler) Get(c *gin.Context) {
	orgID := c.Param("id")
	policies, err := h.store.GetOrgPolicies(c.Request.Context(), orgID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get policies"})
		return
	}
	c.JSON(http.StatusOK, policies)
}

// Put handles PUT /api/v1/orgs/:id/policies/:key. Upserts a single policy.
func (h *PolicyHandler) Put(c *gin.Context) {
	orgID := c.Param("id")
	rawKey := c.Param("key")
	userID := h.authSvc.GetUserID(c)

	key := types.OrgPolicyKey(rawKey)
	if !isValidKey(key) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid policy key"})
		return
	}

	var body json.RawMessage
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	if !isValidValue(key, body) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid policy value for key"})
		return
	}
	if key == types.PolicyAllowedModels {
		if rejected := h.rejectedBedrockModelIDs(body); len(rejected) > 0 {
			c.JSON(http.StatusBadRequest, gin.H{
				"error":           "allowed_models includes Bedrock model IDs that are not in the platform's invokable set",
				"rejected":        rejected,
				"invokableModels": h.bedrockModels(),
				"detail":          "The invokable set is derived from the platform's live IAM configuration for Bedrock-via-IRSA (GET /api/v1/orgs/:id/policies/bedrock-models reports it the same way, for building a picker UI); an org can narrow allowed_models to any subset of it, but cannot widen beyond it. If a model you expect is missing, ask a platform admin — it's added by updating the IAM role's allowed inference-profile ARNs (llmsafespaces-aws-cdk) and the matching BEDROCK_INVOKE_MODEL_IDS ConfigMap value, not by this endpoint.",
			})
			return
		}
	}

	if err := h.store.SetOrgPolicy(c.Request.Context(), orgID, key, body, userID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to set policy"})
		return
	}
	if err := h.store.LogOrgEvent(c.Request.Context(), orgID, userID, "policy.set", string(key), map[string]any{"value": body}); err != nil && h.logger != nil {
		h.logger.Warn("audit log emission failed", "action", "policy.set", "orgID", orgID, "error", err.Error())
	}
	if h.svc != nil {
		h.svc.InvalidateCache(c.Request.Context(), orgID)
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// Delete handles DELETE /api/v1/orgs/:id/policies/:key. Removes a policy
// (reverts to default / unrestricted).
func (h *PolicyHandler) Delete(c *gin.Context) {
	orgID := c.Param("id")
	rawKey := c.Param("key")

	key := types.OrgPolicyKey(rawKey)
	if !isValidKey(key) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid policy key"})
		return
	}

	if err := h.store.DeleteOrgPolicy(c.Request.Context(), orgID, key); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete policy"})
		return
	}
	actorID := h.authSvc.GetUserID(c)
	if err := h.store.LogOrgEvent(c.Request.Context(), orgID, actorID, "policy.delete", string(key), nil); err != nil && h.logger != nil {
		h.logger.Warn("audit log emission failed", "action", "policy.delete", "orgID", orgID, "error", err.Error())
	}
	if h.svc != nil {
		h.svc.InvalidateCache(c.Request.Context(), orgID)
	}
	c.Status(http.StatusNoContent)
}

func isValidKey(k types.OrgPolicyKey) bool {
	switch k {
	case types.PolicyAllowedModels,
		types.PolicyAllowedProviders,
		types.PolicyMaxWorkspacesPerMember,
		types.PolicyMaxActiveWorkspacesPerMem,
		types.PolicySysPromptOrg,
		types.PolicyAllowUserPrompt,
		types.PolicyAllowUserMcpServers,
		types.PolicyMaxMcpServersPerWorkspace,
		types.PolicyDefaultRuntime,
		types.PolicyAllowedImageConfigs:
		return true
	}
	return false
}

// isValidValue validates the JSONB payload shape for the given key.
func isValidValue(key types.OrgPolicyKey, body json.RawMessage) bool {
	switch key {
	case types.PolicyAllowedModels, types.PolicyAllowedProviders:
		var arr []string
		return json.Unmarshal(body, &arr) == nil
	case types.PolicyMaxWorkspacesPerMember, types.PolicyMaxActiveWorkspacesPerMem:
		var n int
		if err := json.Unmarshal(body, &n); err != nil {
			return false
		}
		return n >= 0
	case types.PolicySysPromptOrg:
		var s string
		if err := json.Unmarshal(body, &s); err != nil {
			return false
		}
		return len(s) <= types.MaxPromptPerLevel()
	case types.PolicyAllowUserPrompt:
		var b bool
		return json.Unmarshal(body, &b) == nil
	case types.PolicyAllowUserMcpServers:
		var b bool
		return json.Unmarshal(body, &b) == nil
	case types.PolicyMaxMcpServersPerWorkspace:
		var n int
		if err := json.Unmarshal(body, &n); err != nil {
			return false
		}
		return n >= 0
	case types.PolicyDefaultRuntime:
		var s string
		return json.Unmarshal(body, &s) == nil
	case types.PolicyAllowedImageConfigs:
		var arr []string
		return json.Unmarshal(body, &arr) == nil
	}
	return false
}

// isBedrockModelID reports whether id looks like a Bedrock model/
// inference-profile identifier rather than an OpenAI/Anthropic-direct/
// custom-endpoint model ID. Bedrock IDs are either a bare foundation-model
// ID ("anthropic.claude-...") or a cross-region inference-profile ID
// ("us.anthropic.claude-...", "eu.anthropic.claude-...") — see
// pkg/secrets/credential_identity.go's BedrockInvokeModelIDs for the
// real examples this platform seeds. Deliberately narrow: this must
// only catch IDs that are plausibly Bedrock so validateBedrockSubset
// never rejects an OpenAI/Anthropic-direct/custom-endpoint model ID
// that happens to share the vendor name (e.g. a direct Anthropic API
// model ID like "claude-sonnet-5-5" with no region prefix and no
// "anthropic." vendor prefix is NOT touched by this check).
func isBedrockModelID(id string) bool {
	rest, ok := strings.CutPrefix(id, "anthropic.")
	if !ok {
		if idx := strings.Index(id, "."); idx > 0 && idx < len(id)-1 {
			// <region-prefix>.anthropic.<rest> (cross-region inference profile).
			prefix, tail := id[:idx], id[idx+1:]
			if isPlausibleRegionPrefix(prefix) {
				return isBedrockModelID(tail)
			}
		}
		return false
	}
	return rest != ""
}

// isPlausibleRegionPrefix reports whether s looks like a Bedrock
// cross-region inference-profile prefix (us, eu, apac, ...): short,
// lowercase, alphabetic. Loose on purpose — the real validation is
// "is this ID in resolveBedrockInvokeModelIDs()'s result", this only
// decides whether to attempt stripping a region prefix before that
// check.
func isPlausibleRegionPrefix(s string) bool {
	if len(s) == 0 || len(s) > 6 {
		return false
	}
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

// rejectedBedrockModelIDs parses body as a []string (the allowed_models
// policy shape, already confirmed valid JSON by isValidValue) and
// returns the subset of entries that look like Bedrock model IDs
// (isBedrockModelID) but are not in the CDK/IAM-derived invokable set
// resolveBedrockInvokeModelIDs() reports via h.bedrockModels.
//
// This is deliberately narrow in the OTHER direction from
// isBedrockModelID: a non-Bedrock entry (OpenAI, Anthropic-direct,
// custom endpoint) is never rejected here regardless of its value —
// the CDK-derived constraint is specific to Bedrock-via-IRSA, which is
// the only model family with an IAM-enforced "real invokable set" this
// app can check against (design decision 2026-12-23, this task: the IAM
// policy's ARN allowlist is the single source of truth for which
// Bedrock models exist to invoke at all — see
// resolveBedrockInvokeModelIDs's doc comment — so an org MUST NOT be
// able to widen its member-visible model set beyond what IAM actually
// permits by writing an arbitrary string into allowed_models; it MAY
// freely narrow within that set, or set any non-Bedrock model ID,
// exactly as before this change).
//
// Returns nil (not an error) when h.bedrockModels is unset — a handler
// built without SetBedrockModelSource keeps the pre-existing,
// shape-only validation behavior unchanged. Returns nil when body is
// not a []string or resolveBedrockInvokeModelIDs returns no IDs
// (defensive: never block a write on an internal plumbing gap the
// caller has no way to diagnose from a generic policy endpoint).
func (h *PolicyHandler) rejectedBedrockModelIDs(body json.RawMessage) []string {
	if h.bedrockModels == nil {
		return nil
	}
	var requested []string
	if err := json.Unmarshal(body, &requested); err != nil {
		return nil
	}
	invokable := h.bedrockModels()
	if len(invokable) == 0 {
		return nil
	}
	allowed := make(map[string]struct{}, len(invokable))
	for _, id := range invokable {
		allowed[id] = struct{}{}
	}
	var rejected []string
	for _, id := range requested {
		if !isBedrockModelID(id) {
			continue
		}
		if _, ok := allowed[id]; !ok {
			rejected = append(rejected, id)
		}
	}
	return rejected
}
