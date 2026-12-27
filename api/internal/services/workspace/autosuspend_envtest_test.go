//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// autosuspend_envtest_test.go — settings audit S2 / F2 (tsk-gusty-shanty-upholds),
// the API half: an admin's workspace.autoSuspend.enabled=false, stamped by
// CreateWorkspace → applyWorkspaceDefaults and written through the API's real
// REST client (pkg/kubernetes), must read back enabled:false from a REAL
// apiserver serving the shipped CRD. Pre-fix the `omitempty` bool dropped
// false on the wire and the CRD's `enabled: default: true` restored it —
// invisible to every mock-client test in this package.
//
// The controller half (the stored enabled:false is never idle-suspended)
// is controller/internal/workspace/autosuspend_envtest_test.go.
//
// Run: go test ./api/internal/services/workspace/ -tags envtest -run TestEnvtestAPIAutoSuspend
// Requires KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	lmocks "github.com/lenaxia/llmsafespaces/mocks/logger"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	pkgk8s "github.com/lenaxia/llmsafespaces/pkg/kubernetes"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func startAPIEnvtest(t *testing.T) *rest.Config {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "..", "helm", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { _ = env.Stop() })
	return cfg
}

// newEnvtestService wires a real workspace Service onto the envtest
// apiserver: the production pkg/kubernetes client, a real InstanceService
// over an in-memory store, and a permissive DB mock (metadata rows are not
// under test here).
func newEnvtestService(t *testing.T, cfg *rest.Config, settingsData map[string]any) *Service {
	t.Helper()
	log := lmocks.NewMockLogger()
	log.On("Info", mock.Anything, mock.Anything).Maybe()
	log.On("Debug", mock.Anything, mock.Anything).Maybe()
	log.On("Warn", mock.Anything, mock.Anything).Maybe()
	log.On("Error", mock.Anything, mock.Anything, mock.Anything).Maybe()
	log.On("With", mock.Anything).Return(log).Maybe()

	db := &imocks.MockDatabaseService{}
	db.On("CreateWorkspace", mock.Anything, mock.Anything).Return(nil).Maybe()
	db.On("EnsureWorkspacePhraseRegistered", mock.Anything, mock.Anything).Return("amber-river-7", nil).Maybe()
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

	k8s := pkgk8s.NewForTesting(nil, nil, cfg, nil, nil)
	svc, err := New(log, k8s, db, nil, met, &Config{Namespace: "default"})
	require.NoError(t, err)
	svc.SetInstanceSettings(newTestSettings(settingsData))
	return svc
}

func getStoredWorkspace(t *testing.T, svc *Service, id string) *v1.Workspace {
	t.Helper()
	c, err := svc.workspaceCRDClient()
	require.NoError(t, err)
	ws, err := c.Get(context.Background(), id, metav1.GetOptions{})
	require.NoError(t, err)
	return ws
}

// TestEnvtestAPIAutoSuspend_DisabledSettingReadsBackFalse is the S2 AC1 pin
// (API half). Born-red on main: the stored CR reads back enabled:true.
func TestEnvtestAPIAutoSuspend_DisabledSettingReadsBackFalse(t *testing.T) {
	cfg := startAPIEnvtest(t)
	svc := newEnvtestService(t, cfg, map[string]any{
		"workspace.autoSuspend.enabled":            false,
		"workspace.autoSuspend.idleTimeoutMinutes": 30,
	})

	created, err := svc.CreateWorkspace(context.Background(), "user-1", types.CreateWorkspaceRequest{
		Name: "as-off", StorageSize: "1Gi", Runtime: "ghcr.io/test/python:3.11", Harness: "opencode",
	})
	require.NoError(t, err)

	stored := getStoredWorkspace(t, svc, created.ID)
	require.NotNil(t, stored.Spec.AutoSuspend)
	require.False(t, stored.Spec.AutoSuspend.Enabled,
		"the admin's enabled=false must be what the apiserver stores (F2)")
	require.Equal(t, int64(1800), stored.Spec.AutoSuspend.IdleTimeoutSeconds)
}

// TestEnvtestAPIAutoSuspend_EnabledSettingReadsBackTrue is the control arm.
func TestEnvtestAPIAutoSuspend_EnabledSettingReadsBackTrue(t *testing.T) {
	cfg := startAPIEnvtest(t)
	svc := newEnvtestService(t, cfg, map[string]any{"workspace.autoSuspend.enabled": true})

	created, err := svc.CreateWorkspace(context.Background(), "user-1", types.CreateWorkspaceRequest{
		Name: "as-on", StorageSize: "1Gi", Runtime: "ghcr.io/test/python:3.11", Harness: "opencode",
	})
	require.NoError(t, err)

	stored := getStoredWorkspace(t, svc, created.ID)
	require.True(t, stored.Spec.AutoSuspend.Enabled)
	require.Equal(t, int64(3600), stored.Spec.AutoSuspend.IdleTimeoutSeconds, "schema default 60 min")
}

// TestEnvtestAPIApplyDefaults_ExistingWorkspacePicksUpNewDefaults is the S2
// AC2 pin at the real-apiserver tier: a workspace created at timeout 60 min
// picks up 120 min (and the flipped enabled/TTL/memory) after the admin's
// apply-defaults — through the production client, against the shipped CRD
// (so enabled:false also survives the UPDATE path, not just CREATE).
func TestEnvtestAPIApplyDefaults_ExistingWorkspacePicksUpNewDefaults(t *testing.T) {
	cfg := startAPIEnvtest(t)
	svc := newEnvtestService(t, cfg, map[string]any{
		"workspace.autoSuspend.idleTimeoutMinutes": 60,
		"workspace.ttlDaysAfterSuspended":          7,
	})
	ctx := context.Background()

	created, err := svc.CreateWorkspace(ctx, "user-1", types.CreateWorkspaceRequest{
		Name: "as-apply", StorageSize: "1Gi", Runtime: "ghcr.io/test/python:3.11", Harness: "opencode",
	})
	require.NoError(t, err)
	before := getStoredWorkspace(t, svc, created.ID)
	require.Equal(t, int64(3600), before.Spec.AutoSuspend.IdleTimeoutSeconds)
	require.True(t, before.Spec.AutoSuspend.Enabled)
	require.Equal(t, int64(7*86400), before.Spec.TTLSecondsAfterSuspended)

	// The admin changes the defaults; nothing reaches the existing workspace…
	svc.SetInstanceSettings(newTestSettings(map[string]any{
		"workspace.autoSuspend.enabled":            false,
		"workspace.autoSuspend.idleTimeoutMinutes": 120,
		"workspace.ttlDaysAfterSuspended":          0,
		"workspace.defaultResources.memory":        "4Gi",
		"workspace.defaultResources.memoryLimit":   "8Gi",
	}))
	require.Equal(t, int64(3600), getStoredWorkspace(t, svc, created.ID).Spec.AutoSuspend.IdleTimeoutSeconds,
		"pre-apply: the setting change alone never reaches an existing workspace (F3)")

	// …until apply-defaults.
	res, err := svc.ApplyDefaultsToExistingWorkspaces(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, res.Updated)
	require.Empty(t, res.Failed)

	after := getStoredWorkspace(t, svc, created.ID)
	require.Equal(t, int64(7200), after.Spec.AutoSuspend.IdleTimeoutSeconds)
	require.False(t, after.Spec.AutoSuspend.Enabled, "enabled:false survives the UPDATE path too")
	require.Equal(t, int64(0), after.Spec.TTLSecondsAfterSuspended, "TTL 0 clears the stamped deletion")
	// Explicit limits (#2548): guaranteed and maximum are stamped together.
	require.Equal(t, "4Gi", after.Spec.Resources.Memory)
	require.Equal(t, "8Gi", after.Spec.Resources.MemoryLimit)
	require.Equal(t, "4.0", after.Spec.Resources.CPULimit, "schema default maximum")
	require.Equal(t, before.Spec.RestartGeneration, after.Spec.RestartGeneration, "no recycle")

	// Idempotent: a second run writes nothing.
	res2, err := svc.ApplyDefaultsToExistingWorkspaces(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, res2.Updated)
	require.Equal(t, 1, res2.Unchanged)
}
