// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// S8 (settings audit F23, 05 §4 X9): the board.presenceV2 kill-switch must
// reach the AGENTD half too. The agentd emitter reads
// LLMSAFESPACES_BOARD_PRESENCEV2 (default ON when unset); the controller
// injects an explicit "false" into every agentd process's env when the
// switch is off, and injects nothing when on (pod specs stay
// byte-identical to the pre-S8 default).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

const presenceEnv = "LLMSAFESPACES_BOARD_PRESENCEV2"

func TestPresenceV2_Disabled_SingleContainerMainCarriesFalse(t *testing.T) {
	pwSecret := makePasswordSecret("ws-pv2-off", "default")
	ws := makeWorkspace("ws-pv2-off", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "pvc-" + ws.Name
	ws.Spec.Runtime = "base"
	r := reconcilerFor(t, pwSecret, makeBoundPVC(ws.Status.PVCName, "default", ws.UID), makeRuntimeEnv("base"))
	r.BoardPresenceV2Disabled = true

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	main := &pod.Spec.Containers[0]
	require.Equal(t, "workspace", main.Name)
	e, ok := envVar(main, presenceEnv)
	require.True(t, ok, "single-container mode: the main agentd process must receive the kill-switch")
	assert.Equal(t, "false", e.Value)
}

func TestPresenceV2_Enabled_NoEnvAnywhere(t *testing.T) {
	pwSecret := makePasswordSecret("ws-pv2-on", "default")
	ws := makeWorkspace("ws-pv2-on", "default", v1.WorkspacePhaseCreating)
	ws.Status.PVCName = "pvc-" + ws.Name
	ws.Spec.Runtime = "base"
	r := reconcilerFor(t, pwSecret, makeBoundPVC(ws.Status.PVCName, "default", ws.UID), makeRuntimeEnv("base"))

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	for i := range pod.Spec.Containers {
		_, ok := envVar(&pod.Spec.Containers[i], presenceEnv)
		assert.False(t, ok, "default ON: container %q carries no presence env (agentd defaults ON)", pod.Spec.Containers[i].Name)
	}
	for i := range pod.Spec.InitContainers {
		_, ok := envVar(&pod.Spec.InitContainers[i], presenceEnv)
		assert.False(t, ok, "default ON: init container %q carries no presence env", pod.Spec.InitContainers[i].Name)
	}
}

func TestPresenceV2_Disabled_SidecarCarriesFalse(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	r := reconcilerWithAgentdSidecar(t)
	r.BoardPresenceV2Disabled = true

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	sc := sidecarInitContainer(pod, "agentd")
	require.NotNil(t, sc, "the agentd native sidecar must exist")
	e := sidecarEnvVar(sc, presenceEnv)
	require.NotNil(t, e, "sidecar mode: the agentd sidecar process must receive the kill-switch")
	assert.Equal(t, "false", e.Value)
}

func TestPresenceV2_Enabled_SidecarCarriesNothing(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	r := reconcilerWithAgentdSidecar(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	sc := sidecarInitContainer(pod, "agentd")
	require.NotNil(t, sc)
	assert.Nil(t, sidecarEnvVar(sc, presenceEnv))
}
