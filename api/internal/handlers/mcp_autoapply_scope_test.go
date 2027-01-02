// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// MCP auto-apply target scoping: an auto-apply rule (and an org-scope
// explicit binding) may only reach workspaces the server's owner controls.
//   - user servers:  targetType "user", targetId == the owner (defaulted);
//   - org servers:   targetType "org",  targetId == the owning org (defaulted);
//   - admin servers: "all", or a named org/user.

import (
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

const (
	scopeUserID  = "user-1"
	scopeOrgID   = "11111111-1111-1111-1111-111111111111"
	scopeOtherID = "22222222-2222-2222-2222-222222222222"
)

// scopeRouter mounts h's auto-apply routes in the shape the production
// router uses for the handler's scope (admin /:id, org /:id/../:serverId,
// user /:id with the caller in context).
func scopeRouter(h *MCPServersHandler) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userID", scopeUserID); c.Next() })
	switch h.ownerType {
	case types.MCPServerOwnerOrg:
		r.POST("/orgs/:id/mcp-servers/:serverId/auto-apply", h.CreateAutoApply)
		r.GET("/orgs/:id/mcp-servers/:serverId/auto-apply", h.ListAutoApply)
		r.POST("/orgs/:id/mcp-servers/:serverId/bindings", h.Bind)
		r.POST("/orgs/:id/mcp-servers", h.OrgCreate)
	default:
		r.POST("/s/:id/auto-apply", h.CreateAutoApply)
		r.GET("/s/:id/auto-apply", h.ListAutoApply)
		r.DELETE("/s/:id/auto-apply/:targetType/:targetId", h.DeleteAutoApply)
		r.DELETE("/s/:id/auto-apply/:targetType", h.DeleteAutoApply)
		r.POST("/s", h.AdminCreate)
		r.POST("/me", h.UserCreate)
	}
	return r
}

func doJSON(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func userScopeHandler() (*MCPServersHandler, *stubMCPStore) {
	store := &stubMCPStore{servers: []*secrets.MCPServerRow{{
		ID: "srv-u", OwnerType: types.MCPServerOwnerUser, OwnerID: scopeUserID, Name: "mine",
	}}}
	return NewUserMCPServersHandler(store, &stubMcpOrgChecker{}, nil, nil), store
}

func orgScopeHandler() (*MCPServersHandler, *stubMCPStore) {
	store := &stubMCPStore{servers: []*secrets.MCPServerRow{{
		ID: "srv-o", OwnerType: types.MCPServerOwnerOrg, OwnerID: scopeOrgID, Name: "orgs",
	}}}
	h := NewOrgMCPServersHandler(store, &stubEncryptor{}, &stubMcpOrgChecker{})
	h.SetSettings(&stubSettings{allowOrgAdmin: true})
	return h, store
}

func adminScopeHandler() (*MCPServersHandler, *stubMCPStore) {
	store := &stubMCPStore{servers: []*secrets.MCPServerRow{{
		ID: "srv-a", OwnerType: types.MCPServerOwnerAdmin, OwnerID: types.PlatformMcpOwnerID, Name: "plat",
	}}}
	return NewAdminMCPServersHandler(store, &stubEncryptor{}), store
}

// TestCreateAutoApply_RejectsOutOfScopeTargets covers every rejected
// (scope, target) combination: each answers 400/403 and never reaches
// the store.
func TestCreateAutoApply_RejectsOutOfScopeTargets(t *testing.T) {
	cases := []struct {
		name string
		mk   func() (*MCPServersHandler, *stubMCPStore)
		path string
		body string
		want int
	}{
		{"user→all", userScopeHandler, "/s/srv-u/auto-apply", `{"targetType":"all"}`, http.StatusForbidden},
		{"user→other user", userScopeHandler, "/s/srv-u/auto-apply", `{"targetType":"user","targetId":"victim-user"}`, http.StatusForbidden},
		{"user→org", userScopeHandler, "/s/srv-u/auto-apply", `{"targetType":"org","targetId":"` + scopeOrgID + `"}`, http.StatusForbidden},
		{"user→unknown type", userScopeHandler, "/s/srv-u/auto-apply", `{"targetType":"everyone"}`, http.StatusBadRequest},
		{"user→missing type", userScopeHandler, "/s/srv-u/auto-apply", `{}`, http.StatusBadRequest},
		{"org→all", orgScopeHandler, "/orgs/" + scopeOrgID + "/mcp-servers/srv-o/auto-apply", `{"targetType":"all"}`, http.StatusForbidden},
		{"org→other org", orgScopeHandler, "/orgs/" + scopeOrgID + "/mcp-servers/srv-o/auto-apply", `{"targetType":"org","targetId":"` + scopeOtherID + `"}`, http.StatusForbidden},
		{"org→user", orgScopeHandler, "/orgs/" + scopeOrgID + "/mcp-servers/srv-o/auto-apply", `{"targetType":"user","targetId":"victim-user"}`, http.StatusForbidden},
		{"org→unknown type", orgScopeHandler, "/orgs/" + scopeOrgID + "/mcp-servers/srv-o/auto-apply", `{"targetType":"tenant"}`, http.StatusBadRequest},
		{"admin→all with id", adminScopeHandler, "/s/srv-a/auto-apply", `{"targetType":"all","targetId":"x"}`, http.StatusBadRequest},
		{"admin→org missing id", adminScopeHandler, "/s/srv-a/auto-apply", `{"targetType":"org"}`, http.StatusBadRequest},
		{"admin→user missing id", adminScopeHandler, "/s/srv-a/auto-apply", `{"targetType":"user"}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, store := c.mk()
			rec := doJSON(scopeRouter(h), "POST", c.path, c.body)
			require.Equal(t, c.want, rec.Code, rec.Body.String())
			assert.Empty(t, store.autoApplyCalls, "a rejected target must never reach the store")
			assert.Zero(t, store.backfillCalls, "a rejected target must never backfill")
		})
	}
}

// TestCreateAutoApply_LegitimateTargets covers the accepted flows and the
// canonical form that reaches the store (omitted targetId → the owner).
func TestCreateAutoApply_LegitimateTargets(t *testing.T) {
	cases := []struct {
		name     string
		mk       func() (*MCPServersHandler, *stubMCPStore)
		path     string
		body     string
		wantType string
		wantID   *string
	}{
		// The personal-scope UI sends {"targetType":"user"} with no id.
		{"user→self (omitted id)", userScopeHandler, "/s/srv-u/auto-apply", `{"targetType":"user"}`, "user", strPtr(scopeUserID)},
		{"user→self (explicit id)", userScopeHandler, "/s/srv-u/auto-apply", `{"targetType":"user","targetId":"` + scopeUserID + `"}`, "user", strPtr(scopeUserID)},
		// The org UI sends {"targetType":"org","targetId":orgId}.
		{"org→own org", orgScopeHandler, "/orgs/" + scopeOrgID + "/mcp-servers/srv-o/auto-apply", `{"targetType":"org","targetId":"` + scopeOrgID + `"}`, "org", strPtr(scopeOrgID)},
		{"org→own org (omitted id)", orgScopeHandler, "/orgs/" + scopeOrgID + "/mcp-servers/srv-o/auto-apply", `{"targetType":"org"}`, "org", strPtr(scopeOrgID)},
		{"admin→all", adminScopeHandler, "/s/srv-a/auto-apply", `{"targetType":"all"}`, "all", nil},
		{"admin→named org", adminScopeHandler, "/s/srv-a/auto-apply", `{"targetType":"org","targetId":"` + scopeOrgID + `"}`, "org", strPtr(scopeOrgID)},
		{"admin→named user", adminScopeHandler, "/s/srv-a/auto-apply", `{"targetType":"user","targetId":"` + scopeUserID + `"}`, "user", strPtr(scopeUserID)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, store := c.mk()
			rec := doJSON(scopeRouter(h), "POST", c.path, c.body)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			require.Len(t, store.autoApplyCalls, 1)
			got := store.autoApplyCalls[0]
			assert.Equal(t, c.wantType, got.targetType)
			if c.wantID == nil {
				assert.Nil(t, got.targetID)
			} else {
				require.NotNil(t, got.targetID)
				assert.Equal(t, *c.wantID, *got.targetID)
			}
			assert.Equal(t, 1, store.backfillCalls)
		})
	}
}

// TestCreateAutoApply_StoreScopeRejection_403: the store-level backstop's
// ErrMCPAutoApplyOutOfScope maps to 403 (not an opaque 500) and skips the
// backfill.
func TestCreateAutoApply_StoreScopeRejection_403(t *testing.T) {
	h, store := userScopeHandler()
	store.autoApplyErr = secrets.ErrMCPAutoApplyOutOfScope
	rec := doJSON(scopeRouter(h), "POST", "/s/srv-u/auto-apply", `{"targetType":"user"}`)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	assert.Zero(t, store.backfillCalls)
}

// TestCreateAutoApply_ForeignServer_404: the server-ownership check still
// runs first — another tenant's server id is hidden.
func TestCreateAutoApply_ForeignServer_404(t *testing.T) {
	h, store := userScopeHandler()
	store.servers = append(store.servers, &secrets.MCPServerRow{
		ID: "srv-victim", OwnerType: types.MCPServerOwnerUser, OwnerID: "victim-user", Name: "v",
	})
	rec := doJSON(scopeRouter(h), "POST", "/s/srv-victim/auto-apply", `{"targetType":"user","targetId":"victim-user"}`)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Empty(t, store.autoApplyCalls)
}

// TestListAutoApply_ForeignServer_404: listing another tenant's rules is
// refused (previously unchecked).
func TestListAutoApply_ForeignServer_404(t *testing.T) {
	h, store := userScopeHandler()
	store.servers = append(store.servers, &secrets.MCPServerRow{
		ID: "srv-victim", OwnerType: types.MCPServerOwnerUser, OwnerID: "victim-user", Name: "v",
	})
	r := scopeRouter(h)
	rec := doJSON(r, "GET", "/s/srv-victim/auto-apply", "")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Zero(t, store.listRuleCalls)

	rec = doJSON(r, "GET", "/s/srv-u/auto-apply", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, store.listRuleCalls)
}

// TestDeleteAutoApply_GhostServer_404: delete checks ownership too.
func TestDeleteAutoApply_GhostServer_404(t *testing.T) {
	h, store := adminScopeHandler()
	r := scopeRouter(h)
	rec := doJSON(r, "DELETE", "/s/ghost/auto-apply/all", "")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Zero(t, store.deleteRuleCall)

	rec = doJSON(r, "DELETE", "/s/srv-a/auto-apply/all", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, store.deleteRuleCall)
}

// TestCreateServer_AutoApplyOutOfScope_RejectedBeforeWrite: an out-of-scope
// autoApply on create is refused before the server row is written.
func TestCreateServer_AutoApplyOutOfScope_RejectedBeforeWrite(t *testing.T) {
	const stdio = `"name":"tool","transport":"stdio","command":"npx"`
	t.Run("org server autoApply all → 403", func(t *testing.T) {
		h, store := orgScopeHandler()
		rec := doJSON(scopeRouter(h), "POST", "/orgs/"+scopeOrgID+"/mcp-servers",
			`{`+stdio+`,"autoApply":{"targetType":"all"}}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Nil(t, store.created)
		assert.Empty(t, store.autoApplyCalls)
	})
	t.Run("org server autoApply other org → 403", func(t *testing.T) {
		h, store := orgScopeHandler()
		rec := doJSON(scopeRouter(h), "POST", "/orgs/"+scopeOrgID+"/mcp-servers",
			`{`+stdio+`,"autoApply":{"targetType":"org","targetId":"`+scopeOtherID+`"}}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Nil(t, store.created)
	})
	t.Run("user server autoApply all → 403 (before DEK gate)", func(t *testing.T) {
		store := &stubMCPStore{}
		h := NewUserMCPServersHandler(store, &stubMcpOrgChecker{userPlan: "enterprise"}, nil, nil)
		rec := doJSON(scopeRouter(h), "POST", "/me", `{`+stdio+`,"autoApply":{"targetType":"all"}}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "scope")
		assert.Nil(t, store.created)
	})
	t.Run("user server autoApply other user → 403", func(t *testing.T) {
		store := &stubMCPStore{}
		h := NewUserMCPServersHandler(store, &stubMcpOrgChecker{userPlan: "enterprise"}, nil, nil)
		rec := doJSON(scopeRouter(h), "POST", "/me", `{`+stdio+`,"autoApply":{"targetType":"user","targetId":"victim"}}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Nil(t, store.created)
	})
	t.Run("admin server autoApply bad type → 400", func(t *testing.T) {
		h, store := adminScopeHandler()
		rec := doJSON(scopeRouter(h), "POST", "/s", `{`+stdio+`,"autoApply":{"targetType":"everyone"}}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		assert.Nil(t, store.created)
	})
}

// TestCreateServer_AutoApplyLegit: the legitimate create-time flows persist
// the canonical rule and backfill.
func TestCreateServer_AutoApplyLegit(t *testing.T) {
	const stdio = `"name":"tool","transport":"stdio","command":"npx"`
	t.Run("admin all", func(t *testing.T) {
		h, store := adminScopeHandler()
		rec := doJSON(scopeRouter(h), "POST", "/s", `{`+stdio+`,"autoApply":{"targetType":"all"}}`)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		require.Len(t, store.autoApplyCalls, 1)
		assert.Equal(t, "all", store.autoApplyCalls[0].targetType)
		assert.Nil(t, store.autoApplyCalls[0].targetID)
		assert.Equal(t, 1, store.backfillCalls)
	})
	t.Run("org own org", func(t *testing.T) {
		h, store := orgScopeHandler()
		rec := doJSON(scopeRouter(h), "POST", "/orgs/"+scopeOrgID+"/mcp-servers",
			`{`+stdio+`,"autoApply":{"targetType":"org","targetId":"`+scopeOrgID+`"}}`)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		require.Len(t, store.autoApplyCalls, 1)
		assert.Equal(t, "org", store.autoApplyCalls[0].targetType)
		require.NotNil(t, store.autoApplyCalls[0].targetID)
		assert.Equal(t, scopeOrgID, *store.autoApplyCalls[0].targetID)
		assert.Equal(t, store.created.ID, store.autoApplyCalls[0].serverID)
	})
}

// TestOrgBind_WorkspaceScope: an org server binds only to that org's
// workspaces; another org's (or a personal) workspace is hidden (404).
func TestOrgBind_WorkspaceScope(t *testing.T) {
	path := "/orgs/" + scopeOrgID + "/mcp-servers/srv-o/bindings"
	body := `{"workspaceId":"00000000-0000-4000-8000-000000000001"}`
	for _, c := range []struct {
		name    string
		wsOrgID string
		want    int
	}{
		{"own org workspace", scopeOrgID, http.StatusOK},
		{"other org workspace", scopeOtherID, http.StatusNotFound},
		{"personal workspace", "", http.StatusNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, store := orgScopeHandler()
			store.wsOrgID = c.wsOrgID
			rec := doJSON(scopeRouter(h), "POST", path, body)
			require.Equal(t, c.want, rec.Code, rec.Body.String())
		})
	}
}
