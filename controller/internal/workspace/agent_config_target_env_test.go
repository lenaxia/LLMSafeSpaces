// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// agent_config_target_env_test.go — the controller-side pin of the
// 2026-12-13 orchestrator-incident fix's arming: the pi SIDECAR (the
// one harness whose agent-config dir is user-writable — /pi-agent,
// the world-writable sticky tmpfs both containers share RW) carries
// LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR, arming agentd's
// symlink-delivery layer (render targets move to the sidecar-owned
// /sandbox-runtime/agent-config/pi tree; the harness paths become
// links — the platform never writes into the user-writable dir). The
// opencode sidecar deliberately carries NO such env: its config dir
// is sidecar-RW / workspace-RO by MOUNT — the same integrity without
// a farm (the mixed-fleet-compatible asymmetry the incident named).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func sidecarContainerOf(t *testing.T, pod *corev1.Pod) *corev1.Container {
	t.Helper()
	for i := range pod.Spec.InitContainers {
		if pod.Spec.InitContainers[i].Name == agentdSidecarContainerName {
			return &pod.Spec.InitContainers[i]
		}
	}
	t.Fatalf("sidecar container %q not found", agentdSidecarContainerName)
	return nil
}

func envValueOf(t *testing.T, env []corev1.EnvVar, name string) (string, bool) {
	t.Helper()
	for _, e := range env {
		if e.Name == name {
			return e.Value, true
		}
	}
	return "", false
}

// TestPiSidecar_ArmsAgentConfigTargetDir: the pi sidecar's env wires
// the store-arming coordinate — the one-env change that moves the
// render targets out of the user-writable shared dir. Born-red on the
// pre-fix controller: the env is absent and the flat-dir topology
// (the incident) persists.
func TestPiSidecar_ArmsAgentConfigTargetDir(t *testing.T) {
	ws := piHarnessWorkspace(t)
	r := reconcilerWithPi(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	sc := sidecarContainerOf(t, pod)
	value, ok := envValueOf(t, sc.Env, agentConfigTargetDirEnvName)
	require.True(t, ok, "the pi sidecar must arm the symlink-delivery store (the incident's flat-dir fix)")
	assert.Equal(t, "/sandbox-runtime/agent-config/pi", value,
		"the render targets live in the sidecar-owned tmpfs tree, not the shared dir")
	// The farm rides the shared agent dir mount (RW both containers).
	found := false
	for _, m := range sc.VolumeMounts {
		if m.Name == piAgentDirVolumeName && m.MountPath == piAgentDirMountPath {
			found = true
		}
	}
	assert.True(t, found, "the sidecar still mounts the shared pi agent dir (its links live there)")
}

// TestOpencodeSidecar_NoAgentConfigTargetDir: the opencode sidecar
// carries NO farm env — integrity by mount (/agentd-config is
// sidecar-RW / workspace-RO, the US-4b shape). Arming it there would
// be a topology change with no incident class behind it; the asymmetry
// is the design.
func TestOpencodeSidecar_NoAgentConfigTargetDir(t *testing.T) {
	ws := piHarnessWorkspace(t)
	ws.Spec.Harness = v1.HarnessOpencode
	r := reconcilerWithPi(t)

	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	sc := sidecarContainerOf(t, pod)
	_, ok := envValueOf(t, sc.Env, agentConfigTargetDirEnvName)
	assert.False(t, ok,
		"the opencode sidecar must NOT arm the farm — its config dir is mount-protected (integrity by mount, US-4b)")
}
