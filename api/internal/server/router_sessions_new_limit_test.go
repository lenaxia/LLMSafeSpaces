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
	"testing"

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

// TestSessionsNew_BornUnbound_BindFlowReachesEnsureSession — the
// 2026-12-21 live deadlock's regression pin (the operator's own new
// workspace): a BORN-UNBOUND workspace (Phase Creating, PodIP empty, no
// pod — the controller parks it until the bind) MUST pass the creation
// gate through to EnsureSession's bind-once flow: the gate's adapter
// resolve demanded readiness, the 503 fired before the bind's spec
// write, the controller never saw a harness, the pod never existed —
// the picker's submit 503'd forever (the request in the api log:
// {"harness":"pi"} → 503 workspace not ready, harness:"" on the CRD).
// The gate resolves the CRD LENIENTLY now: a pod-less workspace has
// zero active sessions — the check passes and the boot wait belongs to
// EnsureSession's waitForWorkspaceActive. Born-RED against the
// resolve-first refusal (the bind never ran; EnsureSession never
// called).
//
// The not-ready 503 for a BOUND workspace still exists — it comes from
// EnsureSession's waitForWorkspaceActive (the pod is booting), which
// is the correct posture: the bind landed, the client retries.
func TestSessionsNew_BornUnbound_BindFlowReachesEnsureSession(t *testing.T) {
	wsID := "ws-limit-notready"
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
	// The bind-once flow REACHED: EnsureSession runs with the picker's
	// harness (the bind's spec write is its job) and succeeds.
	ws.On("EnsureSession", mock.Anything, "test-user", wsID, "pi").
		Return(&types.EnsureSessionResponse{WorkspaceID: wsID, WorkspacePhase: "Creating", SessionID: "ses-bound"}, nil).Once()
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
	// The BORN-UNBOUND workspace: Phase Creating, PodIP empty — the
	// controller's parked shape (no pod exists; the bind releases it).
	wsInterface.On("Get", mock.Anything, wsID, mock.Anything).Return(&v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: wsID, Namespace: "default"},
		Spec:       v1.WorkspaceSpec{MaxActiveSessions: 2},
		Status: v1.WorkspaceStatus{
			Phase: v1.WorkspacePhaseCreating,
			PodIP: "",
		},
	}, nil).Maybe()

	proxyHandler, err := handlers.NewProxyHandler(k8sMock, log, "default", nil, &nullTestAdapter{})
	require.NoError(t, err)

	svc := &mockServices{auth: auth, metrics: met, workspace: ws}
	router := NewRouter(svc, log, proxyHandler, RouterConfig{Debug: false})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+wsID+"/sessions/new",
		strings.NewReader(`{"harness":"pi"}`))
	req.Header.Set("Authorization", "Bearer token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	// The bind flow RAN: 200 from EnsureSession (the mock's response —
	// the real service binds and waits for Active). Born-RED against
	// the gate's old resolve-first 503 (the bind never ran).
	require.Equal(t, http.StatusOK, rec.Code,
		"the born-unbound workspace passes the gate through to the bind-once flow: %s", rec.Body.String())
	ws.AssertCalled(t, "EnsureSession", mock.Anything, "test-user", wsID, "pi")
}

// totalCapIndex is the partial session-index fake: ONLY CountByWorkspace
// is answered (the total-cap gate's own seam) — any other call would hit
// the nil-embedded interface and panic, so a wired-but-wrong path fails
// loud instead of passing vacuously.
type totalCapIndex struct {
	interfaces.SessionIndexService
	count int
}

func (t *totalCapIndex) CountByWorkspace(_ context.Context, _ string) (int, error) {
	return t.count, nil
}

// TestSessionsNew_TotalCap_CountsArchived — the owner's 2026-12-21
// ruling: the workspace's durable session count — archived INCLUDED —
// refuses creation at the hard cap. The active gate bounds concurrency
// (0 active here — everything archived); the TOTAL gate bounds
// accumulation: 512 durable rows (400 of them archived) refuse a new
// creation with the archived-counts message. Born-RED against the
// total gate's absence (the request proceeds to EnsureSession — the
// accumulation that blinded the 1091-session workspace's presence
// plane would return through the front door).
func TestSessionsNew_TotalCap_CountsArchived(t *testing.T) {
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
	// WHERE, pinned PG-side in CountSessionIndex's test).
	proxyHandler.SetSessionIndex(&totalCapIndex{count: proxyHandler.DefaultMaxTotalSessions()})

	svc := &mockServices{auth: auth, metrics: met, workspace: ws}
	router := NewRouter(svc, log, proxyHandler, RouterConfig{Debug: false})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+wsID+"/sessions/new", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusTooManyRequests, rec.Code,
		"the hard total cap refuses creation with archived rows counted: %s", rec.Body.String())
	require.Contains(t, rec.Body.String(), "max total sessions reached",
		"the refusal names the TOTAL cap (archived included — the owner's ruling)")
	require.Contains(t, rec.Body.String(), "delete sessions to make room",
		"the refusal carries the freeing lever (archiving does NOT free capacity)")
	// EnsureSession never ran: the total gate gates the creation.
	ws.AssertNotCalled(t, "EnsureSession", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}
