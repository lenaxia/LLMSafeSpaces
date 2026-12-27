// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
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

// metadataMatches asserts the audit metadata JSON carries the run's counts
// and the applied snapshot (sqlmock.Argument).
type metadataMatches struct{}

func (m metadataMatches) Match(v driver.Value) bool {
	raw, ok := v.(string)
	if !ok {
		return false
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		return false
	}
	applied, _ := got["applied"].(map[string]any)
	return got["updated"] == float64(3) && got["unchanged"] == float64(1) &&
		got["skipped"] == float64(2) && got["failed"] == float64(1) &&
		got["resourcesKept"] == float64(1) &&
		applied != nil && applied["idleTimeoutSeconds"] == float64(7200) &&
		applied["memoryLimit"] == "16Gi"
}

func auditResult() *types.ApplyWorkspaceDefaultsResult {
	return &types.ApplyWorkspaceDefaultsResult{
		Updated: 3, Unchanged: 1, Skipped: 2, ResourcesKept: 1,
		Failed:  []types.ApplyWorkspaceDefaultsFailure{{WorkspaceID: "ws-x", Error: "denied"}},
		Applied: types.AppliedWorkspaceDefaults{IdleTimeoutSeconds: 7200, MemoryLimit: "16Gi"},
	}
}

func TestAdminApplyDefaults_AuditRowWritten(t *testing.T) {
	db, sm, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	sm.ExpectExec(`INSERT INTO audit_log \(actor_id, domain, action, target_id, metadata\)\s+VALUES \(\$1, 'admin', 'workspace_apply_defaults', \$2, \$3\)`).
		WithArgs("admin-1", "all-workspaces", metadataMatches{}).
		WillReturnResult(sqlmock.NewResult(1, 1))

	w := serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(&stubDefaultsApplier{res: auditResult()}, db, defaultsHandlerLogger()))
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, sm.ExpectationsWereMet(), "the audit INSERT must be executed with the admin/workspace_apply_defaults shape")
}

func TestAdminApplyDefaults_AuditLogFailure_DoesNotFailRequest(t *testing.T) {
	db, sm, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	sm.ExpectExec(`INSERT INTO audit_log`).WillReturnError(assert.AnError)

	stub := &stubDefaultsApplier{res: auditResult()}
	w := serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(stub, db, defaultsHandlerLogger()))
	assert.Equal(t, http.StatusOK, w.Code, "the fleet change already happened; an audit hiccup must not report failure")
	assert.Contains(t, w.Body.String(), `"updated":3`)
	require.NoError(t, sm.ExpectationsWereMet())
}

func TestAdminApplyDefaults_NilDB_DoesNotPanic(t *testing.T) {
	stub := &stubDefaultsApplier{res: auditResult()}
	assert.NotPanics(t, func() {
		w := serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(stub, nil, defaultsHandlerLogger()))
		assert.Equal(t, http.StatusOK, w.Code)
	})
}

func TestAdminApplyDefaults_ServiceError_WritesNoAuditRow(t *testing.T) {
	db, sm, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	stub := &stubDefaultsApplier{err: errors.New("boom")}
	w := serveApplyDefaults(NewAdminWorkspaceDefaultsHandler(stub, db, defaultsHandlerLogger()))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	require.NoError(t, sm.ExpectationsWereMet(), "no audit row for a run that wrote nothing")
}
