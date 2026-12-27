// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Latent defect L5 (coverage audit 01-matrix.md §7.1b): clearSuspendRequest
// re-fetched the workspace and nil'd Spec.Suspend WHATEVER its value. A user
// request written between the controller consuming one request and clearing
// it was erased: resume (&false) consumed → user clicks suspend (&true) →
// the clear wipes &true → the workspace resumes and stays Active; the
// owner's suspend is silently lost (TLA+ M3 NoLostSuspendRequest).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// userWritesSuspendOnFirstGet injects the owner's write (Spec.Suspend =
// want) at the first Workspace Get — the clear's re-fetch, which runs right
// after the phase transition committed: the exact consume→clear window.
func userWritesSuspendOnFirstGet(want bool) interceptor.Funcs {
	done := false
	return interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, isWS := obj.(*v1.Workspace); isWS && !done {
				done = true
				var cur v1.Workspace
				if err := c.Get(ctx, key, &cur); err != nil {
					return err
				}
				cur.Spec.Suspend = &want
				if err := c.Update(ctx, &cur); err != nil {
					return err
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}
}

func TestSuspendRequest_UserRequestDuringClearNotLost(t *testing.T) {
	t.Run("suspend requested while a resume is being acknowledged", func(t *testing.T) {
		ws := makeWorkspace("ws-l5-resume", "default", v1.WorkspacePhaseSuspended)
		resume := false
		ws.Spec.Suspend = &resume
		r, _ := reconcilerWithInterceptor(t, userWritesSuspendOnFirstGet(true), ws)

		_, err := r.handleSuspended(context.Background(), ws)
		require.NoError(t, err)

		got := &v1.Workspace{}
		require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
		assert.Equal(t, v1.WorkspacePhaseResuming, got.Status.Phase, "the consumed resume still transitions")
		require.NotNil(t, got.Spec.Suspend, "the owner's suspend request written during the clear must survive")
		assert.True(t, *got.Spec.Suspend)
	})

	t.Run("resume requested while a suspend is being acknowledged", func(t *testing.T) {
		ws := makeSuspendWorkspace("ws-l5-suspend")
		suspend := true
		ws.Spec.Suspend = &suspend
		r, _ := reconcilerWithInterceptor(t, userWritesSuspendOnFirstGet(false), ws)

		require.NoError(t, r.clearSuspendRequest(context.Background(), ws))

		got := &v1.Workspace{}
		require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
		require.NotNil(t, got.Spec.Suspend, "the owner's resume request written during the clear must survive")
		assert.False(t, *got.Spec.Suspend)
	})
}
