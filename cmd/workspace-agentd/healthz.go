// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// healthzHandler returns the http.HandlerFunc serving GET /v1/healthz.
//
// US-22.1 contract: process-only liveness. The handler MUST NOT make any
// HTTP calls to opencode. If this handler executes, the workspace-agentd
// process is alive and able to respond to HTTP — which is exactly the
// signal kubelet's liveness probe needs.
//
// Pre-US-22.1, the handler called client.IsHealthy() (which HTTP-GETs
// opencode's /global/health). When opencode was busy under SSE load,
// IsHealthy timed out, kubelet's liveness probe failed repeatedly, and
// after FailureThreshold=6 the kubelet killed the pod even though
// agentd itself was healthy. Worklog 0096 documented the failure mode;
// this implementation eliminates it by removing the opencode dependency
// from the liveness path entirely.
//
// Performance contract: p99 < 100ms. Implementation is allocation-light
// (one json.Encode, one small ReadFile via modelResolutionWarnings, and
// a clock read); all observed latency is from json encoding and the
// OS-level HTTP layer, not in-handler logic.
//
// Response shape is agentd.HealthzResponse. Healthy is always true when
// the handler executes (a dead process can't respond, by definition).
//
// modelWarnPath is the path to the model-resolution warning marker
// (agentd.ModelResolutionWarningPath). When present, the persisted default
// model could not be resolved to a provider at materialize time; the
// warning is surfaced so the controller can relay it into the AgentHealthy
// condition message the user sees. Absent or corrupt marker → no warnings;
// liveness is never affected.
//
// spawnEnvSnapshot (US-70.1, design 0057 I10/I13), when non-nil, supplies
// the supervisor's terminal-verified spawn-env state for the spawnEnv
// field: the revision the child actually spawned with, plus a
// machine-readable degrade reason when delivery is incomplete. Cached
// state only — the handler still performs no I/O (US-22.1 contract); a
// degrade surfaces as the spawnEnv field AND a `degraded:<reason>`
// warning the controller relays into the AgentHealthy condition, never
// as Healthy=false (a secrets degrade must not cascade to pod-kill).
//
// pendingApplySnapshot (#1342 item 4), when non-nil, supplies the
// deferred-credential-apply state for the pendingApply field: a
// restart-worthy credential change staged on the pod whose applying
// restart is riding a maintenance window behind busy sessions. Cached
// state only — the handler contract is unchanged. The controller
// mirrors it into the CredentialsApplyPending condition.
//
// relaySnapshot (US-72.4, design 0058 §4.5), when non-nil, supplies the
// relay-only liveness slice (cached monitor state over the batch's
// token-emitted providers). A relay degrade surfaces as the relay field
// AND a `degraded:<reason>` warning — never as Healthy=false (a relay
// outage must not cascade to a liveness-probe kill; the remedy is the
// bounded re-arm + conditions, §4.8).
//
// supervisorSnapshot (#1760), when non-nil, supplies the supervisor
// restart slice: lifetime watchdog/crash restart count, the last
// restart's attribution, the current health-failure run, and the
// suppression count. Cached state only — a restart record is
// observability and must NEVER flip Healthy (US-22.1).
//
// configConflictSnapshot (2026-12-13 incident) supplies the
// agent-config per-file conflict set: the typed records off the
// runtime AgentConfigWriter (a foreign-owned or hostile file at one
// of the harness's config paths — cross_uid_unreplaceable, or a
// write failure — plus the quarantine destination when the uid-1000
// escalation moved the foreign file). Cached state only (the writer's
// read-only reporter; US-22.1's no-I/O contract holds). Each record
// renders a warning line AND the structured field; a conflict is
// never silence. Observability only: never affects Healthy.
//
// piChildFleetSnapshot (the idle-child attach leak fix, pi_reap.go),
// when non-nil, supplies the pi pod's live-child count vs its declared
// budget (cached from the harness-status store's last poll — the
// US-22.1 no-I/O contract holds; nil on opencode pods and before the
// first poll). Observability only: never affects Healthy — a fleet
// over budget is a reap/admission question, never a liveness one.
func healthzHandler(startedAt time.Time, modelWarnPath string, spawnEnvSnapshot func() *agentd.SpawnEnvHealth, pendingApplySnapshot func() *agentd.PendingApplyHealth, relaySnapshot func() *agentd.RelayHealth, legacyScrubSnapshot func() *agentd.LegacyScrubHealth, supervisorSnapshot func() *agentd.SupervisorStatus, piChildFleetSnapshot func() *agentd.PiChildFleet, configConflictSnapshot func() []agentd.AgentConfigConflict) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		warnings := modelResolutionWarnings(modelWarnPath)
		var spawnEnv *agentd.SpawnEnvHealth
		if spawnEnvSnapshot != nil {
			spawnEnv = spawnEnvSnapshot()
			if w := spawnEnvWarning(spawnEnv); w != "" {
				warnings = append(warnings, w)
			}
		}
		var pendingApply *agentd.PendingApplyHealth
		if pendingApplySnapshot != nil {
			pendingApply = pendingApplySnapshot()
		}
		var relay *agentd.RelayHealth
		if relaySnapshot != nil {
			relay = relaySnapshot()
			if w := relayLivenessWarning(relay); w != "" {
				warnings = append(warnings, w)
			}
		}
		var legacyScrub *agentd.LegacyScrubHealth
		if legacyScrubSnapshot != nil {
			legacyScrub = legacyScrubSnapshot()
		}
		var supervisor *agentd.SupervisorStatus
		if supervisorSnapshot != nil {
			supervisor = supervisorSnapshot()
		}
		var piChildren *agentd.PiChildFleet
		if piChildFleetSnapshot != nil {
			piChildren = piChildFleetSnapshot()
		}
		// 2026-12-13: the agent-config per-file conflict set (the typed
		// ConfigConflictReporter surface off the runtime writer — cached
		// state only, US-22.1's no-I/O contract holds). A conflict is
		// NEVER silence: every record renders BOTH a warning line (the
		// controller relays warnings into the AgentHealthy condition
		// message the user sees) and the structured configConflicts
		// field (the controller mirrors it into the Workspace's
		// SecretsDelivery CRD surface). Observability only — a config
		// conflict never flips Healthy (the liveness-probe kill would
		// destroy the very retry path that converges it).
		var configConflicts []agentd.AgentConfigConflict
		if configConflictSnapshot != nil {
			configConflicts = configConflictSnapshot()
			for _, c := range configConflicts {
				warnings = append(warnings, agentConfigConflictWarning(c))
			}
		}
		// #2759: the last materialize's per-entry skip set (the marker
		// the boot and reload materialize write beside the secrets env
		// file — a tmpfs read, the modelWarnPath marker's class). Same
		// loud-twice rule as config conflicts: a warning line AND the
		// structured field the controller mirrors into SecretsDelivery.
		materializeSkips := readMaterializeSkips(materializeSkipsPath(secretsEnvPathFromEnv()))
		for _, s := range materializeSkips {
			warnings = append(warnings, materializeSkipWarning(s))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(agentd.HealthzResponse{
			Healthy:          true,
			Version:          buildVersion,
			CommitSHA:        buildCommit,
			BuildTime:        buildTime,
			UptimeSeconds:    int(time.Since(startedAt).Seconds()),
			Delivery:         agentd.DeliveryCapability,
			SpawnEnv:         spawnEnv,
			PendingApply:     pendingApply,
			Relay:            relay,
			LegacyScrub:      legacyScrub,
			Supervisor:       supervisor,
			PiChildren:       piChildren,
			ConfigConflicts:  configConflicts,
			MaterializeSkips: materializeSkips,
			Warnings:         warnings,
		})
	}
}

// agentConfigConflictWarning renders one typed agent-config conflict
// as the user-facing warning line: the file, the harness's read
// coordinate (the ORIGINAL path of the foreign file), the reason
// class, and — when the uid-1000 escalation quarantined it — where
// the user's file now lives. The controller relays warning lines into
// the AgentHealthy condition message.
func agentConfigConflictWarning(c agentd.AgentConfigConflict) string {
	w := fmt.Sprintf("agent-config conflict: %s at %s (%s)", c.File, c.Path, c.Reason)
	if c.QuarantinedTo != "" {
		w += " — foreign file quarantined to " + c.QuarantinedTo
	}
	return w
}

// modelResolutionWarnings reads the model-resolution warning marker and
// renders the user-facing warning strings. Absent or corrupt marker → nil
// (degrades to no warning; the next materialize rewrites the marker).
func modelResolutionWarnings(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var marker struct {
		DefaultModel string `json:"defaultModel"`
	}
	if json.Unmarshal(data, &marker) != nil || marker.DefaultModel == "" {
		return nil
	}
	return []string{fmt.Sprintf("default model %q unavailable — using the agent default model", marker.DefaultModel)}
}
