// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrl "sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// tsk-mild-uniform-reviews: the workspace network sandbox gate + DNS.

// sandboxReconciler is reconcilerFor with networking/v1 in the scheme
// (the shared test scheme omits it).
func sandboxReconciler(t *testing.T, objs ...runtime.Object) *WorkspaceReconciler {
	t.Helper()
	scheme := testScheme(t)
	require.NoError(t, networkingv1.AddToScheme(scheme))
	fc := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...).
		WithStatusSubresource(&v1.Workspace{}).Build()
	r := reconcilerFor(t)
	r.Client, r.Scheme, r.APIReader = fc, scheme, fc
	return r
}

func sandboxCfg() SandboxNetworkConfig {
	return SandboxNetworkConfig{
		RequiredPolicies: []SandboxPolicyRef{
			{Kind: "NetworkPolicy", Name: "rel-workspace-default-deny-ingress"},
			{Kind: "NetworkPolicy", Name: "rel-workspace-egress"},
			{Kind: "CiliumNetworkPolicy", Name: "rel-workspace-internal-deny"},
		},
		DNSServiceNamespace: "platform",
		DNSServiceName:      "rel-workspace-dns",
		ClusterDomain:       "cluster.local",
		DNSPodSelector:      map[string]string{"app.kubernetes.io/component": "workspace-dns"},
	}
}

func sandboxObjects(ns string) []runtime.Object {
	cnp := &unstructured.Unstructured{}
	cnp.SetGroupVersionKind(ciliumNetworkPolicyGVK)
	cnp.SetNamespace(ns)
	cnp.SetName("rel-workspace-internal-deny")
	return []runtime.Object{
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "rel-workspace-default-deny-ingress"}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "rel-workspace-egress"}},
		cnp,
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Namespace: "platform", Name: "rel-workspace-dns"},
			Spec:       corev1.ServiceSpec{ClusterIP: "172.20.0.53"},
		},
	}
}

func TestSandboxGate_AllPresentReturnsNameserver(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	r := sandboxReconciler(t, sandboxObjects(ws.Namespace)...)
	r.SandboxNetwork = sandboxCfg()
	ns, err := r.sandboxNetworkGate(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, "172.20.0.53", ns)
}

func TestSandboxGate_EachMissingPieceHoldsThePod(t *testing.T) {
	for _, drop := range []string{"rel-workspace-default-deny-ingress", "rel-workspace-egress", "rel-workspace-internal-deny", "rel-workspace-dns"} {
		t.Run(drop, func(t *testing.T) {
			ws := newWorkspaceForSecurity(t)
			var objs []runtime.Object
			for _, o := range sandboxObjects(ws.Namespace) {
				if o.(metav1.Object).GetName() != drop {
					objs = append(objs, o)
				}
			}
			r := sandboxReconciler(t, objs...)
			r.SandboxNetwork = sandboxCfg()
			_, err := r.sandboxNetworkGate(context.Background(), ws)
			var notReady *sandboxNotReadyError
			require.ErrorAs(t, err, &notReady)
			assert.Contains(t, err.Error(), drop)
		})
	}
}

func TestSandboxGate_PolicyInAnotherNamespaceDoesNotCount(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	r := sandboxReconciler(t, sandboxObjects("elsewhere")...)
	r.SandboxNetwork = sandboxCfg()
	r.SandboxNetwork.DNSServiceName = ""
	_, err := r.sandboxNetworkGate(context.Background(), ws)
	var notReady *sandboxNotReadyError
	require.ErrorAs(t, err, &notReady, "policies must be in the WORKSPACE namespace")
}

func TestSandboxGate_HeadlessServiceIsNotANameserver(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	r := sandboxReconciler(t, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "platform", Name: "rel-workspace-dns"},
		Spec:       corev1.ServiceSpec{ClusterIP: corev1.ClusterIPNone},
	})
	r.SandboxNetwork = SandboxNetworkConfig{DNSServiceNamespace: "platform", DNSServiceName: "rel-workspace-dns", DNSPodSelector: map[string]string{"a": "b"}}
	_, err := r.sandboxNetworkGate(context.Background(), ws)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no ClusterIP")
}

func TestSandboxGate_ZeroConfigIsANoop(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	r := reconcilerFor(t)
	ns, err := r.sandboxNetworkGate(context.Background(), ws)
	require.NoError(t, err)
	assert.Empty(t, ns)
}

// The phase handler must NOT create the pod while the gate fails, must
// surface the reason, and must requeue (self-heal), not park.
func TestSandboxGate_CreatingPhaseHoldsAndRequeues(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	ws.UID = "uid-sandbox"
	ws.Status.Phase = v1.WorkspacePhaseCreating
	r := sandboxReconciler(t, ws)
	r.SandboxNetwork = sandboxCfg()
	res, err := r.handleCreating(context.Background(), ws)
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: sandboxGateRequeue}, res)

	var pods corev1.PodList
	require.NoError(t, r.List(context.Background(), &pods))
	assert.Empty(t, pods.Items, "no workspace pod without its network sandbox")

	got := &v1.Workspace{}
	require.NoError(t, r.Get(context.Background(), client.ObjectKeyFromObject(ws), got))
	assert.Contains(t, got.Status.Message, "network sandbox not in place")
	assert.True(t, hasCondition(got, v1.WorkspaceConditionPodBuildFailed))
}

func TestApplyWorkspaceDNSConfig(t *testing.T) {
	spec := &corev1.PodSpec{}
	applyWorkspaceDNSConfig(spec, "172.20.0.53", "llmsafespaces", "")
	assert.Equal(t, corev1.DNSNone, spec.DNSPolicy)
	require.NotNil(t, spec.DNSConfig)
	assert.Equal(t, []string{"172.20.0.53"}, spec.DNSConfig.Nameservers)
	assert.Equal(t, []string{"llmsafespaces.svc.cluster.local", "svc.cluster.local", "cluster.local"}, spec.DNSConfig.Searches)
	require.Len(t, spec.DNSConfig.Options, 1)
	assert.Equal(t, "5", *spec.DNSConfig.Options[0].Value)

	untouched := &corev1.PodSpec{}
	applyWorkspaceDNSConfig(untouched, "", "ns", "cluster.local")
	assert.Nil(t, untouched.DNSConfig, "no resolver configured: cluster DNS stays")
}

// Per-workspace egress NetworkPolicies (spec.networkAccess.egress) must not
// reopen kube-dns when the workspace resolver is in place.
func TestPerWorkspaceEgressNP_DNSPeerFollowsResolver(t *testing.T) {
	ws := newWorkspaceForSecurity(t)
	ws.Spec.NetworkAccess = &v1.WorkspaceNetworkAccess{Egress: []v1.WorkspaceEgressRule{{Domain: "api.openai.com"}}}
	r := reconcilerFor(t)
	r.HostResolver = stubResolver{hosts: map[string][]string{"api.openai.com": {"104.18.0.1"}}}

	r.SandboxNetwork = sandboxCfg()
	np, err := r.buildWorkspaceEgressNetworkPolicy(context.Background(), ws)
	require.NoError(t, err)
	peers := np.Spec.Egress[0].To
	require.Len(t, peers, 1)
	assert.Equal(t, "workspace-dns", peers[0].PodSelector.MatchLabels["app.kubernetes.io/component"])
	assert.Equal(t, "platform", peers[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"])

	r.SandboxNetwork.ClusterDNSOpen = true
	np, err = r.buildWorkspaceEgressNetworkPolicy(context.Background(), ws)
	require.NoError(t, err)
	require.Len(t, np.Spec.Egress[0].To, 2, "legacy lever adds kube-dns")

	r.SandboxNetwork = SandboxNetworkConfig{}
	np, err = r.buildWorkspaceEgressNetworkPolicy(context.Background(), ws)
	require.NoError(t, err)
	require.Len(t, np.Spec.Egress[0].To, 1)
	assert.Equal(t, "kube-dns", np.Spec.Egress[0].To[0].PodSelector.MatchLabels["k8s-app"])
}

func TestParseSandboxFlags(t *testing.T) {
	refs, err := ParseSandboxPolicyRefs("NetworkPolicy/a, CiliumNetworkPolicy/b,")
	require.NoError(t, err)
	assert.Equal(t, []SandboxPolicyRef{{"NetworkPolicy", "a"}, {"CiliumNetworkPolicy", "b"}}, refs)
	for _, bad := range []string{"Pod/a", "NetworkPolicy", "NetworkPolicy/"} {
		_, err := ParseSandboxPolicyRefs(bad)
		assert.Error(t, err, bad)
	}
	l, err := ParseLabelsFlag("a=b,c=d")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"a": "b", "c": "d"}, l)
	_, err = ParseLabelsFlag("nokey")
	assert.Error(t, err)
	ns, n, err := ParseNamespacedName("x/y")
	require.NoError(t, err)
	assert.Equal(t, []string{"x", "y"}, []string{ns, n})
	_, _, err = ParseNamespacedName("y")
	assert.Error(t, err)
}
