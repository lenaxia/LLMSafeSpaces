// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// tsk-crimson-tanker-endures: POST /api/v1/workspaces with a harness the
// controller cannot deliver answers the typed 422 at create time, and the
// body names the code and the reason (the service-level refusal is pinned
// in services/workspace/harness_deliverability_test.go).
func TestCreateWorkspace_HarnessNotDeliverableIs422Typed(t *testing.T) {
	f := newWorkspaceQuotaFixture(t, nil, false)
	const reason = `workspace harness "pi" requires the agentd sidecar topology (supervise-pi is a PID-1 supervisor; set helm agentdSidecar.enabled on this controller)`
	f.ws.On("CreateWorkspace", mock.Anything, "test-user", mock.MatchedBy(func(r types.CreateWorkspaceRequest) bool {
		return r.Harness == "pi"
	})).Return(nil, apierrors.NewHarnessNotDeliverableError("pi", reason)).Once()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces",
		strings.NewReader(`{"name":"p","runtime":"python","harness":"pi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer x")
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "harness_not_deliverable")
	assert.Contains(t, w.Body.String(), "agentd sidecar topology")
	f.ws.AssertExpectations(t)
}
