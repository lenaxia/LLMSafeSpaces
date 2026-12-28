// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// #2585: the provider deadlines reach every agentd process (main container
// in single-container mode, the agentd sidecar otherwise). Unset bounds
// inject nothing, so default pod specs are unchanged.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

var providerDeadlineEnvNames = []string{EnvProviderFirstTokenTimeout, EnvProviderStallTimeout, EnvProviderRequestTimeout}

func TestProviderDeadlines_SingleContainerMainCarriesSetBounds(t *testing.T) {
	pwSecret := makePasswordSecret("ws-pdl", "default")
	ws := makeWorkspace("ws-pdl", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "pvc-" + ws.Name
	ws.Spec.Runtime = "base"
	r := reconcilerFor(t, pwSecret, makeBoundPVC(ws.Status.PVCName, "default", ws.UID), makeRuntimeEnv("base"))
	r.ProviderDeadlines = ProviderDeadlineConfig{FirstTokenSeconds: ProviderDeadlineSeconds(30), StallSeconds: ProviderDeadlineSeconds(0)}

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	main := &pod.Spec.Containers[0]
	e, ok := envVar(main, EnvProviderFirstTokenTimeout)
	require.True(t, ok, "single-container mode: the main agentd process must receive the first-token bound")
	assert.Equal(t, "30", e.Value)
	e, ok = envVar(main, EnvProviderStallTimeout)
	require.True(t, ok, "0 (disable) is an explicit value and must be injected")
	assert.Equal(t, "0", e.Value)
	_, ok = envVar(main, EnvProviderRequestTimeout)
	assert.False(t, ok, "an unset bound injects nothing (agentd's default applies)")
}

func TestProviderDeadlines_SidecarCarriesSetBounds(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	r := reconcilerWithAgentdSidecar(t)
	r.ProviderDeadlines = ProviderDeadlineConfig{
		FirstTokenSeconds: ProviderDeadlineSeconds(30), StallSeconds: ProviderDeadlineSeconds(120), RequestSeconds: ProviderDeadlineSeconds(900),
	}

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	sc := sidecarInitContainer(pod, "agentd")
	require.NotNil(t, sc, "the agentd native sidecar must exist")
	for name, want := range map[string]string{EnvProviderFirstTokenTimeout: "30", EnvProviderStallTimeout: "120", EnvProviderRequestTimeout: "900"} {
		e := sidecarEnvVar(sc, name)
		require.NotNil(t, e, "sidecar mode: agentd must receive %s", name)
		assert.Equal(t, want, e.Value)
	}
}

func TestProviderDeadlines_UnsetInjectsNothing(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	r := reconcilerWithAgentdSidecar(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	for i := range pod.Spec.Containers {
		for _, n := range providerDeadlineEnvNames {
			_, ok := envVar(&pod.Spec.Containers[i], n)
			assert.False(t, ok, "default: container %q carries no %s", pod.Spec.Containers[i].Name, n)
		}
	}
	for i := range pod.Spec.InitContainers {
		for _, n := range providerDeadlineEnvNames {
			_, ok := envVar(&pod.Spec.InitContainers[i], n)
			assert.False(t, ok, "default: init container %q carries no %s", pod.Spec.InitContainers[i].Name, n)
		}
	}
}

func TestProviderDeadlineSeconds(t *testing.T) {
	assert.Nil(t, ProviderDeadlineSeconds(-1))
	require.NotNil(t, ProviderDeadlineSeconds(0))
	assert.Equal(t, 0, *ProviderDeadlineSeconds(0))
	assert.Equal(t, 45, *ProviderDeadlineSeconds(45))
}

// The env names are agentd's wire (cmd/workspace-agentd/provider_deadlines.go
// reads the same literals): pinned literally on both sides.
func TestProviderDeadlineEnvNames_MatchAgentdWire(t *testing.T) {
	assert.Equal(t, "LLMSAFESPACES_PROVIDER_FIRST_TOKEN_TIMEOUT_SECONDS", EnvProviderFirstTokenTimeout)
	assert.Equal(t, "LLMSAFESPACES_PROVIDER_STALL_TIMEOUT_SECONDS", EnvProviderStallTimeout)
	assert.Equal(t, "LLMSAFESPACES_PROVIDER_REQUEST_TIMEOUT_SECONDS", EnvProviderRequestTimeout)
}
