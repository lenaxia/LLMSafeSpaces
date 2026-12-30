// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// tsk-junior-henna-wounds: a platform-disabled trigger lists its
// disabledReason; an enabled one carries no key.
func TestTriggerList_SurfacesDisabledReason(t *testing.T) {
	store := newMockTriggerStore()
	r := setupTriggerRouter(t, store, &mockQuotaChecker{values: map[string]int{}}, &mockEncryptor{})
	store.triggers["t-gone"] = &wf.TriggerRow{
		ID: "t-gone", OwnerType: "user", OwnerID: "test-user",
		Name: "send-gate", Enabled: false, SourceType: types.TriggerSourceCron,
		WorkspaceID: strPtrWF("ws-1"), Prompt: "p",
		DisabledReason: wf.DisabledReasonDestinationNotFound,
	}
	store.triggers["t-ok"] = &wf.TriggerRow{
		ID: "t-ok", OwnerType: "user", OwnerID: "test-user",
		Name: "fine", Enabled: true, SourceType: types.TriggerSourceCron,
		WorkspaceID: strPtrWF("ws-1"), Prompt: "p",
	}

	w := doTriggerRequest(t, r, "GET", "/api/v1/me/triggers", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Triggers []map[string]json.RawMessage `json:"triggers"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Triggers, 2)
	for _, row := range resp.Triggers {
		var id string
		require.NoError(t, json.Unmarshal(row["id"], &id))
		raw, present := row["disabledReason"]
		if id == "t-ok" {
			assert.False(t, present, "an enabled trigger carries no disabledReason")
			continue
		}
		require.True(t, present, "a platform-disabled trigger must list its disabledReason")
		var reason string
		require.NoError(t, json.Unmarshal(raw, &reason))
		assert.Equal(t, "destination_not_found", reason)
	}
}
