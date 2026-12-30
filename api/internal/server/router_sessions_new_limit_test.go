// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

// router_sessions_new_limit_test.go — the MaxActiveSessions
// enforcement's born-red pin (the 2026-12-20 storm's owner directive:
// the platform config is CONTRACT, not decoration). The workspace's
// MaxActiveSessions was enforced by the proxy's write-op checks since
// Epic 13 — the CREATION path never checked: the workspace accumulated
// 993 sessions (the unknown-flood's own precondition; the truth-plane
// drain's own backlog). The sessions/new route now counts the creation
// against the SAME active set the writes enforce: at cap → the loud 429
// with Retry-After, EnsureSession never called. Born-RED: the pre-fix
// shape creates past the cap (the 993's own shape).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"

	"github.com/gin-gonic/gin"
	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func sessionsNewLimitFixture(t *testing.T, wsID string, maxSessions int32, active []string) (*gin.Engine, *imocks.MockWorkspaceService) {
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
	ws.On("EnsureSession", mock.Anything, "test-user", wsID, mock.Anything).
		Return(&types.EnsureSessionResponse{WorkspaceID: wsID, SessionID: "ses-new"}, nil).Maybe()
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		if c.GetHeader("Authorization") == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		c.Set("userID", "test-user")
		c.Next()
	}))
	auth.On("GetUserID", mock.Anything).Return("test-user")

	// The K8s mock chain: LlmsafespacesV1 → Workspaces → Get returns the
	// workspace CRD with MaxActiveSessions — the resolve's contract.
	k8sMock := k8smocks.NewMockKubernetesClient()
	llmMock := k8smocks.NewMockLLMSafespacesV1Interface()
	wsInterface := k8smocks.NewMockWorkspaceInterface()
	k8sMock.On("LlmsafespacesV1").Return(llmMock, nil).Maybe()
	k8sMock.On("Clientset").Return(k8sfake.NewSimpleClientset()).Maybe()
	llmMock.On("Workspaces", "default").Return(wsInterface)
	wsInterface.On("Get", mock.Anything, wsID, mock.Anything).Return(&v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: wsID, Namespace: "default"},
		Spec:       v1.WorkspaceSpec{MaxActiveSessions: maxSessions},
		Status: v1.WorkspaceStatus{
			Phase: v1.WorkspacePhaseActive,
			PodIP: "10.0.0.1",
		},
	}, nil).Maybe()

	proxyHandler, err := handlers.NewProxyHandler(k8sMock, log, "default", nil, &nullTestAdapter{})
	require.NoError(t, err)
	proxyHandler.SetCachedPasswordForTest(wsID, "test-pw")
	// The active set seeded: the writes' own shape (the sessions the
	// proxy's write-op checks count).
	proxyHandler.SetActiveSessionsForTest(wsID, active)

	svc := &mockServices{auth: auth, metrics: met, workspace: ws}
	router := NewRouter(svc, log, proxyHandler, RouterConfig{Debug: false})
	return router, ws
}

func sessionsNewPost(t *testing.T, router *gin.Engine, wsID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+wsID+"/sessions/new", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// The at-cap shape: the workspace's active set at MaxActiveSessions —
// the creation refuses with the loud 429 (the Retry-After + the config's
// echo) and EnsureSession NEVER runs (the creation is the enforcement's
// missing leg — the storm's 993 accumulated through it).
func TestSessionsNew_MaxActiveSessions_AtCapRefuses429(t *testing.T) {
	wsID := "ws-limit-cap"
	router, ws := sessionsNewLimitFixture(t, wsID, 2, []string{"sess-1", "sess-2"})

	rec := sessionsNewPost(t, router, wsID)
	require.Equal(t, http.StatusTooManyRequests, rec.Code,
		"born-red: the pre-fix shape created past the cap (the storm's 993-session workspace)")
	require.Contains(t, rec.Body.String(), "max active sessions reached")
	assert.NotEmpty(t, rec.Header().Get("Retry-After"), "the 429 carries Retry-After (the #782 posture)")
	// EnsureSession NEVER ran: the creation is the enforcement's gate.
	ws.AssertNotCalled(t, "EnsureSession", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

// The under-cap shape: the active set below the limit — the creation
// proceeds (the config's headroom is real, not a blanket refusal).
func TestSessionsNew_MaxActiveSessions_UnderCapProceeds(t *testing.T) {
	wsID := "ws-limit-under"
	router, ws := sessionsNewLimitFixture(t, wsID, 3, []string{"sess-1", "sess-2"})

	rec := sessionsNewPost(t, router, wsID)
	require.Equal(t, http.StatusOK, rec.Code, "under the cap the creation proceeds")
	ws.AssertCalled(t, "EnsureSession", mock.Anything, "test-user", wsID, mock.Anything)
}

// TestSessionsNew_CreationDoesNotLeakConnectionSlots — the round-4
// review's leak finding's regression pin: the creation path's resolve
// ACQUIRES a connection slot (the adapter crosscutting's discipline) —
// the pre-fix route never released: after maxConnectionsPerWorkspace
// creations (success OR refusal) the workspace's adapter routes 429
// with "connection limit reached" until API restart, and the cap check
// itself became unreachable (the resolve failed first). The fix
// releases on every exit: the adapter routes resolve forever.
func TestSessionsNew_CreationDoesNotLeakConnectionSlots(t *testing.T) {
	wsID := "ws-limit-leak"
	router, _ := sessionsNewLimitFixture(t, wsID, 2, []string{"sess-1", "sess-2"})

	// The at-cap creations: the cap 10 + 1 — each 429s, each's resolve
	// acquires and releases (the leak's shape: ten acquisitions, zero
	// releases, the adapter routes bricked).
	for i := 0; i < 11; i++ {
		rec := sessionsNewPost(t, router, wsID)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
	}

	// The adapter route STILL resolves: NOT the connection-limit 429 —
	// the slots released, the workspace's chat/completions/events flow.
	rec := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/"+wsID+"/sessions/sess-1", nil)
	rec.Header.Set("Authorization", "Bearer token")
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, rec)
	require.NotContains(t, rec2.Body.String(), "connection limit reached",
		"the creation path's resolve leak would brick the workspace's adapter routes at the connection cap — the born-red shape")
}

// SUPERSEDED by #2446 (router_sessions_new_readybind_test.go): the
// not-ready 503 was the lost-choice defect — on a parked-unbound
// workspace (no pod until the first-session bind) it is a
// retry-forever trap, because the gated call's own bind is the ONLY
// thing that can make the workspace ready. The not-ready arm now
// reaches EnsureSession (bind, then the service's wait); the cap
// still refuses 429 on the same tracked set. The ready-path shapes
// above are unchanged.

// totalCapIndex is the partial session-index fake: ONLY CountTopLevelSessions
// is answered (the total-cap gate's own seam) — any other call would hit
// the nil-embedded interface and panic, so a wired-but-wrong path fails
// loud instead of passing vacuously.
type totalCapIndex struct {
	interfaces.SessionIndexService
	count int
	err   error
}

func (t *totalCapIndex) CountTopLevelSessions(_ context.Context, _ string) (int, error) {
	return t.count, t.err
}

// ListByWorkspace answers the S2 gate pass with an empty index (the
// pass's fast path): the cap here is not ghost-filled, so the pass
// frees nothing and the refusal stands.
func (t *totalCapIndex) ListByWorkspace(_ context.Context, _ string) ([]types.SessionListItem, error) {
	return nil, nil
}

// CleanTombstoned answers the gate pass's S4 hard-clean: nothing tombstoned.
func (t *totalCapIndex) CleanTombstoned(_ context.Context, _ string) (int64, error) {
	return 0, nil
}

// TestSessionsNew_TopLevelQuota_CountsArchived — the owner's
// 2026-12-21 ruling: the workspace's TOP-LEVEL session count (the
// children/workers ride their own caps) — active AND archived counted —
// refuses creation at 75. The active gate bounds concurrency (0 active
// here — everything archived); the TOP-LEVEL quota bounds
// accumulation: 75 durable top-level rows (400 archived among them in
// the real fleet — the count is the COUNT) refuse a new creation with
// the archived-counts message. Born-RED against the quota gate's
// absence (the request proceeds to EnsureSession — the accumulation
// that blinded the 1091-session workspace's presence plane would
// return through the front door).
func TestSessionsNew_TopLevelQuota_CountsArchived(t *testing.T) {
	wsID := "ws-total-cap"
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)

	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	ws := &imocks.MockWorkspaceService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	ws.On("ResolveWorkspace", mock.Anything, wsID).
		Return(&types.WorkspaceMetadata{ID: wsID, UserID: "test-user"}, nil).Maybe()
	ws.On("CheckOwnership", mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	ws.On("EnsureSession", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&types.EnsureSessionResponse{WorkspaceID: wsID, WorkspacePhase: "Active", SessionID: "ses-x"}, nil).Maybe()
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
	llmMock := k8smocks.NewMockLLMSafespacesV1Interface()
	wsInterface := k8smocks.NewMockWorkspaceInterface()
	k8sMock.On("LlmsafespacesV1").Return(llmMock, nil).Maybe()
	k8sMock.On("Clientset").Return(k8sfake.NewSimpleClientset()).Maybe()
	llmMock.On("Workspaces", "default").Return(wsInterface)
	// The READY workspace (the total gate fires on ready ones — the
	// born-unbound pass-through owns the not-ready shape).
	wsInterface.On("Get", mock.Anything, wsID, mock.Anything).Return(&v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: wsID, Namespace: "default"},
		Spec:       v1.WorkspaceSpec{MaxActiveSessions: 5},
		Status: v1.WorkspaceStatus{
			Phase: v1.WorkspacePhaseActive,
			PodIP: "10.0.0.1",
		},
	}, nil).Maybe()

	proxyHandler, err := handlers.NewProxyHandler(k8sMock, log, "default", nil, &nullTestAdapter{})
	require.NoError(t, err)
	// The durable count AT the cap: 512 rows, 400 of them archived (the
	// count is the COUNT — the archived rows' inclusion is the query's
	// WHERE, pinned PG-side in CountSessionIndex's integration test).
	proxyHandler.SetSessionIndex(&totalCapIndex{count: proxyHandler.DefaultMaxTopLevelSessions()})

	svc := &mockServices{auth: auth, metrics: met, workspace: ws}
	router := NewRouter(svc, log, proxyHandler, RouterConfig{Debug: false})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+wsID+"/sessions/new", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusTooManyRequests, rec.Code,
		"the top-level quota refuses creation with archived rows counted: %s", rec.Body.String())
	require.Contains(t, rec.Body.String(), "max top-level sessions reached",
		"the refusal names the TOP-LEVEL quota (archived included — the owner's ruling)")
	require.Contains(t, rec.Body.String(), "delete sessions to make room",
		"the refusal carries the freeing lever (archiving does NOT free capacity)")
	// EnsureSession never ran: the total gate gates the creation.
	ws.AssertNotCalled(t, "EnsureSession", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

// capturingLogger is the Warn-capturing logger (the count-error
// surfacing pin's instrument — a warn nothing asserts is the storm's
// class).
type capturingLogger struct {
	inner pkginterfaces.LoggerInterface
	mu    sync.Mutex
	warns []string
}

func (c *capturingLogger) Debug(msg string, kv ...interface{}) { c.inner.Debug(msg, kv...) }
func (c *capturingLogger) Info(msg string, kv ...interface{})  { c.inner.Info(msg, kv...) }
func (c *capturingLogger) Warn(msg string, kv ...interface{}) {
	c.mu.Lock()
	c.warns = append(c.warns, msg)
	c.mu.Unlock()
	c.inner.Warn(msg, kv...)
}
func (c *capturingLogger) Error(msg string, err error, kv ...interface{}) {
	c.inner.Error(msg, err, kv...)
}
func (c *capturingLogger) Fatal(msg string, err error, kv ...interface{}) {
	c.inner.Fatal(msg, err, kv...)
}
func (c *capturingLogger) With(kv ...interface{}) pkginterfaces.LoggerInterface {
	return c
}
func (c *capturingLogger) Sync() error { return nil }

// TestSessionsNew_TotalCap_CountErrorSurfaces — rule 3 (never swallow):
// a DB error on the total-cap's count DISABLES the accumulation gate
// for that request (the total is unreadable — the request proceeds),
// and the warn MUST surface (the blind-window's marker — the operator
// sees the gate went blind instead of silently losing the cap).
// Born-RED against the silent-skip arm (the countErr == nil guard).
func TestSessionsNew_TopLevelQuota_CountErrorSurfaces(t *testing.T) {
	wsID := "ws-count-err"
	gin.SetMode(gin.TestMode)
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)
	capture := &capturingLogger{inner: log}

	auth := &imocks.MockAuthMiddlewareService{}
	met := &imocks.MockMetricsService{}
	ws := &imocks.MockWorkspaceService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	ws.On("ResolveWorkspace", mock.Anything, wsID).
		Return(&types.WorkspaceMetadata{ID: wsID, UserID: "test-user"}, nil).Maybe()
	ws.On("CheckOwnership", mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	ws.On("EnsureSession", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&types.EnsureSessionResponse{WorkspaceID: wsID, WorkspacePhase: "Active", SessionID: "ses-x"}, nil).Maybe()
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
	llmMock := k8smocks.NewMockLLMSafespacesV1Interface()
	wsInterface := k8smocks.NewMockWorkspaceInterface()
	k8sMock.On("LlmsafespacesV1").Return(llmMock, nil).Maybe()
	k8sMock.On("Clientset").Return(k8sfake.NewSimpleClientset()).Maybe()
	llmMock.On("Workspaces", "default").Return(wsInterface)
	wsInterface.On("Get", mock.Anything, wsID, mock.Anything).Return(&v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: wsID, Namespace: "default"},
		Spec:       v1.WorkspaceSpec{MaxActiveSessions: 5},
		Status: v1.WorkspaceStatus{
			Phase: v1.WorkspacePhaseActive,
			PodIP: "10.0.0.1",
		},
	}, nil).Maybe()

	proxyHandler, err := handlers.NewProxyHandler(k8sMock, capture, "default", nil, &nullTestAdapter{})
	require.NoError(t, err)
	// The count ERRORS (the DB instability shape): the gate is blind —
	// the request proceeds, the warn surfaces.
	proxyHandler.SetSessionIndex(&totalCapIndex{count: 0, err: assert.AnError})

	svc := &mockServices{auth: auth, metrics: met, workspace: ws}
	router := NewRouter(svc, log, proxyHandler, RouterConfig{Debug: false})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+wsID+"/sessions/new", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	// The request proceeds (the blind arm) — never a fabricated 429.
	require.Equal(t, http.StatusOK, rec.Code,
		"the count error proceeds to EnsureSession (the blind arm, no fabricated refusal): %s", rec.Body.String())
	// The warn SURFACED: the operator sees the gate went blind.
	capture.mu.Lock()
	surfaced := false
	for _, w := range capture.warns {
		if strings.Contains(w, "the top-level quota count failed") {
			surfaced = true
		}
	}
	capture.mu.Unlock()
	require.True(t, surfaced,
		"the count error's warn surfaces — a silently disabled gate is the exact shape the ruling forbids")
}
