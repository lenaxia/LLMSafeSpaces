// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// harnesses_test.go — tsk-torrid-sapling-kicks: the harness catalog
// read, the generic admin PUT's harness.enabled validation, and the
// pod-identity enabled-set write's auth rules.

// settingsBackedCatalog computes the catalog off a REAL InstanceService
// (the workspace service's computation in miniature: registry order,
// opencode unioned) so the write→read round trip is real.
type settingsBackedCatalog struct{ svc *settings.InstanceService }

func (c settingsBackedCatalog) HarnessCatalog(ctx context.Context) types.HarnessCatalog {
	list, err := c.svc.GetStrings(ctx, settings.KeyHarnessEnabled.Name())
	on := map[string]bool{"opencode": true}
	for _, h := range list {
		on[h] = true
	}
	cat := types.HarnessCatalog{Fallback: err != nil}
	for _, spec := range agent.KnownHarnesses() {
		id := string(spec.Type)
		if on[id] {
			cat.Enabled = append(cat.Enabled, id)
		}
		cat.Harnesses = append(cat.Harnesses, types.HarnessCatalogEntry{
			ID: id, Description: spec.Description, Enabled: on[id], Locked: id == "opencode",
		})
	}
	return cat
}

type fakeOwnerLookup struct {
	user *types.User
	err  error
}

func (f *fakeOwnerLookup) GetUser(_ context.Context, _ string) (*types.User, error) {
	return f.user, f.err
}

type harnessFixture struct {
	router *gin.Engine
	store  *mockSettingsStore
	isvc   *settings.InstanceService
	owner  *fakeOwnerLookup
	review *fakeTokenReviewer
}

const harnessTestWS = "ws-harness-1"

func newHarnessHandlerFixture(t *testing.T, ownerRole string) *harnessFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store := newMockSettingsStore()
	isvc := settings.NewInstanceService(store, &mockSettingsLogger{})
	h := NewHarnessesHandler(settingsBackedCatalog{isvc}, isvc)
	owner := &fakeOwnerLookup{user: &types.User{ID: "owner-1", Role: ownerRole, Status: types.UserStatusActive}}
	review := &fakeTokenReviewer{username: "system:serviceaccount:" + testBootstrapNamespace + ":workspace-" + harnessTestWS}
	lookup := &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: harnessTestWS, UserID: "owner-1"}}
	h.SetPodIdentity(review, lookup, owner, testBootstrapNamespace)

	r := gin.New()
	r.GET("/api/v1/harnesses", h.List)
	r.GET("/internal/v1/harnesses", h.PodList)
	r.PUT("/internal/v1/harnesses/enabled", h.PodSetEnabled)
	return &harnessFixture{router: r, store: store, isvc: isvc, owner: owner, review: review}
}

func (f *harnessFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer pod-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func decodeCatalog(t *testing.T, w *httptest.ResponseRecorder) types.HarnessCatalog {
	t.Helper()
	var cat types.HarnessCatalog
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cat), w.Body.String())
	return cat
}

func TestHarnesses_List_Shape(t *testing.T) {
	f := newHarnessHandlerFixture(t, "user")
	w := f.do(t, http.MethodGet, "/api/v1/harnesses", "")
	require.Equal(t, http.StatusOK, w.Code)
	cat := decodeCatalog(t, w)
	require.Len(t, cat.Harnesses, len(agent.KnownHarnesses()))
	// Nothing stored: the [opencode, pi] default (tsk-crimson-tanker-endures).
	assert.Equal(t, []string{"opencode", "pi"}, cat.Enabled)
	assert.True(t, cat.Harnesses[0].Locked)
}

func TestHarnesses_PodList_AnyOwnerRole(t *testing.T) {
	f := newHarnessHandlerFixture(t, "user")
	w := f.do(t, http.MethodGet, "/internal/v1/harnesses?workspaceID="+harnessTestWS, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Len(t, decodeCatalog(t, w).Harnesses, len(agent.KnownHarnesses()))
}

func TestHarnesses_PodList_IdentityMismatchRefused(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	w := f.do(t, http.MethodGet, "/internal/v1/harnesses?workspaceID=someone-else", "")
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestHarnesses_PodList_UnauthenticatedRefused(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	f.review.err = errTokenNotAuthenticated
	w := f.do(t, http.MethodGet, "/internal/v1/harnesses?workspaceID="+harnessTestWS, "")
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestHarnesses_PodSetEnabled_AdminRoundTrip(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	w := f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled",
		`{"workspaceID":"`+harnessTestWS+`","enabled":["pi"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	cat := decodeCatalog(t, w)
	assert.Equal(t, []string{"opencode", "pi"}, cat.Enabled, "opencode is kept even when the full list omits it")

	var stored []string
	require.NoError(t, json.Unmarshal(f.store.instanceData[settings.KeyHarnessEnabled.Name()], &stored))
	assert.Equal(t, []string{"opencode", "pi"}, stored, "the persisted value is the effective list")

	// And back to opencode-only — a full list, not a delta.
	w = f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled",
		`{"workspaceID":"`+harnessTestWS+`","enabled":[]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"opencode"}, decodeCatalog(t, w).Enabled)
}

// TestHarnesses_PodSetEnabled_HelmReadOnlyConflict covers the
// settings.ErrReadOnly arm of applyEnabled: when Helm manages
// harness.enabled the pod-identity write answers 409 "managed by Helm"
// and persists nothing.
func TestHarnesses_PodSetEnabled_HelmReadOnlyConflict(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	f.isvc.SetHelmOverrides(map[string]any{settings.KeyHarnessEnabled.Name(): []string{"opencode"}})

	w := f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled",
		`{"workspaceID":"`+harnessTestWS+`","enabled":["opencode","pi"]}`)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, strings.ToLower(w.Body.String()), "managed by helm")
	_, persisted := f.store.instanceData[settings.KeyHarnessEnabled.Name()]
	assert.False(t, persisted, "a Helm-managed key must not be written to the store")
}

func TestHarnesses_PodSetEnabled_NonAdminForbidden(t *testing.T) {
	for _, role := range []string{"user", "", "orgadmin"} {
		f := newHarnessHandlerFixture(t, role)
		w := f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled",
			`{"workspaceID":"`+harnessTestWS+`","enabled":["opencode","pi"]}`)
		assert.Equal(t, http.StatusForbidden, w.Code, "role %q", role)
		assert.Contains(t, w.Body.String(), "platform admin")
		_, written := f.store.instanceData[settings.KeyHarnessEnabled.Name()]
		assert.False(t, written, "a refused write never persists (role %q)", role)
	}
}

func TestHarnesses_PodSetEnabled_SuspendedAdminForbidden(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	f.owner.user.Status = types.UserStatusSuspended
	w := f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled",
		`{"workspaceID":"`+harnessTestWS+`","enabled":["pi"]}`)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestHarnesses_PodSetEnabled_OwnerLookupFailure(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	f.owner.err = errors.New("db down")
	w := f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled",
		`{"workspaceID":"`+harnessTestWS+`","enabled":["pi"]}`)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestHarnesses_PodSetEnabled_UnknownIDRejectedNamingValidOnes(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	w := f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled",
		`{"workspaceID":"`+harnessTestWS+`","enabled":["opencode","claude-code"]}`)
	require.Equal(t, http.StatusBadRequest, w.Code)
	var body struct {
		Error          string   `json:"error"`
		ValidHarnesses []string `json:"validHarnesses"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Contains(t, body.Error, `"claude-code"`)
	for _, h := range agent.HarnessTypeNames() {
		assert.Contains(t, body.Error, h)
	}
	assert.Equal(t, agent.HarnessTypeNames(), body.ValidHarnesses)
	_, written := f.store.instanceData[settings.KeyHarnessEnabled.Name()]
	assert.False(t, written)
}

func TestHarnesses_PodSetEnabled_MissingListRejected(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	w := f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled", `{"workspaceID":"`+harnessTestWS+`"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "FULL desired list")
}

// --- the generic admin PUT (the admin UI's and the platform MCP tool's
// write path) ----------------------------------------------------------

func putAdminSetting(t *testing.T, r *gin.Engine, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/"+key, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestAdminSettings_PUT_HarnessEnabled_UnknownIDIs400NamingValidIDs(t *testing.T) {
	r, store := setupSettingsRouter("admin")
	w := putAdminSetting(t, r, "harness.enabled", `{"value":["opencode","pl"]}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	msg, _ := body["error"].(string)
	assert.Contains(t, msg, `"pl"`)
	for _, h := range agent.HarnessTypeNames() {
		assert.Contains(t, msg, h, "the 400 names every valid id")
	}
	assert.Equal(t, []any{"opencode", "pi"}, body["validValues"], "the 400 carries the vocabulary machine-readably")
	_, written := store.instanceData["harness.enabled"]
	assert.False(t, written, "unknown ids are rejected, never stored for the read side to drop")
}

func TestAdminSettings_PUT_HarnessEnabled_RoundTrip(t *testing.T) {
	r, _ := setupSettingsRouter("admin")
	w := putAdminSetting(t, r, "harness.enabled", `{"value":["pi"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp struct {
		Value []string `json:"value"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, []string{"opencode", "pi"}, resp.Value, "the PUT answers with the stored effective value")

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
	gw := httptest.NewRecorder()
	r.ServeHTTP(gw, req)
	require.Equal(t, http.StatusOK, gw.Code)
	assert.True(t, strings.Contains(gw.Body.String(), `"harness.enabled":["opencode","pi"]`), gw.Body.String())
}

func TestAdminSettings_Schema_HarnessEnabledCarriesVocabulary(t *testing.T) {
	r, _ := setupSettingsRouter("admin")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/schema", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Settings []settings.SettingDef `json:"settings"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	for _, d := range resp.Settings {
		if d.Key == "harness.enabled" {
			assert.Equal(t, agent.HarnessTypeNames(), d.Enum)
			assert.Equal(t, []string{"opencode"}, d.Locked)
			return
		}
	}
	t.Fatal("harness.enabled missing from the admin schema")
}

// 2026-12-27 57d76dfa: harness.enabled's save-time validator (the
// workspace service's HarnessEnabledValidator in production) refuses
// enabling a harness the controller cannot build. The pod-identity write
// answers 422 naming the prerequisite — never a 500 — and persists
// nothing.
func TestHarnesses_PodSetEnabled_UnbuildableHarnessRejected422(t *testing.T) {
	f := newHarnessHandlerFixture(t, "admin")
	f.isvc.SetValueValidator(settings.KeyHarnessEnabled.Name(), func(_ context.Context, value any) error {
		if list, _ := value.([]string); slices.Contains(list, "pi") {
			return errors.Join(settings.ErrValueRejected,
				errors.New(`harness "pi" cannot be enabled: requires the agentd sidecar topology (set helm agentdSidecar.enabled on this controller)`))
		}
		return nil
	})
	w := f.do(t, http.MethodPut, "/internal/v1/harnesses/enabled",
		`{"workspaceID":"`+harnessTestWS+`","enabled":["opencode","pi"]}`)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "agentdSidecar.enabled")
	_, persisted := f.store.instanceData[settings.KeyHarnessEnabled.Name()]
	assert.False(t, persisted, "a rejected enable persists nothing")
}
