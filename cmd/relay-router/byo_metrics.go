// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"net/http"
	"strconv"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// byoMetrics carries the BYO resolve router's Prometheus surface.
// Labels are metadata-only (K7): workspace, provider slug, status — never
// body content.
type byoMetrics struct {
	requests  *prometheus.CounterVec
	bytes     *prometheus.CounterVec
	internal  *prometheus.CounterVec
	envelopes prometheus.GaugeFunc

	// agedArg (#1949): aged-arg compaction observability — the transform
	// rewrites what the model sees of its own history, so it must be
	// loudly countable whenever it fires (labels metadata-only, K7).
	agedArgRequests   *prometheus.CounterVec
	agedArgStubbed    *prometheus.CounterVec
	agedArgBytesSaved *prometheus.CounterVec
	// fabricatedResponses (#2141 v4): the response-side detector — the
	// relay-scanned fabricated-transcript census (fleet verification of
	// the fix without pod DB access).
	fabricatedResponses *prometheus.CounterVec

	// agedArgRecentWindow (#2141 drift detector): the boot-resolved
	// recent-tool-call window, published as a gauge so out-of-band env
	// drift is ALERTABLE. The restructure counters cannot detect drift
	// — a drifted window 0 still restructures (counters climb) — but
	// the poison posture is exactly window 0, and only the configured
	// value distinguishes it. Chart truth is 2; the alert
	// (LlmRelayAgedArgWindowPoisoned) fires on 0.
	agedArgRecentWindow prometheus.Gauge

	registry *prometheus.Registry
	handler  http.Handler

	mu       sync.Mutex
	cacheLen func() int
}

func newByoMetrics() *byoMetrics {
	m := &byoMetrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_relay_byo_requests_total",
			Help: "BYO resolve requests by workspace, provider and status.",
		}, []string{"workspace", "provider", "status"}),
		bytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_relay_byo_response_bytes_total",
			Help: "BYO resolve response bytes by workspace and provider.",
		}, []string{"workspace", "provider"}),
		internal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_relay_byo_internal_requests_total",
			Help: "Internal API (mint/rotate) requests by path and status.",
		}, []string{"path", "status"}),
		agedArgRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_relay_byo_aged_arg_compactions_total",
			Help: "Chat-completion requests where prior tool usage was restructured into markdown bullets (aged-arg v3, #1949; silent history rewriting is the failure mode — every fire is counted).",
		}, []string{"workspace", "provider"}),
		agedArgStubbed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_relay_byo_aged_arg_calls_restructured_total",
			Help: "Tool calls restructured into markdown bullets by relay aged-arg compaction v3 (#1949).",
		}, []string{"workspace", "provider"}),
		agedArgBytesSaved: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_relay_byo_aged_arg_bytes_saved_total",
			Help: "Request-body bytes delta, clamped at zero — restructured bullets can exceed tiny aged args (#1949).",
		}, []string{"workspace", "provider"}),
		agedArgRecentWindow: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "llm_relay_byo_aged_arg_recent_window",
			Help: "Configured aged-arg v3 recent-tool-call window (#1949/#2141): -1 kill switch; 0 the emission-starvation poison posture (alert! — with zero real tool_calls in context glm-5.3 pattern-continues the bullet format as fabricated text); >=1 the protected recent window (chart truth: 2). Drift detector: an out-of-band kubectl env override lands here as a value the chart did not set.",
		}),
		fabricatedResponses: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_relay_byo_fabricated_transcript_responses_total",
			Help: "Responses whose first bytes matched the fabricated tool-transcript signature (aged-arg v4 detector, #2141) — detection only; the fleet-visible census of the emission class.",
		}, []string{"workspace", "provider"}),
	}
	m.registry = prometheus.NewRegistry()
	m.registry.MustRegister(m.requests, m.bytes, m.internal, m.agedArgRequests, m.agedArgStubbed, m.agedArgBytesSaved, m.agedArgRecentWindow, m.fabricatedResponses)
	m.handler = promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
	return m
}

func (m *byoMetrics) withCacheLen(f func() int) *byoMetrics {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cacheLen = f
	m.envelopes = prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "llm_relay_byo_envelopes_cached",
		Help: "Staged envelope Secrets currently in the informer cache.",
	}, func() float64 {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.cacheLen == nil {
			return 0
		}
		return float64(m.cacheLen())
	})
	m.registry.MustRegister(m.envelopes)
	return m
}

func (m *byoMetrics) recordRequest(workspace, provider string, status int) {
	m.requests.WithLabelValues(workspace, provider, strconv.Itoa(status)).Inc()
}

func (m *byoMetrics) recordBytes(workspace string, n int64) {
	m.bytes.WithLabelValues(workspace, "aggregate").Add(float64(n))
}

func (m *byoMetrics) recordInternal(path string, status int) {
	m.internal.WithLabelValues(path, strconv.Itoa(status)).Inc()
}

// recordFabricatedResponse counts one response-side detection of the
// fabricated tool-transcript signature (aged-arg v4 detector, #2141) —
// detection only, never enforcement.
func (m *byoMetrics) recordFabricatedResponse(workspace, provider string) {
	m.fabricatedResponses.WithLabelValues(workspace, provider).Inc()
}

// recordAgedArgCompaction counts one compaction fire (#1949): the
// request, the restructured-call count, and the body bytes removed. The
// bytes delta is CLAMPED at zero: a small aged payload (e.g. a 17-byte
// board_read arg) can be SMALLER than the restructured bullets, so the
// body can grow — Prometheus Counter.Add panics on negatives (the r3
// review's reproduced crash), and observability must never be able to
// kill the request it observes.
func (m *byoMetrics) recordAgedArgCompaction(workspace, provider string, callsStubbed, bytesSaved int) {
	if bytesSaved < 0 {
		bytesSaved = 0
	}
	m.agedArgRequests.WithLabelValues(workspace, provider).Inc()
	m.agedArgStubbed.WithLabelValues(workspace, provider).Add(float64(callsStubbed))
	m.agedArgBytesSaved.WithLabelValues(workspace, provider).Add(float64(bytesSaved))
}

// setAgedArgRecentWindow publishes the boot-resolved window (#2141):
// the DRIFT DETECTOR's signal. Steady-state helm applies do not repair
// fresh out-of-band env drift (the strategic merge only patches entries
// the new manifest changes — the mechanism that let the original
// kubectl-set 0 survive 158 revisions), so the live window must be
// observable: the alert on this gauge reading 0 is the only standing
// guard against the poison posture.
func (m *byoMetrics) setAgedArgRecentWindow(n int) {
	m.agedArgRecentWindow.Set(float64(n))
}

func (m *byoMetrics) writePrometheus(w http.ResponseWriter, r *http.Request) {
	m.handler.ServeHTTP(w, r)
}
