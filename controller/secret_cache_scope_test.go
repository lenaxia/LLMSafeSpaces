// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
)

func secretCacheNamespaces(t *testing.T, opts cache.Options) map[string]cache.Config {
	t.Helper()
	for obj, by := range opts.ByObject {
		if _, ok := obj.(*corev1.Secret); ok {
			return by.Namespaces
		}
	}
	return nil
}

func TestBuildCacheOptions_RelayOffClusterWideUnchanged(t *testing.T) {
	opts, err := buildCacheOptions("", "", false, "llm-relay")
	require.NoError(t, err)
	assert.Nil(t, opts.DefaultNamespaces)
	assert.Nil(t, opts.ByObject, "no --secret-namespaces and relay off: byte-identical cluster-wide cache")
}

func TestBuildCacheOptions_WatchNamespacesOnly(t *testing.T) {
	opts, err := buildCacheOptions("ws", "", true, "llm-relay")
	require.NoError(t, err)
	assert.Equal(t, map[string]cache.Config{"ws": {}}, opts.DefaultNamespaces)
	assert.Nil(t, opts.ByObject, "Secrets follow --watch-namespaces when --secret-namespaces is unset")
}

// The cluster-scope + relay-only shape: cluster-wide default cache (the
// #469 informers) with the Secret informer confined.
func TestBuildCacheOptions_ClusterWideWithConfinedSecrets(t *testing.T) {
	opts, err := buildCacheOptions("", "llmsafespaces, tenant-a", true, "llm-relay")
	require.NoError(t, err)
	assert.Nil(t, opts.DefaultNamespaces, "non-Secret kinds stay cluster-wide (#469)")
	assert.Equal(t, map[string]cache.Config{"llmsafespaces": {}, "tenant-a": {}}, secretCacheNamespaces(t, opts))
}

// Design 0058 §4.3: relay-only with a cluster-wide Secret informer is
// refused (it would LIST the llm-relay keypair into controller memory).
func TestBuildCacheOptions_RelayRefusesClusterWideSecretCache(t *testing.T) {
	for _, watch := range []string{"", "*", " , "} {
		_, err := buildCacheOptions(watch, "", true, "llm-relay")
		require.Error(t, err, "watch=%q", watch)
		assert.Contains(t, err.Error(), "0058 §4.3")
	}
}

func TestBuildCacheOptions_RelayRefusesRelayNamespaceInSecretCache(t *testing.T) {
	_, err := buildCacheOptions("", "llmsafespaces,llm-relay", true, "llm-relay")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"llm-relay"`)

	_, err = buildCacheOptions("ws,llm-relay", "", true, "llm-relay")
	require.Error(t, err, "a watched llm-relay namespace feeds the Secret informer too")

	_, err = buildCacheOptions("", "llmsafespaces,relay-b", true, "relay-b")
	require.Error(t, err, "the check follows --llm-relay-namespace, not a hard-coded name")
}

func TestBuildCacheOptions_SecretNamespacesRefusesWildcardAndEmpty(t *testing.T) {
	for _, v := range []string{"*", "ns,*", " , "} {
		_, err := buildCacheOptions("", v, false, "llm-relay")
		require.Error(t, err, "--secret-namespaces=%q must be refused even with relay off", v)
	}
}

func TestRegisterSecretNamespacesFlag_Parses(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	v := registerSecretNamespacesFlag(fs)
	require.NoError(t, fs.Parse([]string{"--secret-namespaces=a,b"}))
	assert.Equal(t, "a,b", *v)
}
