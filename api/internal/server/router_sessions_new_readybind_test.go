// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

// router_sessions_new_readybind_test.go — #2446's bind-once harness
// picker pins at the sessions/new creation gate.
//
// The defect: the gate's not-ready arm wrote the adapter resolve's
// 503 {"error":"workspace not ready"} and returned BEFORE EnsureSession
// ran. On a parked-unbound workspace (phase Creating, no pod — the
// controller parks until the first-session bind) that is a
// retry-forever trap: the ONLY thing that can make the workspace ready
// is the gated call's own bind (the service's resolveSessionHarness
// writes spec.harness — the parked-unbound record holds the chosen
// harness — which releases Creating to build the pod; EnsureSession
// then waits for Active itself). The picker's choice never reached the
// bind: lost, and the workspace stayed stuck unbound.
//
// The corrected contract: the gate enforces MaxActiveSessions on the
// SAME active set regardless of phase, and a not-ready workspace
// REACHES EnsureSession — the bind lands, the service waits. Born-RED
// per #2416: the lost-choice pins redden on the pre-fix tree (the 503
// skips the bind; the at-cap 429 never fires on a not-ready workspace).

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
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

// sessionsNewReadyBindFixture is the limit fixture with the workspace's
// STATUS as the parameter: the not-ready shapes are the parked-unbound
// workspace's own (Phase Creating, PodIP empty — no pod until the bind).
func sessionsNewReadyBindFixture(t *testing.T, wsID string, status v1.WorkspaceStatus, maxSessions int32, active []string) (*gin.Engine, *imocks.MockWorkspaceService) {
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

	k8sMock := k8smocks.NewMockKubernetesClient()
	llmMock := k8smocks.NewMockLLMSafespacesV1Interface()
	wsInterface := k8smocks.NewMockWorkspaceInterface()
	k8sMock.On("LlmsafespacesV1").Return(llmMock, nil).Maybe()
	k8sMock.On("Clientset").Return(k8sfake.NewSimpleClientset()).Maybe()
	llmMock.On("Workspaces", "default").Return(wsInterface)
	wsInterface.On("Get", mock.Anything, wsID, mock.Anything).Return(&v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{
			Name:        wsID,
			Namespace:   "default",
			Annotations: map[string]string{v1.AnnotationHarnessUnbound: "true"},
		},
		Spec:   v1.WorkspaceSpec{MaxActiveSessions: maxSessions},
		Status: status,
	}, nil).Maybe()

	proxyHandler, err := handlers.NewProxyHandler(k8sMock, log, "default", nil, &nullTestAdapter{})
	require.NoError(t, err)
	// The active set seeded: the SAME set the write-op checks count —
	// the cap's one definition of "active" regardless of phase.
	proxyHandler.SetActiveSessionsForTest(wsID, active)

	svc := &mockServices{auth: auth, metrics: met, workspace: ws}
	router := NewRouter(svc, log, proxyHandler, RouterConfig{Debug: false})
	return router, ws
}

func sessionsNewPostBody(t *testing.T, router *gin.Engine, wsID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+wsID+"/sessions/new", bytes.NewReader([]byte(body)))
	req.Header.Set("Authorization", "Bearer token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// parkedUnboundStatus is the defect's own precondition: phase Creating,
// no pod — the controller parks the workspace until the first-session
// bind, and NOTHING else can move it to Active.
func parkedUnboundStatus() v1.WorkspaceStatus {
	return v1.WorkspaceStatus{Phase: v1.WorkspacePhaseCreating, PodIP: ""}
}

// TestSessionsNew_NotReadyBindProceeds_CreatingCarriesTheHarness — THE
// lost-choice pin (#2446 born-red). The picker's submit on a
// parked-unbound workspace carries the chosen harness: the gate must
// let the creation REACH EnsureSession (the bind's spec write is what
// releases Creating), never a bare 503 with the bind skipped. Pre-fix
// this reddened: 503 "workspace not ready", EnsureSession never called,
// the choice lost, the workspace stuck unbound.
func TestSessionsNew_NotReadyBindProceeds_CreatingCarriesTheHarness(t *testing.T) {
	wsID := "ws-readybind-pi"
	router, ws := sessionsNewReadyBindFixture(t, wsID, parkedUnboundStatus(), 2, nil)

	rec := sessionsNewPostBody(t, router, wsID, `{"harness":"pi"}`)

	require.Equal(t, http.StatusOK, rec.Code,
		"the parked-unbound workspace's bind-carrying creation reaches EnsureSession — the 503 not-ready refusal was the lost-choice defect")
	ws.AssertCalled(t, "EnsureSession", mock.Anything, "test-user", wsID, "pi")
	// One JSON body — never a second appended to a committed error.
	require.Equal(t, 1, strings.Count(rec.Body.String(), "{"))
}

// TestSessionsNew_NotReadyBindProceeds_OmittedHarnessRidesTheDefault —
// the programmatic arm rides the same pass-through: an omitted harness
// on an unbound workspace binds opencode (the non-interactive default,
// harness_binding.go's own vocabulary). A board worker's session-create
// must not be bricked by the gate either.
func TestSessionsNew_NotReadyBindProceeds_OmittedHarnessRidesTheDefault(t *testing.T) {
	wsID := "ws-readybind-default"
	router, ws := sessionsNewReadyBindFixture(t, wsID, parkedUnboundStatus(), 2, nil)

	rec := sessionsNewPostBody(t, router, wsID, "")

	require.Equal(t, http.StatusOK, rec.Code)
	ws.AssertCalled(t, "EnsureSession", mock.Anything, "test-user", wsID, "")
	require.Equal(t, 1, strings.Count(rec.Body.String(), "{"))
}

// TestSessionsNew_NotReadyStillEnforcesTheCap429 — the pass-through
// does NOT drop the storm fix's enforcement: the MaxActiveSessions cap
// counts the SAME tracked active set regardless of phase. At cap on a
// not-ready workspace → the loud 429 (Retry-After + the config's echo),
// EnsureSession never called. Pre-fix this reddened too: the not-ready
// 503 fired first and the cap never got its honest refusal.
func TestSessionsNew_NotReadyStillEnforcesTheCap429(t *testing.T) {
	wsID := "ws-readybind-cap"
	router, ws := sessionsNewReadyBindFixture(t, wsID, parkedUnboundStatus(), 2, []string{"s1", "s2"})

	rec := sessionsNewPostBody(t, router, wsID, `{"harness":"pi"}`)

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Contains(t, rec.Body.String(), "max active sessions reached")
	ws.AssertNotCalled(t, "EnsureSession", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	require.Equal(t, 1, strings.Count(rec.Body.String(), "{"))
}
