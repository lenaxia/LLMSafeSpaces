// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// health_config_conflict_test.go — the 2026-12-13 orchestrator-incident
// CRD-surface pin: agentd's typed agent-config per-file conflicts
// (healthz configConflicts + the warning lines) are mirrored into the
// Workspace status — the SecretsDelivery surface the task names — and
// the warning copy rides the AgentHealthy condition message the user
// sees. Silence on a conflict is the pre-fix behavior: pre-fix there
// was no field and no warning line, so a cross-uid conflict surfaced
// nowhere but a raw EPERM string in the agentd log.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// TestCheckAgentHealth_MirrorsConfigConflicts: a healthy scrape whose
// healthz carries the typed conflict set lands it in
// status.secretsDelivery.configConflicts verbatim (file, original
// path, reason class, quarantine destination) and appends the
// warning line to the AgentHealthy condition message.
func TestCheckAgentHealth_MirrorsConfigConflicts(t *testing.T) {
	r, ws, _ := setupSpawnEnvHealthTest(t, agentd.HealthzResponse{
		Healthy: true,
		Warnings: []string{
			"agent-config conflict: settings.json at /pi-agent/settings.json (cross_uid_unreplaceable) — foreign file quarantined to /pi-agent/.agentd-quarantine/settings.json.173",
		},
		ConfigConflicts: []agentd.AgentConfigConflict{
			{
				File:          "settings.json",
				Path:          "/pi-agent/settings.json",
				Reason:        "cross_uid_unreplaceable",
				QuarantinedTo: "/pi-agent/.agentd-quarantine/settings.json.173",
			},
		},
	})

	r.checkAgentHealth(context.Background(), ws)

	require.NotNil(t, ws.Status.SecretsDelivery,
		"a healthy scrape carrying config conflicts must populate the SecretsDelivery surface (silence is the pre-fix behavior)")
	conflicts := ws.Status.SecretsDelivery.ConfigConflicts
	require.Len(t, conflicts, 1)
	assert.Equal(t, "settings.json", conflicts[0].File)
	assert.Equal(t, "/pi-agent/settings.json", conflicts[0].Path,
		"the ORIGINAL path of the foreign file is surfaced to the user")
	assert.Equal(t, "cross_uid_unreplaceable", conflicts[0].Reason)
	assert.Equal(t, "/pi-agent/.agentd-quarantine/settings.json.173", conflicts[0].QuarantinedTo,
		"the quarantine destination names where the user's file now lives")

	// The warning line rides the AgentHealthy condition message.
	cond := findCondition(ws, v1.WorkspaceConditionAgentHealthy)
	require.NotNil(t, cond)
	assert.Contains(t, cond.Message, "agent-config conflict: settings.json",
		"the conflict's warning line is relayed into the condition message the user sees")
	assert.Contains(t, cond.Message, "cross_uid_unreplaceable")
}

// TestCheckAgentHealth_NoConfigConflicts_NoField: a converged scrape
// (no conflicts) leaves the field empty — the surface reports state,
// not history.
func TestCheckAgentHealth_NoConfigConflicts_NoField(t *testing.T) {
	r, ws, _ := setupSpawnEnvHealthTest(t, agentd.HealthzResponse{
		Healthy:  true,
		SpawnEnv: &agentd.SpawnEnvHealth{SpawnedRev: "rev-1"},
	})

	r.checkAgentHealth(context.Background(), ws)

	require.NotNil(t, ws.Status.SecretsDelivery)
	assert.Empty(t, ws.Status.SecretsDelivery.ConfigConflicts,
		"no conflict — the CRD surface is empty (current-state semantics)")
}

// TestCheckAgentHealth_UnreachablePod_ClearsConflicts: the
// dead-pod evidence rule (US-70.1) clears the conflict surface with
// the rest of SecretsDelivery — no stale conflict from a previous
// pod survives.
func TestCheckAgentHealth_UnreachablePod_ClearsConflicts(t *testing.T) {
	r, ws, _ := setupSpawnEnvHealthTest(t, agentd.HealthzResponse{
		Healthy: true,
		ConfigConflicts: []agentd.AgentConfigConflict{
			{File: "settings.json", Path: "/pi-agent/settings.json", Reason: "cross_uid_unreplaceable"},
		},
	})
	// Prime the mirror, then point the pod IP at a dead endpoint.
	r.checkAgentHealth(context.Background(), ws)
	require.NotEmpty(t, ws.Status.SecretsDelivery.ConfigConflicts)

	// Drive the unreachable branch directly: an unroutable pod IP
	// (TEST-NET-3) fails the scrape.
	ws.Status.PodIP = "203.0.113.1"
	r.checkAgentHealth(context.Background(), ws)
	assert.Nil(t, ws.Status.SecretsDelivery,
		"a dead pod's conflict state is unknown — never carried forward (the US-70.1 evidence rule)")
}
