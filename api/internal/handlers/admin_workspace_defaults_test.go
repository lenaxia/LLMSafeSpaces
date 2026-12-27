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

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

type stubDefaultsApplier struct {
	res   *types.ApplyWorkspaceDefaultsResult
	err   error
	calls int
}

func (s *stubDefaultsApplier) ApplyDefaultsToExistingWorkspaces(context.Context) (*types.ApplyWorkspaceDefaultsResult, error) {
	s.calls++
	return s.res, s.err
}

func defaultsHandlerLogger() *lmocks.MockLogger {
	l := lmocks.NewMockLogger()
	l.On("Info", mock.Anything, mock.Anything).Maybe()
	l.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	l.On("Warn", mock.Anything, mock.Anything).Maybe()
	return l
}

func serveApplyDefaults(h *AdminWorkspaceDefaultsHandler) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/apply", func(c *gin.Context) { c.Set("userID", "admin-1"); c.Next() }, h.ApplyDefaults)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/apply", nil))
	return w
}

func TestAdminApplyDefaults_ReturnsResult(t *testing.T) {
	stub := &stubDefaultsApplier{res: &types.ApplyWorkspaceDefaultsResult{
		Updated: 3, Unchanged: 1, Skipped: 2, Failed: []types.ApplyWorkspaceDefaultsFailure{},
		Applied: types.AppliedWorkspaceDefaults{IdleTimeoutSeconds: 7200},
	}}
	w := serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(stub, nil, defaultsHandlerLogger()))

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 1, stub.calls)
	var got types.ApplyWorkspaceDefaultsResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, 3, got.Updated)
	assert.Equal(t, int64(7200), got.Applied.IdleTimeoutSeconds)
}

func TestAdminApplyDefaults_PartialFailureIsStill200WithFailures(t *testing.T) {
	stub := &stubDefaultsApplier{res: &types.ApplyWorkspaceDefaultsResult{
		Updated: 1, Failed: []types.ApplyWorkspaceDefaultsFailure{{WorkspaceID: "ws-x", Error: "denied"}},
	}}
	w := serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(stub, nil, defaultsHandlerLogger()))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "ws-x")
}

func TestAdminApplyDefaults_ServiceErrorMapsStatus(t *testing.T) {
	stub := &stubDefaultsApplier{err: apierrors.NewServiceUnavailableError("settings_unavailable", "no settings", errors.New("nil"))}
	w := serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(stub, nil, defaultsHandlerLogger()))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)

	stub = &stubDefaultsApplier{err: errors.New("boom")}
	w = serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(stub, nil, defaultsHandlerLogger()))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestAdminApplyDefaults_NilApplierIsUnavailable(t *testing.T) {
	w := serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(nil, nil, defaultsHandlerLogger()))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}
