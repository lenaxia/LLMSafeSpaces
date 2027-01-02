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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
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
