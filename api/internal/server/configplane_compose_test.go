// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/pkg/configplane"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// Story CF1 composition pins: the REAL handler under the REAL
// configPlaneMiddleware. The middleware pins above drive stub handlers
// and the handler pins run without the middleware; these are where the
// moved live-delivery guarantee (handler push -> one config-plane
// notify) is observed end to end.

// composeSecretStore is the minimal SecretStore SetBindings reads and
// writes; every other method is the nil embedded interface (unused).
type composeSecretStore struct {
	secrets.SecretStore
	owned    map[string]*secrets.UserSecret
	bindings map[string][]string
}

func (s *composeSecretStore) GetSecret(_ context.Context, userID, id string) (*secrets.UserSecret, error) {
	if sec, ok := s.owned[id]; ok && sec.UserID == userID {
		return sec, nil
	}
	return nil, nil
}

func (s *composeSecretStore) GetBindings(_ context.Context, ws string) ([]*secrets.UserSecret, error) {
	var out []*secrets.UserSecret
	for _, id := range s.bindings[ws] {
		out = append(out, s.owned[id])
	}
	return out, nil
}

func (s *composeSecretStore) SetBindings(_ context.Context, ws string, ids []string) error {
	s.bindings[ws] = ids
	return nil
}

func (s *composeSecretStore) LogAudit(context.Context, *secrets.AuditEntry) error { return nil }

// TestConfigPlane_RealSetBindingsNotifiesOnce is the CF1 home of
// TestHandler_BindNotifiesEvenWithAPIKeyAuthAndOrgCredential's
// guarantee: a bind by an API-key caller (userID, no user session)
// still triggers exactly one notify, scoped to the bound workspace.
func TestConfigPlane_RealSetBindingsNotifiesOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &composeSecretStore{
		owned: map[string]*secrets.UserSecret{
			"sec-1": {ID: "sec-1", UserID: "user-1", Name: "db", Type: secrets.SecretTypeEnvSecret},
		},
		bindings: map[string][]string{},
	}
	h := handlers.NewSecretsHandler(secrets.NewSecretService(nil, store))

	n := &recordingNotifier{}
	e := gin.New()
	e.Use(configPlaneMiddleware(n))
	e.Use(func(c *gin.Context) {
		c.Set("userID", "user-1")
		c.Set("sessionID", "apikey:fake-hash-for-test")
		c.Next()
	})
	e.PUT("/api/v1/workspaces/:id/bindings", h.SetBindings)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/bindings",
		strings.NewReader(`{"secretIds":["sec-1"]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, []string{"sec-1"}, store.bindings["ws-1"])
	assert.Equal(t, []configplane.Scope{configplane.Workspace("ws-1")}, n.got())

	// A refused bind (secret not the caller's) notifies nothing.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/ws-1/bindings",
		strings.NewReader(`{"secretIds":["sec-unknown"]}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	e.ServeHTTP(w, req)
	require.NotEqual(t, http.StatusNoContent, w.Code)
	assert.Len(t, n.got(), 1, "a failed write must not notify")
}

// composeMCPStore is the minimal MCP store the admin Bind path reads
// and writes; every other method is the nil embedded interface.
type composeMCPStore struct {
	mcpStoreIface
	bound map[string]string
}

type mcpStoreIface interface {
	CreateMCPServer(ctx context.Context, row *secrets.MCPServerRow) error
	ListMCPServers(ctx context.Context, ownerType, ownerID string) ([]*secrets.MCPServerRow, error)
	GetMCPServer(ctx context.Context, ownerType, ownerID, serverID string) (*secrets.MCPServerRow, error)
	UpdateMCPServer(ctx context.Context, ownerType, ownerID, serverID string, row *secrets.MCPServerRow) error
	DeleteMCPServer(ctx context.Context, ownerType, ownerID, serverID string) error
	CountMCPServersByOwner(ctx context.Context, ownerType, ownerID string) (int, error)
	CountWorkspaceMCPServers(ctx context.Context, workspaceID string) (int, error)
	GetWorkspaceOrgIDForMCP(ctx context.Context, workspaceID string) (string, error)
	GetWorkspaceUserIDForMCP(ctx context.Context, workspaceID string) (string, error)
	BindMCPServerToWorkspace(ctx context.Context, serverID, workspaceID string) error
	UnbindMCPServerFromWorkspace(ctx context.Context, serverID, workspaceID string) error
	CreateMCPServerAutoApply(ctx context.Context, serverID, targetType string, targetID *string) error
	DeleteMCPServerAutoApply(ctx context.Context, serverID, targetType string, targetID *string) error
	ListMCPServerAutoApply(ctx context.Context, serverID string) ([]secrets.MCPAutoApplyRule, error)
}

func (s *composeMCPStore) GetMCPServer(_ context.Context, _, _, id string) (*secrets.MCPServerRow, error) {
	if id == "srv-1" {
		return &secrets.MCPServerRow{ID: id}, nil
	}
	return nil, nil
}

func (s *composeMCPStore) GetWorkspaceUserIDForMCP(context.Context, string) (string, error) {
	return "owner-1", nil
}

func (s *composeMCPStore) BindMCPServerToWorkspace(_ context.Context, srv, ws string) error {
	s.bound[ws] = srv
	return nil
}

// TestConfigPlane_RealMCPBindNarrowsToBodyWorkspace: the real admin
// Bind under the real middleware issues exactly one notify, narrowed
// from the route default (All) to the workspace named in the body.
func TestConfigPlane_RealMCPBindNarrowsToBodyWorkspace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &composeMCPStore{bound: map[string]string{}}
	h := handlers.NewAdminMCPServersHandler(store, nil)

	n := &recordingNotifier{}
	e := gin.New()
	e.Use(configPlaneMiddleware(n))
	e.POST("/api/v1/admin/mcp-servers/:id/bindings", h.Bind)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/mcp-servers/srv-1/bindings",
		strings.NewReader(`{"workspaceId":"ws-7"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "srv-1", store.bound["ws-7"])
	assert.Equal(t, []configplane.Scope{configplane.Workspace("ws-7")}, n.got())
}
