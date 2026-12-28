// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// error_arms_helpers_test.go — fault-injection helpers for the
// phase-handler error-arm tests (coverage audit S8). Each helper wraps
// the reconciler's fake client with an interceptor that fails exactly
// one verb on one object type with a transient apiserver error, so a
// test can pin what the handler does on that arm: propagate the error,
// leave status unadvanced, roll back a gauge, etc.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// errInjected is a transient (503) apiserver failure: not NotFound, not
// AlreadyExists, not Conflict, not an admission refusal — the generic
// "something went wrong, retry" arm every handler must propagate.
var errInjected = apierrors.NewServiceUnavailable("injected apiserver failure")

// injectFaults wraps r.Client with f and returns the raw (unwrapped)
// client, which tests use to observe the stored state after the arm.
func injectFaults(t *testing.T, r *WorkspaceReconciler, f interceptor.Funcs) client.Client {
	t.Helper()
	raw, ok := r.Client.(client.WithWatch)
	require.True(t, ok, "reconciler client must be a fake WithWatch client")
	r.Client = interceptor.NewClient(raw, f)
	return raw
}

func failGet[T client.Object]() func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
	return func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(T); ok {
			return errInjected
		}
		return c.Get(ctx, key, obj, opts...)
	}
}

// failGetAfter lets the first n Gets of T through, then fails.
func failGetAfter[T client.Object](n int) func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
	calls := 0
	return func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(T); ok {
			calls++
			if calls > n {
				return errInjected
			}
		}
		return c.Get(ctx, key, obj, opts...)
	}
}

func failCreate[T client.Object]() func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
	return func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if _, ok := obj.(T); ok {
			return errInjected
		}
		return c.Create(ctx, obj, opts...)
	}
}

func failUpdate[T client.Object]() func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
	return func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
		if _, ok := obj.(T); ok {
			return errInjected
		}
		return c.Update(ctx, obj, opts...)
	}
}

func failDelete[T client.Object]() func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
	return func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		if _, ok := obj.(T); ok {
			return errInjected
		}
		return c.Delete(ctx, obj, opts...)
	}
}

func failPatch[T client.Object]() func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
	return func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if _, ok := obj.(T); ok {
			return errInjected
		}
		return c.Patch(ctx, obj, patch, opts...)
	}
}

// failStatusAfter lets the first n Workspace status writes through and
// fails every later one.
func failStatusAfter(n int) func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
	calls := 0
	return func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
		if _, ok := obj.(*v1.Workspace); ok && sub == "status" {
			calls++
			if calls > n {
				return errInjected
			}
		}
		return c.SubResource(sub).Update(ctx, obj, opts...)
	}
}

// failStatus fails every Workspace status write.
func failStatus() func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
	return failStatusAfter(0)
}

// storedWs reads the workspace as persisted (bypassing the faults).
func storedWs(t *testing.T, raw client.Client, name string) *v1.Workspace {
	t.Helper()
	ws := &v1.Workspace{}
	require.NoError(t, raw.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, ws))
	return ws
}

// objAbsent asserts obj (by name, default namespace) was never written.
func objAbsent(t *testing.T, raw client.Client, name string, obj client.Object, msg string) {
	t.Helper()
	err := raw.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, obj)
	require.True(t, apierrors.IsNotFound(err), "%s (got err=%v)", msg, err)
}

// objPresent asserts obj (by name, default namespace) exists.
func objPresent(t *testing.T, raw client.Client, name string, obj client.Object, msg string) {
	t.Helper()
	require.NoError(t, raw.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, obj), msg)
}

// ownerlessScheme is a scheme WITHOUT the llmsafespaces types: an owner
// reference to a Workspace cannot be resolved against it, so
// controllerutil.SetControllerReference fails (the "scheme setup" arm).
func ownerlessScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	return runtime.NewScheme()
}

// freshWs returns the stored workspace (with resourceVersion) for a
// direct handler call.
func freshWs(t *testing.T, r *WorkspaceReconciler, name string) *v1.Workspace {
	t.Helper()
	return getWs(t, r, name)
}
