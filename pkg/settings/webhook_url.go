// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

// webhook_url.go — #2152's SSRF finding (the ask-notification outbox
// review, round 1): the tenant-configured notifyAskWebhookURL is
// POSTed from the API pod, so it must never be aimable at the
// internal network — the same posture the workspace-tier RFC1918
// egress filter keeps for tenant-triggered traffic. This file owns
// the SHARED destination guard so every surface that reads the
// setting enforces the identical rule:
//
//   - settings-WRITE time: Validate() rejects an internal destination
//     before the value is persisted (the schema's ^https?:// pattern
//     admits any host — the regex cannot see address ranges).
//   - delivery time (the ask-notify worker): the worker re-validates
//     every pass — the setting is re-read per pass, and a value that
//     slipped past an older write-time check (or a DNS name whose
//     resolution changed) is refused at the per-pass enforcement
//     point. The worker additionally resolves hostnames and refuses
//     names that ANSWER internally (rebinding posture).
//
// The static guard is offline by construction (no DNS): it refuses
// what a URL literally says — non-http(s) schemes, IP literals in the
// internal ranges, loopback aliases, and cluster-internal names. The
// resolution check lives with the worker (api/internal/app) because
// it is networked and per-pass.

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// ValidateAskWebhookURL is the static (offline) destination guard for
// the ask-notify webhook URL. The empty string is the channel-off
// state and is valid by definition (no destination, no SSRF surface).
// A non-empty URL must parse, carry an http/https scheme, and name a
// non-internal destination: IP literals outside the internal ranges,
// or hostnames that are neither loopback aliases nor
// cluster-internal names. Hostname→IP resolution is the delivery
// worker's per-pass leg (see ask_notify_worker.go).
func ValidateAskWebhookURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		return fmt.Errorf("not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme %q is not allowed (must be http or https)", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("URL has no host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsInternalIP(ip) {
			return fmt.Errorf("host %q is a private/internal address: SSRF not allowed", host)
		}
		return nil
	}
	if isInternalHostname(host) {
		return fmt.Errorf("hostname %q is a loopback/cluster-internal name: SSRF not allowed", host)
	}
	return nil
}

// isInternalHostname refuses the names that resolve inside the
// cluster or the node by construction, without DNS: the loopback
// aliases (localhost and its subdomains), the multicast/local
// namespaces (.local — mDNS), the infrastructure convention
// (.internal — cloud metadata services ride it, e.g.
// metadata.google.internal), and the Kubernetes in-cluster DNS space
// (.svc, .cluster.local, and the apiserver's short names).
func isInternalHostname(host string) bool {
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	if lower == "kubernetes" || lower == "kubernetes.default" {
		return true
	}
	for _, suffix := range []string{
		".local",
		".internal",
		".svc",
		".cluster.local",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// IsInternalIP reports whether ip is in an address range the API pod
// must never be turned against by a tenant-configured webhook:
// loopback, link-local (the cloud-metadata range 169.254.0.0/16 rides
// it), unspecified, RFC-1918, IPv6 ULA/link-local/loopback, and
// carrier-grade NAT shared space. Exported so the delivery worker's
// per-pass resolution check compares against the identical ranges the
// write-time guard uses (one source of truth, no drift).
func IsInternalIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4 // normalize IPv4-mapped IPv6 so the v4 ranges match
	}
	for _, cidr := range []string{
		"0.0.0.0/8",      // unspecified (0.0.0.0 dials localhost on Linux)
		"127.0.0.0/8",    // loopback
		"169.254.0.0/16", // link-local + cloud metadata (169.254.169.254)
		"10.0.0.0/8",     // RFC-1918
		"172.16.0.0/12",  // RFC-1918
		"192.168.0.0/16", // RFC-1918
		"100.64.0.0/10",  // shared address space (carrier NAT)
		"::/128",         // IPv6 unspecified
		"::1/128",        // IPv6 loopback
		"fe80::/10",      // IPv6 link-local
		"fc00::/7",       // IPv6 ULA
	} {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			continue
		}
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
