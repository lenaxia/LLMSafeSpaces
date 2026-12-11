// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_pi_identity_test.go — #2258's pins: the pi parity of the origin
// plugin's caller-identity stamp. The header arrives from pi's MCP
// client (its ${PI_SESSION_ID} env expansion, per session, on every
// tools/call); the choke point stamps it onto the stamp-set tools'
// arguments with the plugin's own discipline — unconditional
// overwrite, stamp set only. Born-red: remove the
// injectPiCallerSession call (or the entry header) and every
// identity-dependent tool from a pi session refuses with the
// degraded-pod error again — the exact state #2258 filed.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// callMCPEnvelopeWithHeader drives one tools/call carrying the #2258
// pi caller-identity header (the shape pi's MCP client sends when the
// platform entry's ${PI_SESSION_ID} expands non-empty).
func callMCPEnvelopeWithHeader(t *testing.T, password, tool string, args map[string]any, headerSession string) map[string]any {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": tool, "arguments": args})
	require.NoError(t, err)
	req := mcpRequest{JSONRPC: "2.0", ID: 42, Method: "tools/call", Params: params}
	body, err := json.Marshal(req)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	if headerSession != "" {
		r.Header.Set(piCallerSessionHeader, headerSession)
	}
	mcpHandler(password)(w, r)

	require.Equal(t, http.StatusOK, w.Code, "application-level JSON-RPC errors ride 200")
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Result, "expected a result envelope, got error: %v", resp.Error)
	result, ok := resp.Result.(map[string]any)
	require.True(t, ok, "result must be a JSON object")
	return result
}

// TestPiCallerIdentityHeader_SendMessageDelivers: send_message from a
// pi session (the header is the ONLY identity source — no
// lsp_injected_session in the args, exactly the pi wire shape)
// delivers with the header's session as the injected origin. Born-red
// against the pre-#2258 refusal ("no origin … degraded pod").
func TestPiCallerIdentityHeader_SendMessageDelivers(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	origin := f.newSession("pi-origin")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("pi-caller-send", target)

	result := callMCPEnvelopeWithHeader(t, mcpTestPassword, "send_message", map[string]any{
		"session_id": "pi-caller-send",
		"message":    "hello from pi",
	}, origin)
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	assert.NotContains(t, blocks[0], "Error:", "the pi caller identity must deliver: %s", blocks[0])
	assert.Contains(t, blocks[0], `"origin_mode":"injected"`,
		"the header's session is the injected origin — the plugin's own attestation mode")
}

// TestPiCallerIdentityHeader_OverwritesModelSuppliedStamp: the
// platform namespace is UNCONDITIONALLY the harness's — a
// model-supplied lsp_injected_session copy can never survive the
// header (the plugin's #1849 rule, verbatim). The delivered origin is
// the header's session, never the forged arg.
func TestPiCallerIdentityHeader_OverwritesModelSuppliedStamp(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	origin := f.newSession("real-origin")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("pi-caller-forged", target)

	result := callMCPEnvelopeWithHeader(t, mcpTestPassword, "send_message", map[string]any{
		"session_id":           "pi-caller-forged",
		"message":              "hello",
		"lsp_injected_session": "forged-by-model",
	}, origin)
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	assert.NotContains(t, blocks[0], "Error:", "the overwrite must not fail the call: %s", blocks[0])
	assert.Contains(t, blocks[0], `"origin_mode":"injected"`)
	assert.NotContains(t, blocks[0], "forged-by-model",
		"a model-supplied platform-namespace copy must never survive the header's stamp")
}

// TestPiCallerIdentityHeader_AbsentStillRefuses: no header, no arg
// stamp — the degraded-pod refusal stands (pi pods without the
// entry-side wiring, unknown clients). The #1849 posture is not
// loosened by the parity channel.
func TestPiCallerIdentityHeader_AbsentStillRefuses(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("pi-caller-none", target)

	result := callMCPEnvelopeWithHeader(t, mcpTestPassword, "send_message", map[string]any{
		"session_id": "pi-caller-none",
		"message":    "hello",
	}, "")
	isErr, _ := result["isError"].(bool)
	require.True(t, isErr, "no identity source must refuse")
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	assert.Contains(t, blocks[0], "no origin")
	assert.Contains(t, blocks[0], "degraded pod")
}

// TestPiCallerIdentityHeader_SubscribeRegisters: subscribe_session —
// the other #2258-filed tool — registers the watch edge with the
// header's session as the caller (the pre-fix state: "no caller
// identity").
func TestPiCallerIdentityHeader_SubscribeRegisters(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("worker")
	watcher := f.newSession("pi-watcher")
	withAgentServer(t, f.handler(t))
	_, store := withSubscriptionNotifier(t)

	result := callMCPEnvelopeWithHeader(t, mcpTestPassword, "subscribe_session", map[string]any{
		"sessionId": target,
	}, watcher)
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	assert.NotContains(t, blocks[0], "Error:", "the pi watcher must register: %s", blocks[0])
	assert.Equal(t, 1, store.subscriberCount(target),
		"the header's session is the registered subscriber")
}

// TestPiCallerIdentityHeader_NonStampSetToolUntouched: the stamp is
// the plugin's own discipline — stamp-set tools ONLY. A call to a
// tool outside the set with the header present must not gain the
// platform-namespace key (the strict-args lane treats a stamp key on
// non-stamp-set tools as a model emission; the server-side stamp must
// never manufacture one).
func TestPiCallerIdentityHeader_NonStampSetToolUntouched(t *testing.T) {
	// session_read is NOT in boardStampSetTools (the plugin never
	// stamps it) — drive the injection directly for the guard.
	args := map[string]any{"session_id": "some-session"}
	r := httptest.NewRequest(http.MethodPost, "/v1/mcp", nil)
	r.Header.Set(piCallerSessionHeader, "pi-caller")
	got := injectPiCallerSession(r, "session_read", args)
	assert.NotContains(t, got, "lsp_injected_session",
		"tools outside the stamp set are never stamped (plugin parity)")

	// The stamp-set tool with the same header IS stamped.
	got = injectPiCallerSession(r, "send_message", args)
	assert.Equal(t, "pi-caller", got["lsp_injected_session"])

	// No header: nothing is stamped, map untouched (nil stays nil).
	assert.Nil(t, injectPiCallerSession(httptest.NewRequest(http.MethodPost, "/v1/mcp", nil), "send_message", nil))
	blank := httptest.NewRequest(http.MethodPost, "/v1/mcp", nil)
	blank.Header.Set(piCallerSessionHeader, "   ")
	args2 := map[string]any{"k": "v"}
	assert.Equal(t, args2, injectPiCallerSession(blank, "send_message", args2))
}

// TestPiPlatformEntryWithCallerIdentity: the pi entry construction
// gains the ${PI_SESSION_ID} header while the SHARED
// platformAgentMCPServerEntry stays untouched (opencode pods keep the
// origin plugin as their channel — the header is pi-specific wiring).
func TestPiPlatformEntryWithCallerIdentity(t *testing.T) {
	shared, ok := platformAgentMCPServerEntry("pw")
	require.True(t, ok)
	assert.NotContains(t, shared.Headers, piCallerSessionHeader,
		"the shared entry is never stamped — opencode's channel is the plugin")

	piEntry := piPlatformEntryWithCallerIdentity(shared)
	assert.Equal(t, "${PI_SESSION_ID}", piEntry.Headers[piCallerSessionHeader],
		"the pi entry carries the literal expansion token pi resolves per child")
	assert.Equal(t, shared.Headers["Authorization"], piEntry.Headers["Authorization"],
		"the existing auth header is preserved")
	// The helper must not mutate the caller's entry (both pi entry
	// sites construct from the shared one).
	assert.NotContains(t, shared.Headers, piCallerSessionHeader)

	// A header-less entry (degraded) gains only the identity header.
	bare := agent.MCPServerEntry{Name: "x", Transport: "http", URL: "http://u"}
	got := piPlatformEntryWithCallerIdentity(bare)
	require.NotNil(t, got.Headers)
	assert.Equal(t, "${PI_SESSION_ID}", got.Headers[piCallerSessionHeader])
}
