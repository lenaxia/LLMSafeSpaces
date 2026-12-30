// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// pi_agent_dir_sizing_test.go — tsk-gilded-harvest-notices: the pi agent
// dir is a small memory-medium emptyDir; pi's npm package root moves onto
// the PVC home (the supervisor links /pi-agent/npm into the declared state
// dir), so first-use package installs can no longer fill the tmpfs and
// truncate pi's writes beside them.

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func TestPiMainContainer_AgentStateDirOnPVC(t *testing.T) {
	ws := piHarnessWorkspace(t)
	r := reconcilerWithPi(t)
	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	main := mainContainerOf(t, pod)
	stateDir, ok := envValueOf(t, main.Env, PiAgentStateDirEnvName)
	require.True(t, ok, "the supervisor must be told where the npm package root lives")
	assert.Equal(t, piAgentStateDirPath, stateDir)
	assert.False(t, strings.HasPrefix(stateDir, piAgentDirMountPath+"/"),
		"the package root must not live on the agent-dir tmpfs")

	// The state dir sits under a PVC (workspace volume) mount of the
	// main container — never a memory-medium volume.
	var backing *corev1.VolumeMount
	for i := range main.VolumeMounts {
		m := &main.VolumeMounts[i]
		if strings.HasPrefix(stateDir, m.MountPath+"/") && (backing == nil || len(m.MountPath) > len(backing.MountPath)) {
			backing = m
		}
	}
	require.NotNil(t, backing, "the state dir must sit under a main-container mount")
	assert.Equal(t, "workspace", backing.Name, "the state dir is PVC-backed")

	// The agent dir itself stays a bounded memory-medium emptyDir (it
	// holds the credential-bearing pi files; #2672 keeps them off the PVC).
	var agentDirVol *corev1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == piAgentDirVolumeName {
			agentDirVol = &pod.Spec.Volumes[i]
		}
	}
	require.NotNil(t, agentDirVol)
	require.NotNil(t, agentDirVol.EmptyDir)
	assert.Equal(t, corev1.StorageMediumMemory, agentDirVol.EmptyDir.Medium)
	require.NotNil(t, agentDirVol.EmptyDir.SizeLimit, "the memory-medium agent dir stays bounded")

	// The sidecar renders config only and never installs packages.
	_, onSidecar := envValueOf(t, sidecarContainerOf(t, pod).Env, PiAgentStateDirEnvName)
	assert.False(t, onSidecar, "the uid-2000 sidecar has no PVC home and installs nothing")
}

func TestOpencodeMainContainer_NoAgentStateDir(t *testing.T) {
	ws := piHarnessWorkspace(t)
	ws.Spec.Harness = v1.HarnessOpencode
	r := reconcilerWithPi(t)
	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)
	_, ok := envValueOf(t, mainContainerOf(t, pod).Env, PiAgentStateDirEnvName)
	assert.False(t, ok, "opencode has no pi agent dir")
}
