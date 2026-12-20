// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// #2420 render pins — the build-cache tmpfs ceiling dial must actually
// REACH the controller argv. The #2402 r1 review precedent: a values.yaml
// knob documented while no template rendered its flag is a silent no-op —
// the operator dials the arm and the deployment path ignores it (the
// #2265-M2 silent-no-op-knob class). The controller→pod_builder leg of
// the thread is pinned by TestPin_BC_BuildCacheSizeLimitKnobReachesPod
// (controller/internal/workspace); this file owns the chart→controller
// leg. The killswitch file's discipline: the chart's own default renders
// when the section is untouched, and explicit overrides thread
// chart → argv.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The chart default: empty wires NOTHING — the controller's built-in
// derived ceiling (8Gi, the #1758 addendum's bound) stands, zero behavior
// change for untouched installs (the workspaceTerminationGraceSeconds=0
// off-posture precedent).
func TestPin_BC_BuildCacheChartSurface_DefaultWiresNothing(t *testing.T) {
	args := controllerArgs(t, controllerDeployment(t, helmTemplate(t, "")))
	for _, a := range args {
		assert.False(t, strings.HasPrefix(a, "--workspace-build-cache-size-limit="),
			"the empty default must render no --workspace-build-cache-size-limit arg — the controller's built-in derived ceiling stands (zero behavior change for untouched installs)")
	}
}

// The operator's dial threads chart → controller argv — the knob is
// live, never a silent no-op. Born-red on the pre-fix chart (the values
// key documented, no template rendered the flag): the override renders
// nothing and this pin FAILS.
func TestPin_BC_BuildCacheChartSurface_OverrideReachesArgv(t *testing.T) {
	args := controllerArgs(t, controllerDeployment(t, helmTemplate(t, "controller:\n  workspaceBuildCacheSizeLimit: 4Gi\n")))
	assert.Contains(t, args, "--workspace-build-cache-size-limit=4Gi",
		"controller.workspaceBuildCacheSizeLimit must render --workspace-build-cache-size-limit on the controller Deployment — the documented lever is dead if the value never reaches the argv (the #2402 r1 silent-no-op-knob class)")
}
