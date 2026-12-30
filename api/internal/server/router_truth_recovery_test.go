// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

// router_truth_recovery_test.go — the truth-plane recovery headers'
// born-red pins (the 2026-12-20 storm's owner directive: taking time to
// recover is fine, SILENCE is not). The sessions list's additive
// response headers carry the workspace's recovery state — the boot
// re-derivation's backlog (the fresh UNKNOWN presence rows) means the
// session badges are syncing and the user must SEE that. The three
// shapes:
//
//	fresh    the fresh UNKNOWN presence rows exist → Recovering: true +
//	         the count (the storm's signature — born-RED against the
//	         pre-fix shape, which served no headers at all: the blindness
//	         ran six hours unnoticed).
//	zero     no fresh unknown rows → Recovering: false (the steady state,
//	         never a stale true).
//	error    the probe's query fails → NO headers + the loud log (the
//	         silent-degradation class — the storm ran six hours on a log
//	         line nothing read; the probe's own failure must never add a
//	         silent branch).

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func truthRecoveryRouter(t *testing.T, wsID string, dbSvc *database.Service) (*gin.Engine, *mockServices) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)

	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	ws := &imocks.MockWorkspaceService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	met.On("IncrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	met.On("DecrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	ws.On("ResolveWorkspace", mock.Anything, wsID).
		Return(&types.WorkspaceMetadata{ID: wsID, UserID: "test-user"}, nil).Maybe()
	ws.On("CheckOwnership", mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		if c.GetHeader("Authorization") == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		c.Set("userID", "test-user")
		c.Next()
	}))
	auth.On("GetUserID", mock.Anything).Return("test-user")

	k8sMock := k8smocks.NewMockKubernetesClient()
	k8sMock.On("LlmsafespacesV1").Return(nil, nil).Maybe()
	k8sMock.On("Clientset").Return(k8sfake.NewSimpleClientset()).Maybe()

	proxyHandler, err := handlers.NewProxyHandler(k8sMock, log, "default", nil, &nullTestAdapter{})
	require.NoError(t, err)
	ws.On("ListWorkspaceSessions", mock.Anything, "test-user", wsID).Return([]types.SessionListItem{
		{ID: "ses_live", InternalID: "ses_live", Title: "Live"},
	}, nil).Maybe()

	svc := &mockServices{auth: auth, metrics: met, workspace: ws, databaseConcrete: dbSvc}
	return NewRouter(svc, log, proxyHandler, RouterConfig{Debug: false}), svc
}

func truthRecoveryGet(t *testing.T, router *gin.Engine, wsID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/"+wsID+"/sessions", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestWorkspaceSessionsList_TruthRecoveryHeaders(t *testing.T) {
	h := testharness.New(t)
	pool := h.Pool()
	ctx := h.NewContext()
	wsID := uuid.NewString()
	_, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`, "test-user", "test-user@example.com")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, 'default', now(), now())`, wsID, "test-user", "ws-truthrec")
	require.NoError(t, err)

	dbSvc := &database.Service{DB: h.SQLDB()}

	// SHAPE 1 — the fresh unknown flood: Recovering true + the count.
	_, err = pool.Exec(ctx, `
		INSERT INTO session_presence (session_id, workspace_id, state, state_since, published_at)
		VALUES ($1::uuid, $2::uuid, 'unknown', now(), now()), ($3::uuid, $2::uuid, 'unknown', now(), now())`,
		uuid.NewString(), wsID, uuid.NewString())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM session_presence WHERE workspace_id=$1::uuid`, wsID)
	})

	router, _ := truthRecoveryRouter(t, wsID, dbSvc)
	rec := truthRecoveryGet(t, router, wsID)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "true", rec.Header().Get("X-Workspace-Truth-Recovering"),
		"born-red: the pre-fix shape served NO headers — the blindness ran six hours unnoticed")
	require.Equal(t, "2", rec.Header().Get("X-Workspace-Truth-Unknown-Fresh"),
		"the drain's remaining count rides the header (the operator's and the UI's number)")

	// SHAPE 2 — the steady state: no fresh unknown rows → Recovering false.
	_, err = pool.Exec(ctx, `DELETE FROM session_presence WHERE workspace_id=$1::uuid`, wsID)
	require.NoError(t, err)
	rec = truthRecoveryGet(t, router, wsID)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "false", rec.Header().Get("X-Workspace-Truth-Recovering"),
		"the steady state is never a stale recovering")
	require.Empty(t, rec.Header().Get("X-Workspace-Truth-Unknown-Fresh"))
}

// TestWorkspaceSessionsList_TruthRecoveryProbeFailureIsLoud — the silent
// path is the storm's own class: the probe's failure must never add a
// silent branch. The database handle is CLOSED (the query errors): the
// headers omit (the handler cannot know the state) and the log carries
// the failure (the pinned warning word).
// captureHandler captures the default slog records — the loudness pin's
// instrument (a log nothing asserts is the storm's class).
type captureHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r)
	return nil
}
func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(name string) slog.Handler       { return h }

func TestWorkspaceSessionsList_TruthRecoveryProbeFailureIsLoud(t *testing.T) {
	h := testharness.New(t)
	pool := h.Pool()
	ctx := h.NewContext()
	wsID := uuid.NewString()
	_, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`, "test-user", "test-user@example.com")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, 'default', now(), now())`, wsID, "test-user", "ws-truthrec-err")
	require.NoError(t, err)

	dbSvc := &database.Service{DB: h.SQLDB()}
	require.NoError(t, dbSvc.DB.Close()) // the probe's query will fail

	// The LOUDNESS pin: the default slog swapped for the capture —
	// deleting the router's slog.Warn still passes the header asserts;
	// THIS assert is the one that catches the silent branch.
	capture := &captureHandler{}
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	router, _ := truthRecoveryRouter(t, wsID, dbSvc)
	rec := truthRecoveryGet(t, router, wsID)
	require.Equal(t, http.StatusOK, rec.Code, "the list itself still serves (the telemetry failure never fails the snapshot)")
	require.Empty(t, rec.Header().Get("X-Workspace-Truth-Recovering"),
		"the failed probe omits the headers — never a fabricated state")
	require.Empty(t, rec.Header().Get("X-Workspace-Truth-Unknown-Fresh"))
	capture.mu.Lock()
	loud := len(capture.records) > 0
	capture.mu.Unlock()
	require.True(t, loud,
		"born-red: deleting the router's slog.Warn leaves the probe's failure silent — the storm's own class")
}

// TestWorkspaceSessionsList_TruthRecoveryIsABoundedWindow — the
// 2026-12-29 owner report (tsk-windy-magnet-pearls): workspace 091fa3f6
// showed "recovering from a fault … (1 remaining)" for a DAY because
// agentd re-published ONE >2000-message session as unknown every ~60s
// and the probe counted any freshly-PUBLISHED unknown row. Recovery is a
// re-derivation window, never a steady state (the #1686 principle):
//
//	long-lived  one unknown row re-published NOW whose unknown state
//	            began an hour ago → Recovering false (born-RED against
//	            the published_at-only probe: it served true forever).
//	boot        a fresh boot backlog (unknown since a minute ago) →
//	            Recovering true + the count; the long-lived row is NOT
//	            in the count.
//	expired     the backlog's window ends → Recovering false.
func TestWorkspaceSessionsList_TruthRecoveryIsABoundedWindow(t *testing.T) {
	h := testharness.New(t)
	pool := h.Pool()
	ctx := h.NewContext()
	wsID := uuid.NewString()
	_, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`, "test-user", "test-user@example.com")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, 'default', now(), now())`, wsID, "test-user", "ws-truthrec-window")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM session_presence WHERE workspace_id=$1::uuid`, wsID)
	})
	dbSvc := &database.Service{DB: h.SQLDB()}
	router, _ := truthRecoveryRouter(t, wsID, dbSvc)

	// LONG-LIVED: one unknown row, re-published just now, unknown for an hour.
	stuck := uuid.NewString()
	_, err = pool.Exec(ctx, `
		INSERT INTO session_presence (session_id, workspace_id, state, state_since, published_at)
		VALUES ($1::uuid, $2::uuid, 'unknown', now() - interval '1 hour', now())`, stuck, wsID)
	require.NoError(t, err)
	rec := truthRecoveryGet(t, router, wsID)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "false", rec.Header().Get("X-Workspace-Truth-Recovering"),
		"born-red: a single long-lived unknown row is that session's own syncing badge — never a permanent workspace fault banner")
	require.Empty(t, rec.Header().Get("X-Workspace-Truth-Unknown-Fresh"))

	// BOOT: a fresh re-derivation backlog (two rows unknown since a minute ago).
	_, err = pool.Exec(ctx, `
		INSERT INTO session_presence (session_id, workspace_id, state, state_since, published_at)
		VALUES ($1::uuid, $3::uuid, 'unknown', now() - interval '1 minute', now()),
		       ($2::uuid, $3::uuid, 'unknown', now() - interval '1 minute', now())`,
		uuid.NewString(), uuid.NewString(), wsID)
	require.NoError(t, err)
	rec = truthRecoveryGet(t, router, wsID)
	require.Equal(t, "true", rec.Header().Get("X-Workspace-Truth-Recovering"), "a fresh boot backlog IS recovery")
	require.Equal(t, "2", rec.Header().Get("X-Workspace-Truth-Unknown-Fresh"),
		"the count is the backlog inside its window — the long-lived row is not in it")

	// EXPIRED: the backlog's window ends (unknown since past the window).
	_, err = pool.Exec(ctx, `UPDATE session_presence SET state_since = now() - $2::interval
		WHERE workspace_id=$1::uuid`, wsID, (truthRecoveryWindow + time.Minute).String())
	require.NoError(t, err)
	rec = truthRecoveryGet(t, router, wsID)
	require.Equal(t, "false", rec.Header().Get("X-Workspace-Truth-Recovering"),
		"past the bounded window the banner ends — never a permanent line (#1686)")
}
