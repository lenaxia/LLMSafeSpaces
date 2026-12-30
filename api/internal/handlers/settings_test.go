// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"strings"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/api/internal/middleware"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// mockSettingsStore implements both InstanceStore and UserStore for testing.
type mockSettingsStore struct {
	instanceData map[string]json.RawMessage
	userData     map[string]map[string]json.RawMessage
}

func newMockSettingsStore() *mockSettingsStore {
	return &mockSettingsStore{
		instanceData: make(map[string]json.RawMessage),
		userData:     make(map[string]map[string]json.RawMessage),
	}
}

func (m *mockSettingsStore) GetAllInstanceSettings(_ context.Context) (map[string]json.RawMessage, error) {
	cp := make(map[string]json.RawMessage, len(m.instanceData))
	for k, v := range m.instanceData {
		cp[k] = v
	}
	return cp, nil
}

func (m *mockSettingsStore) SetInstanceSetting(_ context.Context, key string, value json.RawMessage) error {
	m.instanceData[key] = value
	return nil
}

func (m *mockSettingsStore) GetAllUserSettings(_ context.Context, userID string) (map[string]json.RawMessage, error) {
	if m.userData[userID] == nil {
		return map[string]json.RawMessage{}, nil
	}
	cp := make(map[string]json.RawMessage, len(m.userData[userID]))
	for k, v := range m.userData[userID] {
		cp[k] = v
	}
	return cp, nil
}

func (m *mockSettingsStore) SetUserSetting(_ context.Context, userID, key string, value json.RawMessage) error {
	if m.userData[userID] == nil {
		m.userData[userID] = make(map[string]json.RawMessage)
	}
	m.userData[userID][key] = value
	return nil
}

type mockSettingsLogger struct{}

func (l *mockSettingsLogger) Debug(msg string, keysAndValues ...interface{})            {}
func (l *mockSettingsLogger) Info(msg string, keysAndValues ...interface{})             {}
func (l *mockSettingsLogger) Warn(msg string, keysAndValues ...interface{})             {}
func (l *mockSettingsLogger) Error(msg string, err error, keysAndValues ...interface{}) {}
func (l *mockSettingsLogger) Fatal(msg string, err error, keysAndValues ...interface{}) {}
func (l *mockSettingsLogger) With(keysAndValues ...interface{}) pkginterfaces.LoggerInterface {
	return l
}
func (l *mockSettingsLogger) Sync() error { return nil }

func setupSettingsRouter(role string) (*gin.Engine, *mockSettingsStore) {
	gin.SetMode(gin.TestMode)
	store := newMockSettingsStore()
	var logger pkginterfaces.LoggerInterface = &mockSettingsLogger{}

	instanceSvc := settings.NewInstanceService(store, logger)
	userSvc := settings.NewUserService(store, logger)
	handler := NewSettingsHandler(instanceSvc, userSvc)

	r := gin.New()

	// Simulate auth middleware setting userID and userRole
	r.Use(func(c *gin.Context) {
		c.Set("userID", "test-user-1")
		c.Set("userRole", role)
		c.Next()
	})

	// Admin routes
	admin := r.Group("/api/v1/admin/settings")
	admin.Use(middleware.AdminGuard())
	admin.GET("", handler.GetAdminSettings)
	admin.GET("/schema", handler.GetAdminSettingsSchema)
	admin.PUT("/:key", handler.SetAdminSetting)

	// User routes
	user := r.Group("/api/v1/users/me/settings")
	user.GET("", handler.GetUserSettings)
	user.GET("/schema", handler.GetUserSettingsSchema)
	user.PUT("/:key", handler.SetUserSetting)

	return r, store
}

func TestAdminSettings_GET_ReturnsAllSettings(t *testing.T) {
	r, _ := setupSettingsRouter("admin")

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/api/v1/admin/settings", nil)
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["schemaVersion"] == nil {
		t.Error("expected schemaVersion in response")
	}
	settingsMap, ok := resp["settings"].(map[string]any)
	if !ok {
		t.Fatal("expected settings map in response")
	}
	if len(settingsMap) != len(settings.InstanceSettings()) {
		t.Errorf("expected %d settings, got %d", len(settings.InstanceSettings()), len(settingsMap))
	}
}

func TestAdminSettings_GET_NonAdminGets404(t *testing.T) {
	r, _ := setupSettingsRouter("user")

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/api/v1/admin/settings", nil)
	r.ServeHTTP(w, req)

	if w.Code != 404 {
		t.Errorf("expected 404 for non-admin, got %d", w.Code)
	}
}

func TestAdminSettings_Schema_ReturnsFullSchema(t *testing.T) {
	r, _ := setupSettingsRouter("admin")

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/api/v1/admin/settings/schema", nil)
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	defs, ok := resp["settings"].([]any)
	if !ok {
		t.Fatal("expected settings array in schema response")
	}
	if len(defs) != len(settings.InstanceSettings()) {
		t.Errorf("expected %d definitions, got %d", len(settings.InstanceSettings()), len(defs))
	}
}

func TestAdminSettings_PUT_ValidValue(t *testing.T) {
	r, _ := setupSettingsRouter("admin")

	body := `{"value": 10}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/api/v1/admin/settings/auth.lockoutAttempts", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
}

func TestAdminSettings_PUT_InvalidValue(t *testing.T) {
	r, _ := setupSettingsRouter("admin")

	body := `{"value": 999}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPut, "/api/v1/admin/settings/auth.lockoutAttempts", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != 400 {
		t.Errorf("expected 400 for out-of-range value, got %d: %s", w.Code, w.Body.String())
	}
}

// HTTP-level boundary for the floating-tag fix (2026-08-15): the router
// wiring must surface the RejectMutableTags validation as 400 with the
// pinning message — not just the service-level Set (unit-tested in
// pkg/settings). This is the exact write an admin would attempt.
func TestAdminSettings_PUT_WorkspaceDefaultImage_FloatingTagsRejected(t *testing.T) {
	cases := []struct {
		name  string
		value string
	}{
		{"latest", "ghcr.io/lenaxia/llmsafespaces/base:latest"},
		{"dev", "ghcr.io/lenaxia/llmsafespaces/base:dev"},
		{"stable alias", "ghcr.io/lenaxia/llmsafespaces/base:stable"},
		{"untagged implicit latest", "ghcr.io/lenaxia/llmsafespaces/base"},
		{"docker.io shorthand latest", "ubuntu:latest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := setupSettingsRouter("admin")

			body, _ := json.Marshal(map[string]string{"value": tc.value})
			w := httptest.NewRecorder()
			req, _ := http.NewRequest(http.MethodPut, "/api/v1/admin/settings/workspace.defaultImage", bytes.NewBuffer(body))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)

			if w.Code != 400 {
				t.Errorf("expected 400 for %q, got %d: %s", tc.value, w.Code, w.Body.String())
			}
			if !bytes.Contains(w.Body.Bytes(), []byte("mutable")) &&
				!bytes.Contains(w.Body.Bytes(), []byte(":latest")) {
				t.Errorf("error should explain the pinning requirement, got: %s", w.Body.String())
			}
		})
	}
}

func TestAdminSettings_PUT_WorkspaceDefaultImage_PinnedAccepted(t *testing.T) {
	r, store := setupSettingsRouter("admin")

	body := `{"value": "ghcr.io/lenaxia/llmsafespaces/base:0.15.5"}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPut, "/api/v1/admin/settings/workspace.defaultImage", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200 for pinned tag, got %d: %s", w.Code, w.Body.String())
	}
	if got := string(store.instanceData["workspace.defaultImage"]); got != `"ghcr.io/lenaxia/llmsafespaces/base:0.15.5"` {
		t.Errorf("pinned value not persisted, store has %s", got)
	}
}

func TestAdminSettings_PUT_UnknownKey(t *testing.T) {
	r, _ := setupSettingsRouter("admin")

	body := `{"value": true}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/api/v1/admin/settings/nonexistent.key", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != 400 {
		t.Errorf("expected 400 for unknown key, got %d", w.Code)
	}
}

func TestAdminSettings_PUT_NonAdminGets404(t *testing.T) {
	r, _ := setupSettingsRouter("user")

	body := `{"value": 10}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/api/v1/admin/settings/auth.lockoutAttempts", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != 404 {
		t.Errorf("expected 404 for non-admin PUT, got %d", w.Code)
	}
}

func TestUserSettings_GET_ReturnsAllSettings(t *testing.T) {
	r, _ := setupSettingsRouter("user")

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/api/v1/users/me/settings", nil)
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	settingsMap, ok := resp["settings"].(map[string]any)
	if !ok {
		t.Fatal("expected settings map in response")
	}
	if len(settingsMap) != len(settings.UserSettings()) {
		t.Errorf("expected %d settings, got %d", len(settings.UserSettings()), len(settingsMap))
	}
}

func TestUserSettings_Schema_ReturnsFullSchema(t *testing.T) {
	r, _ := setupSettingsRouter("user")

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/api/v1/users/me/settings/schema", nil)
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestUserSettings_PUT_ValidValue(t *testing.T) {
	r, _ := setupSettingsRouter("user")

	body := `{"value": "dark"}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/api/v1/users/me/settings/theme", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUserSettings_PUT_InvalidEnum(t *testing.T) {
	r, _ := setupSettingsRouter("user")

	body := `{"value": "neon"}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/api/v1/users/me/settings/theme", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != 400 {
		t.Errorf("expected 400 for invalid enum, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUserSettings_PUT_UnknownKey(t *testing.T) {
	r, _ := setupSettingsRouter("user")

	body := `{"value": true}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/api/v1/users/me/settings/nonexistent", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != 400 {
		t.Errorf("expected 400 for unknown key, got %d", w.Code)
	}
}

// ── Epic 66 dev-preview keys (issue #946) ──────────────────────────────────
// HTTP-level wiring for the three devPreview.* settings: the schema endpoint
// must serve them (the admin UI is schema-driven — a missing entry renders
// no switch), and PUT must accept them (the remediation path the issue
// found rejected: "unknown instance setting key").

func TestAdminSettings_SCHEMA_ContainsDevPreviewKeys(t *testing.T) {
	r, _ := setupSettingsRouter("admin")

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/api/v1/admin/settings/schema", nil)
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp struct {
		Settings []struct {
			Key      string `json:"key"`
			Type     string `json:"type"`
			Category string `json:"category"`
			Label    string `json:"label"`
			ReadOnly bool   `json:"readOnly"`
			Default  any    `json:"default"`
			Min      *int   `json:"min"`
			Max      *int   `json:"max"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}

	want := map[string]struct {
		typ      string
		category string
		label    string
		def      any
		min      *int
		max      *int
	}{
		// The label is pinned deliberately: "Enable Dev Preview" reads as an
		// enable-toggle (ON = feature available). The original "Dev Preview" +
		// "Kill-switch" description read as ON = feature killed.
		"devPreview.enabled":              {typ: "bool", category: "Dev Preview", label: "Enable Dev Preview", def: true},
		"devPreview.maxResponseBytes":     {typ: "int", category: "Dev Preview", label: "Max Response (bytes)", def: float64(52428800), min: ptr(1024), max: ptr(1073741824)},
		"devPreview.maxConnsPerWorkspace": {typ: "int", category: "Dev Preview", label: "Max Conns Per Workspace", def: float64(50), min: ptr(1), max: ptr(1000)},
	}

	served := map[string]bool{}
	for _, s := range resp.Settings {
		served[s.Key] = true
		w, ok := want[s.Key]
		if !ok {
			continue
		}
		if s.Type != w.typ {
			t.Errorf("%s: type = %q, want %q", s.Key, s.Type, w.typ)
		}
		if s.Category != w.category {
			t.Errorf("%s: category = %q, want %q", s.Key, s.Category, w.category)
		}
		if s.Label != w.label {
			t.Errorf("%s: label = %q, want %q", s.Key, s.Label, w.label)
		}
		if s.ReadOnly {
			t.Errorf("%s: must be admin-mutable (Tier 2), got readOnly", s.Key)
		}
		if s.Default != w.def {
			t.Errorf("%s: default = %v, want %v", s.Key, s.Default, w.def)
		}
		if (s.Min == nil) != (w.min == nil) || (s.Min != nil && *s.Min != *w.min) {
			t.Errorf("%s: min = %v, want %v", s.Key, s.Min, w.min)
		}
		if (s.Max == nil) != (w.max == nil) || (s.Max != nil && *s.Max != *w.max) {
			t.Errorf("%s: max = %v, want %v", s.Key, s.Max, w.max)
		}
	}
	for key := range want {
		if !served[key] {
			t.Errorf("%s missing from schema endpoint — admin UI renders no switch for it (the #946 bug)", key)
		}
	}
}

func TestAdminSettings_PUT_DevPreview_RoundTrip(t *testing.T) {
	r, _ := setupSettingsRouter("admin")

	// Flip the kill-switch off.
	body := `{"value": false}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("PUT", "/api/v1/admin/settings/devPreview.enabled", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("PUT devPreview.enabled=false: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// Tighten the connection cap.
	body = `{"value": 10}`
	w = httptest.NewRecorder()
	req, _ = http.NewRequest("PUT", "/api/v1/admin/settings/devPreview.maxConnsPerWorkspace", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("PUT devPreview.maxConnsPerWorkspace=10: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// Both values must be visible on the read side.
	w = httptest.NewRecorder()
	req, _ = http.NewRequest("GET", "/api/v1/admin/settings", nil)
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET admin settings: expected 200, got %d", w.Code)
	}
	var resp struct {
		Settings map[string]any `json:"settings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if v, ok := resp.Settings["devPreview.enabled"].(bool); !ok || v {
		t.Errorf("devPreview.enabled after PUT = %v, want false", resp.Settings["devPreview.enabled"])
	}
	if v, ok := resp.Settings["devPreview.maxConnsPerWorkspace"].(float64); !ok || v != 10 {
		t.Errorf("devPreview.maxConnsPerWorkspace after PUT = %v, want 10", resp.Settings["devPreview.maxConnsPerWorkspace"])
	}
}

// TestAdminSettings_PUT_DevPreview_BoundsRejected pins the Min/Max policy
// introduced with the registration (1 KiB–1 GiB, 1–1000) at the HTTP
// boundary, both sides: out-of-range → 400, boundary values → 200.
func TestAdminSettings_PUT_DevPreview_BoundsRejected(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
		want  int
	}{
		{"conns zero rejected", "devPreview.maxConnsPerWorkspace", `{"value": 0}`, 400},
		{"conns below min rejected", "devPreview.maxConnsPerWorkspace", `{"value": -5}`, 400},
		{"conns above max rejected", "devPreview.maxConnsPerWorkspace", `{"value": 1001}`, 400},
		{"conns min boundary accepted", "devPreview.maxConnsPerWorkspace", `{"value": 1}`, 200},
		{"conns max boundary accepted", "devPreview.maxConnsPerWorkspace", `{"value": 1000}`, 200},
		{"bytes below min rejected", "devPreview.maxResponseBytes", `{"value": 1023}`, 400},
		{"bytes above max rejected", "devPreview.maxResponseBytes", `{"value": 1073741825}`, 400},
		{"bytes min boundary accepted", "devPreview.maxResponseBytes", `{"value": 1024}`, 200},
		{"bytes max boundary accepted", "devPreview.maxResponseBytes", `{"value": 1073741824}`, 200},
		{"wrong type rejected", "devPreview.enabled", `{"value": "yes"}`, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := setupSettingsRouter("admin")
			w := httptest.NewRecorder()
			req, _ := http.NewRequest("PUT", "/api/v1/admin/settings/"+tc.key, bytes.NewBufferString(tc.value))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Errorf("PUT %s %s: expected %d, got %d: %s", tc.key, tc.value, tc.want, w.Code, w.Body.String())
			}
		})
	}
}

func ptr(i int) *int { return &i }

// Timezone setting updates fire the push hook (async, best-effort —
// the PUT succeeds regardless); non-timezone keys never do.
func TestSetUserSetting_TimezoneFiresPushHook(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newMockSettingsStore()
	var logger pkginterfaces.LoggerInterface = &mockSettingsLogger{}
	h := NewSettingsHandler(settings.NewInstanceService(store, logger), settings.NewUserService(store, logger))
	called := make(chan string, 1)
	h.SetTimezonePushHook(func(_ context.Context, userID, tz string) {
		if userID == "test-user-1" {
			called <- tz
		}
	})

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userID", "test-user-1"); c.Next() })
	r.PUT("/api/v1/users/me/settings/:key", h.SetUserSetting)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/users/me/settings/timezone", strings.NewReader(`{"value":"America/Los_Angeles"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, "PUT must succeed: %s", w.Body.String())

	select {
	case tz := <-called:
		assert.Equal(t, "America/Los_Angeles", tz)
	case <-time.After(2 * time.Second):
		t.Fatal("push hook never fired")
	}
}

func TestSetUserSetting_OtherKeyNoHook(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newMockSettingsStore()
	var logger pkginterfaces.LoggerInterface = &mockSettingsLogger{}
	h := NewSettingsHandler(settings.NewInstanceService(store, logger), settings.NewUserService(store, logger))
	fired := make(chan struct{}, 1)
	h.SetTimezonePushHook(func(_ context.Context, _, _ string) { fired <- struct{}{} })

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userID", "test-user-1"); c.Next() })
	r.PUT("/api/v1/users/me/settings/:key", h.SetUserSetting)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/users/me/settings/sendOnEnter", strings.NewReader(`{"value":true}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	select {
	case <-fired:
		t.Fatal("hook must not fire for non-timezone keys")
	case <-time.After(300 * time.Millisecond):
	}
}

// Explicit workspace limits (review finding admin-save-422-claim): an admin
// save that breaks a workspace resource rule — maximum below guarantee, or
// above the cluster cap — is a 422 naming the field, not a generic 400.
// (putAdminSetting is shared with the harness.enabled admin-PUT tests in
// harnesses_test.go.)
func TestAdminSettings_PUT_WorkspaceResources_LimitBelowRequest_Is422(t *testing.T) {
	r, _ := setupSettingsRouter("admin")
	// Default guarantee is 2Gi: a 1Gi maximum breaks limit >= request.
	w := putAdminSetting(t, r, "workspace.defaultResources.memoryLimit", `{"value": "1Gi"}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["field"] != "memoryLimit" {
		t.Errorf("field = %v, want memoryLimit", resp["field"])
	}
	if msg, _ := resp["error"].(string); !strings.Contains(msg, "must be >= guaranteed memory") {
		t.Errorf("error = %q, want the limit>=request message", msg)
	}
}

func TestAdminSettings_PUT_WorkspaceResources_RequestAboveLimit_Is422(t *testing.T) {
	r, _ := setupSettingsRouter("admin")
	// Default CPU maximum is 4 cores: a 6-core guarantee exceeds it.
	w := putAdminSetting(t, r, "workspace.defaultResources.cpu", `{"value": "6.0"}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", w.Code, w.Body.String())
	}
}

// The owner's live value stays accepted (4Gi guarantee under the 16Gi default maximum).
func TestAdminSettings_PUT_WorkspaceResources_Owner4Gi_Is200(t *testing.T) {
	r, _ := setupSettingsRouter("admin")
	if w := putAdminSetting(t, r, "workspace.defaultResources.memory", `{"value": "4Gi"}`); w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
}

// A malformed resource value (plain-integer CPU) is a format error like any
// other setting: 400, not the cross-key 422.
func TestAdminSettings_PUT_WorkspaceResources_Malformed_Is400(t *testing.T) {
	r, _ := setupSettingsRouter("admin")
	if w := putAdminSetting(t, r, "workspace.defaultResources.cpuLimit", `{"value": "4"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}
