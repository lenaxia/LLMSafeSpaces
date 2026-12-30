// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"github.com/prometheus/client_golang/prometheus"
)

// bind_metrics.go — the API tier's CRD-skew observability (#2092
// ruling 2): the bind-not-persisted verdict (previously a named error
// returned to one caller at a time) promoted to a counter the
// LLMSafeSpacesHarnessBindNotPersisted alert can ride. Registered on
// the DEFAULT registry — the API's authenticated /metrics endpoint
// (server/router.go) serves it.
//
// Fatigue posture (the #2047 alert-lane discipline): the counter ticks
// once per failed-bind EPISODE-ATTEMPT (one per bind call that verified
// un-persisted), the alert gates on increase() over a 15m window held
// for 5m, and it self-resolves the moment binds stop failing — after
// the CRD lands the .16 verify passes and the rate drops to zero. It is
// the user-impact echo of the controller's llmsafespaces_crd_skew
// gauge (which pages); this one explains WHO is being blocked.
var harnessBindNotPersistedTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "llmsafespaces_harness_bind_not_persisted_total",
		Help: "Harness bind attempts whose verified persistence FAILED (spec.harness read back empty after an accepted write — the cluster's Workspace CRD predates 0.44.15; issue #2092), by surface. The bind API + first-session bind paths increment bind_verify; the create-time capability probe's fail-loud refusal increments create_probe",
	},
	[]string{"surface"},
)

// The label values (exported for tests).
const (
	bindNotPersistedSurfaceBindVerify  = "bind_verify"
	bindNotPersistedSurfaceCreateProbe = "create_probe"
)

func init() {
	prometheus.MustRegister(harnessBindNotPersistedTotal)
}

// countBindNotPersisted increments the counter by surface.
func countBindNotPersisted(surface string) {
	harnessBindNotPersistedTotal.WithLabelValues(surface).Inc()
}

// harnessEnabledReadFallbackTotal counts EnabledHarnesses/HarnessCatalog
// reads that could not read the harness.enabled setting and served the
// opencode-only fallback (tsk-torrid-sapling-kicks). Each tick is a
// read whose answer may be hiding a configured harness (pi) from the
// new-workspace picker; the LLMSafeSpacesHarnessEnabledReadFallback
// alert rides it, and the catalog's Fallback flag is the admin-visible
// twin. A healthy instance never ticks it.
var harnessEnabledReadFallbackTotal = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "llmsafespaces_harness_enabled_read_fallback_total",
		Help: "Harness enabled-set reads that failed to read the harness.enabled instance setting and served the opencode-only fallback (a configured non-default harness is hidden from new-workspace pickers while this ticks)",
	},
)

// harnessBuildabilityReadFallbackTotal counts reads of the controller's
// published harness verdicts (llmsafespaces-controller-harnesses) that
// failed and fell open: every harness was treated as buildable. A
// permanently failing read (an RBAC mis-roll) re-offers an unbuildable
// harness, the 2026-12-27 57d76dfa precondition, so this must alert. A
// healthy instance never ticks it.
var harnessBuildabilityReadFallbackTotal = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "llmsafespaces_harness_buildability_read_fallback_total",
		Help: "Reads of the controller's published harness buildability verdicts that failed and fell open (every harness treated as buildable; an unbuildable harness may be offered while this ticks)",
	},
)

func init() {
	prometheus.MustRegister(harnessEnabledReadFallbackTotal, harnessBuildabilityReadFallbackTotal)
}

// countHarnessBuildabilityReadFallback ticks the verdict-read fallback counter.
func countHarnessBuildabilityReadFallback() {
	harnessBuildabilityReadFallbackTotal.Inc()
}

// countHarnessEnabledReadFallback ticks the fallback counter.
func countHarnessEnabledReadFallback() {
	harnessEnabledReadFallbackTotal.Inc()
}
