// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// webhook_url_test.go — the write-time half of #2152's SSRF finding
// (born red): the tenant-configured notifyAskWebhookURL is POSTed
// from the API pod, so an internal destination is refused BEFORE it
// is persisted — the schema pattern only checks shape, it cannot see
// address ranges. The delivery-time half (per-pass re-validation +
// hostname resolution) is pinned in api/internal/app.

// The static guard's table: every internal class the review named
// (loopback, loopback aliases, link-local — the cloud-metadata
// oracle, RFC-1918, IPv6 loopback/link-local/ULA, carrier-NAT,
// unspecified, cluster-internal names) is refused; public
// destinations and the channel-off empty string pass.
func TestValidateAskWebhookURL(t *testing.T) {
	refused := []string{
		// loopback + aliases
		"http://127.0.0.1/hook",
		"http://127.1.2.3/hook",
		"https://localhost/hook",
		"http://svc.localhost/hook",
		"http://LOCALHOST/hook",
		// link-local: the cloud-metadata status-code oracle
		"http://169.254.169.254/latest/meta-data",
		"http://169.254.0.9/hook",
		// RFC-1918
		"http://10.0.0.5/hook",
		"http://172.16.0.1/hook",
		"http://172.31.255.254/hook",
		"http://192.168.1.10/hook",
		// carrier-NAT shared + unspecified
		"http://100.64.0.1/hook",
		"http://0.0.0.0/hook",
		// IPv6 loopback / link-local / ULA / unspecified / mapped
		"http://[::1]/hook",
		"http://[fe80::1]/hook",
		"http://[fc00::1]/hook",
		"http://[::]/hook",
		"http://[::ffff:10.0.0.5]/hook",
		// cluster-internal / infra names (no DNS needed)
		"http://kubernetes.default.svc/hook",
		"http://kubernetes.default/hook",
		"http://kubernetes/hook",
		"http://api.internal/hook",
		"http://metadata.google.internal/computeMetadata/v1",
		"http://printer.local/hook",
		"http://svc.cluster.local/hook",
		"http://db.namespace.svc.cluster.local/hook",
		// non-http(s) schemes the pattern alone would let shape past
		"gopher://127.0.0.1/hook",
		"file:///etc/passwd",
	}
	for _, raw := range refused {
		err := ValidateAskWebhookURL(raw)
		require.Error(t, err, "internal/invalid target %q must be refused", raw)
		assert.Contains(t, err.Error(), "not allowed",
			"the refusal names its class: %q", raw)
	}

	allowed := []string{
		"",                             // channel off — no destination, no surface
		"http://93.184.216.34/hook",    // public literal (no DNS)
		"https://93.184.216.34/hook",   // https literal
		"https://example.com/hook",     // public hostname (static check only — resolution is delivery-time)
		"http://example.com:8080/hook", // any port on a public host
		"https://hooks.example.com/ask",
	}
	for _, raw := range allowed {
		assert.NoError(t, ValidateAskWebhookURL(raw), "public target %q must pass the static guard", raw)
	}
}

// IsInternalIP is one source of truth for both guards: the ranges the
// write-time check compares are the ranges the delivery-time
// resolution check compares (no drift between the surfaces).
func TestIsInternalIP(t *testing.T) {
	for _, s := range []string{
		"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "fc00::1",
		"10.0.0.1", "172.16.0.1", "192.168.0.1", "100.64.0.1", "0.0.0.0",
	} {
		assert.True(t, IsInternalIP(parseIPOrNil(s)), "%s is internal", s)
	}
	for _, s := range []string{
		"93.184.216.34", "8.8.8.8", "2606:2800:220:1:248:1893:25c8:1946",
	} {
		assert.False(t, IsInternalIP(parseIPOrNil(s)), "%s is public", s)
	}
	assert.False(t, IsInternalIP(nil), "nil is not internal (not a target)")
}

func parseIPOrNil(s string) net.IP {
	return net.ParseIP(s)
}

// The WRITE-TIME pin: the settings schema's ^https?:// pattern admits
// any host, so Validate() additionally refuses an internal destination
// for notifyAskWebhookURL — a tenant cannot persist a webhook aimed at
// the API pod's own network.
func TestValidate_AskWebhookURLWriteTimeRefusesInternal(t *testing.T) {
	def := SettingDef{Key: "notifyAskWebhookURL", Type: TypeString, Pattern: `^https?://[^\s]+$|^$`}
	for _, raw := range []string{
		"http://10.0.0.5/hook",
		"https://localhost/hook",
		"http://169.254.169.254/hook",
		"http://kubernetes.default.svc/hook",
		"http://[::1]/hook",
	} {
		err := Validate(def, raw)
		require.Error(t, err, "write refuses the internal destination %q", raw)
		assert.True(t, strings.Contains(err.Error(), "notifyAskWebhookURL") && strings.Contains(err.Error(), "SSRF"),
			"the rejection names the key and the class: %v", err)
	}
	assert.NoError(t, Validate(def, "https://example.com/hook"), "public destinations persist")
	assert.NoError(t, Validate(def, ""), "the channel-off empty value persists")
	// The guard is key-scoped: other string settings never hit it.
	other := SettingDef{Key: "some.other.string", Type: TypeString}
	assert.NoError(t, Validate(other, "http://10.0.0.5/hook"), "unrelated keys keep the pattern-only contract")
}

// The write-path pin: UserService.Set is the canonical settings-write
// seam (the handler's PUT path lands here) — an internal webhook URL
// is refused end-to-end, never persisted.
func TestUserService_Set_AskWebhookURLInternalRefused(t *testing.T) {
	svc := NewUserService(newMockUserStore(), &mockLogger{})
	ctx := context.Background()

	err := svc.Set(ctx, "user-1", "notifyAskWebhookURL", "http://192.168.0.9/hook")
	require.Error(t, err, "the internal destination is refused at write time")
	assert.Contains(t, err.Error(), "SSRF")

	// Refused means not persisted: the read falls back to the default.
	got, err := svc.GetString(ctx, "user-1", "notifyAskWebhookURL")
	require.NoError(t, err)
	assert.Equal(t, "", got, "no internal URL ever lands in the store")

	require.NoError(t, svc.Set(ctx, "user-1", "notifyAskWebhookURL", "https://example.com/hook"))
	got, err = svc.GetString(ctx, "user-1", "notifyAskWebhookURL")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/hook", got, "public destinations persist")
}
