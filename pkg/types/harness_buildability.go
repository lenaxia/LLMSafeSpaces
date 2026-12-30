// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package types

// harness_buildability.go — the controller → API contract for which
// harnesses the controller can actually build a pod for (2026-12-27
// 57d76dfa: the API offered pi through harness.enabled while the
// controller ran without the agentd sidecar, so every pi workspace
// failed at pod build and retried forever).
//
// The controller computes the verdicts at startup (the same pure check
// its pod builder runs) and publishes them as JSON in a ConfigMap in the
// workspace namespace; the API reads it to hide unbuildable harnesses
// and refuse binds/creates/settings writes that name one.

// HarnessBuildabilityConfigMapName is the ConfigMap the controller
// publishes its harness verdicts in (workspace namespace).
const HarnessBuildabilityConfigMapName = "llmsafespaces-controller-harnesses"

// HarnessBuildabilityConfigMapKey is the data key holding the JSON map
// harness id → HarnessBuildability.
const HarnessBuildabilityConfigMapKey = "harnesses.json"

// HarnessBuildability is one harness's verdict: buildable, or the reason
// naming the missing controller prerequisite.
type HarnessBuildability struct {
	Buildable bool   `json:"buildable"`
	Reason    string `json:"reason,omitempty"`
}
