// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// tsk-junior-henna-wounds × ID1: the orchestrator provisioner's registry
// birth, driven through the REAL sessionindex.Service (mock DB below it)
// and a real orchestrator converge wired to the handler's provisioner.
//   - the provisioned session's row is born by Create with created
//     evidence, its title is set, and the pointer CASes pending → id;
//   - a Create refusal is non-fatal: the pointer still CASes (the
//     adopter self-heals the row) and the refusal is counted on
//     session_registry_create_total.

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

const provisionedOrchID = "ses_orch_provisioned"

func createdBirth(b types.SessionBirth) bool {
	return b.Evidence == types.SessionEvidenceCreated && b.Parent == ""
}

// provisionConvergeHandler wires the real registry over db and a pending
// pointer whose converge provisions through h.provisionOrchestratorSession.
func provisionConvergeHandler(t *testing.T, db *mocks.MockDatabaseService) (*ProxyHandler, *memOrchBackend) {
	t.Helper()
	h := newProxyHandlerForAdapterTest(t)
	h.SetSessionIndex(sessionindex.New(db, nil))
	h.adapter = &mockAdapter{
		createSessionFn: func(_ context.Context, _, _, title string) (*session.Session, error) {
			assert.Equal(t, orchestratorSessionTitle, title)
			return &session.Session{ID: provisionedOrchID}, nil
		},
	}
	b := &memOrchBackend{
		ptr:        orchestrator.Pointer{Value: orchestrator.PendingValue, Valid: true},
		known:      map[string]bool{},
		ineligible: map[string]string{},
	}
	h.SetOrchestrator(orchestrator.New(b, h.provisionOrchestratorSession, h.probeOrchestratorSession))
	return h, b
}

func registryCreateCount(t *testing.T, result string) float64 {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() != "session_registry_create_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			labels := map[string]string{}
			for _, lp := range m.GetLabel() {
				labels[lp.GetName()] = lp.GetValue()
			}
			if labels["result"] == result && labels["origin"] == "user" {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func TestProvisionOrchestrator_RowBornWithCreatedEvidenceAndTitled(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", provisionedOrchID, mock.MatchedBy(createdBirth)).
		Return("brisk-orchid-leads", nil).Once()
	db.On("UpsertSessionTitle", mock.Anything, "ws-1", provisionedOrchID, orchestratorSessionTitle).Return(nil).Once()
	h, b := provisionConvergeHandler(t, db)
	before := registryCreateCount(t, string(types.SessionEvidenceCreated))

	out, err := h.orch.Converge(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Equal(t, orchestrator.OutcomeProvisioned, out)
	assert.Equal(t, provisionedOrchID, b.current(), "the pointer CASes pending → the provisioned id")

	db.AssertExpectations(t)
	db.AssertNumberOfCalls(t, "EnsureSessionRegistered", 1)
	assert.Equal(t, before+1, registryCreateCount(t, string(types.SessionEvidenceCreated)),
		"the birth is counted as created evidence")
	assert.Equal(t, "brisk-orchid-leads", h.sessionIndex.ResolveShortID("ws-1", provisionedOrchID),
		"the provisioned session holds a registry phrase")
}

func TestProvisionOrchestrator_CreateRefusalIsNonFatal(t *testing.T) {
	db := &mocks.MockDatabaseService{}
	db.On("EnsureSessionRegistered", mock.Anything, "ws-1", provisionedOrchID, mock.MatchedBy(createdBirth)).
		Return("", errors.New("connection reset by peer")).Once()
	db.On("UpsertSessionTitle", mock.Anything, "ws-1", provisionedOrchID, orchestratorSessionTitle).
		Return(types.ErrSessionUnknown).Maybe()
	h, b := provisionConvergeHandler(t, db)
	before := registryCreateCount(t, "error")

	out, err := h.orch.Converge(context.Background(), "ws-1")
	require.NoError(t, err, "a registry refusal does not fail the provision")
	assert.Equal(t, orchestrator.OutcomeProvisioned, out)
	assert.Equal(t, provisionedOrchID, b.current(), "the pointer still CASes; the adopter heals the row")
	db.AssertNumberOfCalls(t, "EnsureSessionRegistered", 1)
	assert.Equal(t, before+1, registryCreateCount(t, "error"), "the refusal is counted")
}
