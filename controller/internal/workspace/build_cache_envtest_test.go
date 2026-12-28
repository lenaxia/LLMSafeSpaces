//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Envtest integration for the build-cache-on-PVC change: the RENDERED
// workspace pod (both topologies) is admitted by a real API server and,
// as persisted (defaults applied), carries no build-cache emptyDir while
// GOCACHE/GOTMPDIR resolve onto the workspace PVC on every tooling
// container.
//
// Run: go test ./controller/internal/workspace/ -tags envtest -run TestEnvtestBuildCache
// Requires KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func TestEnvtestBuildCache_RenderedPodCacheOnPVC(t *testing.T) {
	cfg := startEnvtest(t)
	dyn, err := client.New(cfg, client.Options{Scheme: testScheme(t)})
	require.NoError(t, err)

	for _, tc := range []struct {
		name    string
		sidecar bool
		uid     string
	}{
		{"single-container", false, "0c0c0c0c-1111-2222-3333-444455556666"},
		{"agentd sidecar", true, "0d0d0d0d-1111-2222-3333-444455556666"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := newWorkspaceForSecurity(t)
			ws.UID = types.UID(tc.uid)
			ws.Spec.InitScript = "true" // render the workspace-setup init too
			ws.Spec.Resources = &v1.ResourceRequirements{CPU: "500m", CPULimit: "4.0", Memory: "2Gi", MemoryLimit: "16Gi"}
			r := reconcilerWithAgentd(t)
			r.AgentdSidecarEnabled = tc.sidecar

			pod, err := r.buildPod(context.Background(), ws)
			require.NoError(t, err)
			pod.Namespace = "default"
			require.NoError(t, dyn.Create(context.Background(), pod), "the API server must admit the rendered pod")

			got := &corev1.Pod{}
			require.NoError(t, dyn.Get(context.Background(), client.ObjectKey{Name: pod.Name, Namespace: "default"}, got))

			assertNoBuildCacheVolume(t, got)
			assertGoBuildOnPVC(t, got, mainContainerOf(t, got))
			var setup *corev1.Container
			for i := range got.Spec.InitContainers {
				if got.Spec.InitContainers[i].Name == "workspace-setup" {
					setup = &got.Spec.InitContainers[i]
				}
			}
			require.NotNil(t, setup, "the persisted pod must carry the workspace-setup init")
			assertGoBuildOnPVC(t, got, setup)
		})
	}
}
