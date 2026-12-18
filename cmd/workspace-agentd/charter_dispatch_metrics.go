// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// charter_dispatch_metrics.go — F (the 2026-12-18 storm's invisible
// leg): the board-worker charter delivery failure class ("spawn
// succeeded, the worker never started") was LOG-ONLY — 480 failures
// in the incident window, nothing scrape-able, nothing alertable,
// nothing in the audit plane. The lease-lapse ladder owns convergence
// (the reclaim events WERE recorded — the storm was findable in the
// DB after the fact), but a failure class that noisy must be a counter
// the operator can watch, not a warn they must know to grep for.

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var charterDispatchFailures = promauto.NewCounter(prometheus.CounterOpts{
	Name: "agentd_board_charter_dispatch_failures_total",
	Help: "Board-worker charter deliveries that failed AFTER the spawn " +
		"(the session exists, the worker never started; the lease-lapse " +
		"ladder owns convergence and the reclaim trail records the cycle). " +
		"The 2026-12-18 incident fired this class continuously (bursts of " +
		"~4 per 15s in the observed log window) as log-only warns; the " +
		"total was never counted — this counter exists so it now is.",
})
