// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// TestE2E_RealAuth_WorkspaceEnv tests PUT/GET/DELETE /workspaces/:id/env
func TestE2E_RealAuth_WorkspaceEnv(t *testing.T) {
	router, token, _ := setupRealAuthRouter(t)
	base := startServer(t, router)
	c := &http.Client{Timeout: 30 * time.Second}

	// Set env vars
	resp := doPut(t, c, base+"/api/v1/workspaces/ws-env-test/env",
		`{"vars":{"DATABASE_URL":"postgres://x","API_KEY":"secret123"}}`, token)
	if resp.StatusCode != 204 {
		t.Fatalf("SetEnv: expected 204, got %d: %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()

	// Get env vars (names only, never values)
	resp = doGet(t, c, base+"/api/v1/workspaces/ws-env-test/env", token)
	if resp.StatusCode != 200 {
		t.Fatalf("GetEnv: expected 200, got %d", resp.StatusCode)
	}
	var envResp struct{ Vars []string }
	_ = json.NewDecoder(resp.Body).Decode(&envResp)
	resp.Body.Close()
	if len(envResp.Vars) != 2 {
		t.Errorf("Expected 2 env vars, got %d", len(envResp.Vars))
	}

	// Delete one env var
	req, _ := http.NewRequest("DELETE", base+"/api/v1/workspaces/ws-env-test/env/DATABASE_URL", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, _ = c.Do(req)
	if resp.StatusCode != 204 {
		t.Fatalf("DeleteEnv: expected 204, got %d: %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()

	// Verify only 1 remains
	resp = doGet(t, c, base+"/api/v1/workspaces/ws-env-test/env", token)
	_ = json.NewDecoder(resp.Body).Decode(&envResp)
	resp.Body.Close()
	if len(envResp.Vars) != 1 {
		t.Errorf("Expected 1 env var after delete, got %d", len(envResp.Vars))
	}

	t.Log("E2E WorkspaceEnv: PUT/GET/DELETE — PASSED")
}

// TestE2E_APIKey_CreateWithDecryptAccess tests API-key secret operations
func TestE2E_APIKey_CreateWithDecryptAccess_SecretsOperationSucceeds(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := testConfig()
	log := testLogger()
	db := &apiKeyAwareDB{
		users:   make(map[string]*types.User),
		apiKeys: make(map[string]*types.APIKey),
	}
	cache := &mockCache{}

	authSvc, err := New(cfg, log, db, cache)
	if err != nil {
		t.Fatalf("New auth: %v", err)
	}

	keyStore := &memKeyStore{records: make(map[string]*secrets.UserKeyRecord)}
	dekCache := &memDEKCache{store: make(map[string][]byte)}
	keySvc := secrets.NewKeyService(keyStore, dekCache)
	testProv, _ := secrets.NewStaticKeyProvider(make([]byte, 32))
	keySvc.SetAPIKeyStore(nil, testProv)
	secretStore := &memSecretStore{secrets: make(map[string]*secrets.UserSecret), bindings: make(map[string][]string)}
	secretSvc := secrets.NewSecretService(keySvc, secretStore)
	secretsHandler := handlers.NewSecretsHandler(secretSvc)

	masterKey := make([]byte, 32)
	_, _ = rand.Read(masterKey)
	authSvc.SetMasterKey(masterKey)
	authSvc.SetKeyService(keySvc)

	router := gin.New()

	router.POST("/api/v1/auth/register", func(c *gin.Context) {
		var req types.RegisterRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		resp, err := authSvc.Register(c.Request.Context(), req)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		c.JSON(201, resp)
	})
	router.POST("/api/v1/auth/login", func(c *gin.Context) {
		var req types.LoginRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		resp, err := authSvc.Login(c.Request.Context(), req)
		if err != nil {
			c.JSON(401, gin.H{"error": err.Error()})
			return
		}
		c.JSON(200, resp)
	})

	authed := router.Group("/api/v1")
	authed.Use(authSvc.AuthMiddleware())
	authed.POST("/api-keys", func(c *gin.Context) {
		var req types.CreateAPIKeyRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		sid, _ := c.Get("sessionID")
		sidStr, _ := sid.(string)
		apiKey, err := authSvc.CreateAPIKey(c.Request.Context(), authSvc.GetUserID(c), req, sidStr, nil)
		if err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		c.JSON(201, apiKey)
	})
	authed.POST("/secrets", secretsHandler.CreateSecret)
	authed.GET("/secrets", secretsHandler.ListSecrets)

	srv := httptest.NewServer(router)
	defer srv.Close()

	base := srv.URL
	client := &http.Client{Timeout: 30 * time.Second}

	resp := doPost(t, client, base+"/api/v1/auth/register",
		`{"username":"e2euser","email":"e2e@test.com","password":"secure-password-123"}`, "")
	if resp.StatusCode != 201 {
		t.Fatalf("Register: %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doPost(t, client, base+"/api/v1/auth/login",
		`{"email":"e2e@test.com","password":"secure-password-123"}`, "")
	if resp.StatusCode != 200 {
		t.Fatalf("Login: %d", resp.StatusCode)
	}
	var loginResp struct{ Token string }
	_ = json.NewDecoder(resp.Body).Decode(&loginResp)
	resp.Body.Close()
	jwt := loginResp.Token

	resp = doPost(t, client, base+"/api/v1/api-keys",
		`{"name":"dek-key","decryptAccess":true}`, jwt)
	if resp.StatusCode != 201 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("Create API key with decrypt_access: %d: %s", resp.StatusCode, body)
	}
	var apiKeyResp struct {
		ID            string `json:"id"`
		Key           string `json:"key"`
		DecryptAccess bool   `json:"decryptAccess"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&apiKeyResp)
	resp.Body.Close()

	if !apiKeyResp.DecryptAccess {
		t.Fatal("Expected decryptAccess=true")
	}
	if apiKeyResp.Key == "" {
		t.Fatal("Expected raw key in response")
	}

	resp = doPost(t, client, base+"/api/v1/secrets",
		`{"name":"e2e-secret","type":"llm-provider","value":"{\"kind\":\"test\",\"slug\":\"test\",\"apiKey\":\"sk-test-123\"}","metadata":{}}`, apiKeyResp.Key)
	if resp.StatusCode != 201 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("Create secret with API key: %d: %s", resp.StatusCode, body)
	}
	resp.Body.Close()

	resp = doGet(t, client, base+"/api/v1/secrets", apiKeyResp.Key)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("List secrets with API key: %d: %s", resp.StatusCode, body)
	}
	var listResp struct{ Secrets []struct{ Name string } }
	_ = json.NewDecoder(resp.Body).Decode(&listResp)
	resp.Body.Close()
	if len(listResp.Secrets) != 1 || listResp.Secrets[0].Name != "e2e-secret" {
		t.Fatalf("Expected 1 secret 'e2e-secret', got %v", listResp.Secrets)
	}

	t.Log("E2E API Key DEK: register → login → create key with decrypt_access → create secret → list — PASSED")
}

type apiKeyAwareDB struct {
	users   map[string]*types.User
	apiKeys map[string]*types.APIKey
}

func (m *apiKeyAwareDB) CountTopLevelSessions(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func (m *apiKeyAwareDB) GetUser(_ context.Context, id string) (*types.User, error) {
	u := m.users[id]
	if u == nil {
		return nil, nil
	}
	cp := *u
	return &cp, nil
}
func (m *apiKeyAwareDB) GetUserByEmail(_ context.Context, email string) (*types.User, error) {
	for _, u := range m.users {
		if u.Email == email {
			cp := *u
			return &cp, nil
		}
	}
	return nil, nil
}
func (m *apiKeyAwareDB) SetSessionArchivedStatus(_ context.Context, _, _ string, _ bool) error {
	return nil
}
func (m *apiKeyAwareDB) IsSessionArchived(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}
func (m *apiKeyAwareDB) CreateUser(_ context.Context, u *types.User) error {
	cp := *u
	m.users[u.ID] = &cp
	return nil
}
func (m *apiKeyAwareDB) CountUsers(_ context.Context) (int, error) { return len(m.users), nil }
func (m *apiKeyAwareDB) UpdateUser(_ context.Context, userID string, updates types.UserUpdates) error {
	u, ok := m.users[userID]
	if !ok {
		return nil
	}
	if updates.EmailVerified != nil {
		u.EmailVerified = *updates.EmailVerified
	}
	return nil
}
func (m *apiKeyAwareDB) DeleteUser(context.Context, string) error { return nil }
func (m *apiKeyAwareDB) SetUserStatus(context.Context, string, types.UserStatus) error {
	return nil
}
func (m *apiKeyAwareDB) GetUserByAPIKey(_ context.Context, key string) (*types.User, error) {
	for _, k := range m.apiKeys {
		if k.Key == key && k.Active {
			return m.users[k.UserID], nil
		}
	}
	return nil, nil
}
func (m *apiKeyAwareDB) CreateAPIKey(_ context.Context, k *types.APIKey) error {
	cp := *k
	m.apiKeys[k.ID] = &cp
	return nil
}
func (m *apiKeyAwareDB) ListAPIKeys(context.Context, string) ([]*types.APIKey, error) {
	return nil, nil
}
func (m *apiKeyAwareDB) GetAPIKey(context.Context, string, string) (*types.APIKey, error) {
	return nil, nil
}
func (m *apiKeyAwareDB) DeleteAPIKey(context.Context, string, string) error { return nil }
func (m *apiKeyAwareDB) GetAPIKeyRecordByHash(_ context.Context, keyHash string) (*types.APIKey, error) {
	for _, k := range m.apiKeys {
		if k.Key == keyHash && k.Active {
			return k, nil
		}
	}
	return nil, nil
}
func (m *apiKeyAwareDB) UpdateAPIKeyDEK(_ context.Context, keyID string, wrappedDEK, kekSalt []byte, synced bool) error {
	for _, k := range m.apiKeys {
		if k.ID == keyID {
			k.WrappedDEK = wrappedDEK
			k.KekSalt = kekSalt
			k.DekSynced = synced
			break
		}
	}
	return nil
}
func (m *apiKeyAwareDB) ListAPIKeysWithDecrypt(_ context.Context, userID string) ([]*types.APIKey, error) {
	var keys []*types.APIKey
	for _, k := range m.apiKeys {
		if k.UserID == userID && k.DecryptAccess && k.Active {
			keys = append(keys, k)
		}
	}
	return keys, nil
}
func (m *apiKeyAwareDB) GetWorkspace(context.Context, string) (*types.WorkspaceMetadata, error) {
	return nil, nil
}
func (m *apiKeyAwareDB) CreateWorkspace(context.Context, *types.WorkspaceMetadata) error {
	return nil
}
func (m *apiKeyAwareDB) UpdateWorkspace(context.Context, string, types.WorkspaceUpdates) error {
	return nil
}
func (m *apiKeyAwareDB) DeleteWorkspace(context.Context, string) error { return nil }
func (m *apiKeyAwareDB) ListWorkspaces(context.Context, string, int, int) ([]*types.WorkspaceMetadata, *types.PaginationMetadata, error) {
	return nil, nil, nil
}
func (m *apiKeyAwareDB) CountWorkspacesByUserAndOrg(context.Context, string, string) (int, error) {
	return 0, nil
}
func (m *apiKeyAwareDB) CountActiveWorkspacesByUserAndOrg(context.Context, string, string) (int, error) {
	return 0, nil
}
func (m *apiKeyAwareDB) SyncWorkspaceVersionInfo(context.Context, string, string, string) {}
func (m *apiKeyAwareDB) MarkWorkspaceDeleted(context.Context, string)                     {}
func (m *apiKeyAwareDB) CheckPermission(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}
func (m *apiKeyAwareDB) CheckResourceOwnership(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (m *apiKeyAwareDB) ListSessionIndex(context.Context, string) ([]types.SessionListItem, error) {
	return nil, nil
}

func (m *apiKeyAwareDB) InsertSessionAlert(context.Context, string, string, string, int, map[string]string) error {
	return nil
}
func (m *apiKeyAwareDB) ListSessionAlerts(context.Context, string, int) ([]types.SessionAlert, error) {
	return nil, nil
}
func (m *apiKeyAwareDB) ResolveSessionAlerts(context.Context, string) (int64, error) {
	return 0, nil
}
func (m *apiKeyAwareDB) ResolveSessionAlertsForSession(context.Context, string, string) (int64, error) {
	return 0, nil
}
func (m *apiKeyAwareDB) ResolveStaleSessionAlerts(context.Context, string, time.Time) (int64, error) {
	return 0, nil
}
func (m *apiKeyAwareDB) DeleteSessionIndex(context.Context, string) error { return nil }
func (m *apiKeyAwareDB) DeleteSessionTree(context.Context, string, string) error {
	return nil
}
func (m *apiKeyAwareDB) TombstoneSessionRow(context.Context, string, string) error { return nil }
func (m *apiKeyAwareDB) EnsureSessionPhrase(context.Context, string, string) (string, error) {
	return "", nil
}
func (m *apiKeyAwareDB) TombstoneSessionTree(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (m *apiKeyAwareDB) CleanTombstonedSessionRows(context.Context, string) (int64, error) {
	return 0, nil
}
func (m *fullMockDB) TombstoneSessionRow(context.Context, string, string) error { return nil }
func (m *fullMockDB) EnsureSessionPhrase(context.Context, string, string) (string, error) {
	return "", nil
}
func (m *fullMockDB) TombstoneSessionTree(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (m *fullMockDB) CleanTombstonedSessionRows(context.Context, string) (int64, error) {
	return 0, nil
}

func (m *fullMockDB) CountTopLevelSessions(_ context.Context, _ string) (int, error) {
	return 0, nil
}
func (m *apiKeyAwareDB) UpsertSessionMessage(context.Context, string, string, time.Time) error {
	return nil
}
func (m *apiKeyAwareDB) UpsertSessionMessageCount(context.Context, string, string, int) error {
	return nil
}
func (m *apiKeyAwareDB) UpsertSessionTitle(context.Context, string, string, string) error {
	return nil
}
func (m *apiKeyAwareDB) UpsertSessionParent(context.Context, string, string, string) error {
	return nil
}
func (m *apiKeyAwareDB) UpsertSessionContextUsed(_ context.Context, _, _ string, _ int64) error {
	return nil
}
func (m *apiKeyAwareDB) UpdateSessionLastSeen(_ context.Context, _, _ string) error { return nil }
func (m *apiKeyAwareDB) Ping(context.Context) error                                 { return nil }
func (m *apiKeyAwareDB) Start() error                                               { return nil }
func (m *apiKeyAwareDB) Stop() error                                                { return nil }
func (m *apiKeyAwareDB) ListAllWorkspaceOwners(context.Context) (map[string]string, error) {
	return nil, nil
}

type testContext struct {
	testUserID string
}

func startServer(t *testing.T, router *gin.Engine) string {
	t.Helper()
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return srv.URL
}

func doPut(t *testing.T, c *http.Client, url, body, token string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("PUT", url, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("PUT %s: %v", url, err)
	}
	return resp
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	buf := new(bytes.Buffer)
	buf.ReadFrom(resp.Body)
	return buf.String()
}

func setupRealAuthRouter(t *testing.T) (*gin.Engine, string, *testContext) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	cfg := testConfig()
	log := testLogger()
	db := &fullMockDB{users: make(map[string]*types.User)}
	cache := newStatefulMockCache()

	authSvc, _ := New(cfg, log, db, cache)

	keyStore := &memKeyStore{records: make(map[string]*secrets.UserKeyRecord)}
	dekCache := &memDEKCache{store: make(map[string][]byte)}
	keySvc := secrets.NewKeyService(keyStore, dekCache)
	testProv, _ := secrets.NewStaticKeyProvider(make([]byte, 32))
	keySvc.SetAPIKeyStore(nil, testProv)
	secretStore := &memSecretStore{secrets: make(map[string]*secrets.UserSecret), bindings: make(map[string][]string)}
	secretSvc := secrets.NewSecretService(keySvc, secretStore)
	secretsHandler := handlers.NewSecretsHandler(secretSvc)
	envHandler := handlers.NewWorkspaceEnvHandler(secretSvc)

	tc := &testContext{}
	authSvc.SetKeyService(&capturingKeyService{inner: keySvc, tc: tc})

	router := gin.New()
	router.POST("/api/v1/auth/register", func(c *gin.Context) {
		var req types.RegisterRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		resp, err := authSvc.Register(c.Request.Context(), req)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		tc.testUserID = resp.User.ID
		c.JSON(201, resp)
	})
	router.POST("/api/v1/auth/login", func(c *gin.Context) {
		var req types.LoginRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		resp, err := authSvc.Login(c.Request.Context(), req)
		if err != nil {
			c.JSON(401, gin.H{"error": err.Error()})
			return
		}
		c.JSON(200, resp)
	})

	authed := router.Group("/api/v1")
	authed.Use(authSvc.AuthMiddleware())
	authed.POST("/secrets", secretsHandler.CreateSecret)
	authed.GET("/secrets", secretsHandler.ListSecrets)
	authed.DELETE("/secrets/:id", secretsHandler.DeleteSecret)
	authed.PUT("/workspaces/:id/env", envHandler.SetWorkspaceEnv)
	authed.GET("/workspaces/:id/env", envHandler.GetWorkspaceEnv)
	authed.DELETE("/workspaces/:id/env/:name", envHandler.DeleteWorkspaceEnv)

	// Register a user and get a token
	resp, _ := authSvc.Register(context.Background(), types.RegisterRequest{
		Username: "e2e-user", Email: "e2e@test.com", Password: "e2e-password-123",
	})
	token := resp.Token

	return router, token, tc
}

type capturingKeyService struct {
	inner *secrets.KeyService
	tc    *testContext
}

func (c *capturingKeyService) InitializeUserKeysServerKEK(ctx context.Context, userID, dekSource string) error {
	return c.inner.InitializeUserKeysServerKEK(ctx, userID, dekSource)
}

func (c *capturingKeyService) UnlockDEK(ctx context.Context, userID string, password []byte, sessionID string, ttl time.Duration) error {
	return c.inner.UnlockDEK(ctx, userID, password, sessionID, ttl)
}

func (c *capturingKeyService) UnlockDEKWithSigningKey(ctx context.Context, userID string, password []byte, sessionID string, ttl time.Duration, _ []byte) error {
	return c.UnlockDEK(ctx, userID, password, sessionID, ttl)
}

func (c *capturingKeyService) DeleteDurableSessionsForUser(_ context.Context, _ string) error {
	return nil
}

func (c *capturingKeyService) HasKeys(ctx context.Context, userID string) (bool, error) {
	return c.inner.HasKeys(ctx, userID)
}

func (c *capturingKeyService) GetDEK(ctx context.Context, sessionID string, matchedSigningKey []byte) ([]byte, error) {
	return c.inner.GetDEK(ctx, sessionID, nil)
}

func (c *capturingKeyService) CacheDEK(ctx context.Context, sessionID string, dek []byte, ttl time.Duration) error {
	return c.inner.CacheDEK(ctx, sessionID, dek, ttl)
}

// Design 0066 (#1691): the new DatabaseService registration/resolution
// surface — no-op stubs for this fixture (it exercises auth flows).
func (m *apiKeyAwareDB) EnsureSessionRegistered(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error) {
	return "", nil
}

func (m *apiKeyAwareDB) FindSessionByShortID(ctx context.Context, workspaceID, shortID string) (string, error) {
	return "", nil
}

func (m *apiKeyAwareDB) FindSessionsByAlias(ctx context.Context, workspaceID, alias string) ([]types.SessionListItem, error) {
	return nil, nil
}

func (m *apiKeyAwareDB) ListWorkspaceIDsByOwner(ctx context.Context, userID string) ([]string, error) {
	return nil, nil
}

func (m *apiKeyAwareDB) FindRefCandidatesAcrossWorkspaces(ctx context.Context, workspaceIDs []string, ref string) ([]types.SessionListItem, error) {
	return nil, nil
}

// Design 0066 (#1691): the new DatabaseService registration/resolution
// surface — no-op stubs for this fixture.
func (m *fullMockDB) EnsureSessionRegistered(ctx context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error) {
	return "", nil
}

func (m *fullMockDB) FindSessionByShortID(ctx context.Context, workspaceID, shortID string) (string, error) {
	return "", nil
}

func (m *fullMockDB) FindSessionsByAlias(ctx context.Context, workspaceID, alias string) ([]types.SessionListItem, error) {
	return nil, nil
}

func (m *fullMockDB) ListWorkspaceIDsByOwner(ctx context.Context, userID string) ([]string, error) {
	return nil, nil
}

func (m *fullMockDB) FindRefCandidatesAcrossWorkspaces(ctx context.Context, workspaceIDs []string, ref string) ([]types.SessionListItem, error) {
	return nil, nil
}

// #1757: the new DatabaseService workspace-phrase surface — no-op
// stubs for this fixture.
func (m *fullMockDB) EnsureWorkspacePhraseRegistered(ctx context.Context, workspaceID string) (string, error) {
	return "", nil
}

func (m *fullMockDB) FindWorkspaceIDByPhrase(ctx context.Context, phrase string) (string, error) {
	return "", nil
}

func (m *fullMockDB) FindWorkspaceIDByName(ctx context.Context, userID, name string) (string, error) {
	return "", nil
}

// #1757: the new DatabaseService workspace-phrase surface — no-op
// stubs for this fixture.
func (m *apiKeyAwareDB) EnsureWorkspacePhraseRegistered(ctx context.Context, workspaceID string) (string, error) {
	return "", nil
}

func (m *apiKeyAwareDB) FindWorkspaceIDByPhrase(ctx context.Context, phrase string) (string, error) {
	return "", nil
}

func (m *apiKeyAwareDB) FindWorkspaceIDByName(ctx context.Context, userID, name string) (string, error) {
	return "", nil
}
