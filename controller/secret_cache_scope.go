// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// registerSecretNamespacesFlag registers --secret-namespaces: the explicit
// namespace set the manager's Secret informer is confined to, independent of
// --watch-namespaces. It is what lets rbac.scope=cluster (cluster-wide
// informers for the non-Secret kinds, #469) coexist with relay-only key
// delivery: design 0058 §4.3 forbids the controller from ever reading the
// llm-relay keypair Secret, and a cluster-wide Secret informer would LIST it
// into controller memory.
func registerSecretNamespacesFlag(fs *flag.FlagSet) *string {
	return fs.String("secret-namespaces", "",
		"Comma-separated namespaces the controller's Secret informer cache is confined to "+
			"(overrides --watch-namespaces for Secrets only). Empty = Secrets follow "+
			"--watch-namespaces. Required when --relay-only-key-delivery runs with a cluster-wide "+
			"cache (design 0058 §4.3: the controller never reads the llm-relay keypair Secret). "+
			"'*' is refused.")
}

// buildCacheOptions assembles the manager's cache options from
// --watch-namespaces and --secret-namespaces, and refuses (fail closed) any
// combination under relay-only key delivery whose Secret informer could
// reach the llm-relay namespace:
//   - a cluster-wide Secret cache (no --watch-namespaces and no
//     --secret-namespaces) — the reflector would LIST every Secret in the
//     cluster, the llm-relay keypair included;
//   - any Secret-cache namespace equal to the llm-relay namespace.
//
// The controller's legitimate llm-relay reads are name-scoped GETs through
// the uncached API reader (staging.go), never the informer.
func buildCacheOptions(watchNamespaces, secretNamespaces string, relayEnabled bool, relayNamespace string) (cache.Options, error) {
	var opts cache.Options
	watch := parseWatchNamespaces(watchNamespaces)
	if watch != nil {
		opts.DefaultNamespaces = watch
	}

	trimmed := strings.TrimSpace(secretNamespaces)
	if strings.Contains(trimmed, "*") {
		return cache.Options{}, fmt.Errorf("--secret-namespaces=%q: '*' is refused — the Secret cache must name its namespaces", secretNamespaces)
	}
	secretNs := parseWatchNamespaces(trimmed)
	if trimmed != "" && secretNs == nil {
		return cache.Options{}, fmt.Errorf("--secret-namespaces=%q collapses to no namespaces", secretNamespaces)
	}
	if secretNs != nil {
		opts.ByObject = map[client.Object]cache.ByObject{
			&corev1.Secret{}: {Namespaces: secretNs},
		}
	}

	if !relayEnabled {
		return opts, nil
	}
	effective := secretNs
	if effective == nil {
		effective = watch
	}
	if effective == nil {
		return cache.Options{}, fmt.Errorf("relay-only key delivery with a cluster-wide Secret cache is refused: " +
			"set --secret-namespaces (or --watch-namespaces) so the Secret informer cannot LIST the llm-relay keypair " +
			"into controller memory (design 0058 §4.3 no-read guarantee)")
	}
	if _, ok := effective[relayNamespace]; ok {
		return cache.Options{}, fmt.Errorf("relay-only key delivery: the Secret cache namespaces include the llm-relay namespace %q — "+
			"the informer would LIST the keypair Secret (design 0058 §4.3 no-read guarantee); llm-relay reads are name-scoped uncached GETs only", relayNamespace)
	}
	return opts, nil
}

// mustCacheOptions is buildCacheOptions for main: a refused scope exits the
// process (fail closed) and the effective scope is logged.
func mustCacheOptions(watchNamespaces, secretNamespaces string, relayEnabled bool, relayNamespace string) cache.Options {
	opts, err := buildCacheOptions(watchNamespaces, secretNamespaces, relayEnabled, relayNamespace)
	if err != nil {
		setupLog.Error(err, "invalid cache scope")
		os.Exit(1)
	}
	logCacheScope(opts, watchNamespaces, secretNamespaces)
	return opts
}

func logCacheScope(opts cache.Options, watchNamespaces, secretNamespaces string) {
	if opts.DefaultNamespaces != nil {
		setupLog.Info("watching specific namespaces", "namespaces", watchNamespaces)
	} else {
		setupLog.Info("watching all namespaces")
	}
	if secretNamespaces != "" {
		setupLog.Info("secret cache confined", "namespaces", secretNamespaces)
	}
}
