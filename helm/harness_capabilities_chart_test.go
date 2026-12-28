// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// 2026-12-27 57d76dfa: the controller publishes which harnesses it can
// build (ConfigMap llmsafespaces-controller-harnesses) in the workspace
// namespace and the API reads it. Least privilege, the pins-grant
// shape:
//
//   - controller-workspace Role: configmaps get/update scoped by
//     resourceNames + an unscoped create (create cannot be
//     resourceNames-scoped); no list/watch (the read is uncached);
//   - API Role: configmaps get scoped by resourceNames, nothing else;
//   - the controller is told the workspace namespace to publish into.

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

const harnessCapabilitiesCM = "llmsafespaces-controller-harnesses"

type rbacRule struct {
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string `yaml:"resources"`
	ResourceNames []string `yaml:"resourceNames,omitempty"`
	Verbs         []string `yaml:"verbs"`
}

func roleRules(t *testing.T, docs []map[string]any, name string) ([]rbacRule, string) {
	t.Helper()
	for _, doc := range findResources(docs, "Role") {
		if metaName(doc) != name {
			continue
		}
		raw, err := yaml.Marshal(doc)
		require.NoError(t, err)
		var role struct {
			Metadata struct {
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
			Rules []rbacRule `yaml:"rules"`
		}
		require.NoError(t, yaml.Unmarshal(raw, &role))
		return role.Rules, role.Metadata.Namespace
	}
	t.Fatalf("Role %q not rendered", name)
	return nil, ""
}

// configMapRules returns the configmaps rules: those scoped to the
// harness-capabilities ConfigMap, and the unscoped ones.
func configMapRules(rules []rbacRule) (scoped, unscoped []rbacRule) {
	for _, r := range rules {
		cm := false
		for _, res := range r.Resources {
			if res == "configmaps" {
				cm = true
			}
		}
		if !cm {
			continue
		}
		if len(r.ResourceNames) == 0 {
			unscoped = append(unscoped, r)
			continue
		}
		for _, n := range r.ResourceNames {
			if n == harnessCapabilitiesCM {
				scoped = append(scoped, r)
			}
		}
	}
	return scoped, unscoped
}

func sortedVerbs(v []string) []string {
	out := append([]string(nil), v...)
	sort.Strings(out)
	return out
}

func TestHarnessCapabilities_ControllerWorkspaceRoleRBAC(t *testing.T) {
	docs := helmTemplate(t, "")
	rules, ns := roleRules(t, docs, "test-release-llmsafespaces-controller-workspace")
	scoped, unscoped := configMapRules(rules)
	require.Len(t, scoped, 1, "exactly one scoped rule for %s", harnessCapabilitiesCM)
	require.Equal(t, []string{harnessCapabilitiesCM}, scoped[0].ResourceNames)
	require.Equal(t, []string{"get", "update"}, sortedVerbs(scoped[0].Verbs))
	require.Len(t, unscoped, 1, "one unscoped configmaps rule (create only)")
	require.Equal(t, []string{"create"}, unscoped[0].Verbs,
		"the unscoped configmaps rule must be create only — no list/watch/update/delete across the namespace")

	args := findControllerArgs(t, docs)
	require.Contains(t, args, "--workspace-namespace="+ns,
		"the controller must publish into the namespace the API Role covers")
}

func TestHarnessCapabilities_APIRoleRBAC(t *testing.T) {
	docs := helmTemplate(t, "")
	rules, _ := roleRules(t, docs, "test-release-llmsafespaces-api")
	scoped, unscoped := configMapRules(rules)
	require.Len(t, scoped, 1)
	require.Equal(t, []string{harnessCapabilitiesCM}, scoped[0].ResourceNames)
	require.Equal(t, []string{"get"}, scoped[0].Verbs, "the API only reads the verdicts")
	require.Empty(t, unscoped, "the API Role must not grant configmaps beyond the one named ConfigMap")
}
