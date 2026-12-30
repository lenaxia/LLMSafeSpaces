// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package v1

import (
	"encoding/json"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspacePhaseCreating(t *testing.T) {
	// Creating phase must exist and be distinct from Pending and Active.
	assert.Equal(t, WorkspacePhase("Creating"), WorkspacePhaseCreating)
	assert.NotEqual(t, WorkspacePhasePending, WorkspacePhaseCreating)
	assert.NotEqual(t, WorkspacePhaseActive, WorkspacePhaseCreating)
}

func TestWorkspaceSpec_RuntimeField(t *testing.T) {
	// Runtime replaces DefaultRuntime. JSON key is "runtime".
	spec := WorkspaceSpec{
		Owner:   WorkspaceOwner{UserID: "u1"},
		Runtime: "python:3.11",
		Storage: WorkspaceStorageConfig{Size: "10Gi"},
	}

	data, err := json.Marshal(spec)
	require.NoError(t, err)

	var raw map[string]interface{}
	require.NoError(t, json.Unmarshal(data, &raw))

	assert.Equal(t, "python:3.11", raw["runtime"])
	_, hasDefaultRuntime := raw["defaultRuntime"]
	assert.False(t, hasDefaultRuntime, "defaultRuntime field must not exist")
}

func TestWorkspaceSpec_PodLifecycleFields(t *testing.T) {
	spec := WorkspaceSpec{
		Owner:             WorkspaceOwner{UserID: "u1"},
		Runtime:           "python:3.11",
		Storage:           WorkspaceStorageConfig{Size: "10Gi"},
		Timeout:           3600,
		RestartGeneration: 2,
		Resources: &ResourceRequirements{
			CPU:    "1000m",
			Memory: "1Gi",
		},
		PodSecurityContext: &PodSecurityContext{
			RunAsUser:      1001,
			RunAsGroup:     1001,
			SeccompProfile: "RuntimeDefault",
		},
	}

	data, err := json.Marshal(spec)
	require.NoError(t, err)

	var roundtrip WorkspaceSpec
	require.NoError(t, json.Unmarshal(data, &roundtrip))

	assert.Equal(t, 3600, roundtrip.Timeout)
	assert.Equal(t, int64(2), roundtrip.RestartGeneration)
	assert.Equal(t, "1000m", roundtrip.Resources.CPU)
	assert.Equal(t, "1Gi", roundtrip.Resources.Memory)
	assert.Equal(t, int64(1001), roundtrip.PodSecurityContext.RunAsUser)
	assert.Equal(t, "RuntimeDefault", roundtrip.PodSecurityContext.SeccompProfile)
}

func TestWorkspaceStatus_PodFields(t *testing.T) {
	status := WorkspaceStatus{
		Phase:                     WorkspacePhaseActive,
		PodName:                   "ws-abc-pod",
		PodNamespace:              "llmsafespaces",
		PodIP:                     "10.0.1.5",
		Endpoint:                  "http://10.0.1.5:4096",
		RestartCount:              1,
		ObservedRestartGeneration: 2,
		CredentialSecretHash:      "sha256:abc123",
	}

	data, err := json.Marshal(status)
	require.NoError(t, err)

	var roundtrip WorkspaceStatus
	require.NoError(t, json.Unmarshal(data, &roundtrip))

	assert.Equal(t, "ws-abc-pod", roundtrip.PodName)
	assert.Equal(t, "llmsafespaces", roundtrip.PodNamespace)
	assert.Equal(t, "10.0.1.5", roundtrip.PodIP)
	assert.Equal(t, "http://10.0.1.5:4096", roundtrip.Endpoint)
	assert.Equal(t, int32(1), roundtrip.RestartCount)
	assert.Equal(t, int64(2), roundtrip.ObservedRestartGeneration)
	assert.Equal(t, "sha256:abc123", roundtrip.CredentialSecretHash)
}

func TestWorkspaceStatus_PodFieldsOmitEmpty(t *testing.T) {
	// Pod fields should be omitempty — not present when zero.
	status := WorkspaceStatus{Phase: WorkspacePhaseSuspended}

	data, err := json.Marshal(status)
	require.NoError(t, err)

	var raw map[string]interface{}
	require.NoError(t, json.Unmarshal(data, &raw))

	_, hasPodName := raw["podName"]
	_, hasPodIP := raw["podIP"]
	assert.False(t, hasPodName, "podName should be omitted when empty")
	assert.False(t, hasPodIP, "podIP should be omitted when empty")
}

func TestPodSecurityContext_Defaults(t *testing.T) {
	// Zero value should be valid (controller applies defaults).
	psc := PodSecurityContext{}
	data, err := json.Marshal(psc)
	require.NoError(t, err)
	assert.Contains(t, string(data), "{")
}

func TestResourceRequirements_InWorkspaceSpec(t *testing.T) {
	// ResourceRequirements must be usable from WorkspaceSpec.
	spec := WorkspaceSpec{
		Owner:   WorkspaceOwner{UserID: "u1"},
		Runtime: "go:1.23",
		Storage: WorkspaceStorageConfig{Size: "5Gi"},
		Resources: &ResourceRequirements{
			CPU:    "2000m",
			Memory: "4Gi",
		},
	}
	assert.Equal(t, "2000m", spec.Resources.CPU)
	assert.Equal(t, "4Gi", spec.Resources.Memory)
}

func TestWorkspaceStatus_DeepCopyInto_OwnsDiskUsedAt(t *testing.T) {
	// #2291 (review r1): DiskUsedAt is a *metav1.Time, so the generated
	// DeepCopyInto must emit a pointer guard — a shallow *out = *in
	// share would alias the timestamp across every informer-cache Get /
	// fake-client copy, and a future through-pointer mutation (the
	// freshness tests themselves do *ws.Status.DiskUsedAt = ...) would
	// corrupt the cache. Pin: the copy owns its stamp.
	ws := &Workspace{
		Status: WorkspaceStatus{
			Phase:          WorkspacePhaseActive,
			DiskUsedBytes:  92,
			DiskTotalBytes: 100,
			DiskUsedAt:     &metav1.Time{Time: time.Now()},
		},
	}

	copy := ws.DeepCopy()
	require.NotNil(t, copy.Status.DiskUsedAt)
	assert.True(t, ws.Status.DiskUsedAt.Equal(copy.Status.DiskUsedAt),
		"the copy carries the same stamp value")

	// Mutate the copy THROUGH the pointer: the original must not move.
	*copy.Status.DiskUsedAt = metav1.Time{Time: time.Now().Add(-25 * time.Minute)}
	assert.True(t, ws.Status.DiskUsedAt.After(copy.Status.DiskUsedAt.Time),
		"DeepCopy must give the copy its own DiskUsedAt value — a shared pointer aliases the informer cache")
}

func TestWorkspaceDeepCopy_NewFields(t *testing.T) {
	ws := &Workspace{
		Spec: WorkspaceSpec{
			Owner:   WorkspaceOwner{UserID: "u1"},
			Runtime: "python:3.11",
			Storage: WorkspaceStorageConfig{Size: "10Gi"},
			Resources: &ResourceRequirements{
				CPU:    "500m",
				Memory: "512Mi",
			},
			PodSecurityContext: &PodSecurityContext{
				RunAsUser:  1000,
				RunAsGroup: 1000,
			},
			RestartGeneration: 3,
			Timeout:           1800,
		},
		Status: WorkspaceStatus{
			Phase:                     WorkspacePhaseActive,
			PodName:                   "ws-pod-1",
			PodIP:                     "10.0.0.1",
			ObservedRestartGeneration: 3,
		},
	}

	copy := ws.DeepCopy()

	// Verify deep copy is independent.
	assert.Equal(t, ws.Spec.Runtime, copy.Spec.Runtime)
	assert.Equal(t, ws.Spec.Resources.CPU, copy.Spec.Resources.CPU)
	assert.Equal(t, ws.Status.PodIP, copy.Status.PodIP)

	// Mutate copy, verify original unchanged.
	copy.Spec.Resources.CPU = "2000m"
	assert.Equal(t, "500m", ws.Spec.Resources.CPU)

	copy.Spec.PodSecurityContext.RunAsUser = 9999
	assert.Equal(t, int64(1000), ws.Spec.PodSecurityContext.RunAsUser)
}

// TestWorkspaceAutoSuspend_EnabledFalseIsSerialized pins settings audit F2
// at the unit tier: an explicit Enabled=false must reach the wire. With
// `omitempty` it was dropped, and the CRD's structural `enabled: default:
// true` restored it on the apiserver — the admin's "off" never took effect
// (the real-apiserver pins: controller/internal/workspace and
// api/internal/services/workspace autosuspend_envtest_test.go).
func TestWorkspaceAutoSuspend_EnabledFalseIsSerialized(t *testing.T) {
	cases := []struct {
		name string
		in   WorkspaceAutoSuspend
		want string
	}{
		{"disabled", WorkspaceAutoSuspend{Enabled: false, IdleTimeoutSeconds: 3600}, `{"enabled":false,"idleTimeoutSeconds":3600}`},
		{"enabled", WorkspaceAutoSuspend{Enabled: true, IdleTimeoutSeconds: 60}, `{"enabled":true,"idleTimeoutSeconds":60}`},
		{"zero value still says false explicitly", WorkspaceAutoSuspend{}, `{"enabled":false}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.in)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, string(b))

			var back WorkspaceAutoSuspend
			require.NoError(t, json.Unmarshal(b, &back))
			assert.Equal(t, tc.in, back, "round-trip preserves Enabled")
		})
	}
}
