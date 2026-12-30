// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Settings audit S6 (F13): email.* are Helm-only. Before, with Helm email
// unset, the four keys were admin-editable, stored, and never read (the
// mailer reads cfg.Email only) — an admin set "ses" and got "provider is
// noop". Now PUT is 409 regardless, and the schema serves them readOnly
// plus requiresRestart on the boot-read keys (F14).

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminSettings_EmailPut409_EvenWhenHelmUnset(t *testing.T) {
	r, store := setupSettingsRouter("admin")
	for _, key := range []string{"email.provider", "email.sesRegion", "email.fromAddress", "email.baseUrl"} {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("PUT", "/api/v1/admin/settings/"+key, bytes.NewBufferString(`{"value":"ses"}`))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusConflict, w.Code, "%s: %s", key, w.Body.String())
		_, stored := store.instanceData[key]
		assert.False(t, stored, "%s must not be stored", key)
	}
}

func TestAdminSettingsSchema_ServesReadOnlyAndRequiresRestart(t *testing.T) {
	r, _ := setupSettingsRouter("admin")
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/api/v1/admin/settings/schema", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)
	var resp struct {
		Settings []struct {
			Key             string `json:"key"`
			ReadOnly        bool   `json:"readOnly"`
			RequiresRestart bool   `json:"requiresRestart"`
		} `json:"settings"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	got := map[string][2]bool{}
	for _, s := range resp.Settings {
		got[s.Key] = [2]bool{s.ReadOnly, s.RequiresRestart}
	}
	for _, k := range []string{"email.provider", "email.sesRegion", "email.fromAddress", "email.baseUrl"} {
		assert.True(t, got[k][0], "%s must be served readOnly", k)
	}
	for _, k := range []string{"credentials.bedrockEnabled", "devPreview.enabled", "devPreview.maxResponseBytes", "devPreview.maxConnsPerWorkspace"} {
		assert.True(t, got[k][1], "%s must be served requiresRestart", k)
		assert.False(t, got[k][0], "%s stays editable", k)
	}
	assert.False(t, got["rateLimiting.defaultLimit"][1], "live keys carry no restart flag")
	for _, gone := range []string{"credentials.autoProvision", "workspace.defaultSecurityLevel", "workflows.maxNodeOutputBytes"} {
		_, ok := got[gone]
		assert.False(t, ok, "%s was removed", gone)
	}
}
