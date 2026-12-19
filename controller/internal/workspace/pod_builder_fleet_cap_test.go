// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The C1 hard fleet cap's controller leg (the 2026-12-18 incident):
// the CRD's maxActiveSessions is the budget the platform advertises —
// the pod's pi supervisor enforces it as an attach-time count cap (the
// ONE bound the re-attach storm cannot outgrow; the reap's
// activity-keyed TTLs reset on every attach). The env rides the
// workspace container: LLMSAFESPACES_PI_CHILD_CAP.

func TestPodBuilder_FleetCapCarriesMaxActiveSessions(t *testing.T) {
	ws := newWorkspaceForPodBuilder(t)
	ws.Spec.MaxActiveSessions = 7
	r := reconcilerFor(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	v, ok := envValue(pod.Spec.Containers[0].Env, "LLMSAFESPACES_PI_CHILD_CAP")
	require.True(t, ok, "the fleet cap must ride the workspace container env")
	assert.Equal(t, "7", v)
}

func TestPodBuilder_FleetCapDefaultShape(t *testing.T) {
	ws := newWorkspaceForPodBuilder(t)
	require.Zero(t, ws.Spec.MaxActiveSessions, "the test workspace builds with no explicit budget")
	r := reconcilerFor(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	// The CRD's kubebuilder default (5) applies at API time, but a
	// directly-constructed zero must still ride the env: the
	// supervisor's non-positive knob falls back to its own default
	// (16) — the env is ALWAYS present so the cap is always armed.
	v, ok := envValue(pod.Spec.Containers[0].Env, "LLMSAFESPACES_PI_CHILD_CAP")
	require.True(t, ok, "the cap env is present even on the default shape")
	assert.Equal(t, "0", v)
}
