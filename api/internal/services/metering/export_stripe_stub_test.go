// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package metering

// Coverage audit S11 (gap 10; test-audit/01-matrix.md §3.2-19): the Stripe
// provider had never been run against even a stub server from the metering
// export path. This wires the REAL billing.StripeProvider (stripe-go, its
// HTTP backend pointed at an httptest stub that behaves like Stripe's
// usage-record endpoint, including idempotency-key replay) under the REAL
// ExportUsage, and pins the #758 contract end to end:
//
//   - a Stripe outage on one meter holds the export cursor and surfaces the
//     error after the bounded same-cycle retries;
//   - the next cycle re-sends the same window with byte-identical
//     idempotency keys, so the group that already succeeded is replayed by
//     Stripe and not billed twice, and the failed group is billed once;
//   - only then does the cursor advance.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v76"

	"github.com/lenaxia/llmsafespaces/pkg/billing"
)

// stripeUsageStub is a minimal Stripe usage-record endpoint:
// POST /v1/subscription_items/{si}/usage_records. A request whose
// Idempotency-Key was already accepted is replayed (same 200, no new
// usage), as Stripe does. Items in failItem answer 500 while failing is set.
type stripeUsageStub struct {
	mu       sync.Mutex
	failItem string
	failing  bool
	requests []stubUsageRequest
	accepted map[string]bool  // idempotency key -> applied
	billed   map[string]int64 // subscription item -> applied quantity
}

type stubUsageRequest struct {
	item, idemKey string
	quantity      int64
	status        int
}

func (s *stripeUsageStub) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("stub: parse form: %v", err)
		}
		item, ok := usageRecordItem(r.URL.Path)
		if !ok || r.Method != http.MethodPost {
			t.Errorf("stub: unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		qty, _ := strconv.ParseInt(r.Form.Get("quantity"), 10, 64)
		key := r.Header.Get("Idempotency-Key")

		s.mu.Lock()
		defer s.mu.Unlock()
		req := stubUsageRequest{item: item, idemKey: key, quantity: qty, status: http.StatusOK}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case s.failing && item == s.failItem:
			req.status = http.StatusInternalServerError
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"stub outage"}}`))
		case s.accepted[key]:
			// Idempotent replay: Stripe returns the original response.
			_, _ = w.Write([]byte(`{"id":"mbur_replay","object":"usage_record"}`))
		default:
			s.accepted[key] = true
			s.billed[item] += qty
			_, _ = w.Write([]byte(`{"id":"mbur_new","object":"usage_record"}`))
		}
		s.requests = append(s.requests, req)
	}
}

// usageRecordItem extracts the subscription item from the usage-record path.
func usageRecordItem(path string) (string, bool) {
	const prefix, suffix = "/v1/subscription_items/", "/usage_records"
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) || len(path) <= len(prefix)+len(suffix) {
		return "", false
	}
	return path[len(prefix) : len(path)-len(suffix)], true
}

func withStubStripe(t *testing.T, h http.Handler) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	prev := stripe.GetBackend(stripe.APIBackend)
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
		URL:               stripe.String(srv.URL),
		MaxNetworkRetries: stripe.Int64(0),
	}))
	prevKey := stripe.Key
	t.Cleanup(func() {
		stripe.SetBackend(stripe.APIBackend, prev)
		stripe.Key = prevKey
	})
}

func TestExportUsage_StripeStub_OutageHoldsCursor_RetryBillsExactlyOnce(t *testing.T) {
	stub := &stripeUsageStub{failItem: "si_compute", failing: true, accepted: map[string]bool{}, billed: map[string]int64{}}
	withStubStripe(t, stub.handler(t))

	provider, err := billing.NewStripeProvider(billing.StripeConfig{
		SecretKey: "sk_test_metering_stub",
		Meters:    map[string]string{"llm_tokens": "si_tokens", "compute_seconds": "si_compute"},
	})
	require.NoError(t, err)

	svc, mock, cleanup := setupTestService(t)
	defer cleanup()
	svc.SetUsageReporter(provider)

	window := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"event_type", "sum", "max_event_time", "external_customer_id"}).
			AddRow("llm_tokens", int64(1500), "2026-06-15T10:00:00Z", "cus_abc").
			AddRow("compute_seconds", int64(60), "2026-06-15T10:00:01Z", "cus_abc")
	}

	// Cycle 1: si_compute is down. No cursor INSERT is expected — sqlmock
	// fails the test if ExportUsage advances it.
	expectExportUsageQueries(t, mock, 10, 25, window())
	n, err := svc.ExportUsage(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cursor held at 10")
	assert.Contains(t, err.Error(), "after 3 attempts")
	assert.Zero(t, n)
	require.NoError(t, mock.ExpectationsWereMet())

	stub.mu.Lock()
	cycle1 := append([]stubUsageRequest(nil), stub.requests...)
	stub.failing = false
	stub.mu.Unlock()
	// One success for tokens, then three failed attempts for compute only:
	// the succeeded group is not re-sent within the cycle.
	require.Len(t, cycle1, 4)
	assert.Equal(t, "si_tokens", cycle1[0].item)
	for _, r := range cycle1[1:] {
		assert.Equal(t, "si_compute", r.item)
		assert.Equal(t, http.StatusInternalServerError, r.status)
		assert.Equal(t, "meter-cus_abc-compute_seconds-10-25", r.idemKey, "same-cycle retries keep the window's key")
	}

	// Cycle 2: Stripe is back. The same window is re-read and re-sent.
	expectExportUsageQueries(t, mock, 10, 25, window())
	expectExportCursorUpdate(t, mock, 25)
	n, err = svc.ExportUsage(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 15, n)
	require.NoError(t, mock.ExpectationsWereMet())

	stub.mu.Lock()
	defer stub.mu.Unlock()
	cycle2 := stub.requests[len(cycle1):]
	require.Len(t, cycle2, 2, "the next cycle re-sends both groups of the held window")
	assert.Equal(t, "meter-cus_abc-llm_tokens-10-25", cycle2[0].idemKey, "the re-sent group carries the key Stripe already accepted")
	assert.Equal(t, "meter-cus_abc-compute_seconds-10-25", cycle2[1].idemKey)
	assert.Equal(t, map[string]int64{"si_tokens": 1500, "si_compute": 60}, stub.billed,
		"each group is billed exactly once across the outage and the retry")
}
