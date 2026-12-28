// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"sort"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/cache"
)

// parseWatchNamespaces converts the --watch-namespaces flag value into a
// cache.Options.DefaultNamespaces map.
//
// Behavior:
//   - empty string         → nil  (watch all namespaces — controller-runtime default)
//   - "*"                  → nil  (watch all namespaces — explicit form)
//   - "ns1"                → {"ns1": {}}
//   - "ns1,ns2,ns3"        → {"ns1": {}, "ns2": {}, "ns3": {}}
//
// Whitespace around commas is trimmed. Empty entries (e.g. "ns1,,ns2") are
// ignored. Duplicates collapse silently.
func parseWatchNamespaces(s string) map[string]cache.Config {
	s = strings.TrimSpace(s)
	if s == "" || s == "*" {
		return nil
	}

	out := map[string]cache.Config{}
	for _, ns := range strings.Split(s, ",") {
		ns = strings.TrimSpace(ns)
		if ns == "" {
			continue
		}
		out[ns] = cache.Config{}
	}

	if len(out) == 0 {
		return nil
	}
	return out
}

// watchNamespaceList returns the explicitly watched namespaces, sorted
// (nil when the controller watches cluster-wide).
func watchNamespaceList(s string) []string {
	m := parseWatchNamespaces(s)
	out := make([]string, 0, len(m))
	for ns := range m {
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}

// splitNonEmpty splits s on sep and returns the non-empty trimmed
// elements. Used by main.go to thread comma-list flags into the
// admission validators (allowed-image-registries, allowed-storage-
// class-names, etc.).
func splitNonEmpty(s, sep string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.Split(s, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
