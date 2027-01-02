// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// dev_preview_activity_test.go — settings audit S3 / F4: authenticated
// dev-preview traffic (the idGroup route: auth + workspace-access
// middleware) is a human using the workspace and records activity. A
// request that never reaches the pod does not.

func TestDevPreviewHandler_ProxiedRequestRecordsActivity(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer backend.Close()
	backendAddr := backend.Listener.Addr().String()
	idx := strings.LastIndex(backendAddr, ":")

	wsGetter := &devPreviewMockWorkspaceGetter{workspaces: map[string]*v1.Workspace{
		"ws-1": activeWorkspaceWithDevPreview("ws-1", backendAddr[:idx], true),
	}}
	h := newDevPreviewHandlerForTest(t, wsGetter, &devPreviewMockPasswordProvider{passwords: map[string]string{"ws-1": "pass"}})
	h.agentdPort = backendAddr[idx+1:]
	rec := &fakeActivityRecorder{}
	h.SetActivityRecorder(rec)

	ts := httptest.NewServer(setupDevPreviewRouter(h))
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/v1/workspaces/ws-1/dev-preview/5173/")
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, []string{"ws-1"}, rec.recorded())
}

func TestDevPreviewHandler_RejectedRequestDoesNotRecordActivity(t *testing.T) {
	wsGetter := &devPreviewMockWorkspaceGetter{workspaces: map[string]*v1.Workspace{
		"ws-off": activeWorkspaceWithDevPreview("ws-off", "10.0.0.1", false),
	}}
	h := newDevPreviewHandlerForTest(t, wsGetter, &devPreviewMockPasswordProvider{passwords: map[string]string{}})
	rec := &fakeActivityRecorder{}
	h.SetActivityRecorder(rec)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-off/dev-preview/5173/", nil)
	setupDevPreviewRouter(h).ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Empty(t, rec.recorded(), "a request refused before the pod is not activity")
}
