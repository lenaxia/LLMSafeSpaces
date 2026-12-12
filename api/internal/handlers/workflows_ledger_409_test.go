// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Ledger item 5 regression: the 409 on a concurrent manual workflow_run
// names the in-flight run so a caller can poll it directly —
// {"error":"already_running","runId":...,"hint":...} — keeping the
// already_running code. Born-red on the pre-sweep code, which answered
// the bare {"error":"already_running"}.

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

const ledgerAlreadyRunningHint = "wait for the active run to finish or poll workflow_runs"

func TestWorkflowRun_Ledger5_AlreadyRunningNamesActiveRun(t *testing.T) {
	validSpec := `{"nodes":[{"id":"start","type":"script","data":{"language":"python","handler":"def handler(i): return {}"}}],"edges":[]}`

	cases := []struct {
		name    string
		storeFn func(*mockWorkflowStore)
	}{
		{
			name: "typed error carries the active run id",
			storeFn: func(s *mockWorkflowStore) {
				s.createRunErr = &wf.ConcurrentRunError{ActiveRunID: "run-99"}
			},
		},
		{
			name: "bare sentinel degrades to the code without a run id",
			storeFn: func(s *mockWorkflowStore) {
				s.createRunErr = wf.ErrConcurrentRun
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockWorkflowStore()
			wsID := "ws-1"
			store.workflows["wf-1"] = &wf.WorkflowRow{
				ID: "wf-1", OwnerType: "user", OwnerID: "test-user",
				SpecYAML: validSpec, SpecJSON: json.RawMessage(validSpec),
				TargetWorkspaceID: &wsID, Status: "active",
			}
			tc.storeFn(store)
			r := setupWorkflowRouter(t, store, &mockQuotaChecker{values: map[string]int{}})

			w := doWFRequest(t, r, "POST", "/api/v1/me/workflows/wf-1/runs", map[string]any{
				"input": map[string]any{"x": 1},
			})
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

			var body map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			assert.Equal(t, "already_running", body["error"], "the machine-readable code stays")

			var wantErr *wf.ConcurrentRunError
			if errors.As(store.createRunErr, &wantErr) && wantErr.ActiveRunID != "" {
				assert.Equal(t, wantErr.ActiveRunID, body["runId"],
					"the 409 must name the in-flight run")
				assert.Equal(t, ledgerAlreadyRunningHint, body["hint"])
			} else {
				assert.NotContains(t, body, "runId",
					"a store that cannot resolve the active run keeps the terse code shape")
			}
		})
	}
}
