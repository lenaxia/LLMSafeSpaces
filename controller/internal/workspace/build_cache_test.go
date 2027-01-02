// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// The Go build cache lives on the workspace PVC (tsk-tonal-inn-refrains,
// reversing the #1758 → #2420 emptyDir economy).
//
// History: #1758 moved GOCACHE/GOTMPDIR off the PVC onto a disk-backed
// emptyDir (the PVC-fill incident: 55%→93% in minutes, the cache had no
// bound). #2420 moved that emptyDir to Medium: Memory because the
// disk-backed shape was enforced by kubelet ephemeral-storage EVICTION
// (pods killed mid-turn). The tmpfs shape's pages charge the pod's
// memory cgroup and are never reclaimed while the files exist (settings
// audit 01-resources §2.1: 855 MB live shmem), so a warm cache pinned the
// workspace above its memory request — a preferred node-pressure eviction
// victim — and builds hit ENOSPC at limit/4.
//
// The PVC answers both: it is not ephemeral storage (no kubelet
// ephemeral-storage accounting, no node-disk consumption) and not memory.
// The size bound #1758 needed is enforced in-pod by agentd's GOCACHE
// trimmer (pkg/gocachetrim — oldest-first trim to a cap derived from the
// PVC size), not by the volume.

// goBuildEnvWant is the env contract agents and the init's package
// installs rely on: both vars are SET (agents read them; Go honors them)
// and both resolve onto the workspace PVC.
var goBuildEnvWant = map[string]string{
	"GOCACHE":  "/home/sandbox/.cache/go-build",
	"GOTMPDIR": "/tmp",
}

// volumeBackingPath resolves which pod volume backs an absolute path in
// a container: the mount with the longest MountPath prefix. Returns nil
// when no mount covers the path (the read-only root filesystem).
func volumeBackingPath(pod *corev1.Pod, c *corev1.Container, path string) *corev1.Volume {
	var best *corev1.VolumeMount
	for i := range c.VolumeMounts {
		m := &c.VolumeMounts[i]
		if path != m.MountPath && !strings.HasPrefix(path, strings.TrimSuffix(m.MountPath, "/")+"/") {
			continue
		}
		if best == nil || len(m.MountPath) > len(best.MountPath) {
			best = m
		}
	}
	if best == nil {
		return nil
	}
	if best.ReadOnly {
		return nil // a read-only mount cannot back a cache
	}
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == best.Name {
			return &pod.Spec.Volumes[i]
		}
	}
	return nil
}

// assertGoBuildOnPVC pins one tooling container: GOCACHE/GOTMPDIR are
// set to the contract values and each resolves to a RW mount of the
// workspace PVC volume — never a memory-medium emptyDir, never the RO
// root filesystem.
func assertGoBuildOnPVC(t *testing.T, pod *corev1.Pod, c *corev1.Container) {
	t.Helper()
	for name, want := range goBuildEnvWant {
		v, ok := envVar(c, name)
		require.True(t, ok, "%s: %s must be platform env (the agent-facing contract)", c.Name, name)
		assert.Equal(t, want, v.Value, "%s: %s", c.Name, name)
		vol := volumeBackingPath(pod, c, v.Value)
		require.NotNil(t, vol, "%s: %s=%s must resolve to a RW volume mount (the root filesystem is read-only)", c.Name, name, v.Value)
		require.NotNil(t, vol.PersistentVolumeClaim,
			"%s: %s=%s must be backed by the workspace PVC — got volume %q (a memory-medium emptyDir charges the pod's memory cgroup; a disk emptyDir is ephemeral storage)",
			c.Name, name, v.Value, vol.Name)
		assert.Equal(t, pod.Spec.Volumes[0].PersistentVolumeClaim.ClaimName, vol.PersistentVolumeClaim.ClaimName,
			"%s: %s must be on THE workspace PVC", c.Name, name)
	}
}

// assertNoBuildCacheVolume pins the deletion: no build-cache volume and
// no /sandbox-cache mount anywhere in the pod.
func assertNoBuildCacheVolume(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	for _, v := range pod.Spec.Volumes {
		assert.NotEqual(t, "build-cache", v.Name,
			"the memory-medium build-cache emptyDir must be gone — its tmpfs pages pin the pod above its memory request")
	}
	all := append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...)
	for _, c := range all {
		for _, m := range c.VolumeMounts {
			assert.False(t, strings.HasPrefix(m.MountPath, "/sandbox-cache"),
				"%s: no /sandbox-cache mount may remain (got %s)", c.Name, m.MountPath)
		}
		for _, e := range c.Env {
			assert.NotContains(t, e.Value, "/sandbox-cache", "%s: env %s must not reference /sandbox-cache", c.Name, e.Name)
		}
	}
}

// PIN: the default-create workspace (2Gi guaranteed / 16Gi maximum) —
// GOCACHE/GOTMPDIR on the PVC on BOTH tooling containers (the main
// container and the workspace-setup init, whose package installs hit
// GOCACHE with a read-only root filesystem), and no memory-medium cache.
func TestPin_BC_GoBuildCacheOnWorkspacePVC(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	ws.Spec.InitScript = "true" // buildPod only creates workspace-setup with packages/initScript
	ws.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}
	pod, err := reconcilerPinned(t).buildPod(context.Background(), ws)
	require.NoError(t, err)

	assertNoBuildCacheVolume(t, pod)
	assertGoBuildOnPVC(t, pod, mainContainerOf(t, pod))

	var setup *corev1.Container
	for i := range pod.Spec.InitContainers {
		if pod.Spec.InitContainers[i].Name == "workspace-setup" {
			setup = &pod.Spec.InitContainers[i]
		}
	}
	require.NotNil(t, setup, "fixture must create the workspace-setup init (without it the init-side assertions are vacuous)")
	assertGoBuildOnPVC(t, pod, setup)
}

// PIN: no memory-medium volume may back any path under the Go cache.
// The only Memory-medium emptyDirs a workspace pod carries are the
// small, fixed credential/config tmpfs volumes — their sum is bounded
// by constants, never by the build workload.
func TestPin_BC_NoWorkloadSizedMemoryVolume(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	ws.Spec.InitScript = "true"
	ws.Spec.Resources = &v1.ResourceRequirements{Memory: "4Gi", MemoryLimit: "64Gi"}
	pod, err := reconcilerPinned(t).buildPod(context.Background(), ws)
	require.NoError(t, err)
	for _, v := range pod.Spec.Volumes {
		if v.EmptyDir == nil || v.EmptyDir.Medium != corev1.StorageMediumMemory {
			continue
		}
		require.NotNil(t, v.EmptyDir.SizeLimit, "memory-medium emptyDir %q must be bounded", v.Name)
		assert.LessOrEqual(t, v.EmptyDir.SizeLimit.Value(), int64(256<<20),
			"memory-medium emptyDir %q is %s — a workload-sized tmpfs (the old build-cache scaled to limit/4) charges the memory cgroup and pins the pod above its request",
			v.Name, v.EmptyDir.SizeLimit.String())
	}
}

// PIN (sidecar mode survives the overlay): applyAgentdSidecar mutates
// the main container (env overlay, mounts) — GOCACHE/GOTMPDIR must
// still resolve onto the PVC on the supervisor (main) container, where
// the engine and the agent tooling run.
func TestPin_BC_GoBuildCacheOnPVC_SurvivesAgentdSidecarOverlay(t *testing.T) {
	pod := buildPodMandatory(t, reconcilerWithAgentdSidecar(t))
	assertNoBuildCacheVolume(t, pod)
	assertGoBuildOnPVC(t, pod, mainContainerOf(t, pod))
}
