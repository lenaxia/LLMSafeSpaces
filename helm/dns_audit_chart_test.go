// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// Workspace DNS audit (tsk-olive-teapot-generates). Two halves:
//
//   - the chart's visibility-only CiliumNetworkPolicy
//     (templates/workspace-dns-audit-cnp.yaml), which sends workspace
//     DNS through the Cilium DNS proxy so Hubble records it;
//   - the cluster-side logging config the ops repo applies
//     (deploy/observability/dns-audit/): the Hubble exporter scope and
//     the Vector pipeline to the 30-day CloudWatch group.
//
// The cluster-side files are checked here because they are the spec the
// ops repo copies: if the chart's workspace selector drifts from the
// exporter's filter, or the pipeline starts feeding Loki, a query stops
// being traceable (or leaks) without any cluster-side error.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

const dnsAuditCloudWatchGroup = "/llmsafespaces/prod/workspace-dns"

func dnsAuditDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(chartDir(t), "..", "deploy", "observability", "dns-audit")
}

func dnsAuditCNPs(t *testing.T, valuesYAML string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, d := range findByKind(helmTemplate(t, valuesYAML), "CiliumNetworkPolicy") {
		if strings.HasSuffix(metaName(d), "-workspace-dns-audit") {
			out = append(out, d)
		}
	}
	return out
}

func asMap(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	require.True(t, ok, "%s: want a map, got %T", what, v)
	return m
}

func asList(t *testing.T, v any, what string) []any {
	t.Helper()
	l, ok := v.([]any)
	require.True(t, ok, "%s: want a list, got %T", what, v)
	return l
}

// workspaceSelectorOf returns the CNP's endpointSelector matchLabels as a
// Hubble label selector string ("k8s:a=b,k8s:c=d", keys sorted).
func workspaceSelectorOf(t *testing.T, cnp map[string]any) string {
	t.Helper()
	spec := asMap(t, cnp["spec"], "spec")
	ml := asMap(t, asMap(t, spec["endpointSelector"], "endpointSelector")["matchLabels"], "matchLabels")
	keys := make([]string, 0, len(ml))
	for k := range ml {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, "k8s:"+k+"="+ml[k].(string))
	}
	return strings.Join(parts, ",")
}

func TestDNSAudit_DefaultRender_NoPolicy(t *testing.T) {
	assert.Empty(t, dnsAuditCNPs(t, ""), "dnsAudit is opt-in: the default render must not emit a CiliumNetworkPolicy (non-Cilium clusters lack the CRD)")
}

func TestDNSAudit_NetworkPolicyDisabled_NoPolicy(t *testing.T) {
	assert.Empty(t, dnsAuditCNPs(t, "networkPolicy:\n  enabled: false\n  dnsAudit:\n    enabled: true\n"))
}

// The policy must be visibility-only: it may never put a workspace pod
// into default-deny (that would cut all non-DNS egress on a cluster with
// no other egress policy), and every rule must be port 53 with the
// allow-all DNS pattern (anything else is enforcement, not logging).
func TestDNSAudit_Enabled_VisibilityOnlyPolicy(t *testing.T) {
	cnps := dnsAuditCNPs(t, "networkPolicy:\n  dnsAudit:\n    enabled: true\n")
	require.Len(t, cnps, 1)
	cnp := cnps[0]
	assert.Equal(t, "cilium.io/v2", cnp["apiVersion"])
	assert.Equal(t, "test-ns", asMap(t, cnp["metadata"], "metadata")["namespace"], "the policy must live in the workspace namespace")

	spec := asMap(t, cnp["spec"], "spec")
	assert.Equal(t, "k8s:app=llmsafespaces,k8s:component=workspace", workspaceSelectorOf(t, cnp),
		"endpointSelector must be the chart's workspacePodSelectorLabels")

	edd := asMap(t, spec["enableDefaultDeny"], "enableDefaultDeny")
	assert.Equal(t, false, edd["egress"], "enableDefaultDeny.egress must be false")
	assert.Equal(t, false, edd["ingress"], "enableDefaultDeny.ingress must be false")
	assert.NotContains(t, spec, "ingress")
	assert.NotContains(t, spec, "egressDeny")
	assert.NotContains(t, spec, "ingressDeny")

	egress := asList(t, spec["egress"], "egress")
	require.Len(t, egress, 2, "default: cluster DNS + public resolvers")
	var sawKubeDNS, sawPublic bool
	for i, r := range egress {
		rule := asMap(t, r, "egress rule")
		ports := asList(t, rule["toPorts"], "toPorts")
		require.Len(t, ports, 1, "rule %d", i)
		pr := asMap(t, ports[0], "toPorts[0]")
		pl := asList(t, pr["ports"], "ports")
		require.Len(t, pl, 1, "rule %d", i)
		assert.Equal(t, "53", asMap(t, pl[0], "port")["port"], "rule %d: port 53 only", i)
		assert.Equal(t, "ANY", asMap(t, pl[0], "port")["protocol"], "rule %d: UDP and TCP", i)
		dns := asList(t, asMap(t, pr["rules"], "rules")["dns"], "rules.dns")
		require.Len(t, dns, 1, "rule %d", i)
		assert.Equal(t, "*", asMap(t, dns[0], "dns rule")["matchPattern"], "rule %d: log every name, filter none", i)

		if eps, ok := rule["toEndpoints"]; ok {
			ml := asMap(t, asMap(t, asList(t, eps, "toEndpoints")[0], "toEndpoints[0]")["matchLabels"], "matchLabels")
			assert.Equal(t, "kube-system", ml["k8s:io.kubernetes.pod.namespace"])
			assert.Equal(t, "kube-dns", ml["k8s:k8s-app"])
			sawKubeDNS = true
		}
		if set, ok := rule["toCIDRSet"]; ok {
			entry := asMap(t, asList(t, set, "toCIDRSet")[0], "toCIDRSet[0]")
			assert.Equal(t, "0.0.0.0/0", entry["cidr"])
			var except []string
			for _, e := range asList(t, entry["except"], "except") {
				except = append(except, e.(string))
			}
			for _, internal := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10", "127.0.0.0/8"} {
				assert.Contains(t, except, internal, "the public-resolver rule must not add an internal destination")
			}
			sawPublic = true
		}
		assert.NotContains(t, rule, "toCIDR", "no internal resolver by default")
		assert.NotContains(t, rule, "toEntities", "no entity-wide allow")
	}
	assert.True(t, sawKubeDNS, "cluster DNS rule missing")
	assert.True(t, sawPublic, "public-resolver rule missing")
}

func TestDNSAudit_ResolverCIDRsAndPublicToggle(t *testing.T) {
	cnps := dnsAuditCNPs(t, `networkPolicy:
  dnsAudit:
    enabled: true
    publicResolvers: never
    resolverCIDRs: ["169.254.169.253/32", "10.42.0.2/32"]
`)
	require.Len(t, cnps, 1)
	egress := asList(t, asMap(t, cnps[0]["spec"], "spec")["egress"], "egress")
	require.Len(t, egress, 2, "cluster DNS + the listed resolvers; no public rule")
	var cidrs []any
	for _, r := range egress {
		rule := asMap(t, r, "rule")
		assert.NotContains(t, rule, "toCIDRSet")
		if c, ok := rule["toCIDR"]; ok {
			cidrs = asList(t, c, "toCIDR")
		}
	}
	assert.Equal(t, []any{"169.254.169.253/32", "10.42.0.2/32"}, cidrs)
}

// publicResolvers=auto must never widen the egress posture: Cilium
// unions allow rules, so a 0.0.0.0/0:53 rule re-opens direct public DNS
// wherever a narrower egress policy (allowlist mode, or an operator CNP
// with the chart NP disabled) leaves it out. It renders only where the
// chart's public-mode NP already allows that range on every port.
func TestDNSAudit_PublicResolvers_AutoNeverWidens(t *testing.T) {
	hasPublic := func(t *testing.T, values string) bool {
		t.Helper()
		cnps := dnsAuditCNPs(t, values)
		require.Len(t, cnps, 1)
		for _, r := range asList(t, asMap(t, cnps[0]["spec"], "spec")["egress"], "egress") {
			if _, ok := asMap(t, r, "rule")["toCIDRSet"]; ok {
				return true
			}
		}
		return false
	}
	cases := []struct {
		name, values string
		want         bool
	}{
		{"default public mode already allows it", "networkPolicy:\n  dnsAudit:\n    enabled: true\n", true},
		{"allowlist mode", "networkPolicy:\n  workspaceEgress:\n    mode: allowlist\n  dnsAudit:\n    enabled: true\n", false},
		{"chart egress NP disabled for an operator CNP", "networkPolicy:\n  workspaceEgress:\n    enabled: false\n  dnsAudit:\n    enabled: true\n", false},
		{"public mode narrowed below 0.0.0.0/0", "networkPolicy:\n  allowedEgressCIDRs: [\"203.0.113.0/24\"]\n  dnsAudit:\n    enabled: true\n", false},
		{"always overrides allowlist", "networkPolicy:\n  workspaceEgress:\n    mode: allowlist\n  dnsAudit:\n    enabled: true\n    publicResolvers: always\n", true},
		{"never in public mode", "networkPolicy:\n  dnsAudit:\n    enabled: true\n    publicResolvers: never\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, hasPublic(t, tc.values))
		})
	}
}

func TestDNSAudit_PublicResolvers_RejectsUnknownValue(t *testing.T) {
	err := helmTemplateErr(t, "networkPolicy:\n  dnsAudit:\n    enabled: true\n    publicResolvers: true\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `networkPolicy.dnsAudit.publicResolvers must be "auto", "always" or "never"`)
}

// With the chart's dedicated workspace resolver (workspaceDNS, the
// sibling sandbox story) workspace pods stop querying kube-dns, so the
// resolver needs its own L7 rule or every query goes unlogged.
func TestDNSAudit_WorkspaceResolverIsProxied(t *testing.T) {
	sel := func(t *testing.T, values string) map[string]any {
		t.Helper()
		cnps := dnsAuditCNPs(t, values)
		require.Len(t, cnps, 1)
		for _, r := range asList(t, asMap(t, cnps[0]["spec"], "spec")["egress"], "egress") {
			eps, ok := asMap(t, r, "rule")["toEndpoints"]
			if !ok {
				continue
			}
			ml := asMap(t, asMap(t, asList(t, eps, "toEndpoints")[0], "toEndpoints[0]")["matchLabels"], "matchLabels")
			if ml["k8s:app.kubernetes.io/component"] == "workspace-dns" {
				return ml
			}
		}
		return nil
	}
	assert.Nil(t, sel(t, "networkPolicy:\n  dnsAudit:\n    enabled: true\nworkspaceDNS:\n  enabled: false\n"))
	ml := sel(t, "networkPolicy:\n  dnsAudit:\n    enabled: true\nworkspaceDNS:\n  enabled: true\n")
	require.NotNil(t, ml, "workspace resolver rule missing")
	assert.Equal(t, map[string]any{
		"k8s:io.kubernetes.pod.namespace": "test-ns",
		"k8s:app.kubernetes.io/name":      "llmsafespaces",
		"k8s:app.kubernetes.io/instance":  "test-release",
		"k8s:app.kubernetes.io/component": "workspace-dns",
	}, ml)
}

// The exporter writes only workspace DNS flows, for both directions, and
// its workspace selector is the one the chart's policy selects on.
func TestDNSAudit_ClusterConfig_HubbleExportScopesWorkspaceDNS(t *testing.T) {
	cnps := dnsAuditCNPs(t, "networkPolicy:\n  dnsAudit:\n    enabled: true\n")
	require.Len(t, cnps, 1)
	selector := workspaceSelectorOf(t, cnps[0])

	raw, err := os.ReadFile(filepath.Join(dnsAuditDir(t), "cilium-hubble-export.values.yaml"))
	require.NoError(t, err)
	var v struct {
		Hubble struct {
			Export struct {
				FileMaxBackups int `json:"fileMaxBackups"`
				Static         struct {
					Enabled   bool     `json:"enabled"`
					FilePath  string   `json:"filePath"`
					FieldMask []string `json:"fieldMask"`
					AllowList []string `json:"allowList"`
					DenyList  []string `json:"denyList"`
				} `json:"static"`
			} `json:"export"`
		} `json:"hubble"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &v))
	st := v.Hubble.Export.Static
	assert.True(t, st.Enabled, "hubble.export.static.enabled")
	assert.Equal(t, "/var/run/cilium/hubble/events.log", st.FilePath)
	assert.Positive(t, v.Hubble.Export.FileMaxBackups)
	for _, f := range []string{"time", "node_name", "IP", "source.pod_name", "source.labels", "destination.pod_name", "destination.labels", "l7"} {
		assert.Contains(t, st.FieldMask, f, "fieldMask must keep %s", f)
	}
	assert.Empty(t, st.DenyList)

	require.Len(t, st.AllowList, 2, "one filter for queries (source), one for answers (destination)")
	var sawSrc, sawDst bool
	for _, entry := range st.AllowList {
		var ff map[string][]string
		require.NoError(t, json.Unmarshal([]byte(entry), &ff), "allowList entry must be FlowFilter JSON: %s", entry)
		assert.Equal(t, []string{"dns"}, ff["protocol"], "every allowList entry must be DNS-only: %s", entry)
		switch {
		case ff["source_label"] != nil:
			assert.Equal(t, []string{selector}, ff["source_label"])
			sawSrc = true
		case ff["destination_label"] != nil:
			assert.Equal(t, []string{selector}, ff["destination_label"])
			sawDst = true
		}
		assert.Len(t, ff, 2, "no other filter keys: %s", entry)
	}
	assert.True(t, sawSrc && sawDst, "both directions must be exported")
}

type vectorConfig struct {
	Sources    map[string]map[string]any `json:"sources"`
	Transforms map[string]map[string]any `json:"transforms"`
	Sinks      map[string]map[string]any `json:"sinks"`
	Tests      []any                     `json:"tests"`
}

func loadDNSAuditVector(t *testing.T) (vectorConfig, string) {
	t.Helper()
	path := filepath.Join(dnsAuditDir(t), "vector-dns-audit.yaml")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var vc vectorConfig
	require.NoError(t, yaml.Unmarshal(raw, &vc))
	return vc, path
}

// The pipeline tails the exporter's file, stamps the workspace id, and
// ships to the 30-day CloudWatch group only — never to Loki.
func TestDNSAudit_ClusterConfig_VectorShipsToCloudWatchOnly(t *testing.T) {
	vc, _ := loadDNSAuditVector(t)

	src := vc.Sources["dns_audit_hubble"]
	require.NotNil(t, src, "file source dns_audit_hubble")
	assert.Equal(t, "file", src["type"])
	assert.Contains(t, src["include"], "/var/run/cilium/hubble/events*.log", "must tail the exporter file and its rotations")

	tr := vc.Transforms["dns_audit"]
	require.NotNil(t, tr, "remap dns_audit")
	assert.Equal(t, "remap", tr["type"])
	assert.Equal(t, []any{"dns_audit_hubble"}, tr["inputs"])
	vrl, _ := tr["source"].(string)
	assert.Contains(t, vrl, `"k8s:llmsafespaces.dev/workspace="`, "the workspace id comes from the controller's pod label")
	assert.Contains(t, vrl, `"workspace_id"`)
	assert.Contains(t, vrl, "abort", "non-workspace flows must be dropped")

	require.Len(t, vc.Sinks, 1, "DNS audit records have exactly one destination")
	sink := vc.Sinks["dns_audit_cloudwatch"]
	require.NotNil(t, sink)
	assert.Equal(t, "aws_cloudwatch_logs", sink["type"])
	assert.Equal(t, []any{"dns_audit"}, sink["inputs"])
	assert.Equal(t, dnsAuditCloudWatchGroup, sink["group_name"])
	assert.Equal(t, false, sink["create_missing_group"], "the group (30-day retention) is owned by IaC; Vector must not create one with infinite retention")
	for name, s := range vc.Sinks {
		assert.NotEqual(t, "loki", s["type"], "sink %s: workspace DNS must not reach Loki (auth off)", name)
	}
	assert.NotEmpty(t, vc.Tests, "the VRL carries its own vector unit tests")
}

// Runs the pipeline's own unit tests (real VRL execution) when the
// vector binary is present. CI installs it next to helm and promtool.
func TestDNSAudit_ClusterConfig_VectorUnitTests(t *testing.T) {
	bin, err := exec.LookPath("vector")
	if err != nil {
		t.Skip("vector not on PATH; skipping the VRL unit tests")
	}
	_, path := loadDNSAuditVector(t)
	out, err := exec.Command(bin, "--color", "never", "test", path).CombinedOutput()
	require.NoError(t, err, "vector test failed:\n%s", out)
	assert.NotContains(t, string(out), "failed")
	assert.Contains(t, string(out), "passed")
}

// ops-prod.patch is the exact cluster-side change (the fragments above
// merged into the ops repo's HelmReleases). It must carry the same VRL,
// exporter filters and chart switch as the fragments the tests pin, so
// the patch the ops side applies is the config that was tested.
func TestDNSAudit_OpsPatchCarriesTheTestedConfig(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(dnsAuditDir(t), "ops-prod.patch"))
	require.NoError(t, err)
	added := map[string]bool{}
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
			added[strings.TrimSpace(l[1:])] = true
		}
	}
	has := func(line, what string) {
		t.Helper()
		assert.True(t, added[strings.TrimSpace(line)], "ops-prod.patch must add %s: %q", what, line)
	}

	vc, _ := loadDNSAuditVector(t)
	for _, l := range strings.Split(vc.Transforms["dns_audit"]["source"].(string), "\n") {
		if strings.TrimSpace(l) != "" {
			has(l, "the tested VRL line")
		}
	}
	has("group_name: "+dnsAuditCloudWatchGroup, "the CloudWatch group")
	has("create_missing_group: false", "the no-auto-create guard")
	has("stream_name: '{{ `{{ stream }}` }}'", "the tpl-escaped stream name")
	has("- /var/run/cilium/hubble/events*.log", "the exporter file glob")
	has("path: /var/run/cilium/hubble", "the hostPath mount")
	has("eks.amazonaws.com/role-arn: arn:aws:iam::572169125554:role/llmsafespaces-vector-dns-audit", "the IRSA annotation")

	exp, err := os.ReadFile(filepath.Join(dnsAuditDir(t), "cilium-hubble-export.values.yaml"))
	require.NoError(t, err)
	for _, l := range strings.Split(string(exp), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "- '{") {
			has(l, "the exporter allowList entry")
		}
	}
	has("enabled: true", "an enabled switch")
	has("dnsAudit:", "the chart's networkPolicy.dnsAudit switch")
	has("kind: CiliumNetworkPolicy", "the hubble access lockdown")
	has("k8s-app: hubble-relay", "the hubble-relay lockdown")
}

// The privacy guarantees of the CloudWatch side live in aws-cdk.patch:
// 30-day retention, a KMS key scoped to this group, a writer role with an
// explicit read-deny, and a reader policy scoped to the group. Dropping
// any of them on a patch regeneration must fail here, not only in the
// ops repo's jest suite (which the patch also extends to assert them).
func TestDNSAudit_CDKPatchCarriesTheAccessControls(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(dnsAuditDir(t), "aws-cdk.patch"))
	require.NoError(t, err)
	added := map[string]bool{}
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
			added[strings.TrimSpace(l[1:])] = true
		}
	}
	for line, what := range map[string]string{
		"retention: logs.RetentionDays.ONE_MONTH,":                                       "30-day retention",
		"const groupName = props.logGroupName ?? '" + dnsAuditCloudWatchGroup + "';":     "the log group name",
		"conditions: { ArnEquals: { 'kms:EncryptionContext:aws:logs:arn': groupArn } },": "the KMS key scoped to this group",
		"sid: 'NoReads',":          "the writer role's read-deny",
		"effect: iam.Effect.DENY,": "the read-deny's Deny effect",
		"actions: ['logs:GetLogEvents', 'logs:FilterLogEvents', 'logs:StartQuery', 'logs:StartLiveTail', 'logs:GetLogRecord'],": "every log-read action denied",
		"managedPolicyName: 'llmsafespaces-workspace-dns-reader',":                                                              "the admin reader policy",
		"resources: [this.logGroup.logGroupArn, `${this.logGroup.logGroupArn}:log-stream:*`],":                                  "reads scoped to this group",
		"Sid: 'NoReads',": "the jest assertion on the read-deny",
		"Effect: 'Deny',": "the jest assertion on the Deny effect",
	} {
		assert.True(t, added[line], "aws-cdk.patch must add %s: %q", what, line)
	}
}
