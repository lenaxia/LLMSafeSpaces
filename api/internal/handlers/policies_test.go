// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

type mockPolicyStore struct {
	mu         sync.Mutex
	policies   map[string]map[types.OrgPolicyKey]json.RawMessage
	setErr     error
	auditCalls []auditCall
}

type auditCall struct {
	orgID    string
	actorID  string
	action   string
	targetID string
}

func newMockPolicyStore() *mockPolicyStore {
	return &mockPolicyStore{policies: make(map[string]map[types.OrgPolicyKey]json.RawMessage)}
}

func (m *mockPolicyStore) GetOrgPolicies(_ context.Context, orgID string) ([]*types.OrgPolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgMap, ok := m.policies[orgID]
	if !ok {
		return []*types.OrgPolicy{}, nil
	}
	var out []*types.OrgPolicy
	for k, v := range orgMap {
		out = append(out, &types.OrgPolicy{OrgID: orgID, Key: k, Value: v})
	}
	return out, nil
}

func (m *mockPolicyStore) SetOrgPolicy(_ context.Context, orgID string, key types.OrgPolicyKey, value json.RawMessage, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.setErr != nil {
		return m.setErr
	}
	if m.policies[orgID] == nil {
		m.policies[orgID] = make(map[types.OrgPolicyKey]json.RawMessage)
	}
	m.policies[orgID][key] = value
	return nil
}

func (m *mockPolicyStore) DeleteOrgPolicy(_ context.Context, orgID string, key types.OrgPolicyKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.policies[orgID] != nil {
		delete(m.policies[orgID], key)
	}
	return nil
}

func (m *mockPolicyStore) LogOrgEvent(_ context.Context, orgID, actorID, action, targetID string, _ map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auditCalls = append(m.auditCalls, auditCall{orgID: orgID, actorID: actorID, action: action, targetID: targetID})
	return nil
}

func setupPolicyRouter(t *testing.T, store *mockPolicyStore) *PolicyHandler {
	t.Helper()
	return NewPolicyHandler(store, nil, &mockOrgAuthService{userID: "admin-1"}, nil)
}

func TestPolicyHandler_Get_Empty(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "GET", "/api/v1/orgs/org-1/policies", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var list []*types.OrgPolicy
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list) != 0 {
		t.Errorf("expected 0 policies, got %d", len(list))
	}
}

func TestPolicyHandler_Put_AllowedModels(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models", `["gpt-4o"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	store.mu.Lock()
	val, ok := store.policies["org-1"][types.PolicyAllowedModels]
	store.mu.Unlock()
	if !ok {
		t.Fatal("policy not stored")
	}
	var models []string
	_ = json.Unmarshal(val, &models)
	if len(models) != 1 || models[0] != "gpt-4o" {
		t.Errorf("unexpected stored value: %v", models)
	}
}

func TestPolicyHandler_Put_MaxWorkspaces(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/max_workspaces_per_member", `5`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPolicyHandler_Put_InvalidKey(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/invalid_key", `["x"]`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid key, got %d", w.Code)
	}
}

func TestPolicyHandler_Put_InvalidValue_NegativeQuota(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/max_workspaces_per_member", `-1`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for negative quota, got %d", w.Code)
	}
}

func TestPolicyHandler_Put_InvalidValue_WrongType(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models", `123`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for non-array allowed_models, got %d", w.Code)
	}
}

func TestPolicyHandler_Delete(t *testing.T) {
	store := newMockPolicyStore()
	store.policies["org-1"] = map[types.OrgPolicyKey]json.RawMessage{
		types.PolicyAllowedModels: json.RawMessage(`["gpt-4o"]`),
	}
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "DELETE", "/api/v1/orgs/org-1/policies/allowed_models", "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", w.Code)
	}
	store.mu.Lock()
	_, ok := store.policies["org-1"][types.PolicyAllowedModels]
	store.mu.Unlock()
	if ok {
		t.Error("policy should be deleted")
	}
}

func TestPolicyHandler_Put_EmitsAuditEvent(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models", `["gpt-4o"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.auditCalls) != 1 {
		t.Fatalf("expected 1 audit call, got %d", len(store.auditCalls))
	}
	call := store.auditCalls[0]
	if call.action != "policy.set" {
		t.Errorf("expected action policy.set, got %q", call.action)
	}
	if call.targetID != "allowed_models" {
		t.Errorf("expected target allowed_models, got %q", call.targetID)
	}
}

func TestPolicyHandler_Delete_EmitsAuditEvent(t *testing.T) {
	store := newMockPolicyStore()
	store.policies["org-1"] = map[types.OrgPolicyKey]json.RawMessage{
		types.PolicyAllowedModels: json.RawMessage(`["gpt-4o"]`),
	}
	h := setupPolicyRouter(t, store)

	w := doRequest(setupPolicyTestRouter(h), "DELETE", "/api/v1/orgs/org-1/policies/allowed_models", "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", w.Code)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.auditCalls) != 1 {
		t.Fatalf("expected 1 audit call, got %d", len(store.auditCalls))
	}
	if store.auditCalls[0].action != "policy.delete" {
		t.Errorf("expected action policy.delete, got %q", store.auditCalls[0].action)
	}
}

func setupPolicyTestRouter(h *PolicyHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/orgs/:id/policies", h.Get)
	r.PUT("/api/v1/orgs/:id/policies/:key", h.Put)
	r.DELETE("/api/v1/orgs/:id/policies/:key", h.Delete)
	return r
}

// --- Bedrock model validation (this task, 2026-12-23) ---
//
// SetBedrockModelSource is optional — a handler built without it (every
// test above) keeps the pre-existing shape-only validation, which the
// tests above already cover. These tests exercise the additive
// Bedrock-aware path once a source is wired.

var fakeBedrockInvokeModelIDs = []string{
	"us.anthropic.claude-sonnet-5-5",
	"us.anthropic.claude-sonnet-5-6",
	"us.anthropic.claude-opus-5-5",
}

func TestPolicyHandler_Put_AllowedModels_BedrockIDInAllowlist_Accepted(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	h.SetBedrockModelSource(func() []string { return fakeBedrockInvokeModelIDs })

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["us.anthropic.claude-sonnet-5-5", "gpt-4o"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for an in-allowlist Bedrock ID mixed with a non-Bedrock ID, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPolicyHandler_Put_AllowedModels_BedrockIDOutsideAllowlist_Rejected(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	h.SetBedrockModelSource(func() []string { return fakeBedrockInvokeModelIDs })

	// claude-sonnet-4-6 is the forbidden pre-5.5 generation AND not in the
	// fake allowlist — exercises the real "org tries to widen beyond what
	// IAM permits" case this validation exists to stop.
	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["us.anthropic.claude-sonnet-4-6"]`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a Bedrock ID outside the CDK-derived allowlist, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Error           string   `json:"error"`
		Rejected        []string `json:"rejected"`
		InvokableModels []string `json:"invokableModels"`
		Detail          string   `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Rejected) != 1 || resp.Rejected[0] != "us.anthropic.claude-sonnet-4-6" {
		t.Errorf("expected rejected=[us.anthropic.claude-sonnet-4-6], got %v", resp.Rejected)
	}
	// This is a user-facing admin action, not an internal API: a bare
	// 400 would leave the caller to guess what IS allowed. The response
	// must name the real invokable set directly (orchestrator ruling,
	// 2026-12-23) so an admin can self-serve the fix without a second
	// GET /orgs/:id/policies/bedrock-models round trip.
	if len(resp.InvokableModels) == 0 {
		t.Error("expected invokableModels to report the real CDK-derived allowlist, got empty")
	}
	for _, id := range fakeBedrockInvokeModelIDs {
		found := false
		for _, got := range resp.InvokableModels {
			if got == id {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("invokableModels missing %q from the fake allowlist: %v", id, resp.InvokableModels)
		}
	}
	if resp.Detail == "" {
		t.Error("expected a human-readable detail message pointing at how to get a model added, got empty")
	}
	store.mu.Lock()
	_, stored := store.policies["org-1"][types.PolicyAllowedModels]
	store.mu.Unlock()
	if stored {
		t.Error("rejected write must not reach the store")
	}
}

func TestPolicyHandler_Put_AllowedModels_NonBedrockIDs_NeverValidatedAgainstBedrockAllowlist(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	h.SetBedrockModelSource(func() []string { return fakeBedrockInvokeModelIDs })

	// None of these are Bedrock-shaped IDs (no "anthropic." vendor prefix,
	// no region-prefixed inference-profile form), so the Bedrock check
	// must not touch them even though none is in fakeBedrockInvokeModelIDs.
	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["gpt-4o", "claude-sonnet-5-5", "litellm/custom-model"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 — non-Bedrock model IDs must pass through unaffected, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPolicyHandler_Put_AllowedProviders_NotSubjectToBedrockModelCheck(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	h.SetBedrockModelSource(func() []string { return fakeBedrockInvokeModelIDs })

	// allowed_providers shares isValidValue's array-of-strings shape check
	// but is a different policy key — the Bedrock model check in Put only
	// fires for types.PolicyAllowedModels, never allowed_providers.
	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_providers",
		`["anthropic.claude-sonnet-4-6"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 — allowed_providers is not Bedrock-model-validated, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPolicyHandler_Put_AllowedModels_NoBedrockSourceWired_SkipsCheck(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store) // no SetBedrockModelSource call

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["us.anthropic.claude-sonnet-4-6"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 when no Bedrock model source is wired (pre-existing behavior preserved), got %d: %s", w.Code, w.Body.String())
	}
}

func TestPolicyHandler_Put_AllowedModels_EmptyBedrockAllowlist_FailsOpen(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	// resolveBedrockInvokeModelIDs never returns an empty slice in
	// practice (it falls back to the hardcoded list), but defends
	// against a plumbing gap here rather than hard-blocking every write.
	h.SetBedrockModelSource(func() []string { return nil })

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["us.anthropic.claude-sonnet-5-5"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 (fail-open) when the Bedrock source returns no IDs, got %d: %s", w.Code, w.Body.String())
	}
}

// --- Vendor-agnostic Bedrock IDs (OpenAI-on-Bedrock, 2026-12-27) ---
//
// The shape test (secrets.IsBedrockModelID, table-tested in pkg/secrets)
// used to recognize only the "anthropic." vendor, so an OpenAI-on-Bedrock
// inference profile like global.openai.gpt-6.3-astra was classed
// non-Bedrock and bypassed the IAM-derived subset validation entirely:
// an org could write a Bedrock ID IAM does not permit. These exercise the
// real PUT path end to end.

var fakeMixedVendorBedrockInvokeModelIDs = []string{
	"us.anthropic.claude-sonnet-5-5",
	"global.anthropic.claude-fable-5-2",
	"global.openai.gpt-6.2-sol",
}

func TestPolicyHandler_Put_AllowedModels_OpenAIBedrockIDsInAllowlist_Accepted(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	h.SetBedrockModelSource(func() []string { return fakeMixedVendorBedrockInvokeModelIDs })

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["global.openai.gpt-6.2-sol", "global.anthropic.claude-fable-5-2", "gpt-6.2-sol"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for in-allowlist OpenAI/Anthropic Bedrock IDs plus a direct-OpenAI ID, got %d: %s", w.Code, w.Body.String())
	}
	store.mu.Lock()
	_, stored := store.policies["org-1"][types.PolicyAllowedModels]
	store.mu.Unlock()
	if !stored {
		t.Error("accepted write must reach the store")
	}
}

func TestPolicyHandler_Put_AllowedModels_OpenAIBedrockIDOutsideAllowlist_Rejected(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	h.SetBedrockModelSource(func() []string { return fakeMixedVendorBedrockInvokeModelIDs })

	// gpt-6.3-astra is a real Bedrock profile but NOT in this fake
	// invokable set — the org must not be able to widen to it. The
	// direct-OpenAI "gpt-6.3-astra" (no vendor/region prefix) is a
	// different provider's ID and must be left alone.
	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["global.openai.gpt-6.2-sol", "global.openai.gpt-6.3-astra", "us.openai.gpt-6.2-sol", "gpt-6.3-astra"]`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for OpenAI Bedrock IDs outside the invokable set, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Rejected []string `json:"rejected"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	want := []string{"global.openai.gpt-6.3-astra", "us.openai.gpt-6.2-sol"}
	if len(resp.Rejected) != len(want) || resp.Rejected[0] != want[0] || resp.Rejected[1] != want[1] {
		t.Errorf("expected rejected=%v (direct-OpenAI gpt-6.3-astra untouched), got %v", want, resp.Rejected)
	}
	store.mu.Lock()
	_, stored := store.policies["org-1"][types.PolicyAllowedModels]
	store.mu.Unlock()
	if stored {
		t.Error("rejected write must not reach the store")
	}
}

func TestPolicyHandler_Put_AllowedModels_BareOpenAIFoundationID_Rejected(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	h.SetBedrockModelSource(func() []string { return fakeMixedVendorBedrockInvokeModelIDs })

	// The bare foundation-model form is Bedrock-shaped but never in the
	// IAM invokable set (only inference profiles are) — same trap the
	// models handler filters for anthropic.* bare IDs.
	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["openai.gpt-6.2-sol"]`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a bare openai.* foundation ID outside the invokable set, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPolicyHandler_Put_AllowedModels_DirectOpenAIIDs_Untouched(t *testing.T) {
	store := newMockPolicyStore()
	h := setupPolicyRouter(t, store)
	h.SetBedrockModelSource(func() []string { return fakeMixedVendorBedrockInvokeModelIDs })

	w := doRequest(setupPolicyTestRouter(h), "PUT", "/api/v1/orgs/org-1/policies/allowed_models",
		`["gpt-6.2-sol", "gpt-6.3-astra", "openai/gpt-6.2-sol"]`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 — direct-OpenAI / router IDs are not Bedrock and must pass through, got %d: %s", w.Code, w.Body.String())
	}
}
