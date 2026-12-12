// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// Ledger item 6 regression: a non-POST to the public hook URL answers
// 405 Method Not Allowed (with a sender-debugging hint), not gin's
// default 404 "404 page not found". Born-red on the pre-sweep code: the
// receiver registered POST only, so a GET fell through the router.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

func TestWebhookReceiver_Ledger6_NonPostIsMethodNotAllowed(t *testing.T) {
	store := newMockWebhookReceiverStore()
	// A KNOWN hook row: the 405 must fire before any store work — the
	// method is wrong regardless of whether the id resolves. The trigger
	// row backs the control leg's POST (past the signature gate).
	store.webhooks["hook-1"] = &wf.WebhookRow{
		ID: "hook-1", TriggerID: "trig-1",
		SecretCipher: []byte("encrypted"), KeyVersion: 1,
		IdempotencyMode: "disabled",
	}
	store.triggers["trig-1"] = &wf.TriggerRow{ID: "trig-1", Enabled: true}
	r := setupWebhookRouter(t, store, &mockDecryptor{secret: "test-secret"})

	methods := []string{"GET", "PUT", "DELETE", "PATCH", "OPTIONS"}
	for _, method := range methods {
		t.Run(method, func(t *testing.T) {
			req := httptest.NewRequest(method, "/api/v1/hooks/trig-1", nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, http.StatusMethodNotAllowed, w.Code,
				"non-POST on the hook URL is a method error, not a 404: %s", w.Body.String())
			assert.Contains(t, w.Body.String(), "method not allowed")
			assert.Equal(t, "POST", w.Header().Get("Allow"),
				"the 405 must advertise the one legal method")
			assert.Zero(t, store.fireCount, "a method rejection must not mint any fire")
		})
	}

	// Control: POST still routes to the receiver (its own 401 for a
	// missing signature — no behavior change on the delivery path).
	req := httptest.NewRequest("POST", "/api/v1/hooks/trig-1", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "missing_signature", body["error"])
}
