// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
)

// Re-home of the deleted TestProxy_EmptyPasswordKey (r1): the
// empty-password-key arm of ResolverHost.GetPassword — production-live
// on every adapter call — must surface a wrapped error, never an empty
// password.
func TestResolverHost_GetPassword_EmptyPasswordKey(t *testing.T) {
	fake := k8sfake.NewSimpleClientset()
	_, err := fake.CoreV1().Secrets("default").Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "workspace-pw-ws-1", Namespace: "default"},
		Data:       map[string][]byte{"password": {}},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	k8sMock := k8smocks.NewMockKubernetesClient()
	k8sMock.On("Clientset").Return(fake).Maybe()

	host := NewResolverHost(k8sMock, "default")
	_, err = host.GetPassword(context.Background(), "ws-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty password key")
}

// --- GetWorkspaceHarness (the #2168 lookup contract) --------------------------

// fakeLlmsafespacesV1 serves exactly one Workspace row to
// GetWorkspaceHarness — the only method of the v1 interface the
// resolver host exercises. Everything else is a stub.
type fakeLlmsafespacesV1 struct {
	ws *v1.Workspace
}

func (f *fakeLlmsafespacesV1) RuntimeEnvironments() pkginterfaces.RuntimeEnvironmentInterface {
	return nil
}
func (f *fakeLlmsafespacesV1) InferenceRelays() pkginterfaces.InferenceRelayInterface {
	return nil
}
func (f *fakeLlmsafespacesV1) Workspaces(string) pkginterfaces.WorkspaceInterface {
	return &fakeWorkspaceIFace{ws: f.ws}
}

// fakeWorkspaceIFace implements WorkspaceInterface's Get (the row under
// test) and stubs the rest.
type fakeWorkspaceIFace struct {
	ws *v1.Workspace
}

func (f *fakeWorkspaceIFace) Get(_ context.Context, _ string, _ metav1.GetOptions) (*v1.Workspace, error) {
	return f.ws, nil
}
func (f *fakeWorkspaceIFace) Create(ctx context.Context, obj *v1.Workspace) (*v1.Workspace, error) {
	return obj, nil
}
func (f *fakeWorkspaceIFace) Update(ctx context.Context, obj *v1.Workspace) (*v1.Workspace, error) {
	return obj, nil
}
func (f *fakeWorkspaceIFace) UpdateStatus(ctx context.Context, obj *v1.Workspace) (*v1.Workspace, error) {
	return obj, nil
}
func (f *fakeWorkspaceIFace) Delete(ctx context.Context, name string, options metav1.DeleteOptions) error {
	return nil
}
func (f *fakeWorkspaceIFace) List(ctx context.Context, opts metav1.ListOptions) (*v1.WorkspaceList, error) {
	return &v1.WorkspaceList{}, nil
}
func (f *fakeWorkspaceIFace) Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	return nil, nil
}
func (f *fakeWorkspaceIFace) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*v1.Workspace, error) {
	return f.ws, nil
}

// TestResolverHost_GetWorkspaceHarness_LookupContract pins the #2168
// contract the HarnessRouter resolves against: born-unbound rows (the
// bind-pending marker) surface as "" — the router dispatches the
// default but NEVER caches, so the bind-at-first-session transition is
// not masked by a stale TTL entry (the 34s opencode-against-pi-bridge
// burn); legacy marker-less empty-harness rows are bound opencode by
// convention (cacheable); bound rows return the bound harness.
func TestResolverHost_GetWorkspaceHarness_LookupContract(t *testing.T) {
	cases := []struct {
		name string
		ws   *v1.Workspace
		want agent.AgentType
	}{
		{
			name: "bound pi",
			ws:   &v1.Workspace{Spec: v1.WorkspaceSpec{Harness: v1.HarnessPi}},
			want: agent.AgentTypePi,
		},
		{
			name: "bound opencode",
			ws:   &v1.Workspace{Spec: v1.WorkspaceSpec{Harness: v1.HarnessOpencode}},
			want: agent.AgentTypeOpenCode,
		},
		{
			name: "legacy marker-less empty harness is bound opencode",
			ws:   &v1.Workspace{},
			want: agent.AgentTypeOpenCode,
		},
		{
			name: "born-unbound marker surfaces as unresolve",
			ws: &v1.Workspace{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{v1.AnnotationHarnessUnbound: "true"},
				},
			},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k8sMock := k8smocks.NewMockKubernetesClient()
			k8sMock.On("LlmsafespacesV1").Return(&fakeLlmsafespacesV1{ws: tc.ws}, nil).Maybe()

			host := NewResolverHost(k8sMock, "default")
			got, err := host.GetWorkspaceHarness(context.Background(), "ws-1")
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
