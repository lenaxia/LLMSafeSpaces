//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// autosuspend_envtest_test.go — settings audit S2 / F2 (tsk-gusty-shanty-upholds):
// workspace.autoSuspend.enabled=false must survive the wire and the
// apiserver, and the controller must then never idle-suspend the workspace.
//
// THE CLASS: WorkspaceAutoSuspend.Enabled was `json:"enabled,omitempty"`,
// so the API's stamp {Enabled:false} serialized as {"idleTimeoutSeconds":N};
// the CRD's structural default (`enabled: default: true`) then filled the
// missing field back in. Every workspace auto-suspended whatever the admin
// chose. Only a real apiserver applies structural defaults — the fake
// client never does — so this pin lives at the envtest tier.
//
// The workspace is written through pkg/kubernetes' LLMSafespacesV1 REST
// client — the exact client and serializer the API's CreateWorkspace uses
// (api/internal/services/workspace.workspaceCRDClient) — then the
// production reconciler drives its Active phase past the idle threshold.
// The API half (settings → applyWorkspaceDefaults → this client) is pinned
// against a real apiserver in
// api/internal/services/workspace/autosuspend_envtest_test.go (Go's
// internal-package rule keeps the two halves in their own trees).
//
// Born-red on main: the stored CR reads back enabled:true and the
// disabled arm transitions to Suspending.
//
// Run: go test ./controller/internal/workspace/ -tags envtest -run TestEnvtestAutoSuspend
// Requires KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	pkgk8s "github.com/lenaxia/llmsafespaces/pkg/kubernetes"
)

// startCurrentCRDEnvtest boots envtest serving the SHIPPED CRDs (helm/crds),
// the schema whose `enabled: default: true` is the half of the trap only a
// real apiserver exercises.
func startCurrentCRDEnvtest(t *testing.T) *rest.Config {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "helm", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { _ = env.Stop() })
	return cfg
}

// createIdleWorkspaceViaAPIClient writes an idle-past-threshold Workspace
// through the API's REST client (pkg/kubernetes) with the given
// AutoSuspend.Enabled, promotes it to Active with a running pod and its
// password secret, and returns the stored object.
func createIdleWorkspaceViaAPIClient(t *testing.T, cfg *rest.Config, c client.Client, name string, enabled bool) *v1.Workspace {
	t.Helper()
	ctx := context.Background()

	apiClient := pkgk8s.NewForTesting(nil, nil, cfg, nil, nil)
	v1c, err := apiClient.LlmsafespacesV1()
	require.NoError(t, err)

	ws := &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "default",
			Annotations: map[string]string{
				// Ten minutes idle against a 60s timeout: far past the threshold.
				v1.AnnotationLastActivityAt: time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339),
			},
		},
		Spec: v1.WorkspaceSpec{
			Owner:       v1.WorkspaceOwner{UserID: "user-1"},
			Runtime:     "ghcr.io/test/python:3.11",
			Harness:     v1.HarnessOpencode,
			Storage:     v1.WorkspaceStorageConfig{Size: "5Gi", AccessMode: "ReadWriteOnce"},
			AutoSuspend: &v1.WorkspaceAutoSuspend{Enabled: enabled, IdleTimeoutSeconds: 60},
		},
	}
	_, err = v1c.Workspaces("default").Create(ctx, ws)
	require.NoError(t, err)

	stored := &v1.Workspace{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: name, Namespace: "default"}, stored))

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: podName(stored.Name, string(stored.UID)), Namespace: "default"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "workspace", Image: "ghcr.io/test/python:3.11"}}},
	}
	require.NoError(t, c.Create(ctx, pod))
	pod.Status = makeRunningPod(pod.Name, "default", "10.42.0.21").Status
	require.NoError(t, c.Status().Update(ctx, pod))
	require.NoError(t, c.Create(ctx, makePasswordSecret(stored.Name, "default")))

	now := metav1.Now()
	stored.Status.Phase = v1.WorkspacePhaseActive
	stored.Status.PodName = pod.Name
	stored.Status.PodNamespace = "default"
	stored.Status.PodIP = "10.42.0.21"
	stored.Status.StartTime = &now
	stored.Status.ObservedRestartGeneration = stored.Spec.RestartGeneration
	require.NoError(t, c.Status().Update(ctx, stored))
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: name, Namespace: "default"}, stored))
	return stored
}

// driveActive runs the production Active handler n times, each pass on a
// fresh read (the reconcile loop's shape), and returns the final stored object.
func driveActive(t *testing.T, r *WorkspaceReconciler, name string, n int) *v1.Workspace {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		ws := getLifecycleWs(t, r.Client, name)
		if ws.Status.Phase != v1.WorkspacePhaseActive {
			return ws
		}
		_, err := r.handleActive(ctx, ws)
		require.NoError(t, err, "handleActive pass %d", i)
	}
	return getLifecycleWs(t, r.Client, name)
}

// TestEnvtestAutoSuspend_DisabledSurvivesAndNeverIdleSuspends is the S2 AC1
// pin: enabled=false reads back false from the real apiserver, and the
// controller never idle-suspends the workspace.
func TestEnvtestAutoSuspend_DisabledSurvivesAndNeverIdleSuspends(t *testing.T) {
	cfg := startCurrentCRDEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)

	stored := createIdleWorkspaceViaAPIClient(t, cfg, r.Client, "ws-as-disabled", false)
	require.NotNil(t, stored.Spec.AutoSuspend)
	require.False(t, stored.Spec.AutoSuspend.Enabled,
		"enabled:false must survive the wire and the CRD's structural default (F2: omitempty dropped it, the CRD defaulted it back to true)")

	got := driveActive(t, r, "ws-as-disabled", 5)
	require.Equal(t, v1.WorkspacePhaseActive, got.Status.Phase,
		"a workspace with auto-suspend disabled must never idle-suspend")
}

// TestEnvtestAutoSuspend_EnabledControlArmSuspends proves the harness CAN
// suspend: the same shape with enabled=true transitions to Suspending — so
// the disabled arm's Active verdict is the setting, not a dead fixture.
func TestEnvtestAutoSuspend_EnabledControlArmSuspends(t *testing.T) {
	cfg := startCurrentCRDEnvtest(t)
	r, _ := lifecycleReconciler(t, cfg)

	stored := createIdleWorkspaceViaAPIClient(t, cfg, r.Client, "ws-as-enabled", true)
	require.True(t, stored.Spec.AutoSuspend.Enabled)

	got := driveActive(t, r, "ws-as-enabled", 5)
	require.Equal(t, v1.WorkspacePhaseSuspending, got.Status.Phase,
		"the control arm: an idle, enabled workspace suspends")
}

// TestEnvtestAutoSuspend_OmittedBlockStillDefaultsOn pins the other side of
// the fix: a writer that omits spec.autoSuspend entirely (kubectl manifests,
// pre-settings clients) still gets the CRD default — enabled:true.
func TestEnvtestAutoSuspend_OmittedBlockStillDefaultsOn(t *testing.T) {
	cfg := startCurrentCRDEnvtest(t)
	scheme := testScheme(t)
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	require.NoError(t, err)

	apiClient := pkgk8s.NewForTesting(nil, nil, cfg, nil, nil)
	v1c, err := apiClient.LlmsafespacesV1()
	require.NoError(t, err)
	_, err = v1c.Workspaces("default").Create(context.Background(), &v1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-as-omitted", Namespace: "default"},
		Spec: v1.WorkspaceSpec{
			Owner:   v1.WorkspaceOwner{UserID: "user-1"},
			Runtime: "ghcr.io/test/python:3.11",
			Storage: v1.WorkspaceStorageConfig{Size: "5Gi"},
		},
	})
	require.NoError(t, err)

	got := getLifecycleWs(t, c, "ws-as-omitted")
	require.NotNil(t, got.Spec.AutoSuspend, "CRD default: {} materializes the block")
	require.True(t, got.Spec.AutoSuspend.Enabled, "an omitted block keeps the default-on posture")
	require.Equal(t, int64(86400), got.Spec.AutoSuspend.IdleTimeoutSeconds)
}
