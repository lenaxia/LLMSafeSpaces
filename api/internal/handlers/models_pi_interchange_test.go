// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// models_pi_interchange_test.go — the #2164 scope 2 picker-load
// contract at the HANDLER layer: the ModelsHandler, the annotation
// pipeline, and the frontend payload are UNCHANGED consumers of the
// ModelClient catalog; the pi arm (pkg/agent/pi/modelsclient.go)
// serves the TYPED interchange catalog (#2222 gap 2 — no arm's wire
// JSON crosses the seam). This suite pins that contract with the pi
// arm's emission shape (the emission side is pinned in
// pkg/agent/pi/modelsclient_test.go — the two suites bracket the
// contract without a cross-layer import):
//
//   - GET /workspaces/:id/models with a pi-sourced catalog serves the
//     picker payload (models[], providerIDs, the #1307 vision
//     tri-state, current-model marking);
//   - PUT /workspaces/:id/model round-trips against a pi-sourced
//     catalog: validated, persisted, and the spawn-bounded push
//     verdict maps to applied=false — the frontend's benign
//     "takes effect on your next message" branch (ModelSelector.tsx),
//     never an error.
//
// No pod, no port: the ModelClient seam is faked — these are the
// per-seam unit pins (the live-cluster catalog e2e rides where
// provider config has landed, per the charter's e2e note).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	agentpi "github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// piInterchangeCatalog is what the pi arm's ListModels emits for the
// pi catalog pkg/agent/pi's fixture pins: one connected provider,
// three models — a vision-capable one with a cost block, a text-only
// one, and one with NO modality list (the unknown-vision leg). The
// typed form mirrors interchangeCatalog's conversion (vision = the
// input-modality tri-state; no list → nil).
func piInterchangeCatalog() *agent.ModelCatalog {
	sonnetVision, haikuVision := true, false
	return &agent.ModelCatalog{
		Connected: []string{"anthropic"},
		Providers: []agent.ModelProviderEntry{
			{
				ID: "anthropic",
				Models: map[string]agent.ModelEntry{
					"claude-4.6-sonnet": {ID: "claude-4.6-sonnet", Name: "Claude 4.6 Sonnet", Cost: agent.ModelCost{Input: 3, Output: 15}, SupportsVision: &sonnetVision},
					"claude-haiku-4.1":  {ID: "claude-haiku-4.1", Name: "Claude Haiku 4.1", Cost: agent.ModelCost{Input: 0.8, Output: 4}, SupportsVision: &haikuVision},
					"legacy-no-list":    {ID: "legacy-no-list", Name: "Legacy", Cost: agent.ModelCost{Input: 1, Output: 1}, SupportsVision: nil},
				},
			},
		},
	}
}

// piCatalogModelClient serves the pi interchange bytes and the pi
// arm's spawn-bounded push verdict.
type piCatalogModelClient struct {
	listCalls  int
	patchCalls int
	patchBody  map[string]any
}

func (c *piCatalogModelClient) ListModels(context.Context, string, string) (*agent.ModelCatalog, error) {
	c.listCalls++
	return piInterchangeCatalog(), nil
}

func (c *piCatalogModelClient) PatchConfig(_ context.Context, _, _ string, config map[string]any) error {
	c.patchCalls++
	c.patchBody = config
	return piSpawnBoundedVerdict(config)
}

// piSpawnBoundedVerdict mirrors the real pi arm's PatchConfig error
// (agentpi.ErrModelPushSpawnBounded, errors.Is-compatible).
func piSpawnBoundedVerdict(config map[string]any) error {
	model, _ := config["model"].(string)
	return &piSpawnBoundedError{model: model}
}

type piSpawnBoundedError struct{ model string }

func (e *piSpawnBoundedError) Error() string {
	return agentpi.ErrModelPushSpawnBounded.Error() + " (model " + e.model + ")"
}

func (e *piSpawnBoundedError) Is(err error) bool { return err == agentpi.ErrModelPushSpawnBounded }

// piWSStore is a minimal ModelStore: records updates, serves a
// settable default model, owns no org (the personal-workspace policy
// path).
type piWSStore struct {
	defaultModel string
	updates      []types.WorkspaceUpdates
}

func (s *piWSStore) UpdateWorkspace(_ context.Context, _ string, updates types.WorkspaceUpdates) error {
	s.updates = append(s.updates, updates)
	return nil
}

func (s *piWSStore) GetDefaultModel(context.Context, string) (string, error) {
	return s.defaultModel, nil
}

func (s *piWSStore) GetWorkspace(_ context.Context, workspaceID string) (*types.WorkspaceMetadata, error) {
	return &types.WorkspaceMetadata{ID: workspaceID, UserID: "user-1"}, nil
}

// newPiInterchangeRouter builds the models routes over the fake pi
// catalog client.
func newPiInterchangeRouter(t *testing.T, store *piWSStore) (*gin.Engine, *piCatalogModelClient) {
	t.Helper()
	clearModelCache()
	gin.SetMode(gin.TestMode)

	mc := &piCatalogModelClient{}
	handler := NewModelsHandler(mc)
	handler.SetModelStore(store)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Next()
	})
	router.GET("/api/v1/workspaces/:id/models", handler.ListModels)
	router.PUT("/api/v1/workspaces/:id/model", handler.SetModel)
	return router, mc
}

func TestListModels_PiInterchangeServesPickerPayload(t *testing.T) {
	router, mc := newPiInterchangeRouter(t, &piWSStore{})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-pi/models", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, "the picker loads from a pi-sourced catalog")
	require.Equal(t, 1, mc.listCalls)

	var payload struct {
		Models []annotatedModel `json:"models"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
	require.Len(t, payload.Models, 3, "every listed model serves (connected provider, all routable)")

	byID := map[string]annotatedModel{}
	for _, m := range payload.Models {
		byID[m.ID] = m
	}

	sonnet, ok := byID["claude-4.6-sonnet"]
	require.True(t, ok)
	assert.Equal(t, "anthropic", sonnet.ProviderID)
	assert.Equal(t, ModelAvailable, sonnet.Availability, "costed models are plain-available (free-tier stays the opencode-id rule)")
	assert.Equal(t, "paid", sonnet.Tier)
	require.NotNil(t, sonnet.SupportsVision, "modalities [text,image] → KNOWN vision")
	assert.True(t, *sonnet.SupportsVision)

	haiku, ok := byID["claude-haiku-4.1"]
	require.True(t, ok)
	require.NotNil(t, haiku.SupportsVision, "modalities [text] → KNOWN text-only")
	assert.False(t, *haiku.SupportsVision)

	legacy, ok := byID["legacy-no-list"]
	require.True(t, ok)
	assert.Nil(t, legacy.SupportsVision, "absent modality list → UNKNOWN (the #1307 rule — never a false)")
}

func TestSetModel_PiInterchangeRoundTrip_SpawnBoundedApply(t *testing.T) {
	store := &piWSStore{}
	router, mc := newPiInterchangeRouter(t, store)

	// PUT a catalog-resolvable qualified selection.
	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-pi/model",
		strings.NewReader(`{"model":"anthropic/claude-4.6-sonnet"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, "PUT /model round-trips against a pi-sourced catalog")

	var resp struct {
		Model          string `json:"model"`
		PersistedModel string `json:"persistedModel"`
		Applied        bool   `json:"applied"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "anthropic/claude-4.6-sonnet", resp.Model)
	assert.Equal(t, "anthropic/claude-4.6-sonnet", resp.PersistedModel, "the catalog-resolved qualified form persists")
	assert.False(t, resp.Applied, "the spawn-bounded verdict maps to applied=false — the benign branch, never a fake success")

	// The push leg WAS attempted (the pi arm's PatchConfig) with the
	// resolved qualified form.
	require.Equal(t, 1, mc.patchCalls)
	assert.Equal(t, map[string]any{"model": "anthropic/claude-4.6-sonnet"}, mc.patchBody)

	// The selection persisted to the workspace store.
	require.Len(t, store.updates, 1)
	require.NotNil(t, store.updates[0].DefaultModel)
	assert.Equal(t, "anthropic/claude-4.6-sonnet", *store.updates[0].DefaultModel)

	// The round-trip's read half: the follow-up GET (cache evicted by
	// the PUT) marks the persisted selection.
	store.defaultModel = "anthropic/claude-4.6-sonnet"
	req = httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-pi/models", nil)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var follow struct {
		Models                 []annotatedModel `json:"models"`
		CurrentModel           string           `json:"currentModel"`
		CurrentModelProviderID string           `json:"currentModelProviderID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &follow))
	assert.Equal(t, "claude-4.6-sonnet", follow.CurrentModel, "the qualified form splits: the model ID serves")
	assert.Equal(t, "anthropic", follow.CurrentModelProviderID)

	var selected *annotatedModel
	for i := range follow.Models {
		if follow.Models[i].ID == "claude-4.6-sonnet" {
			selected = &follow.Models[i]
		}
	}
	require.NotNil(t, selected, "the persisted selection is present in the catalog")
	assert.True(t, selected.Selected, "the persisted selection is MARKED (the picker's round-trip)")
}

func TestSetModel_PiInterchangeRejectsUnknownModel(t *testing.T) {
	// The catalog validation leg is live for pi-sourced catalogs too:
	// a selection outside the catalog is a 400, never a silent
	// persist.
	router, _ := newPiInterchangeRouter(t, &piWSStore{})

	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-pi/model",
		strings.NewReader(`{"model":"anthropic/nope"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)
}
