// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Settings audit S6 (F12): triggers.cronMinIntervalSec and
// triggers.webhookRateLimitPerSec had no reader — the cron floor was never
// enforced and the webhook bucket was a hard-coded 10/s burst 20. These
// pins drive the handlers through the REAL *settings.InstanceService (the
// production wiring, app.go) over an in-memory store.

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

func realInstanceSettings(t *testing.T) *settings.InstanceService {
	t.Helper()
	var logger pkginterfaces.LoggerInterface = &mockSettingsLogger{}
	return settings.NewInstanceService(newMockSettingsStore(), logger)
}

func cronBody(name, expr string) map[string]any {
	return map[string]any{
		"name": name, "sourceType": "cron",
		"sourceConfig": map[string]any{"expr": expr},
		"workspaceId":  "ws-1", "prompt": "p",
	}
}

func TestTriggerCreate_CronMinInterval_DefaultAllowsEveryMinute(t *testing.T) {
	r := setupTriggerRouter(t, newMockTriggerStore(), realInstanceSettings(t), &mockEncryptor{})
	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", cronBody("every-minute", "* * * * *"))
	require.Equal(t, 201, w.Code, "the schema default floor (60s) equals the cron resolution; body=%s", w.Body.String())
}

func TestTriggerCreate_CronMinInterval_RejectsTooFrequent(t *testing.T) {
	svc := realInstanceSettings(t)
	require.NoError(t, svc.Set(context.Background(), "triggers.cronMinIntervalSec", 600))
	store := newMockTriggerStore()
	r := setupTriggerRouter(t, store, svc, &mockEncryptor{})

	for _, expr := range []string{"* * * * *", "*/5 * * * *", "0,1 * * * *"} {
		w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", cronBody("too-often", expr))
		require.Equal(t, 400, w.Code, "expr %q fires more often than 600s; body=%s", expr, w.Body.String())
		assert.Contains(t, w.Body.String(), "triggers.cronMinIntervalSec", "the 400 names the setting")
	}
	assert.Empty(t, store.triggers, "a rejected create stores nothing")

	for i, expr := range []string{"*/10 * * * *", "0 * * * *", "0 3 * * 1"} {
		w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", cronBody(fmt.Sprintf("ok-%d", i), expr))
		require.Equal(t, 201, w.Code, "expr %q is at/above the floor; body=%s", expr, w.Body.String())
	}
}

func TestTriggerUpdate_CronMinInterval_RejectsTooFrequentConfig(t *testing.T) {
	svc := realInstanceSettings(t)
	store := newMockTriggerStore()
	r := setupTriggerRouter(t, store, svc, &mockEncryptor{})
	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", cronBody("hourly", "0 * * * *"))
	require.Equal(t, 201, w.Code, w.Body.String())
	var id string
	for k := range store.triggers {
		id = k
	}

	require.NoError(t, svc.Set(context.Background(), "triggers.cronMinIntervalSec", 1800))
	w = doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/"+id, map[string]any{"sourceConfig": map[string]any{"expr": "*/15 * * * *"}})
	require.Equal(t, 400, w.Code, "a new config must clear the floor; body=%s", w.Body.String())
	assert.Contains(t, w.Body.String(), "triggers.cronMinIntervalSec")

	// Existing triggers are not re-checked: an update that leaves the
	// config alone passes even after the floor rises above it.
	require.NoError(t, svc.Set(context.Background(), "triggers.cronMinIntervalSec", 86400))
	w = doTriggerRequest(t, r, "PUT", "/api/v1/me/triggers/"+id, map[string]any{"description": "renamed"})
	require.Equal(t, 200, w.Code, "a non-schedule update is not re-validated; body=%s", w.Body.String())
}

// Unhappy: a settings fault must not open the floor silently nor 500 the
// create — the schema default (60s) applies.
func TestTriggerCreate_CronMinInterval_SettingsFaultUsesDefaultFloor(t *testing.T) {
	q := &mockQuotaChecker{values: map[string]int{}, errKeys: map[string]bool{"triggers.cronMinIntervalSec": true}}
	r := setupTriggerRouter(t, newMockTriggerStore(), q, &mockEncryptor{})
	w := doTriggerRequest(t, r, "POST", "/api/v1/me/triggers", cronBody("m", "* * * * *"))
	require.Equal(t, 201, w.Code, "60s default floor admits every-minute; body=%s", w.Body.String())
}

func TestCronMinGap(t *testing.T) {
	from := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		expr string
		want time.Duration
	}{
		{"* * * * *", time.Minute},
		{"*/5 * * * *", 5 * time.Minute},
		{"0,1 * * * *", time.Minute},
		{"0 * * * *", time.Hour},
		{"0 3 * * *", 24 * time.Hour},
	}
	for _, tc := range cases {
		got, err := wf.MinCronGap(&types.CronSourceConfig{Expr: tc.expr}, from)
		require.NoError(t, err, tc.expr)
		assert.Equal(t, tc.want, got, tc.expr)
	}
	_, err := wf.MinCronGap(&types.CronSourceConfig{Expr: "nope"}, from)
	assert.Error(t, err)
}

// --- webhook rate ---

type recordingRateChecker struct {
	rates  []float64
	bursts []int
}

func (r *recordingRateChecker) Allow(_ string, rate float64, burst int) bool {
	r.rates = append(r.rates, rate)
	r.bursts = append(r.bursts, burst)
	return true
}

func deliverWebhook(t *testing.T, h *WebhookReceiverHandler) int {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/v1/hooks/:webhookId", h.HandleWebhook)
	body := `{}`
	req := httptest.NewRequest("POST", "/api/v1/hooks/t-r", bytes.NewBufferString(body))
	req.Header.Set("X-Hub-Signature-256", makeHMAC([]byte(body), []byte("s")))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
}

func webhookStoreFixture() *mockWebhookReceiverStore {
	store := newMockWebhookReceiverStore()
	store.webhooks["hook-r"] = &wf.WebhookRow{ID: "hook-r", TriggerID: "t-r", SecretCipher: []byte("enc"), IdempotencyMode: types.WebhookIdempotencyDisabled}
	store.triggers["t-r"] = &wf.TriggerRow{ID: "t-r", OwnerType: "user", OwnerID: "u1", Enabled: true, SourceType: "webhook", WorkflowID: strPtrWF("wf-1")}
	store.workflows["wf-1"] = &wf.WorkflowRow{ID: "wf-1", OwnerType: "user", OwnerID: "u1", SpecJSON: []byte(`{}`), TargetWorkspaceID: strPtrWF("ws-1")}
	return store
}

func TestWebhookReceiver_RateFromSetting_ReadPerDelivery(t *testing.T) {
	svc := realInstanceSettings(t)
	rc := &recordingRateChecker{}
	h := NewWebhookReceiverHandler(webhookStoreFixture(), &mockDecryptor{secret: "s"}, 1<<20)
	h.SetRateChecker(rc, svc)

	deliverWebhook(t, h)
	require.NoError(t, svc.Set(context.Background(), "triggers.webhookRateLimitPerSec", 25))
	deliverWebhook(t, h)

	require.Len(t, rc.rates, 2)
	assert.Equal(t, []float64{10, 25}, rc.rates, "schema default 10, then the live value — no restart")
	assert.Equal(t, []int{20, 50}, rc.bursts, "burst = 2× rate (the historical 10/20 ratio)")
}

func TestWebhookReceiver_RateSettingFault_FallsBackTo10And20(t *testing.T) {
	rc := &recordingRateChecker{}
	h := NewWebhookReceiverHandler(webhookStoreFixture(), &mockDecryptor{secret: "s"}, 1<<20)
	h.SetRateChecker(rc, &mockQuotaChecker{values: map[string]int{}, errKeys: map[string]bool{"triggers.webhookRateLimitPerSec": true}})
	deliverWebhook(t, h)
	h2 := NewWebhookReceiverHandler(webhookStoreFixture(), &mockDecryptor{secret: "s"}, 1<<20)
	h2.SetRateChecker(rc, nil)
	deliverWebhook(t, h2)
	assert.Equal(t, []float64{10, 10}, rc.rates)
	assert.Equal(t, []int{20, 20}, rc.bursts)
}
