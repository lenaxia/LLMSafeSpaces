// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
)

var startupBuckets = []float64{1, 3, 5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 300}

var (
	WorkspacesCreatedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspaces_created_total", Help: "Total workspaces created"},
		[]string{"runtime", "security_level"},
	)
	WorkspacesDeletedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspaces_deleted_total", Help: "Total workspaces deleted"},
		[]string{"runtime", "security_level"},
	)
	WorkspacesRunning = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "llmsafespaces_workspaces_running", Help: "Workspaces currently in Active phase"},
		[]string{"runtime", "security_level"},
	)
	WorkspaceRecoveryAttemptsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_recovery_attempts_total", Help: "Recovery state-machine entries by failure class"},
		[]string{"failure_class"},
	)
	// #760: recovery episodes that crossed the per-class exhaustion
	// threshold. Incremented once per episode (on the crossing), labeled
	// by failure class — the alertable replacement for the retired
	// SafeMode funnel. A non-zero rate means a workspace is stuck in a
	// failure loop that will not self-heal (the Longhorn silent-loop
	// class, which previously produced no signal at all);
	// spec.suspend=true halts it.
	WorkspaceRecoveryExhaustedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_recovery_exhausted_total", Help: "Recovery episodes that crossed the per-class consecutive-failure exhaustion threshold (#760), by failure class. Once per episode, on the crossing"},
		[]string{"failure_class"},
	)
	WorkspaceRecoverySuccessTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_recovery_success_total", Help: "Recovery attempts that returned to Active"},
		[]string{"failure_class"},
	)
	WorkspaceRecoveryBackoffDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "llmsafespaces_workspace_recovery_backoff_duration_seconds",
			Help:    "Time in recovery backoff before restart attempt",
			Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 1800},
		},
		[]string{"failure_class"},
	)
	WorkspaceControllerRestartsTotal = prometheus.NewCounter(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_controller_restarts_total", Help: "Pod restarts initiated by the controller's health-check loop (distinct from user-initiated RestartGeneration bumps)"},
	)
	// #761 session-aware drain before controller-initiated pod deletion.
	// Deferred: a deletion was postponed because sessions were busy (once
	// per drain window, not per poll). Forced: deletion proceeded despite
	// busy sessions stalled beyond the drain bound. FailedOpen: statusz was
	// unreachable, so busy state was unknown and deletion proceeded.
	WorkspaceDrainDeferredTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_drain_deferred_total", Help: "Pod-deletion drains deferred behind busy sessions (#761), by deletion path. Once per drain window"},
		[]string{"reason"},
	)
	WorkspaceDrainForcedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_drain_forced_total", Help: "Pod deletions forced despite busy sessions stalled beyond the drain bound (#761), by deletion path"},
		[]string{"reason"},
	)
	WorkspaceDrainFailedOpenTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_drain_failed_open_total", Help: "Pod-deletion drains that failed open because agentd statusz was unreachable (#761), by deletion path"},
		[]string{"reason"},
	)
	WorkspacesInRecovery = prometheus.NewGauge(
		prometheus.GaugeOpts{Name: "llmsafespaces_workspaces_in_recovery", Help: "Workspaces currently in recovery backoff (ConsecutiveFailures > 0 and not Active)"},
	)
	// #863: entrypoint agentd sha256 verification failures. Should-never-
	// fire signal — a single occurrence indicates rollout drift, node
	// corruption, or tampering. Page-on-any, not threshold.
	WorkspaceAgentdVerifyFailuresTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_agentd_verify_failures_total", Help: "Entrypoint agentd binary verification failures by outcome/node/agentd digest (verify_failed = sha256 mismatch, overlay_missing = pinned binary absent). Once per failure episode, not per restart"},
		[]string{"outcome", "node", "agentd"},
	)
	// Design 0053 §4.2: supervisor opencode sha256 verification
	// failures. Same should-never-fire semantics as the agentd counter —
	// one increment is rollout drift, corruption, or tampering with the
	// delivered opencode binary.
	WorkspaceOpencodeVerifyFailuresTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_opencode_verify_failures_total", Help: "Supervisor opencode binary verification failures by outcome/node/opencode digest (verify_failed = sha256 mismatch, overlay_missing = pinned binary absent). Once per failure episode, not per restart"},
		[]string{"outcome", "node", "opencode"},
	)
	// Second-harness pi overlay delivery (design 0053 §5.4): supervisor
	// pi sha256 verification failures. Same should-never-fire semantics
	// as the agentd/opencode counters — one increment is rollout drift,
	// corruption, or tampering with the delivered pi tree.
	WorkspacePiVerifyFailuresTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_pi_verify_failures_total", Help: "Supervisor pi binary verification failures by outcome/node/pi digest (verify_failed = sha256 mismatch, overlay_missing = pinned binary absent). Once per failure episode, not per restart"},
		[]string{"outcome", "node", "pi"},
	)
	// Design 0051 sidecar migration step 1: platform boot-phase failures
	// (init-fs operational failure, bootstrap/materialize non-zero exit in
	// the sidecar's boot phase or the legacy platform init containers).
	// High-signal — a persistent occurrence means a platform regression
	// (code or contract skew), never user load.
	WorkspacePlatformBootFailuresTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_platform_boot_failures_total", Help: "Platform boot-phase failures (init-fs/bootstrap/materialize in platform containers) by container/node. Once per failure episode, not per restart"},
		[]string{"container", "node"},
	)
	WorkspaceRecoveryDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "llmsafespaces_workspace_recovery_duration_seconds",
			Help:    "Wall-clock time from recovery entry (enterRecovery) to successful return to Active",
			Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 1800, 3600},
		},
		[]string{"failure_class"},
	)
	WorkspaceStatusUpdateConflictsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "llmsafespaces_workspace_status_update_conflicts_total",
			Help: "Optimistic-lock conflicts on workspace status updates, labeled by the calling site",
		},
		[]string{"site"},
	)
	// #772: workspace terminations where the explicit PVC delete failed and
	// cleanup was delegated to owner-reference garbage collection, by API
	// error reason (conflict = likely stuck CSI finalizer, forbidden = RBAC
	// denial). Non-zero rate means physical volume reclaim may lag or stay
	// blocked even though the Workspace object completed termination —
	// alert-worthy, not page-on-any.
	WorkspacePVCCleanupDelegatedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "llmsafespaces_workspace_pvc_cleanup_delegated_total",
			Help: "Workspace terminations where the PVC delete failed and cleanup was delegated to owner-reference garbage collection, by API error reason",
		},
		[]string{"reason"},
	)
	// RC-A (2026-10-30 incident): workspace pods whose RUNNING agentd
	// self-reports a version older than the fleet release the controller
	// was deployed with. The gauge is level (1 while stale — alert on
	// any persistence, e.g. `sum(...) > 0 for 30m`) and DIES WITH THE
	// POD: the controller deletes the series on every indefinite
	// no-pod exit (termination, suspension, health-restart, the legacy
	// Failed self-heal), so a workspace deleted while stale cannot
	// hold the alert open forever. The counter ticks once per stale
	// EPISODE (each new (agentd, fleet) version pair, only after the
	// exactly-once annotation stamp persists), not per 15s scrape.
	// Kills the incident's silent 15-hour skew: the signal existed only
	// inside the pod's admin healthz until this pair existed.
	WorkspaceAgentdVersionSkew = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "llmsafespaces_workspace_agentd_version_skew",
			Help: "1 while the workspace pod's running agentd reports a version older than the fleet release the controller was deployed with (RC-A 2026-10-30), by workspace. The series is deleted when the pod goes away (terminate/suspend/restart) — it never outlives the pod it judged",
		},
		[]string{"workspace_id"},
	)
	WorkspaceAgentdVersionSkewDetectedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "llmsafespaces_workspace_agentd_version_skew_detected_total",
			Help: "Agentd version-skew episodes detected (running agentd older than the fleet release, RC-A 2026-10-30), by workspace. Once per episode (new agentd/fleet version pair), not per scrape",
		},
		[]string{"workspace_id"},
	)
	// CRDSkew (#2092): 1 while the cluster's CRD for the named resource
	// lacks a spec field the running controller writes — the structural
	// apiserver PRUNES the field on every write and returns success, so
	// nothing else converges (the 2026-11-17 born-unbound wedge: the
	// Flux path served the pre-0.44.15 Workspace CRD without
	// spec.harness; every bind write was silently dropped). One series
	// per (crd, field) — deliberately NOT per workspace: a whole-fleet
	// wedge must read as ONE page, not N. Heals to 0 the moment a
	// verify lands (backfill read-back / startup probe), so the
	// LLMSafeSpacesCRDSkew alert auto-resolves on the CRD apply.
	CRDSkew = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "llmsafespaces_crd_skew",
			Help: "1 while the cluster's CRD for the named resource is missing a spec field this controller writes (the apiserver prunes the field on every write; helm never upgrades crds/ — issue #2092), by crd and field. Heals to 0 once a write verifies (CRD applied)",
		},
		[]string{"crd", "field"},
	)
	WorkspaceCreateDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{Name: "llmsafespaces_workspace_create_duration_seconds", Help: "Wall-clock time from creation request to Active", Buckets: startupBuckets},
		[]string{"has_packages", "has_init_script"},
	)
	WorkspaceResumeDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{Name: "llmsafespaces_workspace_resume_duration_seconds", Help: "Wall-clock time from Resuming to Active", Buckets: startupBuckets},
		[]string{"resume_type"},
	)
	WorkspaceInitContainerDurationSeconds = prometheus.NewHistogram(
		prometheus.HistogramOpts{Name: "llmsafespaces_workspace_init_container_duration_seconds", Help: "Time in workspace-setup init container", Buckets: []float64{0.5, 1, 2, 5, 10, 30, 60, 120, 300}},
	)
	ReconciliationDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{Name: "llmsafespaces_reconciliation_duration_seconds", Help: "Reconciliation loop duration", Buckets: prometheus.DefBuckets},
		[]string{"resource", "status"},
	)
	ReconciliationErrorsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_reconciliation_errors_total", Help: "Reconciliation errors"},
		[]string{"resource", "error_type"},
	)

	// METERING — per workspace, second-level precision

	WorkspaceActiveSecondsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_active_seconds_total", Help: "Cumulative seconds in Active phase per workspace"},
		[]string{"workspace_id", "user_id", "runtime", "security_level"},
	)
	WorkspaceStorageBytes = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "llmsafespaces_workspace_storage_bytes", Help: "PVC allocated bytes per workspace"},
		[]string{"workspace_id", "user_id"},
	)
	WorkspaceDiskUsedBytesSecondsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_disk_used_bytes_seconds_total", Help: "Cumulative (disk_used_bytes x elapsed_seconds) per workspace"},
		[]string{"workspace_id", "user_id"},
	)
	WorkspaceDiskUsedBytes = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "llmsafespaces_workspace_disk_used_bytes", Help: "Current disk bytes used (gauge for alerting)"},
		[]string{"workspace_id", "user_id"},
	)
	// #2291 statusz poll-failure observability: a deep-status poll that
	// stops completing (auth drift after a pod restart) previously froze
	// the disk mirror silently. The counter is the lifetime failure count;
	// the gauge is the current consecutive run (0 while healthy) — the
	// alerting-friendly form of "the disk reading is stale".
	WorkspaceStatuszPollFailuresTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_statusz_poll_failures_total", Help: "Total failed /v1/statusz deep-status polls per workspace"},
		[]string{"workspace_id", "user_id"},
	)
	WorkspaceStatuszConsecutiveFailures = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "llmsafespaces_workspace_statusz_consecutive_failures", Help: "Current consecutive failed /v1/statusz deep-status polls (0 while healthy; nonzero means the disk mirror is frozen)"},
		[]string{"workspace_id", "user_id"},
	)
	WorkspaceMemoryUsedBytesSecondsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_memory_used_bytes_seconds_total", Help: "Cumulative (memory_used_bytes x elapsed_seconds) per workspace"},
		[]string{"workspace_id", "user_id"},
	)
	WorkspaceMemoryUsedBytes = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "llmsafespaces_workspace_memory_used_bytes", Help: "Current memory bytes used (gauge for alerting)"},
		[]string{"workspace_id", "user_id"},
	)
	WorkspaceCPUMillisecondsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_workspace_cpu_milliseconds_total", Help: "Cumulative CPU milliseconds consumed by the workspace pod cgroup"},
		[]string{"workspace_id", "user_id"},
	)

	// BILLING — per user aggregates

	UserActiveSecondsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_user_active_seconds_total", Help: "Cumulative active compute seconds per user"},
		[]string{"user_id", "runtime", "security_level"},
	)
	UserCPUMillisecondsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_user_cpu_milliseconds_total", Help: "Cumulative CPU milliseconds per user (divide by 60000 for CPU-minutes)"},
		[]string{"user_id"},
	)
	UserDiskBytesSecondsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_user_disk_bytes_seconds_total", Help: "Cumulative (disk_used_bytes x elapsed_seconds) per user"},
		[]string{"user_id"},
	)
	UserMemoryBytesSecondsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_user_memory_bytes_seconds_total", Help: "Cumulative (memory_used_bytes x elapsed_seconds) per user"},
		[]string{"user_id"},
	)
	APIKeyLegacyTotal = prometheus.NewGauge(
		prometheus.GaugeOpts{Name: "llmsafespaces_api_key_legacy_total", Help: "API keys using plaintext storage (pre-migration 000017, target: 0)"},
	)

	// RELAY — InferenceRelay fleet lifecycle (Epic 42)

	RelayHealthyReplicas = prometheus.NewGauge(
		prometheus.GaugeOpts{Name: "llmsafespaces_relay_healthy_replicas", Help: "count of healthy relay VMs"},
	)
	RelayProvisioningFailed = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "llmsafespaces_relay_provisioning_failed", Help: "circuit breaker tripped (0/1)"},
		[]string{"provider"},
	)
	RelayDraining = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "llmsafespaces_relay_draining", Help: "relay in drain state (0/1)"},
		[]string{"provider"},
	)
	RelayQuotaExhausted = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "llmsafespaces_relay_quota_exhausted", Help: "egress quota exhausted (0/1)"},
		[]string{"provider"},
	)
	RelayProvisionDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "llmsafespaces_relay_provision_duration_seconds",
			Help:    "time to provision + health-check a relay",
			Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 900, 1200},
		},
		[]string{"provider"},
	)
	RelayRotationTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{Name: "llmsafespaces_relay_rotation_total", Help: "rotation events (429, failure, manual)"},
		[]string{"provider", "reason"},
	)
)

func collectors() []prometheus.Collector {
	return AllCollectors()
}

// AllCollectors returns all registered metric collectors. Exported for testing.
func AllCollectors() []prometheus.Collector {
	return []prometheus.Collector{
		WorkspacesCreatedTotal, WorkspacesDeletedTotal, WorkspacesRunning,
		WorkspaceRecoveryAttemptsTotal, WorkspaceRecoverySuccessTotal,
		WorkspaceRecoveryExhaustedTotal,
		WorkspaceRecoveryBackoffDurationSeconds,
		WorkspaceControllerRestartsTotal, WorkspacesInRecovery,
		WorkspaceDrainDeferredTotal, WorkspaceDrainForcedTotal, WorkspaceDrainFailedOpenTotal,
		WorkspaceAgentdVerifyFailuresTotal,
		WorkspaceOpencodeVerifyFailuresTotal,
		WorkspacePiVerifyFailuresTotal,
		WorkspacePlatformBootFailuresTotal,
		WorkspaceRecoveryDurationSeconds,
		WorkspaceStatusUpdateConflictsTotal,
		WorkspacePVCCleanupDelegatedTotal,
		WorkspaceAgentdVersionSkew,
		WorkspaceAgentdVersionSkewDetectedTotal,
		CRDSkew,
		WorkspaceCreateDurationSeconds, WorkspaceResumeDurationSeconds,
		WorkspaceInitContainerDurationSeconds,
		ReconciliationDurationSeconds, ReconciliationErrorsTotal,
		WorkspaceActiveSecondsTotal, WorkspaceCPUMillisecondsTotal,
		WorkspaceStorageBytes, WorkspaceDiskUsedBytesSecondsTotal, WorkspaceDiskUsedBytes,
		WorkspaceStatuszPollFailuresTotal, WorkspaceStatuszConsecutiveFailures,
		WorkspaceMemoryUsedBytesSecondsTotal, WorkspaceMemoryUsedBytes,
		UserActiveSecondsTotal, UserCPUMillisecondsTotal,
		UserDiskBytesSecondsTotal, UserMemoryBytesSecondsTotal,
		APIKeyLegacyTotal,
		RelayHealthyReplicas, RelayProvisioningFailed, RelayDraining,
		RelayQuotaExhausted, RelayProvisionDurationSeconds, RelayRotationTotal,
	}
}

func SetupMetrics() {
	for _, c := range collectors() {
		prometheus.MustRegister(c)
	}
}

func RegisterWith(reg prometheus.Registerer) error {
	for _, c := range collectors() {
		if err := reg.Register(c); err != nil {
			return err
		}
	}
	return nil
}

// SeedWorkspacesRunning resets the WorkspacesRunning gauge to match
// the provided count of currently-active workspaces. Called once at
// controller startup after the informer cache syncs, so the gauge
// reflects reality even though existing Active workspaces never
// trigger the Creating→Active transition that normally calls .Inc().
func SeedWorkspacesRunning(runtime, secLevel string, count int) {
	WorkspacesRunning.WithLabelValues(runtime, secLevel).Set(float64(count))
}
