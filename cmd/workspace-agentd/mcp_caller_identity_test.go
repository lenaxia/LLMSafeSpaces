// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// mcp_caller_identity_test.go — #2258 pins for the harness-neutral
// caller-identity seam at the MCP choke point. Two layers:
//
//   - UNIT: injectCallerSession / callerSessionDerived against the
//     fake agent (the derivation itself is harness-neutral — the seam
//     client answers either leg; the pi leg's end-to-end pins live in
//     mcp_session_mesh_pi_test.go).
//   - FULL CHAIN: the REAL mcpHandler HTTP surface with the
//     connection-scoped header — send_message's return address and
//     subscribe_session's subscriber edge both resolve through the
//     stamp (issue #2258's two broken surfaces), and the opencode
//     shape (args-carried lsp_injected_session, NO header) stays
//     byte-identical.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resetCallerSessionCache clears the derivation cache between pins
// (the cache is process-wide; a stale entry from an earlier test would
// mask the derivation the pin drives).
func resetCallerSessionCache() {
	callerSessionCache.mu.Lock()
	defer callerSessionCache.mu.Unlock()
	callerSessionCache.byVal = map[string]callerSessionDerivation{}
}

// callMCPEnvelopeWithHeader drives one tools/call through the REAL
// mcpHandler carrying the connection-scoped caller-identity header —
// the shape a pi child's MCP client sends on every JSON-RPC request.
func callMCPEnvelopeWithHeader(t *testing.T, password, tool string, args map[string]any, headerVal string) map[string]any {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": tool, "arguments": args})
	require.NoError(t, err)
	req := mcpRequest{JSONRPC: "2.0", ID: 43, Method: "tools/call", Params: params}
	body, err := json.Marshal(req)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/mcp", newBodyReader(body))
	r.Header.Set("Authorization", "Basic "+basicAuth(password))
	if headerVal != "" {
		r.Header.Set(mcpCallerSessionHeader, headerVal)
	}
	mcpHandler(password)(w, r)

	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result, ok := resp.Result.(map[string]any)
	require.True(t, ok, "result must be an object, got %T", resp.Result)
	return result
}

// --- unit: the derivation + the stamp -------------------------------

// TestInjectCallerSession_VerifiedSessionStamps: a live session id in
// the header lands in the args under lsp_injected_session — the one
// key every identity consumer reads.
func TestInjectCallerSession_VerifiedSessionStamps(t *testing.T) {
	resetCallerSessionCache()
	f := newFakeAgent()
	caller := f.newSession("pi caller")
	withAgentServer(t, f.handler(t))

	args := map[string]any{"session_id": "ses_target", "message": "hi"}
	injectCallerSession(context.Background(), mcpTestPassword, caller, "send_message", args)
	assert.Equal(t, caller, args["lsp_injected_session"], "the verified session id must be stamped")
}

// TestInjectCallerSession_NoHeaderLeavesArgsUntouched: the opencode leg
// sends no header — the argument map must stay BYTE-IDENTICAL (the
// plugin's own stamp, when present, already sits in the args and is
// never disturbed by the choke point).
func TestInjectCallerSession_NoHeaderLeavesArgsUntouched(t *testing.T) {
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))

	for _, tool := range []string{"send_message", "subscribe_session", "session_metadata", "board_update_story"} {
		args := map[string]any{"sessionId": "ses_1"}
		injectCallerSession(context.Background(), mcpTestPassword, "", tool, args)
		assert.Equal(t, map[string]any{"sessionId": "ses_1"}, args, "no header = no touch (%s)", tool)
	}
	// The plugin-shaped path: an args-carried stamp with NO header is
	// the opencode shape — it stays exactly as the plugin wrote it.
	stamped := map[string]any{"lsp_injected_session": "ses_plugin"}
	injectCallerSession(context.Background(), mcpTestPassword, "", "send_message", stamped)
	assert.Equal(t, "ses_plugin", stamped["lsp_injected_session"])
}

// TestInjectCallerSession_ModelCopyNeverSurvivesHeader: on a
// header-bearing connection the derivation is the ONLY identity source
// — a verified derivation OVERWRITES any model-supplied copy (the
// plugin's unconditional-overwrite posture), and a value that fails
// derivation STRIPS the copy rather than letting an unattested origin
// ride the args as "injected".
func TestInjectCallerSession_ModelCopyNeverSurvivesHeader(t *testing.T) {
	resetCallerSessionCache()
	f := newFakeAgent()
	caller := f.newSession("real caller")
	_ = f.newSession("target")
	withAgentServer(t, f.handler(t))

	// Verified header value: the model's decoy copy loses.
	args := map[string]any{"lsp_injected_session": "ses_decoy"}
	injectCallerSession(context.Background(), mcpTestPassword, caller, "send_message", args)
	assert.Equal(t, caller, args["lsp_injected_session"], "the platform derivation overwrites the model copy")

	// Unknown header value: the model's copy is stripped, nothing is
	// stamped — the #1849 refusal fires downstream instead of a
	// smuggled self-declared origin.
	args = map[string]any{"lsp_injected_session": "ses_decoy"}
	injectCallerSession(context.Background(), mcpTestPassword, "ses_nobody", "send_message", args)
	_, present := args["lsp_injected_session"]
	assert.False(t, present, "an unverified header value must strip the model-emitted copy")
}

// TestInjectCallerSession_UnknownOrMalformedNeverStamps: values that
// are not live session ids — an unknown id, the unattributed
// placeholder, whitespace junk, JSON-fragment junk — stamp nothing and
// cost no wire probe (the format guard precedes the round trip).
func TestInjectCallerSession_UnknownOrMalformedNeverStamps(t *testing.T) {
	resetCallerSessionCache()
	f := newFakeAgent()
	f.newSession("live one")
	probes := 0
	inner := f.handler(t)
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/session/") &&
			!strings.Contains(strings.TrimPrefix(r.URL.Path, "/session/"), "/") {
			probes++
		}
		inner(w, r)
	})

	for _, v := range []string{
		piCallerSessionUnattributed, // the supervisor's non-session placeholder
		"unattributed.control",
		`ses_x"},{"junk":true}`,
		"  spaced out  ",
		"tab\tid",
	} {
		args := map[string]any{}
		injectCallerSession(context.Background(), mcpTestPassword, v, "send_message", args)
		assert.Nil(t, args["lsp_injected_session"], "value %q must never stamp", v)
		assert.Zero(t, probes, "malformed values must be format-guarded before any probe")
	}

	// The unknown-but-well-formed id DOES probe (the by-ID verdict is
	// the only honest answer) and stamps nothing on the miss.
	args := map[string]any{}
	injectCallerSession(context.Background(), mcpTestPassword, "ses_unknown", "send_message", args)
	assert.Nil(t, args["lsp_injected_session"])
	assert.Equal(t, 1, probes, "the well-formed unknown id probes exactly once")
}

// TestInjectCallerSession_StampSetParity: only the plugin's
// INJECTED_SESSION_TOOLS get the stamp — a non-stamp-set tool (and an
// ALIAS-named board call, which the plugin never stamps either) is
// untouched even with a verified header value.
func TestInjectCallerSession_StampSetParity(t *testing.T) {
	resetCallerSessionCache()
	f := newFakeAgent()
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))

	for _, tool := range []string{"session_list", "session_read", "get_datetime", "board_read"} {
		args := map[string]any{}
		injectCallerSession(context.Background(), mcpTestPassword, caller, tool, args)
		assert.Nil(t, args["lsp_injected_session"], "%s is outside the stamp set", tool)
	}
	// The pre-rename alias spelling: never stamped (the plugin's set
	// carries canonical names only — board_story_alias.go's window).
	args := map[string]any{}
	injectCallerSession(context.Background(), mcpTestPassword, caller, "board_update_task", args)
	assert.Nil(t, args["lsp_injected_session"], "alias-named calls are never stamped")
}

// TestInjectCallerSession_DerivationCacheTTL: one derived id answers
// within the TTL without a second probe, and re-probes once it lapses.
func TestInjectCallerSession_DerivationCacheTTL(t *testing.T) {
	resetCallerSessionCache()
	callerSessionDerivationTTL = 50 * time.Millisecond
	t.Cleanup(func() { callerSessionDerivationTTL = 30 * time.Second })
	reset := func() { t.Helper(); resetCallerSessionCache() }
	t.Cleanup(reset)

	f := newFakeAgent()
	caller := f.newSession("cached caller")
	probes := 0
	inner := f.handler(t)
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/session/") &&
			!strings.Contains(strings.TrimPrefix(r.URL.Path, "/session/"), "/") {
			probes++
		}
		inner(w, r)
	})

	for i := 0; i < 3; i++ {
		args := map[string]any{}
		injectCallerSession(context.Background(), mcpTestPassword, caller, "send_message", args)
		assert.Equal(t, caller, args["lsp_injected_session"])
	}
	assert.Equal(t, 1, probes, "three calls within the TTL share ONE derivation probe")

	time.Sleep(60 * time.Millisecond) // let the entry lapse
	args := map[string]any{}
	injectCallerSession(context.Background(), mcpTestPassword, caller, "send_message", args)
	assert.Equal(t, caller, args["lsp_injected_session"])
	assert.Equal(t, 2, probes, "a lapsed entry re-probes exactly once")
}

// --- full chain: the two broken surfaces, through the real handler --

// TestMCPHandler_CallerHeader_SendMessageDelivers: #2258's first gap —
// a header-carrying (pi-shaped) connection's send_message delivers
// with the CALLER's return address stamped into the composed message
// (the sentinel's fromSession + mode injected) and the result's origin
// fields, where the pre-fix surface answered 'no origin'.
func TestMCPHandler_CallerHeader_SendMessageDelivers(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("pi-shaped caller")
	target := f.newSession("recipient")
	withAgentServer(t, f.handler(t))
	withPhrases(t, caller, target)

	result := callMCPEnvelopeWithHeader(t, mcpTestPassword, "send_message",
		map[string]any{"session_id": testPhrase(target), "message": "hello from the seam"}, caller)

	isErr, _ := result["isError"].(bool)
	require.False(t, isErr, "send_message must deliver from a header-carrying connection (was: 'no origin')")
	var out map[string]any
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	require.NoError(t, json.Unmarshal([]byte(blocks[0]), &out), "block: %s", blocks[0])
	assert.Equal(t, testPhrase(caller), out["origin"], "the return address is the header-derived caller's phrase")
	assert.Equal(t, "injected", out["origin_mode"])

	f.awaitMsgDone(t, target, 1)
	delivered := fmt.Sprint(f.sentFor(target))
	assert.Contains(t, delivered, `"fromSession":"`+testPhrase(caller)+`"`, "the sentinel carries the caller's return address (its phrase)")
	assert.Contains(t, delivered, `"mode":"injected"`)
	assert.Contains(t, delivered, "hello from the seam")
}

// TestMCPHandler_CallerHeader_SubscribeSessionArmsAndLists: #2258's
// second gap — a header-carrying connection's subscribe_session arms
// the caller→target watch edge (list_subscriptions, on the SAME
// header-derived identity, shows it), where the pre-fix surface
// answered 'no caller identity'.
func TestMCPHandler_CallerHeader_SubscribeSessionArmsAndLists(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("pi-shaped subscriber")
	target := f.newSession("watched worker")
	withAgentServer(t, f.handler(t))
	withSubscriptionNotifier(t)
	withPhrases(t, caller, target)

	sub := callMCPEnvelopeWithHeader(t, mcpTestPassword, "subscribe_session",
		map[string]any{"session_id": testPhrase(target)}, caller)
	isErr, _ := sub["isError"].(bool)
	require.False(t, isErr, "subscribe must arm from a header-carrying connection (was: 'no caller identity')")
	var subOut map[string]any
	blocks := envelopeTextBlocks(t, sub)
	require.NotEmpty(t, blocks)
	require.NoError(t, json.Unmarshal([]byte(blocks[0]), &subOut), "block: %s", blocks[0])
	assert.Equal(t, "subscribed", subOut["status"])
	assert.Equal(t, testPhrase(target), subOut["session_id"])

	// The edge lists under the SAME header-derived identity (no
	// session_id argument: the caller's own outbound edges).
	listed := callMCPEnvelopeWithHeader(t, mcpTestPassword, "list_subscriptions",
		map[string]any{}, caller)
	isErr, _ = listed["isError"].(bool)
	require.False(t, isErr)
	var listOut struct {
		Count         int `json:"count"`
		Subscriptions []struct {
			SessionID string   `json:"session_id"`
			Events    []string `json:"events"`
		} `json:"subscriptions"`
	}
	lblocks := envelopeTextBlocks(t, listed)
	require.NotEmpty(t, lblocks)
	require.NoError(t, json.Unmarshal([]byte(lblocks[0]), &listOut), "block: %s", lblocks[0])
	require.Equal(t, 1, listOut.Count, "the watch edge must be listed")
	require.Equal(t, testPhrase(target), listOut.Subscriptions[0].SessionID)
	assert.Equal(t, []string{"idle", "error"}, listOut.Subscriptions[0].Events)
}

// TestMCPHandler_NoHeader_OpencodePathByteIdentical: the opencode leg
// (no header on the wire) behaves exactly as before the seam — the
// plugin's args-carried stamp still attributes (injected mode, the
// sentinel's fromSession), and its absence still refuses delivery with
// the degraded-pod error. These shapes are pinned green elsewhere
// (TestMCPSendMessage_InjectionWinsOverDeclared,
// TestMCPSendMessage_NoOriginAtAllRefusesDelivery,
// TestSubscribeSession_NoInjectionRefused); this pin holds them through
// the FULL handler with the seam in place.
func TestMCPHandler_NoHeader_OpencodePathByteIdentical(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("opencode caller via plugin")
	target := f.newSession("opencode recipient")
	withAgentServer(t, f.handler(t))
	withPhrases(t, caller, target)

	// The plugin's stamp sits in the args, no header: byte-identical
	// attribution.
	result := callMCPEnvelopeWithHeader(t, mcpTestPassword, "send_message",
		map[string]any{"session_id": testPhrase(target), "message": "via the plugin", "lsp_injected_session": caller}, "")
	isErr, _ := result["isError"].(bool)
	require.False(t, isErr)
	var out map[string]any
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	require.NoError(t, json.Unmarshal([]byte(blocks[0]), &out))
	assert.Equal(t, testPhrase(caller), out["origin"])
	assert.Equal(t, "injected", out["origin_mode"])
	f.awaitMsgDone(t, target, 1)
	assert.Contains(t, fmt.Sprint(f.sentFor(target)), `"fromSession":"`+testPhrase(caller)+`"`)

	// No stamp, no header: the #1849 refusal, unchanged.
	refused := callMCPEnvelopeWithHeader(t, mcpTestPassword, "send_message",
		map[string]any{"session_id": testPhrase(target), "message": "nowhere to return"}, "")
	isErr, _ = refused["isError"].(bool)
	require.True(t, isErr, "no identity at all must still refuse delivery")
	errBlocks := envelopeTextBlocks(t, refused)
	require.NotEmpty(t, errBlocks)
	assert.Contains(t, errBlocks[0], "no origin")
}
