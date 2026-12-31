// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// inflight_watchdog_wiring.go — #2761: the in-flight stall watchdog's
// metrics and escalation wiring. The detector and the interrupt-first
// ladder live in the sessionstate module (inflight_watchdog.go, both
// harness legs fold into the same authority); this layer owns the
// prometheus registry and the supervised-restart escalation (the #2045
// admission canary's fire trigger and storm guard).

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

var inFlightWatchdogMetrics = struct {
	suspects      *prometheus.CounterVec
	aborts        *prometheus.CounterVec
	escalations   prometheus.Counter
	eventSilence  *prometheus.GaugeVec
	oldestBlocked *prometheus.GaugeVec
	turnInFlight  prometheus.Histogram
}{
	suspects: promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_inflight_wedge_suspects_total",
		Help: "In-flight turns declared wedge suspects by the #2761 watchdog, by signal: event_silence (no harness event for the stall bound, default 10m) or blocked_starvation (a queued delivery blocked behind the turn past 10m while the turn made no progress).",
	}, []string{"signal"}),
	aborts: promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_inflight_wedge_aborts_total",
		Help: "Recovery-ladder interrupts the #2761 watchdog issued for wedged in-flight turns, by outcome (landed | failed).",
	}, []string{"outcome"}),
	escalations: promauto.NewCounter(prometheus.CounterOpts{
		Name: "llmsafespaces_inflight_wedge_escalations_total",
		Help: "Wedged in-flight turns the #2761 watchdog's abort did not clear, escalated to the supervised restart (the #2045 seam; its storm guard may still withhold the restart — see agentd_workspace_restarts_suppressed_total).",
	}),
	eventSilence: promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "llmsafespaces_inflight_event_silence_seconds",
		Help: "Longest harness event silence (seconds since the last event from the pi RPC child / opencode stream) over the in-flight sessions at the last watchdog pass; 0 when nothing is in flight.",
	}, []string{"workspace_id"}),
	oldestBlocked: promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "llmsafespaces_inflight_oldest_blocked_delivery_seconds",
		Help: "Age of the oldest delivery blocked (ledgered, not admitted) behind an in-flight turn at the last watchdog pass; 0 when none.",
	}, []string{"workspace_id"}),
	turnInFlight: promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "llmsafespaces_turn_inflight_duration_seconds",
		Help:    "In-flight duration of completed turns (harness-attested busy rising edge to the settle).",
		Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200},
	}),
}

// stallRestarter is the escalation seam (the process-wide canary in
// production).
type stallRestarter interface {
	requestStallRestart(sessions []string) bool
}

// runInFlightWatchdogPass runs one watchdog pass and exports its
// outcome. Escalations request the supervised restart.
func runInFlightWatchdogPass(ctx context.Context, workspaceID string, a *sessionstate.Authority, restarter stallRestarter) sessionstate.InFlightWedgeStats {
	if a == nil {
		return sessionstate.InFlightWedgeStats{}
	}
	st := a.CheckInFlightWedges(ctx)
	for _, d := range st.Declared {
		inFlightWatchdogMetrics.suspects.WithLabelValues(d.Signal).Inc()
	}
	if st.Aborted > 0 {
		inFlightWatchdogMetrics.aborts.WithLabelValues("landed").Add(float64(st.Aborted))
	}
	if st.AbortFailures > 0 {
		inFlightWatchdogMetrics.aborts.WithLabelValues("failed").Add(float64(st.AbortFailures))
	}
	if len(st.Escalate) > 0 {
		inFlightWatchdogMetrics.escalations.Add(float64(len(st.Escalate)))
		if restarter != nil {
			restarter.requestStallRestart(st.Escalate)
		}
	}
	m := a.Metrics()
	if workspaceID == "" {
		workspaceID = "unknown"
	}
	inFlightWatchdogMetrics.eventSilence.WithLabelValues(workspaceID).Set(m.MaxEventSilenceSeconds)
	inFlightWatchdogMetrics.oldestBlocked.WithLabelValues(workspaceID).Set(m.OldestBlockedDeliverySeconds)
	for _, d := range a.DrainTurnDurations() {
		inFlightWatchdogMetrics.turnInFlight.Observe(d.Seconds())
	}
	return st
}

// turnStallsFor renders the authority's watchdog view for statusz (nil
// without an authority — the field stays absent).
func turnStallsFor(a *sessionstate.Authority) func() map[string]agentd.TurnStall {
	if a == nil {
		return nil
	}
	return func() map[string]agentd.TurnStall {
		return renderTurnStalls(a.TurnStalls(), time.Now())
	}
}

func renderTurnStalls(in map[string]sessionstate.TurnStall, now time.Time) map[string]agentd.TurnStall {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]agentd.TurnStall, len(in))
	for sid, ts := range in {
		row := agentd.TurnStall{Suspect: ts.Suspect}
		if !ts.TurnStartedAt.IsZero() {
			row.TurnStartedAt = ts.TurnStartedAt.UTC().Format(time.RFC3339)
		}
		if !ts.LastEventAt.IsZero() && now.After(ts.LastEventAt) {
			row.LastEventSeconds = int(now.Sub(ts.LastEventAt).Seconds())
		}
		if !ts.OldestBlockedAt.IsZero() && now.After(ts.OldestBlockedAt) {
			row.OldestBlockedSeconds = int(now.Sub(ts.OldestBlockedAt).Seconds())
		}
		out[sid] = row
	}
	return out
}
