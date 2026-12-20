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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	require.Contains(t, rec.Header().Get("Retry-After"), "")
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

// TestSessionsNew_NotReadyRefuses503 — the resolve-failure shape (the
// workspace not ready: Phase != Active or PodIP empty): the resolve
// writes its own 503 (the Retry-After posture), the route returns
// WITHOUT running EnsureSession — never a second JSON body appended to
// the committed error (the round-4 reviewer's double-write finding).
func TestSessionsNew_NotReadyRefuses503(t *testing.T) {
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
	// The NOT-READY workspace: Phase Creating, PodIP empty — the resolve's
	// own 503 shape (the not-ready state was the storm's own precondition).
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

	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+wsID+"/sessions/new", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	// One clean 503 — the resolve's own failure shape (the not-ready
	// workspace was the storm's own precondition: the gateway's truth
	// plane was blind exactly because the workspace was not ready).
	require.Equal(t, http.StatusServiceUnavailable, rec.Code,
		"the not-ready workspace's resolve failure surfaces as one clean 503")
	// EnsureSession NEVER ran: the resolve's refusal gates the creation.
	ws.AssertNotCalled(t, "EnsureSession", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	// One JSON body — never a second appended to the committed error.
	body := rec.Body.String()
	require.Equal(t, 1, strings.Count(body, "{"), "exactly one JSON body — never a garbled concatenation")
}
