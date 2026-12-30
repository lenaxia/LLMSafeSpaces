// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func mcpPostJSON(r *gin.Engine, url, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func userServerStore() *stubMCPStore {
	return &stubMCPStore{servers: []*secrets.MCPServerRow{{
		ID: "srv-1", OwnerType: types.MCPServerOwnerUser, OwnerID: "user-1", Name: "s",
	}}}
}

// --- Bind quota: a stored 0 means unlimited, unset means the default 5 ---

func bindRouter(h *MCPServersHandler) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userID", "user-1"); c.Next() })
	r.POST("/servers/:id/bind", h.Bind)
	return r
}

func quotaPolicies(t *testing.T, v any) []*types.OrgPolicy {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return []*types.OrgPolicy{{Key: types.PolicyMaxMcpServersPerWorkspace, Value: b}}
}

func TestBind_OrgQuotaZero_IsUnlimited(t *testing.T) {
	store := userServerStore()
	store.wsOrgID = "org-1"
	store.wsCount = 40
	h := NewUserMCPServersHandler(store, &stubMcpOrgChecker{policies: quotaPolicies(t, 0)}, nil, nil)
	rec := mcpPostJSON(bindRouter(h), "/servers/srv-1/bind", `{"workspaceId":"ws-1"}`)
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestBind_OrgQuotaUnset_DefaultFiveEnforced(t *testing.T) {
	store := userServerStore()
	store.wsOrgID = "org-1"
	store.wsCount = types.DefaultMaxMcpServersPerWorkspace
	h := NewUserMCPServersHandler(store, &stubMcpOrgChecker{}, nil, nil)
	rec := mcpPostJSON(bindRouter(h), "/servers/srv-1/bind", `{"workspaceId":"ws-1"}`)
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "(5/5)")
}

func TestBind_OrgQuotaPositive_Enforced(t *testing.T) {
	store := userServerStore()
	store.wsOrgID = "org-1"
	store.wsCount = 2
	h := NewUserMCPServersHandler(store, &stubMcpOrgChecker{policies: quotaPolicies(t, 2)}, nil, nil)
	rec := mcpPostJSON(bindRouter(h), "/servers/srv-1/bind", `{"workspaceId":"ws-1"}`)
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
}

func TestBind_OrgQuotaPositive_UnderLimit_Allowed(t *testing.T) {
	store := userServerStore()
	store.wsOrgID = "org-1"
	store.wsCount = 1
	h := NewUserMCPServersHandler(store, &stubMcpOrgChecker{policies: quotaPolicies(t, 2)}, nil, nil)
	rec := mcpPostJSON(bindRouter(h), "/servers/srv-1/bind", `{"workspaceId":"ws-1"}`)
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}
