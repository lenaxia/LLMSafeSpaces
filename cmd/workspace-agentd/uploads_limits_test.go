// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// S8 (settings audit F22 / 05 §4 X11): the API forwards the live
// instance-setting limits (uploads.maxBytes / uploads.timeoutMs) on every
// hop; agentd enforces exactly those numbers per request, bounded by the
// shared ceilings, and falls back to the code defaults when a header is
// absent or invalid.

func TestUploadLimitsFromRequest(t *testing.T) {
	base := fileUploadConfig{maxBytes: defaultUploadMaxBytes, bodyTimeout: defaultUploadBodyTimeout}
	cases := []struct {
		name        string
		maxBytes    string
		timeoutMs   string
		wantMax     int64
		wantTimeout time.Duration
	}{
		{"absent headers keep defaults", "", "", defaultUploadMaxBytes, defaultUploadBodyTimeout},
		{"valid headers apply", "4096", "2500", 4096, 2500 * time.Millisecond},
		{"ceilings accepted", strconv.FormatInt(agentd.UploadMaxBytesCeiling, 10), strconv.FormatInt(agentd.UploadTimeoutMsCeiling, 10),
			agentd.UploadMaxBytesCeiling, time.Duration(agentd.UploadTimeoutMsCeiling) * time.Millisecond},
		{"above ceiling ignored", strconv.FormatInt(agentd.UploadMaxBytesCeiling+1, 10), strconv.FormatInt(agentd.UploadTimeoutMsCeiling+1, 10),
			defaultUploadMaxBytes, defaultUploadBodyTimeout},
		{"garbage ignored", "lots", "soon", defaultUploadMaxBytes, defaultUploadBodyTimeout},
		{"zero and negative ignored", "0", "-5", defaultUploadMaxBytes, defaultUploadBodyTimeout},
		{"sub-floor timeout ignored", "", "999", defaultUploadMaxBytes, defaultUploadBodyTimeout},
		{"floor timeout accepted", "", "1000", defaultUploadMaxBytes, time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPut, "/v1/files?filename=a", nil)
			if c.maxBytes != "" {
				r.Header.Set(agentd.UploadMaxBytesHeader, c.maxBytes)
			}
			if c.timeoutMs != "" {
				r.Header.Set(agentd.UploadTimeoutMsHeader, c.timeoutMs)
			}
			got := uploadLimitsFromRequest(r, base)
			assert.Equal(t, c.wantMax, got.maxBytes)
			assert.Equal(t, c.wantTimeout, got.bodyTimeout)
		})
	}
}

func putUploadWithCap(t *testing.T, h http.HandlerFunc, filename string, body []byte, capHeader string) *httptest.ResponseRecorder {
	t.Helper()
	req := authedReq(http.MethodPut, "/v1/files?filename="+url.QueryEscape(filename), testAuthPassword, bytesReader(body))
	req.Header.Set(agentd.UploadMaxBytesHeader, capHeader)
	w := httptest.NewRecorder()
	h(w, req)
	return w
}

// The forwarded cap binds the direct (single-container) path per request:
// two requests to the SAME handler with different caps get different
// verdicts — no restart, no env.
func TestUploadFilesHandler_ForwardedCapBindsPerRequest(t *testing.T) {
	cfg := uploadTestConfig(t)
	h := uploadFilesHandler(zap.NewNop(), cfg, testAuthPassword, nil, nil)
	body := make([]byte, 2048)
	_, _ = rand.Read(body)

	w := putUploadWithCap(t, h, "a.bin", body, "1024")
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code, "body: %s", w.Body.String())

	w = putUploadWithCap(t, h, "b.bin", body, "4096")
	require.Equal(t, http.StatusCreated, w.Code, "body: %s", w.Body.String())
}

// The staged (sidecar) path's declared-size gate uses the forwarded cap.
func TestStagedUpload_ForwardedCapBindsDeclaredGate(t *testing.T) {
	_, _, h, _ := stagingHandlerFixture(t, 1<<30, 1<<40)
	req := stagingRequest(t, "hello", strconv.FormatInt(int64(1024)+stagingEnvelopeAllowance+1, 10))
	req.Header.Set(agentd.UploadMaxBytesHeader, "1024")
	w := httptest.NewRecorder()
	h(w, req)
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code, "declared > forwarded cap + allowance must 413")
}
