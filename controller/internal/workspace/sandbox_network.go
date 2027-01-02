// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Workspace network sandbox (tsk-mild-uniform-reviews, GuardDuty P0
// 2027-01). Prod ran with no workspace egress policy for days: the chart's
// NetworkPolicy was disabled in favor of a CiliumNetworkPolicy that had
// been deleted, and nothing noticed. Two controller-side pieces:
//
//   - the gate: before creating a workspace pod the controller checks the
//     sandbox policies the chart declares (--required-sandbox-policies:
//     the default-deny ingress and egress NetworkPolicies, the Cilium
//     internal deny, any declared replacement) exist in the workspace
//     namespace, and that the workspace DNS resolver Service has a
//     ClusterIP. If one is missing the pod is NOT created: the workspace
//     stays in Creating with a PodBuildFailed condition naming what is
//     missing, and the reconcile retries every sandboxGateRequeue, so it
//     self-heals once the policy is applied.
//   - DNS: workspace pods resolve through the workspace DNS resolver
//     (helm/templates/workspace-dns.yaml), which refuses DNS-rebind names.
//     dnsPolicy None + the resolver's ClusterIP + the ClusterFirst search
//     path.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// sandboxGateRequeue is how often a workspace held by the sandbox gate
// re-checks.
const sandboxGateRequeue = 30 * time.Second

const (
	sandboxKindNetworkPolicy       = "NetworkPolicy"
	sandboxKindCiliumNetworkPolicy = "CiliumNetworkPolicy"
)

var ciliumNetworkPolicyGVK = schema.GroupVersionKind{Group: "cilium.io", Version: "v2", Kind: sandboxKindCiliumNetworkPolicy}

// SandboxPolicyRef names a policy that must exist in the workspace
// namespace before a workspace pod is created.
type SandboxPolicyRef struct {
	Kind string
	Name string
}

func (p SandboxPolicyRef) String() string { return p.Kind + "/" + p.Name }

// SandboxNetworkConfig is the controller side of the workspace network
// sandbox. The zero value disables both the gate and the DNS override
// (pods keep the cluster DNS and are created unconditionally).
type SandboxNetworkConfig struct {
	// RequiredPolicies must all exist in the workspace namespace before a
	// workspace pod is created.
	RequiredPolicies []SandboxPolicyRef
	// DNSServiceNamespace/DNSServiceName locate the workspace DNS resolver
	// Service. Empty name = workspace pods use the cluster DNS.
	DNSServiceNamespace string
	DNSServiceName      string
	// ClusterDomain builds the pod search path (default cluster.local).
	ClusterDomain string
	// DNSPodSelector selects the resolver pods: the DNS peer of the
	// per-workspace egress NetworkPolicy (network_policy.go).
	DNSPodSelector map[string]string
	// ClusterDNSOpen keeps DNS to kube-dns in the per-workspace egress
	// NetworkPolicy (no resolver, or the chart's legacyClusterDNSEgress
	// rollout lever).
	ClusterDNSOpen bool
}

// ParseSandboxPolicyRefs parses --required-sandbox-policies: a comma list
// of Kind/name, Kind one of NetworkPolicy, CiliumNetworkPolicy.
func ParseSandboxPolicyRefs(s string) ([]SandboxPolicyRef, error) {
	var out []SandboxPolicyRef
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		kind, name, ok := strings.Cut(item, "/")
		if !ok || name == "" {
			return nil, fmt.Errorf("sandbox policy %q: want Kind/name", item)
		}
		if kind != sandboxKindNetworkPolicy && kind != sandboxKindCiliumNetworkPolicy {
			return nil, fmt.Errorf("sandbox policy %q: kind must be %s or %s", item, sandboxKindNetworkPolicy, sandboxKindCiliumNetworkPolicy)
		}
		out = append(out, SandboxPolicyRef{Kind: kind, Name: name})
	}
	return out, nil
}

// ParseLabelsFlag parses k=v,k=v.
func ParseLabelsFlag(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		k, v, ok := strings.Cut(item, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("label %q: want key=value", item)
		}
		out[k] = v
	}
	return out, nil
}

// ParseNamespacedName parses namespace/name; empty input is ("", "").
func ParseNamespacedName(s string) (string, string, error) {
	if s == "" {
		return "", "", nil
	}
	ns, name, ok := strings.Cut(s, "/")
	if !ok || ns == "" || name == "" {
		return "", "", fmt.Errorf("%q: want namespace/name", s)
	}
	return ns, name, nil
}

// sandboxNotReadyError: the pod must not be created yet (a sandbox policy
// or the DNS resolver is missing). Retried, unlike podBuildConfigError.
type sandboxNotReadyError struct{ missing []string }

func (e *sandboxNotReadyError) Error() string {
	return "workspace network sandbox not in place, pod not created: missing " + strings.Join(e.missing, ", ") +
		" (apply the chart's network policies / workspace DNS resolver; retried every " + sandboxGateRequeue.String() + ")"
}

func (r *WorkspaceReconciler) sandboxReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// sandboxNetworkGate checks the sandbox is in place for ws. It returns the
// workspace DNS nameserver IP ("" when no resolver is configured), a
// *sandboxNotReadyError listing what is missing, or a transient read error.
func (r *WorkspaceReconciler) sandboxNetworkGate(ctx context.Context, ws *v1.Workspace) (string, error) {
	cfg := r.SandboxNetwork
	reader := r.sandboxReader()
	var missing []string
	for _, p := range cfg.RequiredPolicies {
		var obj client.Object
		switch p.Kind {
		case sandboxKindCiliumNetworkPolicy:
			u := &unstructured.Unstructured{}
			u.SetGroupVersionKind(ciliumNetworkPolicyGVK)
			obj = u
		default:
			obj = &networkingv1.NetworkPolicy{}
		}
		err := reader.Get(ctx, client.ObjectKey{Namespace: ws.Namespace, Name: p.Name}, obj)
		switch {
		case err == nil:
		case apierrors.IsNotFound(err), meta.IsNoMatchError(err):
			missing = append(missing, p.String())
		default:
			return "", fmt.Errorf("checking sandbox policy %s: %w", p, err)
		}
	}
	nameserver := ""
	if cfg.DNSServiceName != "" {
		svc := &corev1.Service{}
		err := reader.Get(ctx, client.ObjectKey{Namespace: cfg.DNSServiceNamespace, Name: cfg.DNSServiceName}, svc)
		switch {
		case err == nil:
			if ip := svc.Spec.ClusterIP; ip != "" && ip != corev1.ClusterIPNone {
				nameserver = ip
			} else {
				missing = append(missing, "Service/"+cfg.DNSServiceName+" (no ClusterIP)")
			}
		case apierrors.IsNotFound(err):
			missing = append(missing, "Service/"+cfg.DNSServiceName)
		default:
			return "", fmt.Errorf("reading workspace DNS Service: %w", err)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return "", &sandboxNotReadyError{missing: missing}
	}
	return nameserver, nil
}

// applyWorkspaceDNSConfig points the pod at the workspace DNS resolver with
// the same search path and ndots ClusterFirst would give it. No-op for an
// empty nameserver.
func applyWorkspaceDNSConfig(spec *corev1.PodSpec, nameserver, namespace, clusterDomain string) {
	if nameserver == "" {
		return
	}
	if clusterDomain == "" {
		clusterDomain = "cluster.local"
	}
	ndots := "5"
	spec.DNSPolicy = corev1.DNSNone
	spec.DNSConfig = &corev1.PodDNSConfig{
		Nameservers: []string{nameserver},
		Searches: []string{
			namespace + ".svc." + clusterDomain,
			"svc." + clusterDomain,
			clusterDomain,
		},
		Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: &ndots}},
	}
}
