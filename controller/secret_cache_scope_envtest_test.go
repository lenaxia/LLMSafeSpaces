//go:build envtest

// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// secret_cache_scope_envtest_test.go — tsk-inky-finch-masks: relay-only key
// delivery under rbac.scope=cluster, against a REAL apiserver with RBAC
// authorization (envtest runs --authorization-mode=RBAC).
//
// The chart's actual RBAC (helm template, rbac.scope=cluster +
// relayOnlyKeyDelivery.enabled=true) is applied, then — as the controller
// ServiceAccount (impersonation):
//   1. the SubjectAccessReview matrix: no Secret get/list/watch outside the
//      workspace namespace + the name-scoped llm-relay set; non-Secret
//      cluster-wide informer reads kept (#469);
//   2. the controller-runtime cache built by buildCacheOptions (cluster-
//      wide default + --secret-namespaces) SYNCS every informer the
//      Workspace reconciler registers, and holds only workspace-namespace
//      Secrets (never the llm-relay keypair — design 0058 §4.3);
//   3. negative control: the pre-fix cache shape (cluster-wide Secret
//      informer) does NOT sync under the same RBAC — the confinement is
//      load-bearing;
//   4. the uncached reader gets llm-relay-hpke-pub and is forbidden on
//      llm-relay-hpke-key.
//
// Run: KUBEBUILDER_ASSETS=… go test ./controller/ -tags envtest -run TestEnvtestRelayOnlyClusterScope
// Requires helm on PATH and KUBEBUILDER_ASSETS (see .github/workflows/envtest.yml).

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

const (
	csNS      = "llmsafespaces"
	csRelayNS = "llm-relay"
	csOtherNS = "tenant-other"
	csSA      = "system:serviceaccount:llmsafespaces:llmsafespaces-controller"
)

func renderClusterRelayRBAC(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatalf("helm must be on PATH for the cluster-scope RBAC envtest: %v", err)
	}
	pin := "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cmd := exec.Command("helm", "template", "llmsafespaces", filepath.Join("..", "helm"), "-n", csNS,
		"--kube-version", "1.35.0",
		"--set", "rbac.scope=cluster",
		"--set", "relayOnlyKeyDelivery.enabled=true",
		"--set", "controller.agentdDelivery.image=ghcr.io/lenaxia/llmsafespaces/agentd"+pin,
		"--set", "controller.opencodeDelivery.image=ghcr.io/lenaxia/llmsafespaces/opencode"+pin,
		"--set", "controller.piDelivery.image=ghcr.io/lenaxia/llmsafespaces/pi"+pin,
		"--set", "api.config.security.allowedOrigins[0]=https://envtest.invalid")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	require.NoError(t, cmd.Run(), "helm template: %s", errb.String())

	keep := map[string]bool{"Role": true, "RoleBinding": true, "ClusterRole": true, "ClusterRoleBinding": true, "ServiceAccount": true}
	var objs []*unstructured.Unstructured
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out.Bytes()), 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); err != nil {
			break
		}
		if keep[u.GetKind()] {
			objs = append(objs, u)
		}
	}
	require.NotEmpty(t, objs)
	return objs
}

func TestEnvtestRelayOnlyClusterScope(t *testing.T) {
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("..", "helm", "crds")}}
	admin, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { _ = env.Stop() })

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, networkingv1.AddToScheme(scheme))
	require.NoError(t, authv1.AddToScheme(scheme))
	require.NoError(t, v1.AddToScheme(scheme))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)

	c, err := client.New(admin, client.Options{Scheme: scheme})
	require.NoError(t, err)
	for _, ns := range []string{csNS, csRelayNS, csOtherNS} {
		require.NoError(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	}
	for _, o := range renderClusterRelayRBAC(t) {
		require.NoError(t, c.Create(ctx, o), "apply %s %s/%s", o.GetKind(), o.GetNamespace(), o.GetName())
	}
	for _, s := range []types.NamespacedName{
		{Namespace: csRelayNS, Name: "llm-relay-hpke-key"},
		{Namespace: csRelayNS, Name: "llm-relay-hpke-pub"},
		{Namespace: csRelayNS, Name: "llm-relay-mint-key"},
		{Namespace: csRelayNS, Name: "llm-relay-env-ws1-openai"},
		{Namespace: csOtherNS, Name: "tenant-credentials"},
		{Namespace: csNS, Name: "ws1-password"},
	} {
		require.NoError(t, c.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: s.Namespace, Name: s.Name},
			Data:       map[string][]byte{"k": []byte("CANARY-" + s.Name)},
		}))
	}

	t.Run("can-i matrix", func(t *testing.T) {
		type row struct {
			want                     bool
			verb, res, group, ns, nm string
		}
		var rows []row
		for _, v := range []string{"get", "list", "watch"} {
			rows = append(rows,
				row{false, v, "secrets", "", "", ""},
				row{false, v, "secrets", "", "kube-system", ""},
				row{false, v, "secrets", "", "default", ""},
				row{false, v, "secrets", "", csOtherNS, ""},
				row{false, v, "secrets", "", csRelayNS, ""},
				row{false, v, "secrets", "", csRelayNS, "llm-relay-hpke-key"},
				row{true, v, "secrets", "", csNS, ""},
			)
		}
		rows = append(rows,
			row{true, "get", "secrets", "", csRelayNS, "llm-relay-hpke-pub"},
			row{true, "get", "secrets", "", csRelayNS, "llm-relay-mint-key"},
			row{true, "update", "secrets", "", csRelayNS, "llm-relay-mint-key"},
			row{true, "create", "secrets", "", csRelayNS, ""},
			row{true, "delete", "secrets", "", csRelayNS, ""},
			row{false, "create", "secrets", "", csOtherNS, ""},
		)
		for _, r := range []struct{ res, group string }{
			{"pods", ""}, {"persistentvolumeclaims", ""}, {"events", ""}, {"serviceaccounts", ""},
			{"configmaps", ""}, {"networkpolicies", "networking.k8s.io"}, {"workspaces", "llmsafespaces.dev"},
		} {
			rows = append(rows, row{true, "list", r.res, r.group, "", ""}, row{true, "watch", r.res, r.group, "", ""})
		}
		for _, r := range rows {
			sar := &authv1.SubjectAccessReview{Spec: authv1.SubjectAccessReviewSpec{
				User:   csSA,
				Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + csNS, "system:authenticated"},
				ResourceAttributes: &authv1.ResourceAttributes{
					Verb: r.verb, Resource: r.res, Group: r.group, Namespace: r.ns, Name: r.nm,
				},
			}}
			require.NoError(t, c.Create(ctx, sar))
			scope := r.ns
			if scope == "" {
				scope = "<all>"
			}
			t.Logf("can-i %-6s %-22s ns=%-14s name=%-20s -> %v", r.verb, r.res, scope, r.nm, sar.Status.Allowed)
			assert.Equal(t, r.want, sar.Status.Allowed, "can-i %s %s ns=%q name=%q", r.verb, r.res, r.ns, r.nm)
		}
	})

	ctrlCfg := rest.CopyConfig(admin)
	ctrlCfg.Impersonate = rest.ImpersonationConfig{
		UserName: csSA,
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:" + csNS, "system:authenticated"},
	}
	informerKinds := []client.Object{
		&v1.Workspace{}, &corev1.Pod{}, &corev1.Secret{}, &corev1.ServiceAccount{},
		&corev1.PersistentVolumeClaim{}, &corev1.ConfigMap{}, &networkingv1.NetworkPolicy{},
	}
	startCache := func(t *testing.T, opts cache.Options) (cache.Cache, bool) {
		t.Helper()
		opts.Scheme = scheme
		ca, err := cache.New(ctrlCfg, opts)
		require.NoError(t, err)
		cctx, ccancel := context.WithCancel(ctx)
		t.Cleanup(ccancel)
		for _, k := range informerKinds {
			_, err := ca.GetInformer(cctx, k, cache.BlockUntilSynced(false))
			require.NoError(t, err)
		}
		go func() { _ = ca.Start(cctx) }()
		sctx, scancel := context.WithTimeout(cctx, 10*time.Second)
		defer scancel()
		return ca, ca.WaitForCacheSync(sctx)
	}

	t.Run("confined cache syncs and never holds llm-relay Secrets", func(t *testing.T) {
		opts, err := buildCacheOptions("", csNS, true, csRelayNS)
		require.NoError(t, err)
		ca, synced := startCache(t, opts)
		require.True(t, synced, "cluster-wide informers + confined Secret informer must sync under the cluster-scope relay-only RBAC")

		var secs corev1.SecretList
		require.NoError(t, ca.List(ctx, &secs))
		var names []string
		for _, s := range secs.Items {
			names = append(names, s.Namespace+"/"+s.Name)
			assert.Equal(t, csNS, s.Namespace, "the Secret cache must hold only workspace-namespace Secrets")
		}
		t.Logf("cached Secrets: %v", names)
		assert.Contains(t, names, csNS+"/ws1-password")

		err = ca.Get(ctx, types.NamespacedName{Namespace: csRelayNS, Name: "llm-relay-hpke-key"}, &corev1.Secret{})
		require.Error(t, err, "the cache must not serve the llm-relay keypair")
		t.Logf("cache Get llm-relay/llm-relay-hpke-key: %v", err)

		var pods corev1.PodList
		require.NoError(t, ca.List(ctx, &pods), "cluster-wide Pod informer (#469) must serve")
	})

	t.Run("negative control: cluster-wide Secret informer does not sync", func(t *testing.T) {
		opts, err := buildCacheOptions("", "", false, csRelayNS)
		require.NoError(t, err)
		_, synced := startCache(t, opts)
		assert.False(t, synced, "the pre-fix cluster-wide Secret informer must NOT sync under the namespaced Secret RBAC — proves --secret-namespaces is load-bearing")
	})

	t.Run("uncached reader: hpke-pub yes, hpke-key forbidden", func(t *testing.T) {
		reader, err := client.New(ctrlCfg, client.Options{Scheme: scheme})
		require.NoError(t, err)
		require.NoError(t, reader.Get(ctx, types.NamespacedName{Namespace: csRelayNS, Name: "llm-relay-hpke-pub"}, &corev1.Secret{}))
		err = reader.Get(ctx, types.NamespacedName{Namespace: csRelayNS, Name: "llm-relay-hpke-key"}, &corev1.Secret{})
		require.True(t, apierrors.IsForbidden(err), "Get llm-relay-hpke-key must be Forbidden, got %v", err)
		err = reader.List(ctx, &corev1.SecretList{}, client.InNamespace(csRelayNS))
		require.True(t, apierrors.IsForbidden(err), "List llm-relay Secrets must be Forbidden, got %v", err)
		err = reader.Get(ctx, types.NamespacedName{Namespace: csOtherNS, Name: "tenant-credentials"}, &corev1.Secret{})
		require.True(t, apierrors.IsForbidden(err), "Get a Secret in another namespace must be Forbidden, got %v", err)
		t.Log(fmt.Sprintf("forbidden as expected: %s", strings.SplitN(err.Error(), ":", 2)[0]))
	})
}
