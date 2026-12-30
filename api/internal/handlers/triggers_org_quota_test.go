// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// Settings-audit F1: the org trigger create path reads triggers.maxPerOrg
// through the REAL *settings.InstanceService (app.go wires instanceSettings
// as the quota checker). Before the key existed in the schema, InstanceService
// rejected it as "unknown instance setting key" and every
// POST /orgs/:id/triggers returned 500. The pre-existing quota tests used
// mockQuotaChecker, which returns 0 (= unlimited) for ANY key — that is why
// nothing caught it. These tests deliberately use the real service.

// setupOrgTriggerRouterRealSettings wires OrgCreate behind the router's
// /api/v1/orgs/:id/triggers shape with a real InstanceService over an
// in-memory store.
func setupOrgTriggerRouterRealSettings(t *testing.T, store triggerStore, instanceStore settings.InstanceStore) (*gin.Engine, *settings.InstanceService) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var logger pkginterfaces.LoggerInterface = &mockSettingsLogger{}
	svc := settings.NewInstanceService(instanceStore, logger)
	h := NewOrgTriggersHandler(store, svc, &mockEncryptor{})
	r := gin.New()
	g := r.Group("/api/v1/orgs/:id/triggers")
	g.Use(func(c *gin.Context) { c.Set("userID", "org-admin"); c.Next() })
	g.POST("", h.OrgCreate)
	g.GET("", h.OrgList)
	return r, svc
}

func orgRoutineBody(name string) map[string]any {
	return map[string]any{
		"name":         name,
		"sourceType":   "cron",
		"sourceConfig": map[string]any{"expr": "0 * * * *"},
		"workspaceId":  "ws-1",
		"prompt":       "test routine",
	}
}

func TestOrgTriggerCreate_RealInstanceService_DefaultCapAllowsCreate(t *testing.T) {
	r, _ := setupOrgTriggerRouterRealSettings(t, newMockTriggerStore(), newMockSettingsStore())

	w := doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-1/triggers", orgRoutineBody("t1"))
	require.Equal(t, 201, w.Code, "org trigger create must succeed under the schema default cap; body=%s", w.Body.String())
}

func TestOrgTriggerCreate_RealInstanceService_BelowCap201_AtCap409(t *testing.T) {
	r, svc := setupOrgTriggerRouterRealSettings(t, newMockTriggerStore(), newMockSettingsStore())
	require.NoError(t, svc.Set(context.Background(), "triggers.maxPerOrg", 2))

	for i := 1; i <= 2; i++ {
		w := doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-1/triggers", orgRoutineBody(fmt.Sprintf("t%d", i)))
		require.Equal(t, 201, w.Code, "create %d (count %d < cap 2) must be 201; body=%s", i, i-1, w.Body.String())
	}

	w := doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-1/triggers", orgRoutineBody("t3"))
	require.Equal(t, 409, w.Code, "create at the cap must be 409; body=%s", w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "trigger limit reached (2/2)", resp["error"])
}

func TestOrgTriggerCreate_RealInstanceService_CapIsPerOrg(t *testing.T) {
	r, svc := setupOrgTriggerRouterRealSettings(t, newMockTriggerStore(), newMockSettingsStore())
	require.NoError(t, svc.Set(context.Background(), "triggers.maxPerOrg", 1))

	require.Equal(t, 201, doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-a/triggers", orgRoutineBody("a1")).Code)
	require.Equal(t, 201, doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-b/triggers", orgRoutineBody("b1")).Code,
		"org-b's count is independent of org-a's")
	assert.Equal(t, 409, doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-a/triggers", orgRoutineBody("a2")).Code)
}

func TestOrgTriggerCreate_RealInstanceService_ZeroMeansUnlimited(t *testing.T) {
	r, svc := setupOrgTriggerRouterRealSettings(t, newMockTriggerStore(), newMockSettingsStore())
	require.NoError(t, svc.Set(context.Background(), "triggers.maxPerOrg", 0))

	for i := 0; i < 3; i++ {
		w := doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-1/triggers", orgRoutineBody(fmt.Sprintf("t%d", i)))
		require.Equal(t, 201, w.Code, "maxPerOrg=0 is unlimited; create %d body=%s", i, w.Body.String())
	}
}

func TestOrgTriggerCreate_RealInstanceService_UserCapDoesNotApplyToOrg(t *testing.T) {
	r, svc := setupOrgTriggerRouterRealSettings(t, newMockTriggerStore(), newMockSettingsStore())
	// A per-user cap of 1 must not gate the org path (the org path reads
	// triggers.maxPerOrg, not triggers.maxPerUser).
	require.NoError(t, svc.Set(context.Background(), "triggers.maxPerUser", 1))

	require.Equal(t, 201, doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-1/triggers", orgRoutineBody("t1")).Code)
	assert.Equal(t, 201, doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-1/triggers", orgRoutineBody("t2")).Code)
}

func TestOrgTriggerMaxPerOrg_RejectsNegative(t *testing.T) {
	_, svc := setupOrgTriggerRouterRealSettings(t, newMockTriggerStore(), newMockSettingsStore())
	// A valid write must succeed first, so the rejection below is the Min 0
	// bound and not the "unknown instance setting key" rejection main gave
	// for every write to this key.
	require.NoError(t, svc.Set(context.Background(), "triggers.maxPerOrg", 5))
	err := svc.Set(context.Background(), "triggers.maxPerOrg", -1)
	require.Error(t, err, "triggers.maxPerOrg has Min 0")
	assert.NotContains(t, err.Error(), "unknown", "rejection must be the bound check, got %v", err)
	got, err := svc.GetInt(context.Background(), "triggers.maxPerOrg")
	require.NoError(t, err)
	assert.Equal(t, 5, got, "a rejected write must not change the stored value")
}

// failingInstanceStore makes the settings load fail, so the quota read errors.
type failingInstanceStore struct{}

func (failingInstanceStore) GetAllInstanceSettings(context.Context) (map[string]json.RawMessage, error) {
	return nil, errors.New("db down")
}

func (failingInstanceStore) SetInstanceSetting(context.Context, string, json.RawMessage) error {
	return errors.New("db down")
}

func TestOrgTriggerCreate_RealInstanceService_SettingsStoreFailure500(t *testing.T) {
	store := newMockTriggerStore()
	r, _ := setupOrgTriggerRouterRealSettings(t, store, failingInstanceStore{})

	w := doTriggerRequest(t, r, "POST", "/api/v1/orgs/org-1/triggers", orgRoutineBody("t1"))
	assert.Equal(t, 500, w.Code, "a settings-store fault on the quota read stays a 500; body=%s", w.Body.String())
	assert.Empty(t, store.triggers, "no trigger is created when the quota cannot be checked")
}
