//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// staging_delivered_envtest_test.go — the CredentialsStaged /
// CredentialsDelivered split against a REAL API server. The controller
// owns CredentialsStaged ("sealed and sent"); the API's pod-bootstrap
// path owns CredentialsDelivered ("the pod received usable relay
// credentials"). Before the split the API wrote its batch degrade onto
// CredentialsStaged and the controller's next successful pass — which
// that very status write triggers — reset it to True
// (TestEnvtestRelayStaging_ForeignStagedWriteIsReasserted pins that
// mechanism; it is why the degrade needed its own condition).
//
// Run: go test ./controller/internal/workspace/ -tags envtest -run TestEnvtestRelayStaging_
// Requires KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

func envtestDeliveredRig(t *testing.T, name string) (*WorkspaceReconciler, *fakeProviderSource, types.NamespacedName) {
	t.Helper()
	pubSec, _ := makePubSecret(t, 5)
	ws := makeRelayWorkspace(name)
	ws.Namespace = "default"
	ws.Spec.Runtime = "ghcr.io/lenaxia/llmsafespaces/runtimes/base:test"
	r, src, _ := envtestStagingRig(t, pubSec, ws)
	key := types.NamespacedName{Name: name, Namespace: "default"}
	require.NoError(t, r.reconcileRelayStaging(context.Background(), ws))
	return r, src, key
}

// apiReportsBatch is the API's ReportRelayBatchOutcome write against the
// store: fresh get, the shared upsert, status update.
func apiReportsBatch(t *testing.T, c client.Client, key types.NamespacedName, degradeReason string) {
	t.Helper()
	ctx := context.Background()
	ws := &v1.Workspace{}
	require.NoError(t, c.Get(ctx, key, ws))
	if v1.SetCredentialsDeliveredCondition(ws, degradeReason, metav1.Now()) {
		require.NoError(t, c.Status().Update(ctx, ws))
	}
}

// controllerReconciles is what the API's status write triggers: the
// controller re-reads the object and runs its staging pass.
func controllerReconciles(t *testing.T, r *WorkspaceReconciler, key types.NamespacedName) *v1.Workspace {
	t.Helper()
	ctx := context.Background()
	ws := &v1.Workspace{}
	require.NoError(t, r.Get(ctx, key, ws))
	require.NoError(t, r.reconcileRelayStaging(ctx, ws))
	stored := &v1.Workspace{}
	require.NoError(t, r.Get(ctx, key, stored))
	return stored
}

// The flap mechanism, pinned: any non-controller write onto
// CredentialsStaged is reasserted by the controller's next successful
// pass. On main the API's degrade rode exactly this path and was lost
// within one reconcile.
func TestEnvtestRelayStaging_ForeignStagedWriteIsReasserted(t *testing.T) {
	r, _, key := envtestDeliveredRig(t, "ws-foreign")
	ctx := context.Background()

	fresh := &v1.Workspace{}
	require.NoError(t, r.Get(ctx, key, fresh))
	c := findCond(fresh, v1.WorkspaceConditionCredentialsStaged)
	require.NotNil(t, c)
	c.Status, c.Reason, c.Message = "False", secrets.DegradeRelayFallbackDelivery, "foreign write"
	require.NoError(t, r.Status().Update(ctx, fresh))

	stored := controllerReconciles(t, r, key)
	staged := findCond(stored, v1.WorkspaceConditionCredentialsStaged)
	require.NotNil(t, staged)
	assert.Equal(t, "True", staged.Status, "the controller owns CredentialsStaged")
	assert.Equal(t, v1.ReasonCredentialsStaged, staged.Reason)
}

// The fix: the API's degrade lands on CredentialsDelivered, which the
// controller never touches — it persists across reconciles (steady-state
// passes AND passes that rewrite status), then recovery flips it back.
func TestEnvtestRelayStaging_DeliveredDegradePersistsAcrossReconciles(t *testing.T) {
	for _, reason := range []string{secrets.DegradeRelayStagingNotReady, secrets.DegradeRelayFallbackDelivery} {
		t.Run(reason, func(t *testing.T) {
			r, src, key := envtestDeliveredRig(t, "ws-deliv")

			apiReportsBatch(t, r.Client, key, reason)
			before := &v1.Workspace{}
			require.NoError(t, r.Get(context.Background(), key, before))
			degraded := *findCond(before, v1.WorkspaceConditionCredentialsDelivered)
			require.Equal(t, "False", degraded.Status)
			require.Equal(t, reason, degraded.Reason)

			// Steady-state reconciles (change-gated: zero writes).
			for i := 0; i < 3; i++ {
				stored := controllerReconciles(t, r, key)
				got := findCond(stored, v1.WorkspaceConditionCredentialsDelivered)
				require.NotNil(t, got, "reconcile %d erased CredentialsDelivered", i)
				assert.Equal(t, degraded, *got, "reconcile %d touched CredentialsDelivered", i)
				assert.Equal(t, "True", findCond(stored, v1.WorkspaceConditionCredentialsStaged).Status,
					"staged and delivered are independent: sealed-and-sent stays True")
			}

			// A reconcile that DOES write status (new provider → new revision,
			// new CredentialsStaged message) still carries the degrade through.
			src.mu.Lock()
			src.providers = append(src.providers, openaiPD("openai-2", "sk-second"))
			src.mu.Unlock()
			stored := controllerReconciles(t, r, key)
			assert.Contains(t, findCond(stored, v1.WorkspaceConditionCredentialsStaged).Message, "2 provider(s)")
			assert.Equal(t, degraded, *findCond(stored, v1.WorkspaceConditionCredentialsDelivered),
				"a status-writing pass must carry the API's condition through untouched")

			// Staging itself failing (pub unreadable) also leaves it alone.
			badPub := &corev1.Secret{}
			require.NoError(t, r.Get(context.Background(), types.NamespacedName{Namespace: relayTestNamespace, Name: secrets.RelayPubSecretName}, badPub))
			goodPub := badPub.Data
			badPub.Data = map[string][]byte{secrets.RelayPubDataKey: []byte("}{garbage")}
			require.NoError(t, r.Update(context.Background(), badPub))
			stored = controllerReconciles(t, r, key)
			assert.Equal(t, "False", findCond(stored, v1.WorkspaceConditionCredentialsStaged).Status)
			assert.Equal(t, degraded, *findCond(stored, v1.WorkspaceConditionCredentialsDelivered))
			require.NoError(t, r.Get(context.Background(), types.NamespacedName{Namespace: relayTestNamespace, Name: secrets.RelayPubSecretName}, badPub))
			badPub.Data = goodPub
			require.NoError(t, r.Update(context.Background(), badPub))

			// Recovery: the next clean batch flips Delivered back to True,
			// and the controller leaves that alone too.
			apiReportsBatch(t, r.Client, key, "")
			stored = controllerReconciles(t, r, key)
			healed := findCond(stored, v1.WorkspaceConditionCredentialsDelivered)
			require.NotNil(t, healed)
			assert.Equal(t, "True", healed.Status)
			assert.Equal(t, v1.ReasonCredentialsDelivered, healed.Reason)
			assert.False(t, healed.LastTransitionTime.Before(&degraded.LastTransitionTime))
			assert.Equal(t, "True", findCond(stored, v1.WorkspaceConditionCredentialsStaged).Status)
			stored = controllerReconciles(t, r, key)
			assert.Equal(t, *healed, *findCond(stored, v1.WorkspaceConditionCredentialsDelivered))
		})
	}
}
