// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// Workspace network sandbox (tsk-mild-uniform-reviews, GuardDuty P0
// 2027-01): workspace pods looked up an IMDS DNS-rebind name
// (169.254.169.254 written under a wildcard-DNS zone), and prod ran with NO workspace egress policy — the
// chart NetworkPolicy was disabled in favor of a CiliumNetworkPolicy that
// had been deleted. These tests pin:
//
//   - the egress NetworkPolicy's internet rules subtract every internal
//     range (evaluated per destination IP + port, not by string match);
//   - DNS goes only to the workspace resolver (no kube-dns, no port 53/853
//     to the internet);
//   - disabling the chart NetworkPolicy without a replacement fails the
//     render; the production profile requires the cluster CIDRs;
//   - the Cilium internal deny renders whenever Cilium is on (even with
//     the NetworkPolicy off) and denies each internal class;
//   - the workspace resolver's rebind patterns refuse rebind names and
//     pass ordinary ones.

import (
	"encoding/json"
	"net/netip"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// npAllows evaluates whether the egress rules of a NetworkPolicy allow a
// connection to ip:port/proto through an ipBlock peer (selector peers are
// pod-scoped and never match a bare IP).
func npAllows(t *testing.T, policy map[string]any, ip string, port int, proto string) bool {
	t.Helper()
	addr := netip.MustParseAddr(ip)
	for _, rule := range egressRulesOf(t, policy) {
		if !portsAllow(rule, port, proto) {
			continue
		}
		to, _ := rule["to"].([]any)
		for _, p := range to {
			peer, _ := p.(map[string]any)
			blk, ok := peer["ipBlock"].(map[string]any)
			if !ok {
				continue
			}
			cidr := netip.MustParsePrefix(blk["cidr"].(string))
			if !cidr.Contains(addr) {
				continue
			}
			excluded := false
			exc, _ := blk["except"].([]any)
			for _, e := range exc {
				if netip.MustParsePrefix(e.(string)).Contains(addr) {
					excluded = true
				}
			}
			if !excluded {
				return true
			}
		}
	}
	return false
}

func portsAllow(rule map[string]any, port int, proto string) bool {
	ports, ok := rule["ports"].([]any)
	if !ok || len(ports) == 0 {
		return true
	}
	for _, p := range ports {
		pm, _ := p.(map[string]any)
		if pr, _ := pm["protocol"].(string); pr != "" && pr != proto {
			continue
		}
		lo := toInt(pm["port"])
		hi := lo
		if e, ok := pm["endPort"]; ok {
			hi = toInt(e)
		}
		if port >= lo && port <= hi {
			return true
		}
	}
	return false
}

// internalTargets is every internal destination class the sandbox must
// refuse, with a representative address (prod values where known:
// VPC 10.42.0.0/16, service CIDR 172.20.0.0/16).
var internalTargets = map[string]string{
	"IMDS (IPv4)":          "169.254.169.254",
	"IMDS (IPv6)":          "fd00:ec2::254",
	"ECS/EKS link-local":   "169.254.170.2",
	"VPC / pod (ENI)":      "10.42.9.220",
	"node":                 "10.42.1.10",
	"service / kube API":   "172.20.0.1",
	"kube-dns ClusterIP":   "172.20.0.10",
	"RFC1918 192.168":      "192.168.1.1",
	"CGNAT pod CIDR":       "100.64.0.1",
	"loopback":             "127.0.0.1",
	"this-network":         "0.0.0.0",
	"IPv6 link-local":      "fe80::1",
	"IPv6 ULA":             "fd12:3456::1",
	"kind node (docker)":   "172.18.0.2",
	"kind service CIDR":    "10.96.0.1",
	"kind pod CIDR":        "10.244.1.5",
	"multicast":            "224.0.0.251",
	"IPv6 loopback":        "::1",
	"IPv6 multicast":       "ff02::1",
	"RFC1918 172.31 edge":  "172.31.255.254",
	"RFC1918 10/8 far end": "10.255.255.254",
}

func TestSandbox_DefaultEgress_RefusesEveryInternalTarget(t *testing.T) {
	policy := findWorkspaceEgressPolicy(t, helmTemplate(t, ""))
	for class, ip := range internalTargets {
		for _, port := range []int{80, 443, 6443, 10250, 8080} {
			assert.False(t, npAllows(t, policy, ip, port, "TCP"),
				"%s %s:%d must not be reachable from a workspace pod", class, ip, port)
		}
	}
}

func TestSandbox_DefaultEgress_InternetStaysOpen(t *testing.T) {
	policy := findWorkspaceEgressPolicy(t, helmTemplate(t, ""))
	for _, ip := range []string{"1.1.1.1", "140.82.112.3", "203.0.113.10", "2606:4700::1111"} {
		for _, port := range []int{22, 80, 443, 8080, 65535} {
			assert.True(t, npAllows(t, policy, ip, port, "TCP"),
				"internet %s:%d must stay reachable (owner ruling: unfiltered internet)", ip, port)
		}
		assert.True(t, npAllows(t, policy, ip, 443, "UDP"), "QUIC to %s must stay reachable", ip)
	}
}

func TestSandbox_DefaultEgress_NoDNSStraightOut(t *testing.T) {
	policy := findWorkspaceEgressPolicy(t, helmTemplate(t, ""))
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2001:4860:4860::8888"} {
		for _, port := range []int{53, 853} {
			for _, proto := range []string{"UDP", "TCP"} {
				assert.False(t, npAllows(t, policy, ip, port, proto),
					"DNS %s/%s to public resolver %s must be refused — DNS goes through the workspace resolver", proto, port, ip)
			}
		}
	}
}

// dnsPeers returns the pod-selector peers of the policy's port-53 rules.
func dnsPeers(t *testing.T, policy map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, rule := range egressRulesOf(t, policy) {
		if !containsInt(rulePortNumbers(rule), 53) {
			continue
		}
		to, _ := rule["to"].([]any)
		for _, p := range to {
			peer, _ := p.(map[string]any)
			if _, ok := peer["podSelector"]; ok {
				out = append(out, peer)
			}
		}
	}
	return out
}

func peerLabel(peer map[string]any, key string) string {
	ps, _ := peer["podSelector"].(map[string]any)
	ml, _ := ps["matchLabels"].(map[string]any)
	v, _ := ml[key].(string)
	return v
}

func TestSandbox_DNSOnlyToWorkspaceResolver(t *testing.T) {
	policy := findWorkspaceEgressPolicy(t, helmTemplate(t, ""))
	peers := dnsPeers(t, policy)
	require.Len(t, peers, 1, "exactly one DNS peer: the workspace resolver")
	assert.Equal(t, "workspace-dns", peerLabel(peers[0], "app.kubernetes.io/component"))
	assert.Empty(t, peerLabel(peers[0], "k8s-app"), "kube-dns must not be a DNS peer (it would bypass the rebind refusal)")
}

func TestSandbox_LegacyClusterDNSLeverKeepsKubeDNS(t *testing.T) {
	policy := findWorkspaceEgressPolicy(t, helmTemplate(t, "workspaceDNS:\n  legacyClusterDNSEgress: true\n"))
	var comps, apps []string
	for _, p := range dnsPeers(t, policy) {
		comps = append(comps, peerLabel(p, "app.kubernetes.io/component"))
		apps = append(apps, peerLabel(p, "k8s-app"))
	}
	assert.Contains(t, comps, "workspace-dns")
	assert.Contains(t, apps, "kube-dns")
}

func TestSandbox_WorkspaceDNSDisabledFallsBackToKubeDNS(t *testing.T) {
	docs := helmTemplate(t, "workspaceDNS:\n  enabled: false\n")
	policy := findWorkspaceEgressPolicy(t, docs)
	peers := dnsPeers(t, policy)
	require.Len(t, peers, 1)
	assert.Equal(t, "kube-dns", peerLabel(peers[0], "k8s-app"))
	args := strings.Join(findControllerArgs(t, docs), " ")
	assert.NotContains(t, args, "--workspace-dns-service")
}

func TestSandbox_ClusterCIDRsAreSubtracted(t *testing.T) {
	// Public-space cluster ranges (not covered by RFC1918) must still be
	// refused once declared.
	policy := findWorkspaceEgressPolicy(t, helmTemplate(t, `
networkPolicy:
  clusterCIDRs:
    vpc: ["198.18.0.0/15", "2600:1f14:abc::/56"]
    node: ["198.18.1.0/24"]
    pod: ["198.19.0.0/16"]
    service: ["203.0.113.0/24"]
    kubeAPIServer: ["192.0.2.10/32"]
`))
	for _, ip := range []string{"198.18.5.5", "198.19.3.3", "203.0.113.1", "192.0.2.10", "2600:1f14:abc::5"} {
		assert.False(t, npAllows(t, policy, ip, 443, "TCP"), "declared cluster range %s must be refused", ip)
	}
	assert.True(t, npAllows(t, policy, "192.0.2.11", 443, "TCP"), "outside the declared /32 stays internet")
}

func TestSandbox_ProductionProfileRequiresClusterCIDRs(t *testing.T) {
	full := `
networkPolicy:
  profile: production
  clusterCIDRs:
    vpc: ["10.42.0.0/16"]
    node: ["10.42.0.0/16"]
    pod: ["10.42.0.0/16"]
    service: ["172.20.0.0/16"]
`
	helmTemplate(t, full)
	for _, missing := range []string{"vpc", "node", "pod", "service"} {
		vals := strings.Replace(full, "    "+missing+": ", "    "+missing+": []\n    x"+missing+": ", 1)
		err := helmTemplateErr(t, vals)
		require.Error(t, err, "production profile without clusterCIDRs.%s must fail", missing)
		assert.Contains(t, err.Error(), "clusterCIDRs."+missing)
	}
	err := helmTemplateErr(t, full+"  enabled: false\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requires networkPolicy.enabled=true")
	require.Error(t, helmTemplateErr(t, "networkPolicy:\n  profile: prod\n"), "unknown profile must fail")
}

func TestSandbox_DisablingEgressNeedsReplacement(t *testing.T) {
	err := helmTemplateErr(t, "networkPolicy:\n  workspaceEgress:\n    enabled: false\n")
	require.Error(t, err, "the 2026-12 prod config (egress NP off, nothing in its place) must not render")
	assert.Contains(t, err.Error(), "needs a replacement")

	docs := helmTemplate(t, `
networkPolicy:
  workspaceEgress:
    enabled: false
    externalPolicies:
      - kind: CiliumNetworkPolicy
        name: workspace-egress-allowlist
`)
	args := strings.Join(findControllerArgs(t, docs), " ")
	assert.Contains(t, args, "CiliumNetworkPolicy/workspace-egress-allowlist",
		"a declared replacement joins the controller's pre-create gate — a declared-but-absent CNP blocks pod creation")
	assert.NotContains(t, args, "NetworkPolicy/test-release-llmsafespaces-workspace-egress,")

	err = helmTemplateErr(t, "networkPolicy:\n  workspaceEgress:\n    enabled: false\n    externalPolicies:\n      - kind: Pod\n        name: x\n")
	require.Error(t, err, "externalPolicies kind must be a policy kind")
}

func TestSandbox_ControllerGateArgs(t *testing.T) {
	args := strings.Join(findControllerArgs(t, helmTemplate(t, "networkPolicy:\n  cilium:\n    enabled: true\n")), " ")
	for _, want := range []string{
		"--required-sandbox-policies=NetworkPolicy/test-release-llmsafespaces-workspace-default-deny-ingress,NetworkPolicy/test-release-llmsafespaces-workspace-egress,CiliumNetworkPolicy/test-release-llmsafespaces-workspace-internal-deny",
		"--workspace-dns-service=test-ns/test-release-llmsafespaces-workspace-dns",
		"--workspace-dns-pod-selector=app.kubernetes.io/component=workspace-dns,app.kubernetes.io/instance=test-release,app.kubernetes.io/name=llmsafespaces",
		"--workspace-dns-cluster-domain=cluster.local",
	} {
		assert.Contains(t, args, want)
	}
	assert.NotContains(t, args, "--workspace-dns-cluster-dns-open")
}

// findCiliumDeny returns the Cilium internal deny, or nil.
func findCiliumDeny(docs []map[string]any) map[string]any {
	for _, d := range findByKind(docs, "CiliumNetworkPolicy") {
		if strings.HasSuffix(metaName(d), "-workspace-internal-deny") {
			return d
		}
	}
	return nil
}

func TestSandbox_CiliumDeny_OffByDefault(t *testing.T) {
	assert.Nil(t, findCiliumDeny(helmTemplate(t, "")))
}

func TestSandbox_CiliumDeny_RendersEvenWithEgressNPOff(t *testing.T) {
	docs := helmTemplate(t, "networkPolicy:\n  workspaceEgress:\n    enabled: false\n  cilium:\n    enabled: true\n")
	cnp := findCiliumDeny(docs)
	require.NotNil(t, cnp, "the non-widening deny must render when the chart NetworkPolicy is off")
	spec := cnp["spec"].(map[string]any)

	sel := spec["endpointSelector"].(map[string]any)["matchLabels"].(map[string]any)
	assert.Equal(t, map[string]any{"app": "llmsafespaces", "component": "workspace"}, sel,
		"selects every workspace pod (the controller's closed label set)")
	assert.Equal(t, map[string]any{"egress": false, "ingress": false}, spec["enableDefaultDeny"],
		"the deny only subtracts: on its own it must not close the internet")
	_, hasAllow := spec["egress"]
	assert.False(t, hasAllow, "no allow rules in the deny policy (it must never widen)")

	rules := spec["egressDeny"].([]any)
	var entities, cidrs []string
	var endpointSels []map[string]any
	var dnsOut bool
	for _, r := range rules {
		rule := r.(map[string]any)
		ents, _ := rule["toEntities"].([]any)
		_, ported := rule["toPorts"]
		for _, e := range ents {
			if e == "world" && ported {
				dnsOut = true
				raw := stringify(rule["toPorts"])
				assert.Contains(t, raw, `"53"`)
				assert.Contains(t, raw, `"853"`)
				continue
			}
			require.False(t, e == "world", "world must only be denied on the DNS ports")
			entities = append(entities, e.(string))
		}
		cs, _ := rule["toCIDRSet"].([]any)
		for _, c := range cs {
			cidrs = append(cidrs, c.(map[string]any)["cidr"].(string))
		}
		eps, _ := rule["toEndpoints"].([]any)
		for _, e := range eps {
			endpointSels = append(endpointSels, e.(map[string]any))
		}
	}
	for _, e := range []string{"host", "remote-node", "kube-apiserver", "health", "unmanaged"} {
		assert.Contains(t, entities, e)
	}
	assert.True(t, dnsOut, "DNS to the world must be denied")
	for class, ip := range internalTargets {
		addr := netip.MustParseAddr(ip)
		covered := false
		for _, c := range cidrs {
			if netip.MustParsePrefix(c).Contains(addr) {
				covered = true
			}
		}
		assert.True(t, covered, "Cilium deny toCIDRSet must cover %s (%s)", class, ip)
	}

	require.NotEmpty(t, endpointSels)
	// Every NotIn on the namespace key must sit next to an Exists:
	// NotIn alone also matches identities WITHOUT a namespace (world),
	// which would deny the internet.
	for _, s := range endpointSels {
		exprs, _ := s["matchExpressions"].([]any)
		notInNS, existsNS := false, false
		for _, e := range exprs {
			em := e.(map[string]any)
			if em["key"] == "k8s:io.kubernetes.pod.namespace" {
				switch em["operator"] {
				case "NotIn":
					notInNS = true
				case "Exists":
					existsNS = true
				}
			}
		}
		ml, _ := s["matchLabels"].(map[string]any)
		_, nsPinned := ml["k8s:io.kubernetes.pod.namespace"]
		if notInNS {
			assert.True(t, existsNS, "namespace NotIn selector needs an Exists guard: %v", s)
		} else {
			assert.True(t, nsPinned, "endpoint deny selector must pin a namespace: %v", s)
		}
	}
	raw := stringify(endpointSels)
	assert.Contains(t, raw, `"k8s:io.kubernetes.pod.namespace":"kube-system"`)
	assert.NotContains(t, raw, "kube-dns", "with the workspace resolver on, kube-dns itself is denied")
	for _, c := range []string{"api", "relay-router", "workspace-dns"} {
		assert.Contains(t, raw, `"`+c+`"`, "platform endpoint %q exempt from the pod deny", c)
	}
}

// With every deny list emptied the CNP must not render a bare
// toCIDRSet (a null array fails CiliumNetworkPolicy schema admission at
// apply time); the entity and endpoint denies still render.
func TestSandbox_CiliumDeny_EmptiedDenyListsRenderNoNullCIDRSet(t *testing.T) {
	docs := helmTemplate(t, `
networkPolicy:
  cilium:
    enabled: true
  blockedEgressCIDRs: []
  blockedEgressCIDRsV6: []
  clusterCIDRs:
    vpc: []
    node: []
    pod: []
    service: []
`)
	cnp := findCiliumDeny(docs)
	require.NotNil(t, cnp)
	for _, r := range cnp["spec"].(map[string]any)["egressDeny"].([]any) {
		rule := r.(map[string]any)
		v, present := rule["toCIDRSet"]
		if present {
			assert.NotNil(t, v, "toCIDRSet must never render null")
			assert.NotEmpty(t, v, "toCIDRSet must never render empty")
		}
	}
	assert.Contains(t, stringify(cnp["spec"]), "kube-apiserver", "the entity deny still renders")
}

func TestSandbox_CiliumDeny_LegacyLeverExemptsKubeDNS(t *testing.T) {
	cnp := findCiliumDeny(helmTemplate(t, "networkPolicy:\n  cilium:\n    enabled: true\nworkspaceDNS:\n  legacyClusterDNSEgress: true\n"))
	require.NotNil(t, cnp)
	assert.Contains(t, stringify(cnp["spec"]), "kube-dns")
}

func TestSandbox_CiliumDeny_AllowedNamespacesAndSeparateWorkspaceNS(t *testing.T) {
	cnp := findCiliumDeny(helmTemplate(t, `
networkPolicy:
  cilium:
    enabled: true
    internalDeny:
      allowedNamespaces: [kubernetes-mcp]
api:
  config:
    kubernetes:
      namespace: tenants
`))
	require.NotNil(t, cnp)
	assert.Equal(t, "tenants", cnp["metadata"].(map[string]any)["namespace"])
	raw := stringify(cnp["spec"])
	assert.Contains(t, raw, "kubernetes-mcp")
	assert.Contains(t, raw, `{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"tenants"}}`,
		"a separate workspace namespace is denied wholesale (other workspaces)")
}

func TestSandbox_CiliumDeny_RefusesExtraEgressCIDRs(t *testing.T) {
	err := helmTemplateErr(t, "networkPolicy:\n  cilium:\n    enabled: true\n  extraEgressCIDRs: [10.1.2.3/32]\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "extraEgressCIDRs")
}

// --- the workspace DNS resolver ---

func findWorkspaceDNSConfigMap(t *testing.T, docs []map[string]any) map[string]any {
	t.Helper()
	for _, d := range findByKind(docs, "ConfigMap") {
		if strings.HasSuffix(metaName(d), "-workspace-dns") {
			return d["data"].(map[string]any)
		}
	}
	require.FailNow(t, "workspace-dns ConfigMap not rendered")
	return nil
}

// refused models the Corefile: the decimal pattern in every zone; hex and
// IPv6 only inside the rebind zones.
func refused(name string, decimal, hex, v6 *regexp.Regexp, zones []string) bool {
	name = strings.ToLower(name)
	if !strings.HasSuffix(name, ".") {
		name += "."
	}
	if decimal.MatchString(name) {
		return true
	}
	for _, z := range zones {
		if strings.HasSuffix(name, "."+z+".") || name == z+"." {
			return hex.MatchString(name) || v6.MatchString(name)
		}
	}
	return false
}

func TestSandbox_WorkspaceDNS_RefusesRebindNames(t *testing.T) {
	data := findWorkspaceDNSConfigMap(t, helmTemplate(t, ""))
	decimal := regexp.MustCompile(data["rebind-decimal.regex"].(string))
	hex := regexp.MustCompile(data["rebind-hex.regex"].(string))
	v6 := regexp.MustCompile(data["rebind-v6.regex"].(string))
	corefile := data["Corefile"].(string)
	for _, re := range []string{data["rebind-decimal.regex"].(string), data["rebind-hex.regex"].(string), data["rebind-v6.regex"].(string)} {
		assert.Contains(t, corefile, `match "`+re+`"`, "the Corefile must use the tested pattern verbatim")
	}
	assert.Contains(t, corefile, "rcode REFUSED")
	assert.Contains(t, corefile, "forward . /etc/resolv.conf")
	assert.Contains(t, corefile, "template ANY ANY "+strings.Join(defaultRebindZones, " ")+" {",
		"the default render refuses hex/IPv6 spellings in every shipped wildcard-DNS zone")

	// The name cases run against a render whose rebind zones are
	// synthetic (reserved .invalid TLD): no real wildcard-DNS name may
	// appear in a test (pkg/repolint rebind_names.go, thread 149). The
	// patterns and the zone template are the same code path for any zone
	// list, and the default list is pinned just above.
	zones := []string{"rebind.invalid", "rbndr.invalid"}
	synth := findWorkspaceDNSConfigMap(t, helmTemplate(t, "workspaceDNS:\n  rebindZones: [rebind.invalid, rbndr.invalid]\n"))
	// The address patterns do not depend on the zone list: the synthetic
	// render's patterns are the shipped ones.
	assert.Equal(t, decimal.String(), synth["rebind-decimal.regex"].(string))
	assert.Equal(t, hex.String(), synth["rebind-hex.regex"].(string))
	assert.Equal(t, v6.String(), synth["rebind-v6.regex"].(string))
	assert.Contains(t, synth["Corefile"].(string), "template ANY ANY "+strings.Join(zones, " ")+" {")

	for _, name := range []string{
		"169.254.169.254.rebind.invalid", // the GuardDuty finding's shape
		"169-254-169-254.rebind.invalid",
		"app.169.254.169.254.rebind.invalid",
		"a9fea9fe.rebind.invalid",
		"7f000001.c0a80001.rbndr.invalid",
		"10.0.0.1.rebind.invalid",
		"x-10-42-9-220.rebind.invalid",
		"192.168.1.1.rebind.invalid",
		"172.16.0.1.rbndr.invalid",
		"172-31-255-254.rebind.invalid",
		"100.64.0.1.rebind.invalid",
		"fd00-ec2--254.rebind.invalid",
		"fe80--1.rebind.invalid",
		"make-169.254.169.254-rebind-1.1.1.1-rr.rbndr.invalid",
		"169.254.169.254.attacker.example", // any zone, decimal spelling
		"10-0-0-1.evil.test",
		"C0A80101.REBIND.INVALID", // case-insensitive
	} {
		assert.True(t, refused(name, decimal, hex, v6, zones), "%q must be REFUSED", name)
	}
	for _, name := range []string{
		"github.com", "registry.npmjs.org", "pypi.org", "api.anthropic.com",
		"bedrock-runtime.us-west-2.amazonaws.com", "manhwahub.to",
		"203-0-113-5.rebind.invalid", // public address in a rebind zone stays usable
		"127.0.0.1.rebind.invalid",   // loopback reaches only the pod itself
		"test-release-llmsafespaces-api.test-ns.svc.cluster.local",
		"ubuntu-10-04.example.com",  // not four octets
		"v10-1-2-3.cdn.example",     // no separator before 10
		"172.32.0.1.rebind.invalid", // outside 172.16/12
		"a9fea9fe.example.com",      // hex outside rebind zones
		"deadbeef.cloudfront.net",
	} {
		assert.False(t, refused(name, decimal, hex, v6, zones), "%q must resolve", name)
	}
}

// defaultRebindZones is the shipped workspaceDNS.rebindZones (zones, not
// names: a bare zone is not a lookup target).
var defaultRebindZones = []string{"nip.io", "sslip.io", "xip.io", "traefik.me", "local.gd", "1u.ms", "rbndr.us", "rebind.it", "rebind.network"}

func TestSandbox_WorkspaceDNS_ExtraBlockedZones(t *testing.T) {
	data := findWorkspaceDNSConfigMap(t, helmTemplate(t, "workspaceDNS:\n  extraBlockedZones: [bad.example, worse.example]\n"))
	assert.Contains(t, data["Corefile"].(string), "template ANY ANY bad.example worse.example {\n        rcode REFUSED\n    }")
}

func TestSandbox_WorkspaceDNS_ResolverPolicyAndHardening(t *testing.T) {
	docs := helmTemplate(t, "")
	var np map[string]any
	for _, p := range findByKind(docs, "NetworkPolicy") {
		if strings.HasSuffix(metaName(p), "-workspace-dns") {
			np = p
		}
	}
	require.NotNil(t, np, "the resolver has its own NetworkPolicy")
	raw := stringify(np["spec"])
	assert.Contains(t, raw, `"component":"workspace"`, "ingress from workspace pods")
	assert.Contains(t, raw, `"k8s-app":"kube-dns"`, "egress only to the cluster DNS")

	var dep map[string]any
	for _, d := range findByKind(docs, "Deployment") {
		if strings.HasSuffix(metaName(d), "-workspace-dns") {
			dep = d
		}
	}
	require.NotNil(t, dep)
	draw := stringify(dep)
	assert.Contains(t, draw, "registry.k8s.io/coredns/coredns:v1.14.6@sha256:")
	assert.Contains(t, draw, `"runAsNonRoot":true`)
	assert.Contains(t, draw, `"readOnlyRootFilesystem":true`)
	assert.Contains(t, draw, `"automountServiceAccountToken":false`)
	// The image's /coredns has file capability cap_net_bind_service=+ep:
	// dropping it from the bounding set makes execve fail (crashloop).
	assert.Contains(t, draw, `"add":["NET_BIND_SERVICE"]`)
	assert.Contains(t, draw, `"drop":["ALL"]`)
	assert.NotContains(t, draw, "net.ipv4.ip_unprivileged_port_start")
}

// stringify renders v as compact JSON for substring assertions.
func stringify(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
