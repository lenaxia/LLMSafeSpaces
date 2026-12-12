// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// The 2026-12-12 live exercise (automation-exercise/REPORT.md §B
// "Webhook receiver") verified four receiver contract families:
//
//   - auth 401 CODES: missing signature → missing_signature; invalid
//     HMAC → invalid_signature; a prefix-less signature (raw hex, no
//     "sha256=") → 401; timestamp skew is BIDIRECTIONAL (2h stale AND
//     2h future → timestamp_skew_exceeded).
//
//   - secret rotation invalidates the old secret IMMEDIATELY.
//
//   - idempotency: header mode (default X-Request-ID) dedups on the
//     header REGARDLESS of body; hash mode dedups identical body+ts
//     within the 5-minute window; duplicates → 200 {"status":"duplicate"}
//     with no second fire.
//
//   - mapped input-mode resolution: the static document IS the run
//     input, verbatim.
//
// Each family is one table-driven walk below; the pre-existing
// TestWebhookReceiver_Dedup (same-body header dedup),
// TestComputeHashDedupKey (window math) and
// TestWebhookE2E_AdvertisedURLDelivers (create→rotate→deliver) stay.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// seedMatrixHook seeds one workflow-targeted webhook trigger and its
// hook row, returning the router/store/secret triple with the given
// idempotency mode (and optional custom header).
func seedMatrixHook(t *testing.T, idemMode, idemHeader string) (*gin.Engine, *mockWebhookReceiverStore, string) {
	t.Helper()
	store := newMockWebhookReceiverStore()
	secret := "matrix-secret"
	store.webhooks["hook-matrix"] = &wf.WebhookRow{
		ID: "hook-matrix", TriggerID: "trig-matrix",
		SecretCipher: []byte("enc"), IdempotencyMode: idemMode,
		IdempotencyHeader: idemHeader,
	}
	store.triggers["trig-matrix"] = &wf.TriggerRow{
		ID: "trig-matrix", OwnerType: "user", OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceWebhook,
		WorkflowID: strPtrWF("wf-matrix"),
	}
	store.workflows["wf-matrix"] = &wf.WorkflowRow{
		ID: "wf-matrix", OwnerType: "user", OwnerID: "u1",
		SpecJSON: json.RawMessage(`{}`), TargetWorkspaceID: strPtrWF("ws-1"),
	}
	return setupWebhookRouter(t, store, &mockDecryptor{secret: secret}), store, secret
}

// postMatrix builds a signed POST with arbitrary extra headers.
func postMatrix(t *testing.T, r *gin.Engine, secret, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hooks/trig-matrix", bytes.NewBufferString(body))
	req.Header.Set("X-Hub-Signature-256", makeHMAC([]byte(body), []byte(secret)))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// rawDigestHex computes the correct HMAC digest WITHOUT the sha256=
// prefix — the prefix-less signature row.
func rawDigestHex(body, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestWebhookReceiver_Auth401CodeAndSkewMatrix(t *testing.T) {
	now := time.Now().Unix()

	cases := []struct {
		name    string
		headers map[string]string
		// noSig drops the signature header entirely.
		noSig    bool
		wantCode int
		wantBody string
	}{
		{
			name:     "missing signature → 401 missing_signature",
			noSig:    true,
			wantCode: http.StatusUnauthorized, wantBody: `"missing_signature"`,
		},
		{
			name:     "invalid HMAC → 401 invalid_signature",
			headers:  map[string]string{"X-Hub-Signature-256": makeHMAC([]byte(`{"a":1}`), []byte("wrong-secret"))},
			wantCode: http.StatusUnauthorized, wantBody: `"invalid_signature"`,
		},
		{
			name:     "prefix-less signature (raw digest) → 401 invalid_signature",
			headers:  map[string]string{"X-Hub-Signature-256": rawDigestHex(`{"a":1}`, "matrix-secret")},
			wantCode: http.StatusUnauthorized, wantBody: `"invalid_signature"`,
		},
		{
			name:     "timestamp 2h STALE → 401 timestamp_skew_exceeded",
			headers:  map[string]string{"X-Hub-Signature-Timestamp": strconv.FormatInt(now-2*3600, 10)},
			wantCode: http.StatusUnauthorized, wantBody: `"timestamp_skew_exceeded"`,
		},
		{
			name:     "timestamp 2h FUTURE → 401 timestamp_skew_exceeded (bidirectional)",
			headers:  map[string]string{"X-Hub-Signature-Timestamp": strconv.FormatInt(now+2*3600, 10)},
			wantCode: http.StatusUnauthorized, wantBody: `"timestamp_skew_exceeded"`,
		},
		{
			name:     "timestamp in window (control) → 202",
			headers:  map[string]string{"X-Hub-Signature-Timestamp": strconv.FormatInt(now-30, 10)},
			wantCode: http.StatusAccepted,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, store, secret := seedMatrixHook(t, types.WebhookIdempotencyDisabled, "")
			req := httptest.NewRequest(http.MethodPost, "/api/v1/hooks/trig-matrix", bytes.NewBufferString(`{"a":1}`))
			if !tc.noSig {
				req.Header.Set("X-Hub-Signature-256", makeHMAC([]byte(`{"a":1}`), []byte(secret)))
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code, "body: %s", w.Body.String())
			if tc.wantBody != "" {
				assert.Contains(t, w.Body.String(), tc.wantBody, "the 401 must carry its typed error code")
			}
			if tc.wantCode == http.StatusUnauthorized {
				// Auth precedes everything: a rejected delivery records
				// no fire, no run.
				assert.Empty(t, store.recordedFires, "an unauthenticated delivery must record nothing")
				assert.Empty(t, store.recordedRuns, "an unauthenticated delivery must queue nothing")
			}
		})
	}
}

func TestWebhookReceiver_IdempotencyModeMatrix(t *testing.T) {
	// A fixed, in-window timestamp so hash-mode windows cannot straddle
	// a boundary mid-test (the window is derived from the header).
	ts := strconv.FormatInt(time.Now().Unix(), 10)

	t.Run("header mode: default X-Request-ID dedups regardless of body", func(t *testing.T) {
		r, store, secret := seedMatrixHook(t, types.WebhookIdempotencyHeader, "")

		w := postMatrix(t, r, secret, `{"first":true}`, map[string]string{"X-Request-ID": "delivery-A"})
		require.Equal(t, http.StatusAccepted, w.Code)

		// Same header, DIFFERENT body (its own valid signature): the
		// header is the identity — duplicate.
		w = postMatrix(t, r, secret, `{"second":true}`, map[string]string{"X-Request-ID": "delivery-A"})
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"duplicate"`)
		assert.Equal(t, 1, store.fireCount, "a duplicate must fire exactly once")
	})

	t.Run("header mode: a configured custom header is the identity", func(t *testing.T) {
		r, store, secret := seedMatrixHook(t, types.WebhookIdempotencyHeader, "X-Delivery-Key")

		w := postMatrix(t, r, secret, `{"first":true}`, map[string]string{"X-Delivery-Key": "key-1"})
		require.Equal(t, http.StatusAccepted, w.Code)
		w = postMatrix(t, r, secret, `{"other":9}`, map[string]string{"X-Delivery-Key": "key-1"})
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"duplicate"`)
		assert.Equal(t, 1, store.fireCount, "a duplicate must fire exactly once")
	})

	t.Run("hash mode: identical body+timestamp within the window → duplicate, no second fire", func(t *testing.T) {
		r, store, secret := seedMatrixHook(t, types.WebhookIdempotencyHash, "")

		w := postMatrix(t, r, secret, `{"event":"push"}`, map[string]string{"X-Hub-Signature-Timestamp": ts})
		require.Equal(t, http.StatusAccepted, w.Code)
		w = postMatrix(t, r, secret, `{"event":"push"}`, map[string]string{"X-Hub-Signature-Timestamp": ts})
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"duplicate"`)
		assert.Equal(t, 1, store.fireCount, "a duplicate must fire exactly once")
	})

	t.Run("hash mode: a different body in the same window is NOT a duplicate", func(t *testing.T) {
		r, store, secret := seedMatrixHook(t, types.WebhookIdempotencyHash, "")

		w := postMatrix(t, r, secret, `{"event":"push"}`, map[string]string{"X-Hub-Signature-Timestamp": ts})
		require.Equal(t, http.StatusAccepted, w.Code)
		w = postMatrix(t, r, secret, `{"event":"ping"}`, map[string]string{"X-Hub-Signature-Timestamp": ts})
		require.Equal(t, http.StatusAccepted, w.Code, "a different body is a different delivery: %s", w.Body.String())
		assert.Equal(t, 2, store.fireCount)
	})
}

func TestWebhookReceiver_MappedModeRunInput(t *testing.T) {
	r, store, secret := seedMatrixHook(t, types.WebhookIdempotencyDisabled, "")
	store.triggers["trig-matrix"].InputFrom = types.TriggerInputFromMapped
	store.triggers["trig-matrix"].Input = json.RawMessage(`{"topic":"nightly","urgency":"high"}`)
	store.workflows["wf-matrix"].InputSchema = json.RawMessage(`{"type":"object","required":["topic","urgency"]}`)

	// The posted payload is NOT the run input in mapped mode — the
	// static document is, verbatim.
	w := postMatrix(t, r, secret, `{"totally":"unrelated"}`, nil)
	require.Equal(t, http.StatusAccepted, w.Code, "body: %s", w.Body.String())
	require.Len(t, store.recordedRuns, 1)
	assert.JSONEq(t, `{"topic":"nightly","urgency":"high"}`, string(store.recordedRuns[0].Input),
		"mapped mode: the static document IS the run input, verbatim")
	// The raw envelope still lands on the fire's audit row.
	require.Len(t, store.recordedFires, 1)
	assert.NotNil(t, store.recordedFires[0].InputEnvelope, "the fire audit keeps the posted envelope")
}

// TestWebhookE2E_SecretRotationInvalidatesOldSecret: through the REAL
// create/rotate handlers and the REAL receiver over one store, a
// rotation kills the previous secret IMMEDIATELY — the old signature
// 401s on the very next delivery, the new one delivers.
func TestWebhookE2E_SecretRotationInvalidatesOldSecret(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newWebhookE2EStore()
	store.workflows["wf-rot"] = &wf.WorkflowRow{
		ID: "wf-rot", OwnerType: types.WorkflowOwnerUser, OwnerID: "user-rot",
		SpecJSON: json.RawMessage(`{"nodes":[],"edges":[]}`), TargetWorkspaceID: strPtrWF("ws-rot"),
	}

	owner := gin.New()
	th := NewUserTriggersHandler(store, nil, symmetricCipher{})
	g := owner.Group("/api/v1/me/triggers")
	g.Use(func(c *gin.Context) { c.Set("userID", "user-rot"); c.Next() })
	g.POST("", th.UserCreate)
	g.POST("/:id/rotate-secret", th.UserRotateWebhookSecret)

	// 1. Create: the initial secret is generated and stored (the cipher
	//    is the plaintext under symmetricCipher — readable for signing).
	w := httptest.NewRecorder()
	owner.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/me/triggers",
		bytes.NewReader([]byte(`{"name":"rot-hook","sourceType":"webhook","sourceConfig":{"method":"POST"},"workflowId":"wf-rot"}`))))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created struct {
		Trigger    map[string]any `json:"trigger"`
		WebhookURL string         `json:"webhookUrl"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	triggerID, _ := created.Trigger["id"].(string)
	hookURL := created.WebhookURL
	require.NotEmpty(t, triggerID)

	oldRow, err := store.GetWebhookByTriggerID(context.Background(), triggerID)
	require.NoError(t, err)
	oldSecret := string(oldRow.SecretCipher)

	recv := setupWebhookRouter(t, store, symmetricCipher{})
	deliver := func(secret, requestID string) *httptest.ResponseRecorder {
		payload := `{"event":"rotation"}`
		req := httptest.NewRequest(http.MethodPost, hookURL, bytes.NewReader([]byte(payload)))
		req.Header.Set("X-Hub-Signature-256", makeHMAC([]byte(payload), []byte(secret)))
		req.Header.Set("X-Request-ID", requestID)
		w := httptest.NewRecorder()
		recv.ServeHTTP(w, req)
		return w
	}

	// 2. The pre-rotation secret delivers.
	w = deliver(oldSecret, "rot-1")
	require.Equal(t, http.StatusAccepted, w.Code, "the pre-rotation secret must deliver: %s", w.Body.String())

	// 3. Rotate: a fresh secret replaces it.
	w = httptest.NewRecorder()
	owner.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/me/triggers/"+triggerID+"/rotate-secret", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var rotated struct {
		WebhookSecret string `json:"webhookSecret"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rotated))
	require.NotEqual(t, oldSecret, rotated.WebhookSecret, "rotation must mint a NEW secret")

	// 4. The OLD secret is dead immediately — the very next delivery.
	w = deliver(oldSecret, "rot-2")
	assert.Equal(t, http.StatusUnauthorized, w.Code, "the rotated-out secret must 401 immediately")
	assert.Contains(t, w.Body.String(), `"invalid_signature"`)

	// 5. The NEW secret delivers.
	w = deliver(rotated.WebhookSecret, "rot-3")
	assert.Equal(t, http.StatusAccepted, w.Code, "the new secret must deliver: %s", w.Body.String())
	assert.Len(t, store.runs, 2, "exactly the two authenticated deliveries queued runs")
}
