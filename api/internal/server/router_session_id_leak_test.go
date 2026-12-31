// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

// router_session_id_leak_test.go — the phrase-only contract at the REST
// edge, driven through the PRODUCTION NewRouter (owner decision
// 2026-12-31: full session ids — opencode ses_…, pi's dashless UUIDs —
// and #1745 hash short ids are retired from every user/agent-facing
// surface):
//
//   - INPUT: a retired form on any session route (GET/POST/PUT) answers
//     the typed 400 session_id_format_retired — no Deprecation/Sunset
//     window headers, no resolution, no handler call; a phrase still
//     resolves (the route param rewritten to the internal harness key)
//     and X-Session-Ref-Resolved carries the PHRASE.
//   - OUTPUT: for a REGISTERED session, every representative JSON
//     response (session, history, send, prompt receipt, queue,
//     question/permission lists, alerts, notifications, sessions/active,
//     workflow session origins) renders the phrase — the raw harness id
//     never appears in any body or header (middleware.SessionIDScrub
//     plus the handlers' own phrase rendering).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/asknotify"
	"github.com/lenaxia/llmsafespaces/api/internal/services/outbox"
	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	llmv1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

const (
	// The contract fixture's sessions (sessionContractAdapter answers
	// them): contractSID with parent "ses_parent".
	leakSessionPhrase = "lucid-otter-sings"
	leakParentHarness = "ses_parent"
	leakParentPhrase  = "quiet-parent-rests"
	leakPiHarness     = "0123456789abcdef0123456789abcdef"
	leakPiPhrase      = "brisk-heron-waits"
)

// leakAlerts is a SessionAlertsService serving one persisted alert for
// the registered session.
type leakAlerts struct{}

func (leakAlerts) RecordAlert(_, _, _ string, _ int)                          {}
func (leakAlerts) RecordTaskAlert(_, _, _ string, _ int, _ map[string]string) {}
func (leakAlerts) ResolveWorkspace(_ string)                                  {}
func (leakAlerts) ResolveSession(_, _ string)                                 {}
func (leakAlerts) Start() error                                               { return nil }
func (leakAlerts) Stop() error                                                { return nil }
func (leakAlerts) ListByWorkspace(_ context.Context, ws string, _ int) ([]types.SessionAlert, error) {
	return []types.SessionAlert{{
		ID: "alt_1", WorkspaceID: ws, SessionID: contractSID, Alert: "session_hung",
		OldestBusySeconds: 900, CreatedAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
	}}, nil
}

// leakOriginsStore serves workflow session origins for the registered
// session and the pi session.
type leakOriginsStore struct{ *fakeWorkflowStore }

func (leakOriginsStore) ListSessionOrigins(_ context.Context, ws string) ([]*wf.SessionOriginRow, error) {
	return []*wf.SessionOriginRow{
		{SessionID: contractSID, WorkspaceID: ws, Origin: "workflow", Title: "nightly"},
		{SessionID: leakPiHarness, WorkspaceID: ws, Origin: "trigger", Title: "pi run"},
	}, nil
}

type leakEnv struct {
	srv   *httptest.Server
	db    *imocks.MockDatabaseService
	ws    *imocks.MockWorkspaceService
	proxy *handlers.ProxyHandler
}

func newLeakEnv(t *testing.T) *leakEnv { return newLeakEnvPhase(t, llmv1.WorkspacePhaseActive) }

// newLeakEnvPhase builds the env with the workspace CRD in the given
// phase (non-Active: GetAuthoritativeActiveSessions answers from the
// in-memory active set instead of the pod's statusz).
func newLeakEnvPhase(t *testing.T, phase llmv1.WorkspacePhase) *leakEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	k8sMock := k8smocks.NewMockKubernetesClient()
	llmMock := k8smocks.NewMockLLMSafespacesV1Interface()
	wsMock := k8smocks.NewMockWorkspaceInterface()
	wsCRD := &llmv1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: contractWSID, Namespace: "default"},
		Status:     llmv1.WorkspaceStatus{Phase: phase, PodIP: contractPodIP},
	}
	k8sMock.On("LlmsafespacesV1").Return(llmMock, nil)
	k8sMock.On("Clientset").Return(k8sfake.NewSimpleClientset()).Maybe()
	llmMock.On("Workspaces", "default").Return(wsMock)
	wsMock.On("Get", mock.Anything, contractWSID, mock.Anything).Return(wsCRD, nil).Maybe()

	log := mcpTestLogger(t)
	proxy, err := handlers.NewProxyHandler(k8sMock, log, "default", nil, &sessionContractAdapter{})
	require.NoError(t, err)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	proxy.SetOutboxForTest(outbox.New(rdb))
	proxy.SetCachedPasswordForTest(contractWSID, "pw")
	proxy.SetSessionIndex(newPhraseIndex(map[string]string{
		contractWSID + "/" + contractSID:       leakSessionPhrase,
		contractWSID + "/" + leakParentHarness: leakParentPhrase,
		contractWSID + "/" + leakPiHarness:     leakPiPhrase,
	}))
	proxy.SetSessionAlerts(leakAlerts{})
	nf := asknotify.New(rdb)
	_, err = nf.Mint(context.Background(), contractWSID, asknotify.Record{
		ID: "que_leak1", SessionID: contractSID, Kind: asknotify.KindQuestion,
		Summary: "question from " + contractSID, Status: asknotify.StatusPending,
		CreatedAt: time.Now(), CreatedNs: time.Now().UnixNano(),
	})
	require.NoError(t, err)
	proxy.SetAskNotifyStoreForTest(nf)

	auth := &imocks.MockAuthMiddlewareService{}
	auth.On("AuthMiddleware").Return(ginHandlerSettingUserID(contractUID))
	auth.On("GetUserID", mock.Anything).Return(contractUID)
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	met.On("IncrementActiveConnections", mock.Anything, mock.Anything).Maybe()
	met.On("DecrementActiveConnections", mock.Anything, mock.Anything).Maybe()

	ws := &imocks.MockWorkspaceService{}
	ws.On("ResolveWorkspace", mock.Anything, contractWSID).Return(&types.WorkspaceMetadata{
		ID: contractWSID, UserID: contractUID, Name: "contract", Runtime: "base",
	}, nil).Maybe()
	ws.On("CheckOwnership", mock.Anything, contractUID, mock.Anything).Return(nil).Maybe()

	db := &imocks.MockDatabaseService{}
	db.On("FindWorkspaceIDByName", mock.Anything, mock.Anything, mock.Anything).Return("", nil).Maybe()
	db.On("FindSessionByShortID", mock.Anything, contractWSID, leakSessionPhrase).Return(contractSID, nil).Maybe()
	db.On("ListSessionIndex", mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	db.On("ListWorkspaceIDsByOwner", mock.Anything, mock.Anything).Return(nil, nil).Maybe()

	svc := &contractMockServices{auth: auth, met: met, ws: ws, db: db}
	router := NewRouter(svc, log, proxy, RouterConfig{
		UserWorkflowsHandler: handlers.NewUserWorkflowsHandler(leakOriginsStore{newFakeWorkflowStore()}, fakeQuotaChecker{}),
	})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return &leakEnv{srv: srv, db: db, ws: ws, proxy: proxy}
}

func (e *leakEnv) do(t *testing.T, method, path, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, raw
}

func assertNoRawSessionIDs(t *testing.T, resp *http.Response, body []byte) {
	t.Helper()
	for _, raw := range []string{contractSID, leakParentHarness, leakPiHarness} {
		assert.False(t, sessionref.ContainsHarnessID(body, raw), "raw harness id %q leaked in body: %s", raw, body)
		for k, vals := range resp.Header {
			for _, v := range vals {
				assert.NotContains(t, v, raw, "raw harness id leaked in header %s", k)
			}
		}
	}
	assert.NotContains(t, string(body), "internal_session_id")
	assert.NotContains(t, string(body), "internalSessionId")
	assert.NotContains(t, string(body), "deprecatedSessionId")
	assert.NotContains(t, string(body), "session_id_deprecated")
	assert.Empty(t, resp.Header.Get("Deprecation"))
	assert.Empty(t, resp.Header.Get("Sunset"))
}

// The OUTPUT half: a registered session's raw harness id never appears
// in any representative JSON response.
func TestRouterSessionIDLeak_RegisteredSessionRendersPhraseOnly(t *testing.T) {
	env := newLeakEnv(t)
	base := "/api/v1/workspaces/" + contractWSID
	sess := base + "/sessions/" + leakSessionPhrase

	cases := []struct {
		name, method, path, body string
		status                   int
		mustContain              []string
	}{
		{"get session", http.MethodGet, sess, "", http.StatusOK, []string{leakSessionPhrase, leakParentPhrase}},
		{"message history", http.MethodGet, sess + "/message?limit=2", "", http.StatusOK, nil},
		{"send message", http.MethodPost, sess + "/message", `{"content":"hello","parts":[{"type":"text","text":"hello"}]}`, http.StatusOK, nil},
		{"prompt receipt", http.MethodPost, sess + "/prompt", `{"clientMessageID":"cm-leak-1","parts":[{"type":"text","text":"hi"}]}`, http.StatusAccepted, nil},
		{"queue list", http.MethodGet, sess + "/queue", "", http.StatusOK, nil},
		{"question list", http.MethodGet, base + "/question", "", http.StatusOK, []string{leakSessionPhrase}},
		{"permission list", http.MethodGet, base + "/permission", "", http.StatusOK, []string{leakSessionPhrase}},
		{"alerts", http.MethodGet, base + "/alerts", "", http.StatusOK, []string{leakSessionPhrase}},
		{"notifications", http.MethodGet, base + "/notifications", "", http.StatusOK, []string{leakSessionPhrase}},
		{"workflow session origins", http.MethodGet, base + "/session-origins", "", http.StatusOK, []string{leakSessionPhrase, leakPiPhrase}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := env.do(t, tc.method, tc.path, tc.body)
			require.Equal(t, tc.status, resp.StatusCode, "%s %s: %s", tc.method, tc.path, body)
			assertNoRawSessionIDs(t, resp, body)
			for _, p := range tc.mustContain {
				assert.Contains(t, string(body), p, "the registered session renders as its phrase")
			}
		})
	}
}

// sessions/active is a bare string array — the edge scrub cannot know
// its entries are session ids, so the route renders phrases itself
// (an unregistered active session is omitted, never emitted raw).
func TestRouterSessionIDLeak_SessionsActiveRendersPhrases(t *testing.T) {
	env := newLeakEnvPhase(t, llmv1.WorkspacePhaseSuspended)
	env.proxy.SetActiveSessionsForTest(contractWSID, []string{contractSID, leakPiHarness, "ses_unregistered9"})

	resp, body := env.do(t, http.MethodGet, "/api/v1/workspaces/"+contractWSID+"/sessions/active", "")
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assertNoRawSessionIDs(t, resp, body)
	var got types.ActiveSessionsResponse
	require.NoError(t, json.Unmarshal(body, &got))
	assert.ElementsMatch(t, []string{leakSessionPhrase, leakPiPhrase}, got.Active)
	assert.NotContains(t, string(body), "ses_unregistered9")
	assert.NotContains(t, string(body), sessionref.UnregisteredSessionLabel)
}

// The INPUT half: retired forms answer the typed 400 on GET and POST
// session routes (the proxied surface, not just the PUT routes), with
// no window headers and no handler call.
func TestRouterSessionIDLeak_RetiredInputsTyped400OnProxyRoutes(t *testing.T) {
	env := newLeakEnv(t)
	base := "/api/v1/workspaces/" + contractWSID + "/sessions/"
	for _, ref := range []string{contractSID, "ses_ed9183a46ffeRiNw2PddpL5dAA", leakPiHarness, "oc-ab12cd34"} {
		for _, rt := range []struct{ method, suffix, body string }{
			{http.MethodGet, "", ""},
			{http.MethodGet, "/message", ""},
			{http.MethodGet, "/queue", ""},
			{http.MethodPost, "/message", `{"content":"x","parts":[{"type":"text","text":"x"}]}`},
			{http.MethodPost, "/abort", ""},
			{http.MethodDelete, "", ""},
		} {
			t.Run(ref+"_"+rt.method+rt.suffix, func(t *testing.T) {
				resp, body := env.do(t, rt.method, base+ref+rt.suffix, rt.body)
				require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(body))
				var got struct {
					Code string `json:"code"`
				}
				require.NoError(t, json.Unmarshal(body, &got))
				assert.Equal(t, "session_id_format_retired", got.Code)
				assert.NotContains(t, string(body), ref, "the retired value is never echoed")
				assert.Empty(t, resp.Header.Get("Deprecation"))
				assert.Empty(t, resp.Header.Get("Sunset"))
				assert.Empty(t, resp.Header.Get(types.HeaderSessionRefResolved))
			})
		}
	}
	env.db.AssertNotCalled(t, "FindSessionsByAlias", mock.Anything, mock.Anything, mock.Anything)
}

// A phrase still resolves on a proxied GET: the route param is rewritten
// to the internal key (the adapter answered — 200), and the resolved
// header carries the PHRASE.
func TestRouterSessionIDLeak_PhraseResolvesWithPhraseHeader(t *testing.T) {
	env := newLeakEnv(t)
	resp, body := env.do(t, http.MethodGet, "/api/v1/workspaces/"+contractWSID+"/sessions/"+leakSessionPhrase, "")
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Equal(t, leakSessionPhrase, resp.Header.Get(types.HeaderSessionRefResolved))
	assertNoRawSessionIDs(t, resp, body)
	env.db.AssertCalled(t, "FindSessionByShortID", mock.Anything, contractWSID, mock.Anything)
}
