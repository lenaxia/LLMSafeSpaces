// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// workspace_ensure_session_test.go — the EnsureSession pins: error
// shapes at the phase gates, the session-create DELEGATION (the
// raw-create seam, #2255 story 3), and the short-id emission contract
// (#1756 §1). The create pins run against a fake agent.Adapter (the
// seam's contract, no pod) and one real opencode Adapter over a fake
// 1.x pod (the full wire: the service asks the seam, the seam dials).

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"

	apiinterfaces "github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	kmocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	agent "github.com/lenaxia/llmsafespaces/pkg/agent"
	agentoc "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

type ensureFixture struct {
	svc       *Service
	ws        *kmocks.MockWorkspaceInterface
	db        *imocks.MockDatabaseService
	clientset *k8sfake.Clientset
}

func newEnsureFixture(t *testing.T) *ensureFixture {
	t.Helper()

	log := lmocks.NewMockLogger()
	log.On("Info", mock.Anything, mock.Anything).Maybe()
	log.On("Debug", mock.Anything, mock.Anything).Maybe()
	log.On("Warn", mock.Anything, mock.Anything).Maybe()
	log.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	log.On("With", mock.Anything).Return(log).Maybe()

	k8s := kmocks.NewMockKubernetesClient()
	v1i := kmocks.NewMockLLMSafespacesV1Interface()
	ws := kmocks.NewMockWorkspaceInterface()
	db := &imocks.MockDatabaseService{}
	cache := &imocks.MockCacheService{}
	met := &imocks.MockMetricsService{}

	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

	k8s.On("LlmsafespacesV1").Return(v1i, nil)
	v1i.On("Workspaces", "default").Return(ws)

	clientset := k8sfake.NewSimpleClientset()
	k8s.On("Clientset").Return(clientset)

	svc, err := New(log, k8s, db, cache, met, &Config{Namespace: "default"})
	require.NoError(t, err)

	return &ensureFixture{svc: svc, ws: ws, db: db, clientset: clientset}
}

// fakeCreateAdapter overrides CreateSession on the embedded agent.
// Adapter seam (the fakePiAdapter pattern): it records the exact
// (userID, workspaceID, title) the service handed the seam and
// returns a canned session or error — the delegation pin.
type fakeCreateAdapter struct {
	agent.Adapter
	calls    [][3]string
	returned *session.Session
	err      error
}

func (a *fakeCreateAdapter) CreateSession(_ context.Context, userID, workspaceID, title string) (*session.Session, error) {
	a.calls = append(a.calls, [3]string{userID, workspaceID, title})
	if a.err != nil {
		return nil, a.err
	}
	return a.returned, nil
}

// newActiveCRD is the fixture's active workspace: legacy spec (no
// harness field — omitted defaults to opencode, never a CRD write),
// Active with a PodIP so waitForWorkspaceActive settles immediately.
func newActiveCRD() *v1.Workspace {
	return &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", Namespace: "default"},
		Spec:       v1.WorkspaceSpec{Runtime: "python:3.11", Owner: v1.WorkspaceOwner{UserID: "user-1"}},
		Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseActive, PodIP: "127.0.0.1"},
	}
}

// newEnsureFakeAdapterFixture arms a delegation fixture: active CRD
// behind the ws mock, ownership resolved, and the fake create adapter
// wired through the SetAgentAdapter seam.
func newEnsureFakeAdapterFixture(t *testing.T, returned *session.Session, err error) (*ensureFixture, *fakeCreateAdapter) {
	t.Helper()
	f := newEnsureFixture(t)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(newActiveCRD(), nil)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{UserID: "user-1"}, nil)
	adapter := &fakeCreateAdapter{returned: returned, err: err}
	f.svc.SetAgentAdapter(adapter)
	return f, adapter
}

func TestEnsureSession_TerminatedWorkspace_ReturnsError(t *testing.T) {
	f := newEnsureFixture(t)

	crd := &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", Namespace: "default"},
		Spec:       v1.WorkspaceSpec{Runtime: "python:3.11", Owner: v1.WorkspaceOwner{UserID: "user-1"}},
		Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseTerminated},
	}
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{UserID: "user-1"}, nil)

	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not usable")
}

func TestEnsureSession_FailedWorkspace_ReturnsError(t *testing.T) {
	f := newEnsureFixture(t)

	crd := &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", Namespace: "default"},
		Spec:       v1.WorkspaceSpec{Runtime: "python:3.11", Owner: v1.WorkspaceOwner{UserID: "user-1"}},
		Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseFailed},
	}
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{UserID: "user-1"}, nil)

	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not usable")
}

func TestEnsureSession_WrongOwner_ReturnsForbidden(t *testing.T) {
	f := newEnsureFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{UserID: "other-user"}, nil)

	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	assert.Error(t, err)
}

func TestEnsureSession_WorkspaceNotFound_ReturnsError(t *testing.T) {
	f := newEnsureFixture(t)

	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(nil, fmt.Errorf("not found"))

	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	assert.Error(t, err)
}

func TestEnsureSession_ActiveWorkspace_ReturnsSession(t *testing.T) {
	f, adapter := newEnsureFakeAdapterFixture(t, &session.Session{ID: "sess-abc-123"}, nil)

	resp, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "ws-1", resp.WorkspaceID)
	assert.Equal(t, "sess-abc-123", resp.SessionID)
	assert.Equal(t, "Active", resp.WorkspacePhase)
	assert.False(t, resp.Resumed)
	assert.Equal(t, "opencode", resp.Harness)
	require.Len(t, adapter.calls, 1, "exactly one create through the seam")
}

// TestEnsureSession_OpenCodeArm_DelegatesThroughAdapter is the
// raw-create seam pin (the #2255 lane's story 3): the opencode arm
// (a legacy CRD, harness omitted → opencode) creates through the
// platform Agent Adapter — the harness router's opencode leg — with
// the caller's identity and NO title, never by constructing a pod URL
// itself. The fixture's k8s clientset carries no workspace-pw secret
// and the ws mock pins the CRD surface: a resurrected raw path (its
// own secret read, its own URL build, its own POST) cannot satisfy
// this test — only the seam call does.
func TestEnsureSession_OpenCodeArm_DelegatesThroughAdapter(t *testing.T) {
	f, adapter := newEnsureFakeAdapterFixture(t, &session.Session{ID: "ses_via_seam"}, nil)

	resp, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.NoError(t, err)
	require.NotNil(t, resp)

	require.Len(t, adapter.calls, 1, "the opencode arm delegates exactly one CreateSession to the agent adapter")
	assert.Equal(t, [3]string{"user-1", "ws-1", ""}, adapter.calls[0],
		"the seam call carries the caller's userID, the workspace, and no title")
	assert.Equal(t, "ses_via_seam", resp.SessionID, "the response is the adapter's session view")
	assert.Equal(t, "opencode", resp.Harness, "the legacy CRD defaults to the opencode arm")
}

// TestEnsureSession_AdapterUnwired_FailsClosed pins the nil-seam
// verdict: with no agent adapter wired the create fails closed
// (internal_error) — the raw pod path that used to answer is gone.
func TestEnsureSession_AdapterUnwired_FailsClosed(t *testing.T) {
	f := newEnsureFixture(t)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(newActiveCRD(), nil)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{UserID: "user-1"}, nil)

	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "agent adapter is not wired")
}

// TestEnsureSession_CreateFailure_MapsSessionCreateFailed pins the
// create-error mapping through the seam: the adapter's failure
// surfaces as the incident's own error code (session_create_failed),
// wrapping the seam's verdict.
func TestEnsureSession_CreateFailure_MapsSessionCreateFailed(t *testing.T) {
	f, _ := newEnsureFakeAdapterFixture(t, nil, fmt.Errorf("opencode returned 405"))

	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session_create_failed")
	assert.Contains(t, err.Error(), "opencode returned 405")
}

// TestEnsureSession_OpenCodeArm_WireIsTheSeams runs the REAL opencode
// Adapter over a fake 1.x pod and pins the full create wire the
// service path now rides: the generation probe (GET /api/info — the
// 1.18.x HTML catch-all pins V1), the #1312 MCP-startup wait (GET
// /mcp, moved from the service's raw poll), and the create (POST
// /session), all under the pod's Basic auth. This is the legacy
// service wire (MCP-wait + POST /session) plus the seam's one resolve
// probe — the raw URL class the pin gate's structural arm retired.
func TestEnsureSession_OpenCodeArm_WireIsTheSeams(t *testing.T) {
	var requests []string
	fakePod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		assert.True(t, ok)
		assert.Equal(t, "opencode", user)
		assert.Equal(t, "test-password", pass)
		requests = append(requests, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/api/info":
			// 1.18.x: the web-app HTML catch-all — generation V1.
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html><html><body>opencode</body></html>"))
		case r.URL.Path == "/mcp":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]map[string]string{
				"llmsafespaces": {"status": "connected"},
			})
		case r.URL.Path == "/session" && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "sess-abc-123"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakePod.Close)

	backendURL, _ := url.Parse(fakePod.URL)
	_, portStr, _ := net.SplitHostPort(backendURL.Host)
	port, _ := strconv.Atoi(portStr)

	f := newEnsureFixture(t)
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(newActiveCRD(), nil)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{UserID: "user-1"}, nil)

	pw := func(context.Context, string) (string, error) { return "test-password", nil }
	ip := &staticPodIP{ip: "127.0.0.1"}
	f.svc.SetAgentAdapter(agentoc.NewAdapter(pw, ip, zap.NewNop(), agentoc.WithAdapterPort(port)))

	resp, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "sess-abc-123", resp.SessionID)
	assert.Equal(t, []string{
		"GET /api/info",
		"GET /mcp",
		"POST /session",
	}, requests, "the service-level create wire is the seam's: probe + the moved MCP wait + the create")
}

// staticPodIP is the adapter-side pod-IP resolver for the wire pin
// (the opencode package's own test pattern, inlined here).
type staticPodIP struct{ ip string }

func (s *staticPodIP) GetWorkspacePodIP(_ context.Context, _, _ string) (string, error) {
	return s.ip, nil
}

// fakeEnsureIndex stubs the session index for the EnsureSession
// emission pins: the registry's Create returns the canned short id (""
// = degraded seam). The embedded nil interface panics on any other call
// — only Create is on this path.
type fakeEnsureIndex struct {
	apiinterfaces.SessionIndexService
	shortID string
}

func (f *fakeEnsureIndex) Create(_ context.Context, _, _ string, birth types.SessionBirth) (string, error) {
	if birth.Evidence != types.SessionEvidenceCreated {
		return "", types.ErrNoExistenceEvidence
	}
	return f.shortID, nil
}

// The #1756 §1 minted path (post-union review: previously UNTESTED —
// the fixture wired no session index, so every green run silently
// exercised the degraded path): when the seam mints, the response's
// identifier IS the phrase and the harness id leaves output entirely.
func TestEnsureSession_MintedPath_SessionIDIsThePhrase(t *testing.T) {
	f, _ := newEnsureFakeAdapterFixture(t, &session.Session{ID: "sess-abc-123"}, nil)
	f.svc.SetSessionIndex(&fakeEnsureIndex{shortID: "amber-falcon-glides"})

	resp, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "amber-falcon-glides", resp.SessionID,
		"§1: the phrase is THE identifier on the wire")
	assert.Empty(t, resp.DeprecatedSessionID,
		"the harness id leaves default output when the seam minted")
}

// The degraded path (seam fault): the harness id ships EXPLICITLY —
// SessionID falls back AND DeprecatedSessionID names the deprecated
// form; callers can distinguish the two states.
func TestEnsureSession_DegradedPath_CarriesDeprecatedSessionID(t *testing.T) {
	f, _ := newEnsureFakeAdapterFixture(t, &session.Session{ID: "sess-abc-123"}, nil)
	f.svc.SetSessionIndex(&fakeEnsureIndex{shortID: ""})

	resp, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "sess-abc-123", resp.SessionID,
		"degraded window: the harness id is the fallback identifier")
	assert.Equal(t, "sess-abc-123", resp.DeprecatedSessionID,
		"the degraded response must NAME its deprecated form")
}

// 2026-12-27 e845e1d1: the cluster refused the workspace pod (LimitRange
// max); the controller records PodCreateFailed with the apiserver's own
// message. The session-create wait must return THAT cause at once — never
// a generic workspace_timeout after 60s while the UI shows "Creating".
func TestEnsureSession_PodRefusedByCluster_ReturnsTheCause(t *testing.T) {
	f := newEnsureFixture(t)
	crd := &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", Namespace: "default"},
		Spec:       v1.WorkspaceSpec{Runtime: "python:3.11", Owner: v1.WorkspaceOwner{UserID: "user-1"}, Harness: v1.HarnessOpencode},
		Status: v1.WorkspaceStatus{Phase: v1.WorkspacePhaseCreating, Conditions: []v1.WorkspaceCondition{{
			Type: v1.WorkspaceConditionPodCreateFailed, Status: "True", Reason: "Forbidden",
			Message: `pods "ws-1-abc" is forbidden: maximum cpu usage per Container is 2, but limit is 4`,
		}}},
	}
	f.ws.On("Get", mock.Anything, "ws-1", mock.Anything).Return(crd, nil)
	f.db.On("GetWorkspace", mock.Anything, "ws-1").Return(&types.WorkspaceMetadata{UserID: "user-1"}, nil)

	start := time.Now()
	_, err := f.svc.EnsureSession(context.Background(), "user-1", "ws-1", "")
	require.Error(t, err)
	assert.Less(t, time.Since(start), 10*time.Second, "a refusal returns at once, not after the 60s wait")
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "workspace_pod_refused", apiErr.Code)
	assert.Contains(t, apiErr.Message, "maximum cpu usage per Container is 2, but limit is 4")
	assert.NotEqual(t, http.StatusInternalServerError, apiErr.StatusCode(), "a cluster refusal is not a server fault")
}

// 2026-12-27 e845e1d1: a 1-CPU request (× 4 burst = 4 CPU limit) against a
// 2-CPU LimitRange max. The create must be refused up front with a clear
// 4xx naming the cap — never accepted and refused invisibly at pod create.
func TestCreateWorkspace_ExceedsNamespaceLimitRange_Refused422(t *testing.T) {
	f := newHarnessFixture(t, false)
	// The instance default the incident ran with: a 1-CPU request.
	isvc := settings.NewInstanceService(stubSettingsStore{}, lmocks.NewMockLogger())
	isvc.SetHelmOverrides(map[string]any{settings.KeyWorkspaceDefaultResourcesCPU.Name(): "1.0", settings.KeyWorkspaceDefaultResourcesCPULimit.Name(): "4.0"})
	f.svc.SetInstanceSettings(isvc)
	f.svc.SetLimitRangeLister(func(context.Context, string) ([]corev1.LimitRange, error) {
		return []corev1.LimitRange{{
			ObjectMeta: metav1.ObjectMeta{Name: "workspace-defaults"},
			Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
				Type: corev1.LimitTypeContainer,
				Max:  corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
			}}},
		}}, nil
	})
	req := types.CreateWorkspaceRequest{
		Name: "ws", Runtime: "python:3.11", StorageSize: "5Gi", Harness: "opencode",
	}
	_, err := f.svc.CreateWorkspace(context.Background(), "user-1", req)
	var apiErr *apierrors.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode())
	assert.Equal(t, "workspace_resources_exceed_limits", apiErr.Code)
	assert.Contains(t, apiErr.Message, "maximum cpu usage per Container is 2, but limit is 4")
	// The CRD-create mock has NO expectations: reaching it fails the test.
}
