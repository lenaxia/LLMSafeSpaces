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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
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

// userWritesSuspendThenConflictsFirstUpdate injects the owner's write
// (Spec.Suspend = want) AFTER the clear's CAS Get already saw the consumed
// value, i.e. between the Get and the Update. The clear's Update is then
// rejected with a 409 (it carries the pre-write resourceVersion), exactly as
// the API server would. The RetryOnConflict loop must re-fetch and re-check
// the value instead of clearing the newer request — the interleave the
// pre-fix code amplified. Every Workspace Update after the first is counted
// so the test can assert the retry never issued a clearing write.
func userWritesSuspendThenConflictsFirstUpdate(want bool, gets, laterUpdates *int) interceptor.Funcs {
	conflicted := false
	return interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, isWS := obj.(*v1.Workspace); isWS {
				*gets++
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			ws, isWS := obj.(*v1.Workspace)
			if !isWS {
				return c.Update(ctx, obj, opts...)
			}
			if conflicted {
				*laterUpdates++
				return c.Update(ctx, obj, opts...)
			}
			conflicted = true
			var cur v1.Workspace
			if err := c.Get(ctx, client.ObjectKeyFromObject(ws), &cur); err != nil {
				return err
			}
			cur.Spec.Suspend = &want
			if err := c.Update(ctx, &cur); err != nil {
				return err
			}
			return apierrors.NewConflict(
				schema.GroupResource{Group: "llmsafespaces.dev", Resource: "workspaces"},
				ws.Name, errors.New("the object has been modified"))
		},
	}
}

func TestSuspendRequest_NewerRequestDuringClearConflictPreserved(t *testing.T) {
	for _, tc := range []struct {
		name     string
		consumed bool
		newer    bool
	}{
		{"suspend written between Get and Update of a resume ack", false, true},
		{"resume written between Get and Update of a suspend ack", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := makeSuspendWorkspace("ws-l5-conflict")
			consumed := tc.consumed
			ws.Spec.Suspend = &consumed
			var gets, laterUpdates int
			r, _ := reconcilerWithInterceptor(t,
				userWritesSuspendThenConflictsFirstUpdate(tc.newer, &gets, &laterUpdates), ws)

			require.NoError(t, r.clearSuspendRequest(context.Background(), ws))

			assert.GreaterOrEqual(t, gets, 2, "the 409 must drive a re-fetch (the retry ran)")
			assert.Zero(t, laterUpdates, "the retry must not issue a clearing Update")
			got := &v1.Workspace{}
			require.NoError(t, r.Get(context.Background(), types.NamespacedName{Name: ws.Name, Namespace: "default"}, got))
			require.NotNil(t, got.Spec.Suspend, "the newer request written before the conflicted Update must survive the retry")
			assert.Equal(t, tc.newer, *got.Spec.Suspend)
		})
	}
}
