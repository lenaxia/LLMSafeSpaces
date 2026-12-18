// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// admission_probe_test.go — the E fail-open backstop's pins (the
// 2026-12-18 incident): the pressure gate's failure direction is OPEN
// ("silence heals"), and the reporter is exactly what dies first under
// saturation — the gate stayed open while the pod OOM-crash-looped and
// the board kept minting into the dying container. The backstop
// consults the controller-polled CRD memory ONLY when the sample is
// absent/stale: a pod at/over the admit ratio defers (LOUD — the mint
// site logs the reason), below it opens, and ANY probe failure keeps
// today's open semantics (the backstop must not close the gate on its
// own failure).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// bareProbeService builds a Service with ONLY the probe installed (no
// pressure samples ever pushed — the reporter-dead shape) and no store
// dependencies (admissionDeferred consults the in-memory sample map and
// the probe; nothing else).
func bareProbeService(t *testing.T, probe CRDMemoryProbe) *Service {
	t.Helper()
	s := &Service{crdMemoryProbe: probe}
	t.Cleanup(func() {})
	return s
}

func TestAdmissionProbe_DeferredAtOverRatio(t *testing.T) {
	s := bareProbeService(t, func(ctx context.Context, ws string) (int64, int64, bool) {
		return 90, 100, true // 90% — at the admit mark
	})
	deferred, reason := s.admissionDeferred(context.Background(), "ws-1")
	require.True(t, deferred, "a pod at the admit ratio defers mints")
	require.Contains(t, reason, "90% of limit")
	require.True(t, strings.Contains(reason, "CRD status fallback"), "the reason names the fallback source")
}

func TestAdmissionProbe_OpenBelowRatio(t *testing.T) {
	s := bareProbeService(t, func(ctx context.Context, ws string) (int64, int64, bool) {
		return 50, 100, true // 50% — plenty of room
	})
	deferred, reason := s.admissionDeferred(context.Background(), "ws-1")
	require.False(t, deferred)
	require.Empty(t, reason)
}

func TestAdmissionProbe_OpenOnProbeFailure(t *testing.T) {
	// The backstop must not close the gate on its own failure: an
	// unreadable CRD keeps today's open semantics.
	s := bareProbeService(t, func(ctx context.Context, ws string) (int64, int64, bool) {
		return 0, 0, false
	})
	deferred, _ := s.admissionDeferred(context.Background(), "ws-1")
	require.False(t, deferred, "a probe miss fails open (the charter's direction)")
}

func TestAdmissionProbe_OpenWithoutProbe(t *testing.T) {
	// The severed seam (nil probe): byte-identical to today.
	s := bareProbeService(t, nil)
	deferred, _ := s.admissionDeferred(context.Background(), "ws-1")
	require.False(t, deferred)
}

func TestAdmissionProbe_ProbeDeadlineFailsOpen(t *testing.T) {
	// The fail-HANG guard: the mint sites consult the backstop while
	// HOLDING the workspace's fleet advisory lock and open row-locked
	// transactions, and the CRD client carries no client-side timeout —
	// a probe with no deadline under a degraded API server stalls every
	// mint for the workspace. The budget must turn a hung probe into a
	// fail-OPEN verdict within the bound: the probe here blocks until
	// its ctx is canceled (the hung-GET shape) and the consult still
	// returns — open, tightly.
	s := bareProbeService(t, func(ctx context.Context, ws string) (int64, int64, bool) {
		<-ctx.Done() // block until the budget cancels us — the degraded-API-server shape
		return 0, 0, false
	})
	start := time.Now()
	deferred, _ := s.admissionDeferred(context.Background(), "ws-1")
	elapsed := time.Since(start)
	require.False(t, deferred, "a probe that outlives the budget fails OPEN (never closed, never hung)")
	require.Less(t, elapsed, crdMemoryProbeBudget+5*time.Second,
		"the consult returned within the budget's scheduling margin — the mint site's lock hold is bounded, not indefinite")
	require.GreaterOrEqual(t, elapsed, crdMemoryProbeBudget-time.Second,
		"the budget actually gated the call (the probe was given its full window before the open verdict)")
}

// TestAdmissionProbe_ProbeDeadlineDoesNotConsumeLateAnswers pins the
// deadline's freshness direction: an answer that arrives AFTER the
// budget fired must not defer — a verdict assembled from a stale-timed
// read is exactly the stale-sample class the backstop exists to answer.
func TestAdmissionProbe_ProbeDeadlineDoesNotConsumeLateAnswers(t *testing.T) {
	s := bareProbeService(t, func(ctx context.Context, ws string) (int64, int64, bool) {
		<-ctx.Done()
		// The budget fired mid-flight; the transport still handed back
		// bytes (the client-side race). Report them — the consult's
		// ctx check owns the verdict.
		return 95, 100, true
	})
	deferred, _ := s.admissionDeferred(context.Background(), "ws-1")
	require.False(t, deferred, "an answer the budget disowned is stale by definition — fail open")
}

func TestAdmissionProbe_FreshSampleAlwaysWins(t *testing.T) {
	// A healthy pressure sample is the primary verdict: the probe is
	// the stale-sample backstop, never a second opinion. A pod at 95%
	// per the CRD but PUSHING a clean sample (the controller poll is
	// slower than the 30s push seam) admits.
	s := bareProbeService(t, func(ctx context.Context, ws string) (int64, int64, bool) {
		return 95, 100, true
	})
	s.pressure = map[string]PressureSample{}            // the bare Service has no store-initialized map
	s.cfg.PressureSampleTTL = 2 * time.Minute           // the production default (a zero TTL makes every sample stale)
	s.pressure["ws-1"] = PressureSample{At: time.Now()} // the zero sample reads healthy (no Pressure/SpawnDefer)
	deferred, _ := s.admissionDeferred(context.Background(), "ws-1")
	require.False(t, deferred, "a fresh healthy sample wins over the CRD backstop")
}

func TestAdmissionProbe_StaleSampleFallsThroughToProbe(t *testing.T) {
	// The reporter died mid-window: the sample exists but is past the
	// TTL (ActivePressure returns nil) — the probe owns the verdict.
	s := bareProbeService(t, func(ctx context.Context, ws string) (int64, int64, bool) {
		return 95, 100, true
	})
	s.pressure = map[string]PressureSample{}
	s.pressure["ws-1"] = PressureSample{At: time.Now().Add(-10 * time.Minute)}
	s.cfg.PressureSampleTTL = 2 * time.Minute
	deferred, reason := s.admissionDeferred(context.Background(), "ws-1")
	require.True(t, deferred)
	require.Contains(t, reason, "CRD status fallback")
}

func TestAdmissionProbe_PerWorkspaceIsolation(t *testing.T) {
	// The probe is keyed per workspace: a saturated target defers, an
	// idle sibling admits — one workspace's incident must not stop the
	// fleet's other boards.
	s := bareProbeService(t, func(ctx context.Context, ws string) (int64, int64, bool) {
		if ws == "ws-saturated" {
			return 95, 100, true
		}
		return 10, 100, true
	})
	dSat, _ := s.admissionDeferred(context.Background(), "ws-saturated")
	dIdle, _ := s.admissionDeferred(context.Background(), "ws-idle")
	require.True(t, dSat)
	require.False(t, dIdle)
}
