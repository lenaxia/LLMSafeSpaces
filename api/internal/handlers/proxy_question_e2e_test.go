// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	agentoc "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// US-16.13's question round-trip, ported to the US-69.11 seams: the
// pending-input lifecycle arrives through the usage bridge, and the
// reply/reject POST writes through the pod's agentd Act op. The full
// request path stays wired together:
//
//	pod raises an ABI INPUT_REQUEST
//	  → usageBridge.InputRequested → broker → user subscriber ("agent.question")
//	POST /question/<id>/reply
//	  → Act answerQuestion to the pod with Basic Auth
//	pod resolves the input
//	  → usageBridge.InputResolved → user subscriber ("agent.question.resolved")

// newQuestionFlowEnv serves the pod's ABI surface from podHandler; the
// live pending set holds pendingIDs.
func newQuestionFlowEnv(t *testing.T, podHandler http.HandlerFunc, pendingIDs ...string) *testEnv {
	t.Helper()
	env := newTestEnvWithBackend(t, podHandler)
	env.handler.adapter = &mockAdapter{listPendingFn: livePending(pendingIDs...)}
	env.handler.agentdEndpointOverride = func(context.Context, string) (string, string, error) {
		return env.backend.URL, "test-pw", nil
	}
	env.handler.userBroker = eventbroker.NewUserEventBroker()
	env.handler.userBroker.RecordWorkspaceOwner("ws-1", "user-1")
	t.Cleanup(stubUsageStream())
	env.wsMock.On("Get", mock.Anything, "ws-1", metav1.GetOptions{}).
		Return(makeWorkspaceCRDWithStatus("ws-1", "10.0.0.1", string(v1.WorkspacePhaseActive), "ws-1"), nil).Maybe()
	env.setupPasswordWithT(t, "ws-1", "test-pw")
	return env
}

func TestE2E_QuestionFlow_FullRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var (
		mu               sync.Mutex
		actBody          string
		replyContentType string
	)

	podBackend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		require.True(t, ok, "Basic Auth must reach the pod")
		assert.Equal(t, "opencode", user)
		assert.Equal(t, "test-pw", pass)

		if r.Method == http.MethodPost && r.URL.Path == abiActPath {
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			actBody = string(body)
			replyContentType = r.Header.Get("Content-Type")
			mu.Unlock()
			writeJSONBody(w, map[string]any{})
			return
		}
		http.NotFound(w, r)
	})

	env := newQuestionFlowEnv(t, podBackend, "que_e2e")

	// Question routes are not in the default proxy group; add them on the same router.
	env.router.GET("/api/v1/workspaces/:id/question", env.handler.ListQuestions)
	env.router.POST("/api/v1/workspaces/:id/question/:requestID/reply", env.handler.QuestionReply)
	env.router.POST("/api/v1/workspaces/:id/question/:requestID/reject", env.handler.QuestionReject)

	userSub, _ := env.handler.userBroker.SubscribeUser("user-1")
	defer env.handler.userBroker.UnsubscribeUser("user-1", userSub)

	// 1. The pod raises a pending question (ABI INPUT_REQUEST).
	(&usageBridge{h: env.handler}).InputRequested("ws-1", &abiv1.InputRequest{
		Id: "que_e2e", SessionId: "ses_e2e", Kind: abiv1.InputKind_INPUT_KIND_QUESTION,
		Question: "Pick?", Header: "H",
		Options: []*abiv1.InputOption{{Label: "A", Description: "a"}},
	})

	// 2. The user stream receives agent.question.
	askEvt := recvWithTimeout(t, userSub, "agent.question")
	assert.Equal(t, "que_e2e", askEvt.RequestID)
	assert.Equal(t, "ses_e2e", askEvt.SessionID)
	assert.Equal(t, "ws-1", askEvt.WorkspaceID)

	// 3. User POSTs /question/que_e2e/reply with their answer.
	replyPayload := `{"answers":[["A"]]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/workspaces/ws-1/question/que_e2e/reply",
		strings.NewReader(replyPayload))
	req.Header.Set("Content-Type", "application/json")
	env.router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code, "reply must succeed against the pod")

	// 4. Verify the pod received the answer through Act.
	mu.Lock()
	gotBody := actBody
	gotCT := replyContentType
	mu.Unlock()
	assert.JSONEq(t, `{"sessionId":"ses_1","answerQuestion":{"inputId":"que_e2e","optionIds":["A"]}}`, gotBody,
		"the answer reaches the pod as an Act answerQuestion")
	assert.Equal(t, "application/json", gotCT)

	// 3.5 (#1365): the successful reply publishes the API-side resolved
	// event on the user stream — the clear-every-tab leg rides the reply
	// path itself, before and independent of the harness event. This env
	// carries no inbox record, so the session fields defer to the
	// harness-side event below.
	apiResolvedEvt := recvWithTimeout(t, userSub, "agent.question.resolved")
	apiResolvedData, ok := apiResolvedEvt.Data.(map[string]string)
	require.True(t, ok, "API-side resolved event data must be a map")
	assert.Equal(t, "que_e2e", apiResolvedData["request_id"])
	assert.Equal(t, "answered", apiResolvedData["reason"])

	// 5. The pod resolves the input; the user stream gets agent.question.resolved.
	(&usageBridge{h: env.handler}).InputResolved("ws-1", "ses_e2e", "que_e2e")

	resolvedEvt := recvWithTimeout(t, userSub, "agent.question.resolved")
	resData, ok := resolvedEvt.Data.(map[string]string)
	require.True(t, ok, "resolved event data must be a map")
	assert.Equal(t, "que_e2e", resData["request_id"])
	assert.Equal(t, "ses_e2e", resData["session_id"])
}

// TestE2E_QuestionFlow_RejectClearsQuestion mirrors the round-trip for
// the reject branch: the reject reaches the pod as an Act
// answerQuestion reply="reject" and the input resolves.
func TestE2E_QuestionFlow_RejectClearsQuestion(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var (
		mu      sync.Mutex
		actBody string
	)
	podBackend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); !ok {
			t.Errorf("pod backend requires Basic Auth")
		}
		if r.Method == http.MethodPost && r.URL.Path == abiActPath {
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			actBody = string(body)
			mu.Unlock()
			writeJSONBody(w, map[string]any{})
			return
		}
		http.NotFound(w, r)
	})

	env := newQuestionFlowEnv(t, podBackend, "que_rej")
	env.router.POST("/api/v1/workspaces/:id/question/:requestID/reject", env.handler.QuestionReject)

	userSub, _ := env.handler.userBroker.SubscribeUser("user-1")
	defer env.handler.userBroker.UnsubscribeUser("user-1", userSub)

	(&usageBridge{h: env.handler}).InputRequested("ws-1", &abiv1.InputRequest{
		Id: "que_rej", SessionId: "ses_rej", Kind: abiv1.InputKind_INPUT_KIND_QUESTION,
		Question: "Q?",
	})

	askEvt := recvWithTimeout(t, userSub, "agent.question")
	assert.Equal(t, "agent.question", askEvt.Type)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/workspaces/ws-1/question/que_rej/reject", nil)
	env.router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)

	mu.Lock()
	gotBody := actBody
	mu.Unlock()
	assert.JSONEq(t, `{"sessionId":"ses_1","answerQuestion":{"inputId":"que_rej","reply":"reject"}}`, gotBody,
		"the reject reaches the pod as an Act answerQuestion reply=reject")

	(&usageBridge{h: env.handler}).InputResolved("ws-1", "ses_rej", "que_rej")
	resolvedEvt := recvWithTimeout(t, userSub, "agent.question.resolved")
	resData, ok := resolvedEvt.Data.(map[string]string)
	require.True(t, ok)
	assert.Equal(t, "que_rej", resData["request_id"])
}

// TestE2E_QuestionFlow_BadRequestIDReturns400 verifies the input validation
// gate: the proxy must reject malformed IDs before they reach the pod.
func TestE2E_QuestionFlow_BadRequestIDReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := newTestEnv(t)
	env.wsMock.On("Get", mock.Anything, "ws-1", metav1.GetOptions{}).
		Return(makeWorkspaceCRDWithStatus("ws-1", "10.0.0.1", string(v1.WorkspacePhaseActive), "ws-1"), nil).Maybe()
	env.setupPasswordWithT(t, "ws-1", "test-pw")

	env.router.POST("/api/v1/workspaces/:id/question/:requestID/reply", env.handler.QuestionReply)

	cases := []string{"not-an-id", "per_abc", "que_", "QUE_UPPER"}
	for _, id := range cases {
		t.Run(id, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost,
				"/api/v1/workspaces/ws-1/question/"+id+"/reply", nil)
			env.router.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code,
				"malformed ID %q must be rejected at the proxy before reaching the pod", id)
		})
	}
}

// TestE2E_QuestionFlow_SuspendedWorkspaceReturns503 verifies that a
// suspended workspace never reaches the pod — the proxy must 503 before
// forwarding.
// TestE2E_PermissionReply_WireContract mirrors the question round-trip's
// wire assertions for the permission branch: the Act answerQuestion
// carries {reply, message} with Basic Auth (#828 batch 3 r1: the message
// field must survive the write seam).
func TestE2E_PermissionReply_WireContract(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var gotBody string
	var gotUser, gotPass string
	podBackend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPass, _ = r.BasicAuth()
		if r.Method == http.MethodPost && r.URL.Path == abiActPath {
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
		}
		writeJSONBody(w, map[string]any{})
	})
	env := newTestEnvWithBackend(t, podBackend)
	env.handler.adapter = &mockAdapter{listPendingFn: livePending("per_abc123")}
	env.handler.agentdEndpointOverride = func(context.Context, string) (string, string, error) {
		return env.backend.URL, "test-pw", nil
	}
	env.setupWorkspacePodWithT(t, "ws-1", "10.0.0.1", string(v1.WorkspacePhaseActive), "ws-1")
	env.setupPasswordWithT(t, "ws-1", "test-pw")

	env.router.POST("/api/v1/workspaces/:id/permission/:requestID/reply", env.handler.PermissionReply)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/workspaces/ws-1/permission/per_abc123/reply",
		strings.NewReader(`{"reply":"always","message":"trusted tool"}`))
	req.Header.Set("Content-Type", "application/json")
	env.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"sessionId":"ses_1","answerQuestion":{"inputId":"per_abc123","reply":"always","message":"trusted tool"}}`, gotBody,
		"both fields reach the pod verbatim")
	assert.Equal(t, "opencode", gotUser)
	assert.Equal(t, "test-pw", gotPass)
}

func TestE2E_QuestionFlow_SuspendedWorkspaceReturns503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := newTestEnv(t)
	// Real adapter wired (as the flow rows) + suspended CRD: the 503 now
	// comes from resolveWorkspaceForAdapter BEFORE the adapter is
	// consulted (r1 remediation — the guard the raw transport enforced
	// is re-homed, not lost).
	env.handler.adapter = agentoc.NewAdapter(
		env.handler.AdapterPasswordResolver(),
		env.handler.AdapterPodIPResolver(),
		nil,
		agentoc.WithAdapterHTTPClient(env.handler.httpClient),
	)
	env.wsMock.On("Get", mock.Anything, "ws-1", metav1.GetOptions{}).
		Return(makeWorkspaceCRDWithStatus("ws-1", "10.0.0.1", string(v1.WorkspacePhaseSuspended), "ws-1"), nil).Maybe()

	env.router.POST("/api/v1/workspaces/:id/question/:requestID/reply", env.handler.QuestionReply)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/workspaces/ws-1/question/que_abc/reply", nil)
	env.router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.NotEmpty(t, rec.Header().Get("Retry-After"), "the 503 carries the retry payload")
}
