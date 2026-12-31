// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/services/metrics"
	"github.com/lenaxia/llmsafespaces/api/internal/utilities"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	pkgutil "github.com/lenaxia/llmsafespaces/pkg/utilities"
)

// These tests pin tsk-level-zinc-thirsts: password-reset session revocation
// must not depend on Redis. RevokeAllUserSessions writes a durable epoch
// (users.sessions_revoked_at) and AuthMiddleware rejects every JWT issued at
// or before it, so a cache failure at reset time, the 50-entry tracking cap,
// or eviction of the "revoked" markers can no longer leave a stolen token
// valid.

const (
	revUserID   = "user-rev"
	revEmail    = "rev@example.com"
	revPassword = "old-password-123"
)

// revocationDB is a single-user in-memory users table: GetUser serves the
// durable epoch to AuthMiddleware, UpdateUser persists it.
type revocationDB struct {
	*mockDB
	mu        sync.Mutex
	user      types.User
	updateErr error
}

func newRevocationDB(t *testing.T) *revocationDB {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(revPassword), bcrypt.MinCost)
	require.NoError(t, err)
	return &revocationDB{mockDB: &mockDB{}, user: types.User{
		ID: revUserID, Email: revEmail, PasswordHash: string(hash), Role: "user",
		Active: true, Status: types.UserStatusActive, EmailVerified: true,
	}}
}

func (d *revocationDB) snapshot() *types.User {
	d.mu.Lock()
	defer d.mu.Unlock()
	u := d.user
	if d.user.SessionsRevokedAt != nil {
		at := *d.user.SessionsRevokedAt
		u.SessionsRevokedAt = &at
	}
	return &u
}

func (d *revocationDB) GetUser(_ context.Context, userID string) (*types.User, error) {
	if userID != revUserID {
		return nil, nil
	}
	return d.snapshot(), nil
}

func (d *revocationDB) GetUserByEmail(_ context.Context, email string) (*types.User, error) {
	if email != revEmail {
		return nil, nil
	}
	return d.snapshot(), nil
}

func (d *revocationDB) UpdateUser(_ context.Context, userID string, u types.UserUpdates) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.updateErr != nil {
		return d.updateErr
	}
	if userID != revUserID {
		return nil
	}
	if u.SessionsRevokedAt != nil {
		at := *u.SessionsRevokedAt
		d.user.SessionsRevokedAt = &at
	}
	if u.PasswordHash != nil {
		d.user.PasswordHash = *u.PasswordHash
	}
	return nil
}

// UpdatePasswordHash makes revocationDB the reset handler's pwUpdate too.
func (d *revocationDB) UpdatePasswordHash(ctx context.Context, userID string, pw []byte) error {
	hash, err := bcrypt.GenerateFromPassword(pw, bcrypt.MinCost)
	if err != nil {
		return err
	}
	h := string(hash)
	return d.UpdateUser(ctx, userID, types.UserUpdates{PasswordHash: &h})
}

// memRedis is an in-memory cache with failure injection for the two calls
// RevokeAllUserSessions makes (GetObject for the tracked list, Set for the
// "revoked" markers) and an evict helper simulating memory-pressure eviction.
type memRedis struct {
	*mockCache
	mu           sync.Mutex
	kv           map[string]string
	objects      map[string][]byte
	getObjectErr error
	setErr       error
}

func newMemRedis() *memRedis {
	return &memRedis{mockCache: &mockCache{}, kv: map[string]string{}, objects: map[string][]byte{}}
}

func (c *memRedis) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getObjectErr, c.setErr = err, err
}

func (c *memRedis) Get(_ context.Context, key string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kv[key], nil
}

func (c *memRedis) Set(_ context.Context, key, value string, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.setErr != nil {
		return c.setErr
	}
	c.kv[key] = value
	return nil
}

func (c *memRedis) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.kv, key)
	delete(c.objects, key)
	return nil
}

func (c *memRedis) GetObject(_ context.Context, key string, v interface{}) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.getObjectErr != nil {
		return c.getObjectErr
	}
	data, ok := c.objects[key]
	if !ok {
		return nil
	}
	return json.Unmarshal(data, v)
}

func (c *memRedis) SetObject(_ context.Context, key string, v interface{}, _ time.Duration) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.objects[key] = data
	return nil
}

func (c *memRedis) revokedMarkers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.kv {
		if v == "revoked" {
			n++
		}
	}
	return n
}

func (c *memRedis) trackedSessions(t *testing.T) []string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var entries []string
	if data, ok := c.objects["user-sessions:"+revUserID]; ok {
		require.NoError(t, json.Unmarshal(data, &entries))
	}
	return entries
}

func newRevocationSvc(t *testing.T) (*Service, *revocationDB, *memRedis) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := newRevocationDB(t)
	cache := newMemRedis()
	svc, err := New(testConfig(), testLogger(), db, cache)
	require.NoError(t, err)
	return svc, db, cache
}

func login(t *testing.T, svc *Service, password string) string {
	t.Helper()
	resp, err := svc.Login(context.Background(), types.LoginRequest{Email: revEmail, Password: password})
	require.NoError(t, err)
	return resp.Token
}

// authStatus runs one request through AuthMiddleware and returns the status.
func authStatus(t *testing.T, svc *Service, token string) int {
	t.Helper()
	router := gin.New()
	router.Use(svc.AuthMiddleware())
	router.GET("/secure", func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/secure", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

// --- password-reset handler collaborators ---

type resetTokenStore struct{ tok types.EmailToken }

func (s *resetTokenStore) CreateEmailToken(context.Context, *types.EmailToken) error { return nil }
func (s *resetTokenStore) GetEmailTokenByHash(context.Context, string) (*types.EmailToken, error) {
	t := s.tok
	return &t, nil
}
func (s *resetTokenStore) ConsumeEmailToken(context.Context, string) error { return nil }

type noopKeyInit struct{}

func (noopKeyInit) InitializeUserKeysServerKEK(context.Context, string, string) error { return nil }

type recordingResetLog struct {
	mu     sync.Mutex
	errors []string
}

func (l *recordingResetLog) Warn(string, ...any) {}
func (l *recordingResetLog) Error(msg string, _ error, _ ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, msg)
}

// resetPassword drives the real password-reset Confirm handler with the
// auth Service as its session revoker.
func resetPassword(t *testing.T, svc *Service, db *revocationDB, newPassword string, log *recordingResetLog) {
	t.Helper()
	store := &resetTokenStore{tok: types.EmailToken{
		ID: "tok-1", UserID: revUserID, Kind: "password_reset", ExpiresAt: time.Now().Add(10 * time.Minute),
	}}
	h := handlers.NewPasswordResetHandler(store, db, noopKeyInit{}, db, svc, nil, log)
	router := gin.New()
	router.POST("/confirm", h.Confirm)
	body := `{"token":"reset-token","newPassword":"` + newPassword + `"}`
	req := httptest.NewRequest(http.MethodPost, "/confirm", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// afterEpoch waits until the wall clock is past the revocation epoch's
// millisecond, so a "new session" login is unambiguously after the reset.
func afterEpoch() { time.Sleep(3 * time.Millisecond) }

// A password reset while the cache's GetObject and Set both fail still
// revokes the pre-reset token: no Redis marker is written, the durable
// epoch alone rejects it. A token issued after the reset still validates.
func TestPasswordReset_CacheFailing_PreResetTokenRejected(t *testing.T) {
	svc, db, cache := newRevocationSvc(t)
	stolen := login(t, svc, revPassword)
	require.Equal(t, http.StatusOK, authStatus(t, svc, stolen), "token must validate before the reset")

	cache.fail(errors.New("redis: connection refused"))
	log := &recordingResetLog{}
	resetPassword(t, svc, db, "new-password-456", log)

	assert.Zero(t, cache.revokedMarkers(), "the failing cache must hold no revocation markers")
	require.NotNil(t, db.snapshot().SessionsRevokedAt, "the durable epoch must be written")
	assert.Empty(t, log.errors, "an authoritative epoch write is not a revocation failure")
	assert.Equal(t, http.StatusUnauthorized, authStatus(t, svc, stolen),
		"a token issued before the reset must be rejected with no Redis markers")

	afterEpoch()
	fresh := login(t, svc, "new-password-456")
	assert.Equal(t, http.StatusOK, authStatus(t, svc, fresh), "a token issued after the reset must validate")
}

// 60 prior logins overflow the 50-entry tracking list (10 sessions have no
// Redis marker path at all); every one of the 60 is still rejected.
func TestRevokeAllUserSessions_SixtyLogins_AllRejected(t *testing.T) {
	svc, _, cache := newRevocationSvc(t)
	tokens := make([]string, 60)
	for i := range tokens {
		tokens[i] = login(t, svc, revPassword)
	}
	require.Len(t, cache.trackedSessions(t), 50, "the tracking list is capped; 10 sessions are untracked")

	require.NoError(t, svc.RevokeAllUserSessions(context.Background(), revUserID))

	for i, tok := range tokens {
		assert.Equal(t, http.StatusUnauthorized, authStatus(t, svc, tok), "login %d must be revoked", i)
	}

	afterEpoch()
	fresh := login(t, svc, revPassword)
	assert.Equal(t, http.StatusOK, authStatus(t, svc, fresh), "a login after the revocation must validate")
}

// Evicting both Redis markers (token:<hash> and token:<jti>) after the
// revocation does not re-validate the token.
func TestRevokeAllUserSessions_MarkersEvicted_StillRejected(t *testing.T) {
	svc, _, cache := newRevocationSvc(t)
	tok := login(t, svc, revPassword)
	require.Equal(t, http.StatusOK, authStatus(t, svc, tok), "warms the token-validation cache")

	require.NoError(t, svc.RevokeAllUserSessions(context.Background(), revUserID))
	hashKey := "token:" + pkgutil.HashString(tok)
	jtiKey := "token:" + utilities.ExtractJTI(tok)
	v1, _ := cache.Get(context.Background(), hashKey)
	v2, _ := cache.Get(context.Background(), jtiKey)
	require.Equal(t, "revoked", v1, "the fast-path hash marker is written on a healthy cache")
	require.Equal(t, "revoked", v2, "the fast-path jti marker is written on a healthy cache")

	require.NoError(t, cache.Delete(context.Background(), hashKey))
	require.NoError(t, cache.Delete(context.Background(), jtiKey))

	assert.Equal(t, http.StatusUnauthorized, authStatus(t, svc, tok),
		"evicting the Redis markers must not re-validate a revoked token")

	afterEpoch()
	fresh := login(t, svc, revPassword)
	assert.Equal(t, http.StatusOK, authStatus(t, svc, fresh))
}

// A failed durable epoch write is an error from RevokeAllUserSessions, and
// the password-reset handler logs it at Error and counts it.
func TestRevokeAllUserSessions_EpochWriteFails_ReturnsErrorAndResetAlerts(t *testing.T) {
	svc, db, _ := newRevocationSvc(t)
	db.updateErr = errors.New("pg: connection reset")

	err := svc.RevokeAllUserSessions(context.Background(), revUserID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pg: connection reset")

	before := promtestutil.ToFloat64(metrics.PasswordResetRevocationFailures())
	log := &recordingResetLog{}
	// The handler's own bcrypt update goes through the same failing
	// UpdateUser, so route it around the injected failure.
	store := &resetTokenStore{tok: types.EmailToken{
		ID: "tok-1", UserID: revUserID, Kind: "password_reset", ExpiresAt: time.Now().Add(10 * time.Minute),
	}}
	h := handlers.NewPasswordResetHandler(store, db, noopKeyInit{}, okPwUpdater{}, svc, nil, log)
	router := gin.New()
	router.POST("/confirm", h.Confirm)
	req := httptest.NewRequest(http.MethodPost, "/confirm", strings.NewReader(`{"token":"t","newPassword":"new-password-456"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	assert.Equal(t, before+1, promtestutil.ToFloat64(metrics.PasswordResetRevocationFailures()),
		"a failed revocation must increment the counter")
	require.Len(t, log.errors, 1)
	assert.Contains(t, log.errors[0], "session revocation failed")
}

type okPwUpdater struct{}

func (okPwUpdater) UpdatePasswordHash(context.Context, string, []byte) error { return nil }

func TestSessionRevokedByEpoch(t *testing.T) {
	svc, _, _ := newRevocationSvc(t)
	epoch := time.UnixMilli(1_700_000_000_500)
	user := &types.User{ID: revUserID, SessionsRevokedAt: &epoch}
	jwtWith := func(payload string) string {
		return "h." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".s"
	}

	assert.False(t, svc.sessionRevokedByEpoch(jwtWith(`{"iat_ms":1700000000501}`), user), "issued after the epoch")
	assert.True(t, svc.sessionRevokedByEpoch(jwtWith(`{"iat_ms":1700000000500}`), user), "issued in the epoch's millisecond")
	assert.True(t, svc.sessionRevokedByEpoch(jwtWith(`{"iat_ms":1700000000499}`), user), "issued before the epoch")
	assert.True(t, svc.sessionRevokedByEpoch(jwtWith(`{"iat":1700000000}`), user),
		"a legacy token from the epoch's second rounds down to rejection")
	assert.True(t, svc.sessionRevokedByEpoch(jwtWith(`{"sub":"u"}`), user), "unknown issue time fails closed")
	assert.False(t, svc.sessionRevokedByEpoch("lsp_someapikey", user), "API keys are not sessions")
	assert.False(t, svc.sessionRevokedByEpoch(jwtWith(`{"iat_ms":1}`), &types.User{ID: revUserID}), "no epoch, nothing revoked")
}

// OptionalAuthMiddleware treats a revoked session as anonymous. The cache
// fails during the revocation so no Redis marker exists: only the epoch
// can reject the token.
func TestOptionalAuthMiddleware_RevokedSession_TreatedAsAnon(t *testing.T) {
	svc, _, cache := newRevocationSvc(t)
	tok := login(t, svc, revPassword)
	cache.fail(errors.New("redis: connection refused"))
	require.NoError(t, svc.RevokeAllUserSessions(context.Background(), revUserID))
	require.Zero(t, cache.revokedMarkers())

	router := gin.New()
	router.Use(svc.OptionalAuthMiddleware())
	var userID string
	router.GET("/opt", func(c *gin.Context) {
		userID = c.GetString("userID")
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/opt", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, userID, "a revoked session must not be authenticated")
}
