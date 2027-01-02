// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// #1756 post-union finding 2 pins: the registry pull feeds agentd's
// replica of the phrase→harness-id mapping. The payload's `sessionID`
// is the CANONICAL harness id (InternalID) — the post-#1756 wire `ID`
// is the phrase and would poison the replica phrase→phrase — and rows
// without a minted phrase are skipped (the replica's install rejects
// empty short ids).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

type fakePodRegistry struct {
	registered []string // "ws/session"
	births     []types.SessionBirth
}

func (f *fakePodRegistry) Create(_ context.Context, workspaceID, sessionID string, birth types.SessionBirth) (string, error) {
	f.registered = append(f.registered, workspaceID+"/"+sessionID)
	f.births = append(f.births, birth)
	return "minted-for-" + sessionID, nil
}

type fakeRegistryLister struct {
	items []types.SessionListItem
}

func (f *fakeRegistryLister) ListSessionIndex(_ context.Context, _ string) ([]types.SessionListItem, error) {
	return f.items, nil
}

func newPodSessionRegistryRouter(t *testing.T, lister *fakeRegistryLister) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	reviewer := &fakeTokenReviewer{username: "system:serviceaccount:" + testRenameNamespace + ":workspace-ws-1"}
	lookup := &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: "ws-1", UserID: "user-7"}}
	h := NewPodSessionRegistryHandler(reviewer, lookup, &fakePodRegistry{}, lister, testRenameNamespace)
	r.GET("/internal/v1/session-registry", h.List)
	return r
}

func TestPodSessionRegistry_ListCarriesInternalIDAndSkipsUnminted(t *testing.T) {
	lister := &fakeRegistryLister{items: []types.SessionListItem{
		{ID: "amber-falcon-glides", InternalID: "ses-1", ShortID: "amber-falcon-glides"},
		{ID: "ses-2", InternalID: "ses-2"}, // never minted — must be skipped
		{ID: "calm-otter-2-naps", InternalID: "ses-3", ShortID: "calm-otter-2-naps"},
	}}
	r := newPodSessionRegistryRouter(t, lister)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/internal/v1/session-registry?workspaceID=ws-1", nil)
	req.Header.Set("Authorization", "Bearer tok")
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"sessions":[
		{"sessionID":"ses-1","shortID":"amber-falcon-glides"},
		{"sessionID":"ses-3","shortID":"calm-otter-2-naps"}
	]}`, w.Body.String(),
		"sessionID must be the harness id (InternalID); unminted rows are skipped")
}

// --- POST /internal/v1/session-register (session anti-entropy ID1) ---

func podRegister(t *testing.T, reg *fakePodRegistry, probe func(context.Context, string, string) sessionindex.AdoptProbeResult, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	reviewer := &fakeTokenReviewer{username: "system:serviceaccount:" + testRenameNamespace + ":workspace-ws-1"}
	lookup := &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: "ws-1", UserID: "user-7"}}
	h := NewPodSessionRegistryHandler(reviewer, lookup, reg, &fakeRegistryLister{}, testRenameNamespace)
	if probe != nil {
		h.SetSessionProbe(probe)
	}
	r.POST("/internal/v1/session-register", h.Register)
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/session-register",
		strings.NewReader(`{"workspaceID":"ws-1","sessionID":"`+sessionID+`"}`))
	req.Header.Set("Authorization", "Bearer pod-token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// The pod's emission arm registers subagents too: the by-id probe hands
// the registry's Create the harness's parent, so the row is born linked
// (never counted as top-level, even for its first write).
func TestPodSessionRegister_ProbeParentRidesTheBirth(t *testing.T) {
	reg := &fakePodRegistry{}
	probe := func(context.Context, string, string) sessionindex.AdoptProbeResult {
		return sessionindex.AdoptProbeResult{Verdict: sessionindex.AdoptLive, Parent: "ses_parent"}
	}
	rec := podRegister(t, reg, probe, "ses_child")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, reg.births, 1)
	assert.Equal(t, types.SessionBirth{Evidence: types.SessionEvidencePod, Harness: "opencode", Parent: "ses_parent"}, reg.births[0])
}

// An id the harness definitively does not hold births no row (404).
func TestPodSessionRegister_ProbeGoneCreatesNoRow(t *testing.T) {
	reg := &fakePodRegistry{}
	probe := func(context.Context, string, string) sessionindex.AdoptProbeResult {
		return sessionindex.AdoptProbeResult{Verdict: sessionindex.AdoptGone}
	}
	rec := podRegister(t, reg, probe, "ses_gone")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, reg.registered, "a definitively gone session is never created")
}

// An indeterminate probe (or none wired) keeps the pod's own report as
// the existence evidence: a parentless birth, as before ID1.
func TestPodSessionRegister_IndeterminateProbeKeepsPodEvidence(t *testing.T) {
	for name, probe := range map[string]func(context.Context, string, string) sessionindex.AdoptProbeResult{
		"indeterminate": func(context.Context, string, string) sessionindex.AdoptProbeResult {
			return sessionindex.AdoptProbeResult{Verdict: sessionindex.AdoptIndeterminate}
		},
		"unwired": nil,
	} {
		reg := &fakePodRegistry{}
		rec := podRegister(t, reg, probe, "ses_x")
		require.Equal(t, http.StatusOK, rec.Code, name)
		require.Len(t, reg.births, 1, name)
		assert.Equal(t, types.SessionBirth{Evidence: types.SessionEvidencePod, Harness: "opencode"}, reg.births[0], name)
	}
}

// errPodRegistry answers every Create with one fixed error.
type errPodRegistry struct{ err error }

func (f *errPodRegistry) Create(context.Context, string, string, types.SessionBirth) (string, error) {
	return "", f.err
}

// levelLogger records the level of every line.
type levelLogger struct {
	mu    sync.Mutex
	lines []string // "level:msg"
}

func (l *levelLogger) add(level, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level+":"+msg)
}
func (l *levelLogger) Debug(msg string, _ ...interface{})             { l.add("debug", msg) }
func (l *levelLogger) Info(msg string, _ ...interface{})              { l.add("info", msg) }
func (l *levelLogger) Warn(msg string, _ ...interface{})              { l.add("warn", msg) }
func (l *levelLogger) Error(msg string, _ error, _ ...interface{})    { l.add("error", msg) }
func (l *levelLogger) Fatal(msg string, _ error, _ ...interface{})    { l.add("fatal", msg) }
func (l *levelLogger) With(...interface{}) interfaces.LoggerInterface { return l }
func (l *levelLogger) Sync() error                                    { return nil }

func (l *levelLogger) count(level string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if strings.HasPrefix(s, level+":") {
			n++
		}
	}
	return n
}

func newRegisterRouter(t *testing.T, registry podSessionRegistry, logger *levelLogger) (*gin.Engine, *PodSessionRegistryHandler) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	reviewer := &fakeTokenReviewer{username: "system:serviceaccount:" + testRenameNamespace + ":workspace-ws-1"}
	lookup := &fakeBootstrapLookup{ws: &types.WorkspaceMetadata{ID: "ws-1", UserID: "user-7"}}
	h := NewPodSessionRegistryHandler(reviewer, lookup, registry, &fakeRegistryLister{}, testRenameNamespace)
	h.SetLogger(logger)
	r.POST("/internal/v1/session-register", h.Register)
	return r, h
}

func postRegister(r *gin.Engine, sessionID string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/session-register",
		strings.NewReader(`{"workspaceID":"ws-1","sessionID":"`+sessionID+`"}`))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

// A register of a tombstoned session answers the typed 410 (not 500) and
// never logs at error; each refusal logs at debug, and the window's total
// is logged once at info when the window's timer fires — a burst followed
// by silence still logs its count.
func TestPodSessionRegistry_RegisterTombstonedAnswersTyped410(t *testing.T) {
	logger := &levelLogger{}
	r, h := newRegisterRouter(t, &errPodRegistry{err: fmt.Errorf("create: %w", types.ErrSessionTombstoned)}, logger)
	var armed []func()
	h.tombstonedAfterFn = func(d time.Duration, f func()) {
		assert.Equal(t, tombstonedSummaryWindow, d)
		armed = append(armed, f)
	}

	for i := 0; i < 3; i++ {
		w := postRegister(r, "ses_d2fac14fbffe5R3AIXKPGw8Hwb")
		require.Equal(t, http.StatusGone, w.Code)
		assert.JSONEq(t, `{"code":"session_gone","reason":"tombstoned","error":"session deleted"}`, w.Body.String())
	}
	assert.Equal(t, 0, logger.count("error"), "a tombstoned refusal is expected, never an error line")
	assert.Equal(t, 0, logger.count("warn"))
	assert.Equal(t, 3, logger.count("debug"))
	require.Len(t, armed, 1, "one timer per window, armed by its first refusal")
	assert.Equal(t, 0, logger.count("info"), "no summary before the window closes")

	// Silence after the burst: the timer alone flushes the total.
	armed[0]()
	assert.Equal(t, 1, logger.count("info"), "the burst's total is logged without a further refusal")

	// The next refusal opens a new window.
	require.Equal(t, http.StatusGone, postRegister(r, "ses_other").Code)
	require.Len(t, armed, 2)
	armed[1]()
	assert.Equal(t, 2, logger.count("info"))
}

// Any other registry failure keeps the 500 and the error line.
func TestPodSessionRegistry_RegisterOtherFailureStays500(t *testing.T) {
	logger := &levelLogger{}
	r, _ := newRegisterRouter(t, &errPodRegistry{err: errors.New("db down")}, logger)

	w := postRegister(r, "ses_live")
	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "tombstoned")
	assert.Equal(t, 1, logger.count("error"))
}
