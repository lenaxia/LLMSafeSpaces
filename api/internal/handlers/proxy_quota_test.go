// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/stretchr/testify/require"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/lenaxia/llmsafespaces/api/internal/mocks"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func TestCheckProxyQuota_NilMetering_PassThrough(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &ProxyHandler{logger: &testLogger{}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)

	assert.True(t, h.checkProxyQuota(c, &v1.Workspace{}), "nil metering should pass through")
}

func TestCheckProxyQuota_NoUserID_PassThrough(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ms := new(mocks.MockMeteringService)
	h := &ProxyHandler{logger: &testLogger{}, meteringSvc: ms}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)

	assert.True(t, h.checkProxyQuota(c, &v1.Workspace{}), "no userID should pass through")
}

func TestCheckProxyQuota_CanaryWorkspace_Bypassed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ms := new(mocks.MockMeteringService)
	h := &ProxyHandler{logger: &testLogger{}, meteringSvc: ms}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Set("userID", "user-123")

	ws := &v1.Workspace{}
	ws.Labels = map[string]string{"llmsafespaces.dev/canary": "true"}

	assert.True(t, h.checkProxyQuota(c, ws), "canary workspace should bypass quota")
	ms.AssertNotCalled(t, "CheckQuota")
}

func TestCheckProxyQuota_QuotaAllowed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ms := new(mocks.MockMeteringService)
	ms.On("CheckQuota", mock.Anything, mock.Anything, "llm_tokens").Return(true, int64(10), nil)
	ms.On("ReserveQuota", mock.Anything, mock.Anything, "llm_request", int64(1)).Return(true, int64(9), nil)
	h := &ProxyHandler{logger: &testLogger{}, meteringSvc: ms}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Set("userID", "user-123")

	assert.True(t, h.checkProxyQuota(c, &v1.Workspace{}), "allowed quota should return true")
	ms.AssertExpectations(t)
}

func TestCheckProxyQuota_RequestReservationDenied_Returns429(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ms := new(mocks.MockMeteringService)
	ms.On("CheckQuota", mock.Anything, mock.Anything, "llm_tokens").Return(true, int64(10), nil)
	ms.On("ReserveQuota", mock.Anything, mock.Anything, "llm_request", int64(1)).Return(false, int64(0), nil)
	h := &ProxyHandler{logger: &testLogger{}, meteringSvc: ms}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Set("userID", "user-123")

	assert.False(t, h.checkProxyQuota(c, &v1.Workspace{}), "denied reservation should return false")
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
}

// #768b: quota enforcement fails CLOSED. The pre-fix behavior (fail-open
// on DB error — a transient outage silently disabled quota entirely) is
// the bug; this test is the inverted pin.
func TestCheckProxyQuota_CheckQuotaError_FailsClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ms := new(mocks.MockMeteringService)
	ms.On("CheckQuota", mock.Anything, mock.Anything, "llm_tokens").Return(true, int64(0), context.DeadlineExceeded)
	h := &ProxyHandler{logger: &testLogger{}, meteringSvc: ms}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Set("userID", "user-123")

	assert.False(t, h.checkProxyQuota(c, &v1.Workspace{}),
		"DB error must fail closed — enforcement unavailable, not disabled (#768b)")
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func newQuotaGinContext() (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-q/session-quota", nil)
	return c, w
}

func TestSessionQuotaHandler_HappyPath(t *testing.T) {
	h := &ProxyHandler{logger: &testLogger{}}
	h.SetQuotaCaps(75, 25)
	h.SetSessionIndex(&quotaIndexFake{topLevel: 23})
	h.SetFleetCount(func(ctx context.Context, workspaceID string) (int, error) { return 18, nil })

	c, w := newQuotaGinContext()
	h.SessionQuotaHandler(c, "ws-q")

	require.Equal(t, http.StatusOK, w.Code)
	var q SessionQuota
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &q))
	assert.Equal(t, 75, q.MaxTopLevelSessions)
	assert.Equal(t, 23, q.TopLevelSessions)
	assert.Equal(t, 25, q.MaxWorkerSessions)
	assert.Equal(t, 18, q.WorkerSessions)
	assert.False(t, q.CreationDisabled, "under both caps: creation enabled")
}

// TestSessionQuotaHandler_CountErrorSurfacesDegraded — rule 3 (never
// swallow): a DB error on EITHER count serves the DEGRADED marker (the
// operator sees the quota surface went blind) — never a silent 0 as
// the "live count".
func TestSessionQuotaHandler_CountErrorSurfacesDegraded(t *testing.T) {
	h := &ProxyHandler{logger: &testLogger{}}
	h.SetQuotaCaps(75, 25)
	h.SetSessionIndex(&quotaIndexFake{err: errors.New("db down")})
	h.SetFleetCount(func(ctx context.Context, workspaceID string) (int, error) { return 0, errors.New("fleet db down") })

	c, w := newQuotaGinContext()
	h.SessionQuotaHandler(c, "ws-q")

	require.Equal(t, http.StatusOK, w.Code, "the quota surface degrades honestly (200, not a fabricated refusal)")
	var q SessionQuota
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &q))
	assert.True(t, q.Degraded, "the degraded marker surfaces (the operator sees the blindness)")
}

// TestSessionQuotaHandler_UnwiredSeamsServeZeros — the unwired shape:
// nil seams serve the caps with zero counts (the struct-literal
// constructions — the tests' shape; never a panic).
func TestSessionQuotaHandler_UnwiredSeamsServeZeros(t *testing.T) {
	h := &ProxyHandler{logger: &testLogger{}}
	h.SetQuotaCaps(75, 25)

	c, w := newQuotaGinContext()
	h.SessionQuotaHandler(c, "ws-q")

	require.Equal(t, http.StatusOK, w.Code)
	var q SessionQuota
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &q))
	assert.Equal(t, 75, q.MaxTopLevelSessions)
	assert.Equal(t, 0, q.TopLevelSessions)
	assert.Equal(t, 25, q.MaxWorkerSessions)
}

// TestSessionQuotaHandler_CreationDisabledAtCap — at the top-level cap
// the surface carries the creation-disabled flag with the freeing
// lever (the owner's ruling: the limits displayed so the user knows
// what's going on).
func TestSessionQuotaHandler_CreationDisabledAtCap(t *testing.T) {
	h := &ProxyHandler{logger: &testLogger{}}
	h.SetQuotaCaps(75, 25)
	h.SetSessionIndex(&quotaIndexFake{topLevel: 75})

	c, w := newQuotaGinContext()
	h.SessionQuotaHandler(c, "ws-q")

	var q SessionQuota
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &q))
	assert.True(t, q.CreationDisabled, "at the cap: creation disabled")
	assert.Contains(t, q.Reason, "delete sessions to make room",
		"the freeing lever displayed (archiving does NOT free capacity)")
}

// quotaIndexFake is the partial session-index fake: ONLY
// CountTopLevelSessions is answered (the quota surface's own seam) —
// any other call would hit the nil-embedded interface and panic, so a
// wired-but-wrong path fails loud instead of passing vacuously.
type quotaIndexFake struct {
	interfaces.SessionIndexService
	topLevel int
	err      error
}

func (f *quotaIndexFake) CountTopLevelSessions(ctx context.Context, workspaceID string) (int, error) {
	return f.topLevel, f.err
}

// TestSessionQuotaHandler_ClassCountsShowEachCap — S8 criterion 3: the
// quota surface carries EACH cap's count — the top-level (the user's
// own sessions), the fleet claims, and the two retention classes the
// top-level count excludes: retained worker sessions against the 50
// and preserved routine sessions against the routine cap.
func TestSessionQuotaHandler_ClassCountsShowEachCap(t *testing.T) {
	h := &ProxyHandler{logger: &testLogger{}}
	h.SetQuotaCaps(75, 25)
	h.SetWorkerRetentionCap(50)
	h.SetRoutineRetentionCap(25)
	h.SetSessionIndex(&quotaIndexFake{topLevel: 4})
	h.SetFleetCount(func(ctx context.Context, workspaceID string) (int, error) { return 3, nil })
	h.SetSessionClassCounts(func(ctx context.Context, workspaceID string) (SessionClassCounts, error) {
		require.Equal(t, "ws-q", workspaceID)
		return SessionClassCounts{RetainedWorkers: 50, PreservedRoutines: 10}, nil
	})

	c, w := newQuotaGinContext()
	h.SessionQuotaHandler(c, "ws-q")

	require.Equal(t, http.StatusOK, w.Code)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	assert.EqualValues(t, 4, raw["topLevelSessions"])
	assert.EqualValues(t, 75, raw["maxTopLevelSessions"])
	assert.EqualValues(t, 3, raw["workerSessions"])
	assert.EqualValues(t, 25, raw["maxWorkerSessions"])
	assert.EqualValues(t, 50, raw["retainedWorkerSessions"])
	assert.EqualValues(t, 50, raw["maxRetainedWorkerSessions"])
	assert.EqualValues(t, 10, raw["routineSessions"])
	assert.EqualValues(t, 25, raw["maxRoutineSessions"])
	assert.Equal(t, false, raw["creationDisabled"],
		"50 workers + 10 routines beside 4 user sessions leave creation enabled")
	_, degraded := raw["degraded"]
	assert.False(t, degraded)
}

// A class-count error degrades the surface (rule 3) but keeps the caps
// displayed; the counts are omitted, never a silent 0.
func TestSessionQuotaHandler_ClassCountErrorDegrades(t *testing.T) {
	h := &ProxyHandler{logger: &testLogger{}}
	h.SetQuotaCaps(75, 25)
	h.SetWorkerRetentionCap(50)
	h.SetRoutineRetentionCap(25)
	h.SetSessionIndex(&quotaIndexFake{topLevel: 4})
	h.SetSessionClassCounts(func(ctx context.Context, workspaceID string) (SessionClassCounts, error) {
		return SessionClassCounts{}, errors.New("db down")
	})

	c, w := newQuotaGinContext()
	h.SessionQuotaHandler(c, "ws-q")

	var raw map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	assert.Equal(t, true, raw["degraded"])
	assert.EqualValues(t, 50, raw["maxRetainedWorkerSessions"])
	assert.EqualValues(t, 25, raw["maxRoutineSessions"])
	_, hasWorkers := raw["retainedWorkerSessions"]
	_, hasRoutines := raw["routineSessions"]
	assert.False(t, hasWorkers, "an unreadable count is omitted, never a silent 0")
	assert.False(t, hasRoutines)
}

// Unwired class seam: the class legs are absent (the pre-S8 payload).
func TestSessionQuotaHandler_UnwiredClassSeamOmitsClassLegs(t *testing.T) {
	h := &ProxyHandler{logger: &testLogger{}}
	h.SetQuotaCaps(75, 25)
	c, w := newQuotaGinContext()
	h.SessionQuotaHandler(c, "ws-q")
	var raw map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	for _, k := range []string{"maxRetainedWorkerSessions", "retainedWorkerSessions", "maxRoutineSessions", "routineSessions"} {
		_, ok := raw[k]
		assert.False(t, ok, k)
	}
}
