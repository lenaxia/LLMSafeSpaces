// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The admission controller's metrics (design 0082 §4.8). Only the ones
// the S2 controller itself produces live here; the read-edge gauges are
// S1's (admission_metrics.go on its branch).
var (
	admissionDenials = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_board_admission_denials_total",
		Help: "Board admission denials under the flat policy (design 0082 §4.4.4), by the level that bound: instance, owner, project, fleet, spawn_admission, suspended, project_closed, fair_share.",
	}, []string{"binding_level"})

	admissionLockBusy = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_board_admission_lock_busy_total",
		Help: "Owner-lock contention at admission (design 0082 §4.6): caller=drive is a failed try-lock (the owner is marked dirty and re-driven), caller=http is a retryable 409 (the per-replica semaphore was full or lock_timeout fired).",
	}, []string{"caller"})

	continuationOvershoot = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "llmsafespaces_board_continuation_overshoot_total",
		Help: "Coupling resumes (M7, an accounted continuation that is never refused) that landed with a level above its cap (design 0082 §4.2): the owner claim cap, the instance cap, the project worker_slots or the workspace fleet. Nothing new is admitted at that level until it drains; a non-zero owner series is owner decision 9's revisit trigger.",
	}, []string{"level"})
)
