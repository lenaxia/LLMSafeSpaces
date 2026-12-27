// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// #1758 (the #1744 maintainer addendum): the regenerable Go cache
// economy moves OFF the workspace PVC onto a dedicated emptyDir that
// dies with the pod. Evidence: 55%→93% in minutes under
// 5 concurrent Go lanes, ~5G/hour cache regrowth, 5 manual sweeps in
// one evening — GOCACHE defaulted into $HOME/.cache/go-build and
// GOTMPDIR into /tmp, both PVC subPaths (every writable surface agents
// get is PVC-backed; agents cannot self-relocate).
//
// r2 hardening: the fixture carries InitScript so buildPod CREATES the
// workspace-setup init (the security_test.go:108-110 precedent — a
// bare newWorkspaceForSecurity pod has NO workspace-setup, and the
// init-side assertions would run vacuously), and the test REQUIRES the
// init's presence so the pin cannot silently degrade again.
func TestGoCacheEconomy_RelocatedToEmptyDir(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	ws.Spec.InitScript = "true" // buildPod only creates workspace-setup with packages/initScript
	pod, err := reconcilerPinned(t).buildPod(context.Background(), ws)
	require.NoError(t, err)
	main := mainContainerOf(t, pod)

	setup := false
	for _, c := range pod.Spec.InitContainers {
		if c.Name == "workspace-setup" {
			setup = true
		}
	}
	require.True(t, setup, "fixture must create the workspace-setup init (r2: without it the init-side assertions are vacuous)")

	// ENV: GOCACHE/GOTMPDIR point at the emptyDir, not the PVC-backed
	// defaults ($HOME/.cache/go-build, /tmp) — on BOTH tooling
	// containers (r3 minor: the init's env pinned too, not just main).
	for name, want := range map[string]string{
		"GOCACHE":  "/sandbox-cache/go-build",
		"GOTMPDIR": "/sandbox-cache/gotmp",
	} {
		v, ok := envVar(main, name)
		require.True(t, ok, "#1758: %s must be platform env — the Go defaults land on the PVC (the fill incident)", name)
		assert.Equal(t, want, v.Value, "main: "+name)
		var setupEnv *corev1.EnvVar
		for i := range pod.Spec.InitContainers {
			if pod.Spec.InitContainers[i].Name != "workspace-setup" {
				continue
			}
			for j := range pod.Spec.InitContainers[i].Env {
				if pod.Spec.InitContainers[i].Env[j].Name == name {
					setupEnv = &pod.Spec.InitContainers[i].Env[j]
				}
			}
		}
		require.NotNil(t, setupEnv, "workspace-setup: %s must be set (package installs hit GOCACHE)", name)
		assert.Equal(t, want, setupEnv.Value, "workspace-setup: "+name)
	}

	// VOLUME: emptyDir that dies with the pod — correct for caches
	// (#1758). Since #2420 the medium is MEMORY-backed tmpfs and the
	// SizeLimit is DERIVED (min(memoryLimit/4, ceiling) — the
	// eviction-safe strategy): the disk-backed SizeLimit shape's
	// enforcement was kubelet EVICTION, killing the pod mid-turn for
	// regenerable cache state (issue #2420, the 0.44.48–.51 window).
	// The medium/bound details are pinned by
	// TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive; this pin holds
	// the relocation economy (the volume exists, it is bounded, and
	// GOCACHE/GOTMPDIR still point OFF the PVC at it).
	var vol *corev1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == "build-cache" {
			vol = &pod.Spec.Volumes[i]
			break
		}
	}
	require.NotNil(t, vol, "#1758: the build-cache emptyDir volume must exist")
	require.NotNil(t, vol.EmptyDir, "build-cache must be an emptyDir (dies with the pod — correct for caches)")
	require.NotNil(t, vol.EmptyDir.SizeLimit, "SizeLimit bounds the cache economy per pod")
	assert.Equal(t, corev1.StorageMediumMemory, vol.EmptyDir.Medium,
		"#2420: memory-backed tmpfs — the bound's enforcement is ENOSPC on the build, not pod eviction")

	// MOUNTS: both subPaths on EVERY container that runs platform
	// tooling — the main container (agent builds) and the
	// workspace-setup init (package installs hit GOCACHE too, and its
	// root filesystem is read-only: without the mount go install
	// cannot create the cache dir and the init fails).
	wantMounts := []struct{ mountPath, subPath string }{
		{"/sandbox-cache/go-build", "go-build"},
		{"/sandbox-cache/gotmp", "gotmp"},
	}
	tooling := map[string]bool{"workspace": true, "workspace-setup": true}
	for _, c := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
		if !tooling[c.Name] {
			continue
		}
		for _, w := range wantMounts {
			found := false
			for _, m := range c.VolumeMounts {
				if m.Name == "build-cache" && m.MountPath == w.mountPath {
					found = true
					assert.Equal(t, w.subPath, m.SubPath, "%s: %s subPath", c.Name, w.mountPath)
					assert.False(t, m.ReadOnly, "%s: %s must be RW (it is a cache)", c.Name, w.mountPath)
				}
			}
			assert.True(t, found, "#1758: %s must mount build-cache at %s", c.Name, w.mountPath)
		}
	}
}

// PIN (sidecar mode survives the overlay): applyAgentdSidecar mutates
// the main container (env overlay, mounts) — the build-cache mounts and
// GOCACHE/GOTMPDIR env must survive that mutation in sidecar mode too:
// the supervisor (main container) is where the engine and the agent
// tooling run.
func TestGoCacheEconomy_SurvivesAgentdSidecarOverlay(t *testing.T) {
	pod := buildPodMandatory(t, reconcilerWithAgentdSidecar(t))
	main := mainContainerOf(t, pod)

	v, ok := envVar(main, "GOCACHE")
	require.True(t, ok, "#1758: GOCACHE must survive the sidecar overlay on the main container")
	assert.Equal(t, "/sandbox-cache/go-build", v.Value)
	tmp, ok := envVar(main, "GOTMPDIR")
	require.True(t, ok, "#1758: GOTMPDIR must survive the sidecar overlay too (r2 finding 5)")
	assert.Equal(t, "/sandbox-cache/gotmp", tmp.Value)
	for _, wantPath := range []string{"/sandbox-cache/go-build", "/sandbox-cache/gotmp"} {
		found := false
		for _, m := range main.VolumeMounts {
			if m.Name == "build-cache" && m.MountPath == wantPath {
				found = true
			}
		}
		assert.True(t, found, "#1758: sidecar-mode main container must keep the %s mount", wantPath)
	}
}

// PIN (#2420, design 0080 lane C): the build-cache volume must be
// EVICTION-SAFE — the disk-backed emptyDir with an 8Gi SizeLimit is the
// kill shape and must be unreachable from the pod spec.
//
// The #1758 trade ("exceeding it evicts the pod, which is the correct
// failure mode for a cache that dies with the pod anyway") had two kill
// paths, both MEASURED in the 0.44.48–.51 window (issue #2420: pods
// killed while lanes ran; the work survives on the PVC, the in-flight
// turns do not):
//
//  1. Per-volume eviction — kubelet evicts the pod when GOCACHE
//     crosses the SizeLimit (ephemeral-storage accounting), killing
//     the in-flight turn for the sake of REGENERABLE state.
//  2. Node-pressure eviction — the disk-backed emptyDir consumes node
//     disk, so sustained Go lanes push the node toward kubelet's
//     disk-pressure thresholds and neighbors die too.
//
// The eviction-safe shape (design 0080 §1.1's "eviction-safe cache
// strategy", the tmpfs/size-bounded variant): Medium: Memory turns the
// bound's enforcement from eviction into ENOSPC — the kubelet mounts
// the emptyDir as a size-capped tmpfs, so a cache that crosses the
// bound fails the BUILD (regenerable, visible, recoverable in-turn via
// a cache prune) while the POD stays alive; tmpfs also consumes no node
// disk, killing path 2 outright. Because tmpfs pages charge the
// container's memory cgroup, the SizeLimit is DERIVED — min
// (memoryLimit/4, ceiling, default 8Gi) — so cache growth alone caps
// strictly below the cgroup limit and can never OOM the pod either
// (the third kill path the naive Memory flip would have opened).
//
// BORN-RED demonstrated on the pre-fix tree (Medium "" + SizeLimit 8Gi
// with the derived bound absent): the medium leg and the bound leg both
// FAIL. Greens only on the tmpfs/derived shape.
func TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	ws.Spec.InitScript = "true" // exercise the full pod (the workspace-setup init carries the mounts too)
	// The API's default-create shape (explicit limits, owner decision
	// 2026-12-27): 2Gi guaranteed / 16Gi maximum.
	ws.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}
	pod, err := reconcilerPinned(t).buildPod(context.Background(), ws)
	require.NoError(t, err)

	var vol *corev1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == "build-cache" {
			vol = &pod.Spec.Volumes[i]
			break
		}
	}
	require.NotNil(t, vol, "#1758: the build-cache volume must exist")

	// LEG 1 (the eviction shape must be gone): an emptyDir build-cache
	// is only tolerable as MEMORY-backed tmpfs — the disk-backed shape
	// (Medium "") is the eviction kill and reddens here.
	require.NotNil(t, vol.EmptyDir, "build-cache stays an emptyDir (dies with the pod — correct for caches)")
	assert.Equal(t, corev1.StorageMediumMemory, vol.EmptyDir.Medium,
		"#2420: build-cache must be tmpfs (Medium: Memory) — the disk-backed SizeLimit shape is enforced by "+
			"kubelet EVICTION, killing the pod mid-turn for regenerable cache state; tmpfs re-grounds the bound "+
			"as ENOSPC (the build fails, the pod lives)")

	// LEG 2 (the memory-bound invariant): tmpfs pages charge the
	// container's memory cgroup, so an un-derived SizeLimit would just
	// move the kill from eviction to cgroup OOM. The SizeLimit must be
	// strictly below the container's memory limit — cache growth ALONE
	// (without toolchain RSS) must never reach the OOM threshold.
	require.NotNil(t, vol.EmptyDir.SizeLimit, "SizeLimit must stay set — an unset tmpfs SizeLimit defaults to half the NODE's RAM")
	memLim, ok := resourceRequirementsFor(ws).Limits[corev1.ResourceMemory]
	require.True(t, ok, "the pod builder always sets a memory limit")
	assert.Less(t, vol.EmptyDir.SizeLimit.Value(), memLim.Value(),
		"#2420: the cache bound must sit strictly below the memory cgroup limit — at SizeLimit >= limit, cache growth alone OOMs the pod (the naive Memory flip's kill path)")
	assert.LessOrEqual(t, vol.EmptyDir.SizeLimit.Value(), memLim.Value()/4,
		"#2420: the derived bound is min(memoryLimit/4, ceiling) — a 4x margin keeps cache growth alone from ever reaching the cgroup OOM threshold; the cache scales with the memory the pod already reserved")

	// The concrete default-create instance: 16Gi maximum →
	// min(16Gi/4, 8Gi) = 4Gi. Pinned so a silent derivation change
	// cannot drift the default workspace's cache economy.
	assert.Equal(t, "4Gi", vol.EmptyDir.SizeLimit.String(),
		"default workspace (2Gi guaranteed / 16Gi maximum): the derived cache bound is 4Gi")

	// The economy survives the strategy change: GOCACHE/GOTMPDIR still
	// point at the (now tmpfs) volume — the #1758 relocation off the
	// PVC is NOT reverted by the #2420 medium change.
	main := mainContainerOf(t, pod)
	for name, want := range map[string]string{
		"GOCACHE":  "/sandbox-cache/go-build",
		"GOTMPDIR": "/sandbox-cache/gotmp",
	} {
		v, ok := envVar(main, name)
		require.True(t, ok, "#2420: %s must survive the strategy change — the cache stays OFF the PVC", name)
		assert.Equal(t, want, v.Value, "main: "+name)
	}
	for _, wantPath := range []string{"/sandbox-cache/go-build", "/sandbox-cache/gotmp"} {
		found := false
		for _, m := range main.VolumeMounts {
			if m.Name == "build-cache" && m.MountPath == wantPath {
				found = true
			}
		}
		assert.True(t, found, "#2420: main container must keep the %s mount", wantPath)
	}
}

// PIN (#2420): the derivation is the invariant's engine — pin the pure
// function directly. min(memoryLimit/4, ceiling): the fraction keeps
// cache growth alone below the cgroup OOM threshold (the margin), the
// ceiling (default 8Gi — the #1758 addendum's bound, kept as the
// fleet-wide RAM ceiling) caps big-memory pods, and the operator knob
// (--workspace-build-cache-size-limit) overrides the CEILING only — it
// can lower the bound but never lift it past the fraction, so the
// #2420 invariant is not dialable away.
func TestPin_BC_BuildCacheSizeLimitDerivation(t *testing.T) {
	fraction := func(memLimit string) resource.Quantity {
		q := resource.MustParse(memLimit)
		return *resource.NewQuantity(q.Value()/4, resource.BinarySI)
	}
	cases := []struct {
		name     string
		memLimit string
		ceiling  string // "" = the derived default
		want     string
	}{
		{"default workspace: 2Gi limit → 512Mi", "2Gi", "", "512Mi"},
		{"mid lane: 16Gi limit → 4Gi (fraction binds below the ceiling)", "16Gi", "", "4Gi"},
		{"big lane: 64Gi limit → 8Gi (the ceiling binds)", "64Gi", "", "8Gi"},
		{"small limit: 1Gi → 256Mi", "1Gi", "", "256Mi"},
		{"knob lowers the ceiling below the fraction", "16Gi", "1Gi", "1Gi"},
		{"knob cannot lift the bound past the fraction", "2Gi", "64Gi", "512Mi"},
		{"unparseable knob falls back to the default ceiling", "2Gi", "not-a-quantity", "512Mi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildCacheSizeLimitFor(resource.MustParse(tc.memLimit), tc.ceiling)
			assert.Equal(t, tc.want, got.String(), "min(memoryLimit/4, ceiling) derivation")
		})
	}
	// The fraction arm is exactly Value()/4 (documented derivation —
	// the pin names the formula so a refactor cannot quietly change the
	// margin).
	twoGi := resource.MustParse("2Gi")
	wantFraction := twoGi.Value() / 4
	gotFraction := fraction("2Gi")
	assert.Equal(t, wantFraction, gotFraction.Value(),
		"the fraction is memoryLimit/4 — the 4x OOM margin")
}

// PIN (#2420): the operator knob reaches the pod spec — an explicit
// BuildCacheSizeLimit on the reconciler overrides the default ceiling
// and the rendered SizeLimit reflects it (the knob-to-pod thread; the
// chart arm pins the chart→controller leg, this pins
// controller→pod_builder).
func TestPin_BC_BuildCacheSizeLimitKnobReachesPod(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	ws.Spec.Resources = &v1.ResourceRequirements{Memory: "4Gi", MemoryLimit: "16Gi"} // limit 16Gi → fraction 4Gi
	r := reconcilerPinned(t)
	r.BuildCacheSizeLimit = "1Gi" // the operator's fleet-wide RAM dial
	pod, err := r.buildPod(context.Background(), ws)
	require.NoError(t, err)

	var vol *corev1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == "build-cache" {
			vol = &pod.Spec.Volumes[i]
			break
		}
	}
	require.NotNil(t, vol)
	require.NotNil(t, vol.EmptyDir)
	require.NotNil(t, vol.EmptyDir.SizeLimit)
	assert.Equal(t, "1Gi", vol.EmptyDir.SizeLimit.String(),
		"the knob overrides the ceiling: min(16Gi/4=4Gi, 1Gi) = 1Gi — the dial must reach the rendered pod, not die at the flag")
	assert.Equal(t, corev1.StorageMediumMemory, vol.EmptyDir.Medium,
		"the knob arms on the tmpfs shape — no knob value may resurrect the disk-backed eviction shape")
}
