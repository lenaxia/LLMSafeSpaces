// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// relay_only_cluster_scope_chart_test.go — relay-only key delivery under
// rbac.scope=cluster (tsk-inky-finch-masks).
//
// Design 0058 §4.3: the controller NEVER reads the llm-relay private-key
// Secret and NEVER lists llm-relay Secrets. Pre-fix, rbac.scope=cluster
// granted the controller cluster-wide Secret get/list/watch (the
// informer-cache grant), so the chart refused relay-only + cluster scope
// outright. Post-fix, under relay-only the cluster grant carries NO
// Secrets, the controller's Secret informer is confined by
// --secret-namespaces, and the guard fails closed on any cluster-wide
// Secret grant. The non-Secret cluster-wide informers (#469) stay.

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const clusterRelayValues = `
rbac:
  scope: cluster
relayOnlyKeyDelivery:
  enabled: true
`

func ruleStrings(rule map[string]any, key string) []string {
	raw, _ := rule[key].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func docRules(doc map[string]any) []map[string]any {
	raw, _ := doc["rules"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		if m, ok := r.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func grantsSecrets(rule map[string]any) bool {
	groups := ruleStrings(rule, "apiGroups")
	res := ruleStrings(rule, "resources")
	coreish := hasStr(groups, "") || hasStr(groups, "*")
	return coreish && (hasStr(res, "secrets") || hasStr(res, "*"))
}

func hasStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func docNamespace(doc map[string]any) string {
	meta, _ := doc["metadata"].(map[string]any)
	ns, _ := meta["namespace"].(string)
	return ns
}

// boundToController reports whether a (Cluster)RoleBinding binds the
// controller ServiceAccount, and returns its roleRef name.
func boundToController(binding map[string]any) (string, bool) {
	subjects, _ := binding["subjects"].([]any)
	for _, s := range subjects {
		m, _ := s.(map[string]any)
		name, _ := m["name"].(string)
		if m["kind"] == "ServiceAccount" && strings.Contains(name, "controller") {
			ref, _ := binding["roleRef"].(map[string]any)
			rn, _ := ref["name"].(string)
			return rn, true
		}
	}
	return "", false
}

func findDoc(docs []map[string]any, kind, name, namespace string) map[string]any {
	for _, d := range docs {
		if d["kind"] == kind && metaName(d) == name && (namespace == "" || docNamespace(d) == namespace) {
			return d
		}
	}
	return nil
}

func argValue(args []string, prefix string) (string, bool) {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix), true
		}
	}
	return "", false
}

// The cluster + relay-only combination RENDERS (the pre-fix guard refused
// it), the cluster grant keeps every non-Secret informer kind, and drops
// Secrets.
func TestRelayOnlyClusterScope_ClusterGrantHasNoSecrets(t *testing.T) {
	docs := helmTemplate(t, clusterRelayValues)
	cr := findClusterRoleByNameSubstr(t, docs, "-controller-cluster")
	require.NotNil(t, cr, "rbac.scope=cluster must still render the cluster grant (#469 informers)")

	core := map[string]bool{}
	for _, rule := range docRules(cr) {
		assert.False(t, grantsSecrets(rule), "cluster grant must not include Secrets under relay-only (design 0058 §4.3): %v", rule)
		if hasStr(ruleStrings(rule, "apiGroups"), "") {
			for _, r := range ruleStrings(rule, "resources") {
				core[r] = true
			}
		}
	}
	for _, kind := range []string{"pods", "persistentvolumeclaims", "events", "serviceaccounts", "configmaps"} {
		assert.True(t, core[kind], "cluster-wide %s informer read must be kept (#469)", kind)
	}
}

// Every ClusterRole bound to the controller SA, not only the gated one:
// none may grant Secrets under cluster + relay-only.
func TestRelayOnlyClusterScope_NoControllerClusterRoleGrantsSecrets(t *testing.T) {
	for _, extra := range []string{"", "controller:\n  inferenceRelay:\n    enabled: true\n"} {
		docs := helmTemplate(t, clusterRelayValues+extra)
		n := 0
		for _, b := range findResources(docs, "ClusterRoleBinding") {
			ref, ok := boundToController(b)
			if !ok {
				continue
			}
			n++
			cr := findDoc(docs, "ClusterRole", ref, "")
			require.NotNil(t, cr, "ClusterRole %q must render", ref)
			for _, rule := range docRules(cr) {
				assert.False(t, grantsSecrets(rule), "ClusterRole %q bound to the controller grants Secrets cluster-wide: %v", ref, rule)
			}
		}
		assert.Positive(t, n, "the controller must have cluster bindings (sanity)")
	}
}

// The controller's namespaced Secret grants are exactly: the workspace
// namespace Role, and the llm-relay Role that is write-blind plus
// name-scoped get (no list/watch: a list would return the keypair).
func TestRelayOnlyClusterScope_ControllerSecretRolesAreNamespaced(t *testing.T) {
	docs := helmTemplate(t, clusterRelayValues)
	secretNs := map[string]bool{}
	for _, b := range findResources(docs, "RoleBinding") {
		ref, ok := boundToController(b)
		if !ok {
			continue
		}
		role := findDoc(docs, "Role", ref, docNamespace(b))
		require.NotNil(t, role, "Role %s/%s must render", docNamespace(b), ref)
		for _, rule := range docRules(role) {
			if !grantsSecrets(rule) {
				continue
			}
			secretNs[docNamespace(role)] = true
			if docNamespace(role) != "llm-relay" {
				continue
			}
			verbs := ruleStrings(rule, "verbs")
			names := ruleStrings(rule, "resourceNames")
			assert.NotContains(t, verbs, "list", "controller must never list llm-relay Secrets (§4.3)")
			assert.NotContains(t, verbs, "watch", "controller must never watch llm-relay Secrets (§4.3)")
			if hasStr(verbs, "get") {
				assert.ElementsMatch(t, []string{"llm-relay-hpke-pub", "llm-relay-mint-key"}, names,
					"llm-relay get must be name-scoped to the public key + mint key (never llm-relay-hpke-key)")
			}
		}
	}
	assert.Equal(t, map[string]bool{"test-ns": true, "llm-relay": true}, secretNs,
		"controller Secret grants must live only in the workspace namespace + llm-relay")
}

func TestRelayOnlyClusterScope_SecretNamespacesArg(t *testing.T) {
	cases := []struct {
		name, extra, want string
	}{
		{"default", "", "test-ns"},
		{"workspace-ns-override", "api:\n  config:\n    kubernetes:\n      namespace: sandboxes\n", "sandboxes"},
		{"fleet-adds-release-ns", "api:\n  config:\n    kubernetes:\n      namespace: sandboxes\ncontroller:\n  inferenceRelay:\n    enabled: true\n", "sandboxes,test-ns"},
		{"explicit-watch-list", "controller:\n  watchNamespaces: \"tenant-a, test-ns,*\"\n", "test-ns,tenant-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := findControllerArgs(t, helmTemplate(t, clusterRelayValues+tc.extra))
			got, ok := argValue(args, "--secret-namespaces=")
			require.True(t, ok, "cluster + relay-only must confine the Secret informer: %v", args)
			assert.Equal(t, tc.want, got)
		})
	}
	t.Run("default-keeps-cluster-wide-cache", func(t *testing.T) {
		args := findControllerArgs(t, helmTemplate(t, clusterRelayValues))
		_, ok := argValue(args, "--watch-namespaces=")
		assert.False(t, ok, "non-Secret informers stay cluster-wide (#469)")
	})
}

// Off-paths unchanged: relay-only off keeps the legacy cluster Secret
// read and emits no --secret-namespaces; namespace scope emits none.
func TestRelayOnlyClusterScope_OffPathsUnchanged(t *testing.T) {
	docs := helmTemplate(t, "rbac:\n  scope: cluster\nrelayOnlyKeyDelivery:\n  enabled: false\n")
	cr := findClusterRoleByNameSubstr(t, docs, "-controller-cluster")
	require.NotNil(t, cr)
	found := false
	for _, rule := range docRules(cr) {
		found = found || grantsSecrets(rule)
	}
	assert.True(t, found, "relay-off cluster scope keeps its pre-existing Secret informer grant")
	_, ok := argValue(findControllerArgs(t, docs), "--secret-namespaces=")
	assert.False(t, ok)

	_, ok = argValue(findControllerArgs(t, helmTemplate(t, "rbac:\n  scope: namespace\n")), "--secret-namespaces=")
	assert.False(t, ok, "namespace scope keeps Secrets on --watch-namespaces")
}

func TestRelayOnly_SecretInformerOnRelayNamespaceRefused(t *testing.T) {
	cases := map[string]string{
		"cluster-watch-list": clusterRelayValues + "controller:\n  watchNamespaces: \"a,llm-relay\"\n",
		"cluster-ws-ns":      clusterRelayValues + "api:\n  config:\n    kubernetes:\n      namespace: llm-relay\n",
		"namespace-ws-ns":    "relayOnlyKeyDelivery:\n  enabled: true\napi:\n  config:\n    kubernetes:\n      namespace: llm-relay\n",
		"custom-relay-ns":    clusterRelayValues + "  namespace: relay-x\ncontroller:\n  watchNamespaces: \"relay-x\"\n",
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			err := helmTemplateErr(t, values)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "0058 §4.3")
			assert.Contains(t, err.Error(), "informer would LIST the keypair")
		})
	}
}

// Mutation proof that the guard FAILS CLOSED: re-introduce a cluster-wide
// Secret grant into the controller's cluster rules (both the explicit
// "secrets" and a "*" wildcard spelling) and the render must refuse.
func TestRelayOnlyClusterScope_GuardFailsClosedOnClusterSecretGrant(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not on PATH")
	}
	needle := `  resources: ["pods", "persistentvolumeclaims", "events", "serviceaccounts"]`
	for name, repl := range map[string]string{
		"explicit": `  resources: ["pods", "secrets", "persistentvolumeclaims", "events", "serviceaccounts"]`,
		"wildcard": `  resources: ["*"]`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := copyChart(t)
			p := filepath.Join(dir, "templates", "_helpers.tpl")
			b, err := os.ReadFile(p)
			require.NoError(t, err)
			require.Equal(t, 1, strings.Count(string(b), needle), "mutation anchor must exist exactly once")
			require.NoError(t, os.WriteFile(p, []byte(strings.Replace(string(b), needle, repl, 1)), 0o600))

			values := filepath.Join(t.TempDir(), "v.yaml")
			require.NoError(t, writeFile(values, clusterRelayValues))
			args := []string{"template", "test-release", dir, "-n", "test-ns", "--kube-version", testKubeVersion, "-f", values,
				"--set", "controller.agentdDelivery.image=" + testAgentdPin,
				"--set", "controller.opencodeDelivery.image=" + testOpencodePin,
				"--set", "controller.piDelivery.image=" + testPiPin}
			cmd := exec.Command("helm", append(args, testOriginArgs...)...)
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			require.Error(t, cmd.Run(), "a cluster-wide Secret grant must fail the render:\n%s", tail(out.String()))
			assert.Contains(t, out.String(), "grants Secrets cluster-wide")
			assert.Contains(t, out.String(), "0058 §4.3")
		})
	}
}

func tail(s string) string {
	if len(s) > 2000 {
		return s[len(s)-2000:]
	}
	return s
}

func copyChart(t *testing.T) string {
	t.Helper()
	src := chartDir(t)
	dst := filepath.Join(t.TempDir(), "chart")
	require.NoError(t, filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600)
	}))
	return dst
}
