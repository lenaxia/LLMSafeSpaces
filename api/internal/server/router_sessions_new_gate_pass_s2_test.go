// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

// Session anti-entropy S2, acceptance criterion 2: a POST /sessions/new
// at a top-level cap that only ghost rows fill succeeds after the
// creation gate's bounded synchronous convergence pass. Before S2 the
// gate refused with 429 and never ran a pass (the only trigger was the
// sidebar's GET /sessions), so the cap stayed full until someone opened
// the sidebar.

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// gateCapIndex is a session index whose top-level count is its live
// row count: a reaped row frees capacity, as CountTopLevelSessions does.
type gateCapIndex struct {
	interfaces.SessionIndexService
	mu      sync.Mutex
	rows    []types.SessionListItem
	deleted map[string]bool
	lists   int
}

func (g *gateCapIndex) seed(id string, count int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rows = append(g.rows, types.SessionListItem{ID: id, InternalID: id, ShortID: "phrase-" + id, Title: id, MessageCount: count})
}

func (g *gateCapIndex) liveRowsLocked() []types.SessionListItem {
	out := make([]types.SessionListItem, 0, len(g.rows))
	for _, r := range g.rows {
		if !g.deleted[r.InternalID] {
			out = append(out, r)
		}
	}
	return out
}

// ListByWorkspace is the pass's index read; lists counts the passes.
func (g *gateCapIndex) CleanTombstoned(_ context.Context, _ string) (int64, error) { return 0, nil }

func (g *gateCapIndex) ListByWorkspace(_ context.Context, _ string) ([]types.SessionListItem, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lists++
	return g.liveRowsLocked(), nil
}

func (g *gateCapIndex) CountTopLevelSessions(_ context.Context, _ string) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.liveRowsLocked()), nil
}

func (g *gateCapIndex) DeleteSession(_ context.Context, _, id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deleted[id] = true
	return nil
}

// Reap is the ID1 reconciler reap (the tombstone plus the row removal):
// here, the same row removal as DeleteSession.
func (g *gateCapIndex) Reap(ctx context.Context, workspaceID, id string) error {
	return g.DeleteSession(ctx, workspaceID, id)
}

func (g *gateCapIndex) passes() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lists
}

func (g *gateCapIndex) Register(_ context.Context, _, _, _ string) string { return "" }

// Observe is the registry's update-only phrase read — the route edge's
// phrase-only scrub (SessionIDScrub) calls it for every harness id a
// response carries; the embedded nil interface would panic it.
func (g *gateCapIndex) Observe(_ context.Context, _, id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.rows {
		if r.InternalID == id && !g.deleted[id] {
			return r.ShortID
		}
	}
	return ""
}
func (g *gateCapIndex) RebuildMessageCount(_ context.Context, _, _ string, _ int) error {
	return nil
}

// gateHarness lists the live sessions and answers the by-ID probe:
// live → the session, anything else → the definitive not-found.
type gateHarness struct {
	nullTestAdapter
	live map[string]bool
}

func (a *gateHarness) ListSessions(_ context.Context, _, _ string) ([]session.Session, error) {
	out := make([]session.Session, 0, len(a.live))
	for id := range a.live {
		out = append(out, session.Session{ID: id})
	}
	return out, nil
}

func (a *gateHarness) GetSession(_ context.Context, _, _, id string) (*session.Session, error) {
	if a.live[id] {
		return &session.Session{ID: id}, nil
	}
	return nil, agent.ErrSessionNotFound
}

func (a *gateHarness) CountMessages(_ context.Context, _, _, _ string) (int, error) { return 3, nil }

func gateCapFixture(t *testing.T, wsID string, idx *gateCapIndex, live map[string]bool, maxTopLevel int) (*gin.Engine, *imocks.MockWorkspaceService, *handlers.ProxyHandler) {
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
		Return(&types.EnsureSessionResponse{WorkspaceID: wsID, WorkspacePhase: "Active", SessionID: "amber-new-session"}, nil).Maybe()
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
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
		Spec:       v1.WorkspaceSpec{MaxActiveSessions: 10},
		Status:     v1.WorkspaceStatus{Phase: v1.WorkspacePhaseActive, PodIP: "10.0.0.1"},
	}, nil).Maybe()

	proxyHandler, err := handlers.NewProxyHandler(k8sMock, log, "default", nil, &gateHarness{live: live})
	require.NoError(t, err)
	proxyHandler.SetCachedPasswordForTest(wsID, "test-pw")
	proxyHandler.SetQuotaCaps(maxTopLevel, 25)
	proxyHandler.SetSessionIndex(idx)

	svc := &mockServices{auth: auth, metrics: met, workspace: ws}
	return NewRouter(svc, log, proxyHandler, RouterConfig{Debug: false}), ws, proxyHandler
}

// TestSessionsNew_S2_GhostFilledCap_GatePassFreesIt — criterion 2. The
// cap is 4: 2 live sessions plus 2 count-zero ghosts the harness no
// longer has. The background tick has already seen the ghosts once
// (miss counter 1) and holds the current 30 s cadence window, which is
// the normal state between ticks. The creation still succeeds: the
// gate's own pass (outside the cadence window, under the pass lock)
// reaps both ghosts by-ID-confirmed, the recount is 2, and
// EnsureSession runs. The live rows are untouched.
func TestSessionsNew_S2_GhostFilledCap_GatePassFreesIt(t *testing.T) {
	wsID := "ws-s2-gate"
	idx := &gateCapIndex{deleted: map[string]bool{}}
	idx.seed("ses_live1", 4)
	idx.seed("ses_live2", 7)
	idx.seed("ses_ghost1", 0)
	idx.seed("ses_ghost2", 0)
	router, ws, ph := gateCapFixture(t, wsID, idx, map[string]bool{"ses_live1": true, "ses_live2": true}, 4)
	ph.SeedReconcileMissesForTest(wsID, map[string]int{"ses_ghost1": 1, "ses_ghost2": 1})
	require.True(t, ph.StateStore().ClaimReconcileTurn(context.Background(), wsID, 30*time.Second),
		"the tick holds the current cadence window")

	rec := sessionsNewPost(t, router, wsID)

	require.Equal(t, http.StatusOK, rec.Code, "a ghost-filled cap must not refuse after the gate's pass: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"sessionId":"amber-new-session"`, "the created session is answered by its phrase")
	ws.AssertCalled(t, "EnsureSession", mock.Anything, "test-user", wsID, mock.Anything)
	assert.True(t, idx.deleted["ses_ghost1"] && idx.deleted["ses_ghost2"], "the gate's pass reaped both ghosts")
	assert.False(t, idx.deleted["ses_live1"] || idx.deleted["ses_live2"], "live rows are never reaped")
}

// TestSessionsNew_S2_RealCap_StillRefuses — the gate's pass frees only
// ghosts: a cap that live sessions fill still answers the 429 after the
// pass, and a retry inside the gate cooldown runs no second pass.
func TestSessionsNew_S2_RealCap_StillRefuses(t *testing.T) {
	wsID := "ws-s2-real"
	idx := &gateCapIndex{deleted: map[string]bool{}}
	live := map[string]bool{}
	for _, id := range []string{"ses_a", "ses_b", "ses_c"} {
		idx.seed(id, 2)
		live[id] = true
	}
	router, ws, _ := gateCapFixture(t, wsID, idx, live, 3)

	rec := sessionsNewPost(t, router, wsID)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Contains(t, rec.Body.String(), "max top-level sessions reached")
	assert.Equal(t, 1, idx.passes(), "the gate ran its one pass before refusing")
	assert.Empty(t, idx.deleted)

	rec = sessionsNewPost(t, router, wsID)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Equal(t, 1, idx.passes(), "a retry inside the gate cooldown runs no second pass")
	ws.AssertNotCalled(t, "EnsureSession", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

// TestSessionsNew_S2_UnderCap_NoPass — under the cap the gate never
// spends a harness round trip.
func TestSessionsNew_S2_UnderCap_NoPass(t *testing.T) {
	wsID := "ws-s2-under"
	idx := &gateCapIndex{deleted: map[string]bool{}}
	idx.seed("ses_ghost", 0)
	router, ws, _ := gateCapFixture(t, wsID, idx, map[string]bool{}, 5)

	rec := sessionsNewPost(t, router, wsID)
	require.Equal(t, http.StatusOK, rec.Code)
	ws.AssertCalled(t, "EnsureSession", mock.Anything, "test-user", wsID, mock.Anything)
	assert.Equal(t, 0, idx.passes(), "no pass under the cap")
}
