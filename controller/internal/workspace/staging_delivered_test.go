// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// The controller's staging pass never touches CredentialsDelivered (the
// API's condition): not on a clean pass, not on a status-writing pass,
// not when staging fails, not under flag-off. The envtest twin is
// staging_delivered_envtest_test.go.
func TestStaging_NeverTouchesCredentialsDelivered(t *testing.T) {
	pubSec, _ := makePubSecret(t, 2)
	ws := makeRelayWorkspace("ws-d")
	src := &fakeProviderSource{providers: []secrets.LLMProviderData{openaiPD("openai", "sk-d")}}
	r := stagingReconciler(t, src, &fakeRouterClient{}, nil, pubSec, ws)
	ctx := context.Background()
	key := types.NamespacedName{Name: "ws-d", Namespace: ws.Namespace}

	reconcile := func() *v1.Workspace {
		t.Helper()
		cur := &v1.Workspace{}
		require.NoError(t, r.Get(ctx, key, cur))
		require.NoError(t, r.reconcileRelayStaging(ctx, cur))
		stored := &v1.Workspace{}
		require.NoError(t, r.Get(ctx, key, stored))
		return stored
	}
	reconcile()

	// The API writes the degrade.
	cur := &v1.Workspace{}
	require.NoError(t, r.Get(ctx, key, cur))
	require.True(t, v1.SetCredentialsDeliveredCondition(cur, secrets.DegradeRelayStagingNotReady, metav1.Now()))
	require.NoError(t, r.Status().Update(ctx, cur))
	require.NoError(t, r.Get(ctx, key, cur))
	want := *conditionOf(cur, v1.WorkspaceConditionCredentialsDelivered)

	// Clean steady-state pass.
	stored := reconcile()
	assert.Equal(t, want, *conditionOf(stored, v1.WorkspaceConditionCredentialsDelivered))
	assert.Equal(t, "True", conditionOf(stored, v1.WorkspaceConditionCredentialsStaged).Status)

	// Status-writing pass (a second provider → new revision).
	src.mu.Lock()
	src.providers = append(src.providers, openaiPD("openai-2", "sk-d2"))
	src.mu.Unlock()
	stored = reconcile()
	assert.Contains(t, conditionOf(stored, v1.WorkspaceConditionCredentialsStaged).Message, "2 provider(s)")
	assert.Equal(t, want, *conditionOf(stored, v1.WorkspaceConditionCredentialsDelivered))

	// Staging failure (pub unreadable) → CredentialsStaged=False, Delivered untouched.
	pub := &corev1.Secret{}
	require.NoError(t, r.Get(ctx, types.NamespacedName{Namespace: relayTestNamespace, Name: secrets.RelayPubSecretName}, pub))
	pub.Data = map[string][]byte{secrets.RelayPubDataKey: []byte("}{garbage")}
	require.NoError(t, r.Update(ctx, pub))
	stored = reconcile()
	assert.Equal(t, "False", conditionOf(stored, v1.WorkspaceConditionCredentialsStaged).Status)
	assert.Equal(t, want, *conditionOf(stored, v1.WorkspaceConditionCredentialsDelivered))

	// Flag off: the pass is a no-op and leaves it too.
	r.RelayStaging = nil
	stored = reconcile()
	assert.Equal(t, want, *conditionOf(stored, v1.WorkspaceConditionCredentialsDelivered))
}

// The controller's change detection ignores CredentialsDelivered: an
// API-side flip alone never makes the controller's pass write status.
func TestStaging_DeliveredFlipIsNotControllerDirty(t *testing.T) {
	ws := makeRelayWorkspace("ws-snap")
	before := snapshotRelayState(ws)
	v1.SetCredentialsDeliveredCondition(ws, secrets.DegradeRelayFallbackDelivery, metav1.Now())
	assert.False(t, relayConditionsChanged(before, ws))
}
