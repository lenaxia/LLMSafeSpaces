// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// retired_session_ids_test.go — owner decision 2026-12-31: full harness
// session ids (opencode ses_…, pi's dashless 32-hex UUID) and the #1745
// hashed short ids (oc-ab12cd34) are RETIRED. Caller-typed session refs
// in a retired form refuse at the tools/call envelope with the typed
// session_id_format_retired error before any dispatch; phrases still
// resolve; and no tool output ever carries a raw harness id.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
)

// callMCPRaw drives one tools/call through the REAL mcpHandler and
// returns the raw response body plus the decoded result object.
func callMCPRaw(t *testing.T, tool string, args map[string]any) (string, map[string]any) {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": tool, "arguments": args})
	require.NoError(t, err)
	body, err := json.Marshal(mcpRequest{JSONRPC: "2.0", ID: 77, Method: "tools/call", Params: params})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	mcpHandler(mcpTestPassword)(w, mcpAuthedRequest(body))
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result, ok := resp.Result.(map[string]any)
	require.True(t, ok, "result must be an object: %s", w.Body.String())
	return w.Body.String(), result
}

// countingServer wraps a handler and counts every request it serves.
type countingServer struct {
	mu   sync.Mutex
	hits []string
}

func (c *countingServer) wrap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.hits = append(c.hits, r.Method+" "+r.URL.Path)
		c.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (c *countingServer) count() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.hits...)
}

// retiredRefForms are the three retired input shapes.
var retiredRefForms = map[string]string{
	"opencode full id": "ses_ed9183a46ffeRiNw2PddpL5dDA",
	"pi dashless uuid": "0f3c2a9be1d84c6f9a7b5e2d1c0a9b8e",
	"hashed short id":  "oc-ab12cd34",
}

// TestToolsCall_RetiredSessionRefsRefusedBeforeDispatch: every retired
// form under every caller-typed session key (session_id, sessionId,
// destination, sessionIds, session_ids) answers isError with the typed
// session_id_format_retired text — and NOTHING is dispatched: no harness
// request, no platform request, even though the replica knows the
// session (the retired form is refused, never translated).
func TestToolsCall_RetiredSessionRefsRefusedBeforeDispatch(t *testing.T) {
	f := newFakeAgent()
	caller := f.newSession("caller")
	harness := &countingServer{}
	withAgentServer(t, harness.wrap(f.handler(t)))
	platform := &countingServer{}
	platformSrv := httptest.NewServer(platform.wrap(nil))
	t.Cleanup(platformSrv.Close)
	setupPodSessionEnv(t, platformSrv)
	store := withShortIDStore(t)
	for _, ref := range retiredRefForms {
		putPhrases(t, store, ref) // even a replica-known retired form refuses
	}
	withSubscriptionNotifier(t)

	cases := []struct {
		tool string
		args func(ref string) map[string]any
	}{
		{"session_read", func(ref string) map[string]any { return map[string]any{"sessionId": ref} }},
		{"session_read", func(ref string) map[string]any { return map[string]any{"session_id": ref} }},
		{"session_metadata", func(ref string) map[string]any { return map[string]any{"session_id": ref} }},
		{"abort_session", func(ref string) map[string]any { return map[string]any{"sessionId": ref} }},
		{"rename_session", func(ref string) map[string]any { return map[string]any{"sessionId": ref, "title": "t"} }},
		{"compact", func(ref string) map[string]any { return map[string]any{"sessionId": ref} }},
		{"session_archive", func(ref string) map[string]any { return map[string]any{"sessionId": ref, "archived": true} }},
		{"delete_session", func(ref string) map[string]any {
			return map[string]any{"sessionId": ref, "lsp_injected_session": caller}
		}},
		{"subscribe_session", func(ref string) map[string]any {
			return map[string]any{"sessionId": ref, "lsp_injected_session": caller}
		}},
		{"send_message", func(ref string) map[string]any {
			return map[string]any{"destination": ref, "message": "hi", "lsp_injected_session": caller}
		}},
		{"send_message", func(ref string) map[string]any {
			return map[string]any{"session_id": ref, "message": "hi", "lsp_injected_session": caller}
		}},
		{"session_delete_bulk", func(ref string) map[string]any {
			return map[string]any{"sessionIds": []any{testPhrase(caller), ref}, "lsp_injected_session": caller}
		}},
		{"session_archive_bulk", func(ref string) map[string]any {
			return map[string]any{"session_ids": []any{ref}, "archived": true}
		}},
	}
	for form, ref := range retiredRefForms {
		for _, tc := range cases {
			args := tc.args(ref)
			t.Run(form+"/"+tc.tool, func(t *testing.T) {
				before, beforePlatform := len(harness.count()), len(platform.count())
				raw, result := callMCPRaw(t, tc.tool, args)
				isErr, _ := result["isError"].(bool)
				require.True(t, isErr, "a retired-form ref must refuse: %s", raw)
				blocks := envelopeTextBlocks(t, result)
				require.Len(t, blocks, 1, "the refusal is the only block (no deprecation notice)")
				assert.True(t, strings.HasPrefix(blocks[0], "Error: session_id_format_retired: "), "typed refusal: %s", blocks[0])
				assert.Contains(t, blocks[0], "phrase", "the refusal points at the phrase form")
				assert.NotContains(t, raw, ref, "the retired value is never echoed")
				assert.Len(t, harness.count(), before, "nothing reached the harness: %v", harness.count()[before:])
				assert.Len(t, platform.count(), beforePlatform, "nothing reached the platform: %v", platform.count()[beforePlatform:])
			})
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Empty(t, f.aborted)
	assert.Empty(t, f.renamed)
	assert.Empty(t, f.deleted)
	assert.Empty(t, f.sentBodies)
	assert.Empty(t, currentSessionNotifier().store.rowsForSubscriber(caller))
}

// The injected caller attestation (lsp_injected_session) is INTERNAL
// plumbing, never caller-typed: a harness id there is the canonical
// internal key and is NOT refused.
func TestToolsCall_InjectedHarnessIdentityNotRefused(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	withAgentServer(t, f.handler(t))
	f.withPhraseReplica(t)

	raw, result := callMCPRaw(t, "send_message", map[string]any{
		"destination": testPhrase(target), "message": "hi", "lsp_injected_session": caller,
	})
	isErr, _ := result["isError"].(bool)
	require.False(t, isErr, "an injected harness-id caller is accepted: %s", raw)
	assert.Contains(t, raw, testPhrase(caller), "the origin renders as its phrase")
	assert.False(t, sessionref.ContainsHarnessID([]byte(raw), caller))
	f.awaitMsgDone(t, target, 1)
}

// TestToolsCall_PhrasesStillResolve: the canonical address keeps
// working end to end — case-insensitive phrases under every session key
// dispatch to the harness session behind them.
func TestToolsCall_PhrasesStillResolve(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	caller := f.newSession("caller")
	victim := f.newSession("victim")
	withAgentServer(t, f.handler(t))
	f.withPhraseReplica(t)
	withSubscriptionNotifier(t)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(platform.Close)
	setupPodSessionEnv(t, platform)

	upper := strings.ToUpper(testPhrase(target))

	_, result := callMCPRaw(t, "session_read", map[string]any{"sessionId": upper})
	require.Nil(t, result["isError"], "session_read by phrase: %v", result)

	_, result = callMCPRaw(t, "send_message", map[string]any{
		"destination": upper, "message": "phrase hello", "lsp_injected_session": caller,
	})
	require.Nil(t, result["isError"], "send_message by phrase: %v", result)
	f.awaitMsgDone(t, target, 1)
	assert.Len(t, f.sentFor(target), 1, "the phrase-addressed message reached the harness session")

	_, result = callMCPRaw(t, "subscribe_session", map[string]any{
		"sessionId": testPhrase(target), "lsp_injected_session": caller,
	})
	require.Nil(t, result["isError"], "subscribe_session by phrase: %v", result)
	rows := currentSessionNotifier().store.rowsForSubscriber(caller)
	require.Len(t, rows, 1)
	assert.Equal(t, target, rows[0].Broadcaster, "the registry keys on the canonical harness id")

	_, result = callMCPRaw(t, "abort_session", map[string]any{"session_id": testPhrase(target)})
	require.Nil(t, result["isError"], "abort_session by phrase: %v", result)

	raw, result := callMCPRaw(t, "session_delete_bulk", map[string]any{
		"sessionIds": []any{testPhrase(victim)}, "lsp_injected_session": caller,
	})
	require.Nil(t, result["isError"], "session_delete_bulk by phrase: %v", result)
	assert.Contains(t, raw, `\"status\":\"done\"`, "the bulk item resolved and dispatched: %s", raw)

	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Equal(t, []string{target}, f.aborted)
}

// TestToolsOutput_NeverCarriesHarnessIDs is the repo-of-tools leak
// sweep: with every session registered (the replica knows its phrase),
// the full tools/call response of every session-surfacing tool —
// listings, transcripts (whose bodies carry session ids in structured
// keys AND free text), metadata, send/rename/abort/compact/archive
// results, the subscription family, create_session — never contains a
// raw harness id.
func TestToolsOutput_NeverCarriesHarnessIDs(t *testing.T) {
	f := newFakeAgent()
	caller := f.newSession("orchestrator")
	target := f.newSession("worker")
	archivee := f.newSession("finished lane")
	child := f.newSubtaskSession(target, "worker subtask")
	ids := []string{caller, target, archivee, child}

	// The transcript carries session ids in every shape the harness
	// emits: info.sessionID, part.sessionID, a parentID link, and free
	// text naming other sessions.
	transcript, err := json.Marshal([]map[string]any{
		{"info": map[string]any{"id": "msg_1", "sessionID": target, "role": "user"},
			"parts": []any{map[string]any{"type": "text", "sessionID": target, "text": "ask " + caller + " and " + child + " about it"}}},
		{"info": map[string]any{"id": "msg_2", "sessionID": target, "role": "assistant", "parentID": "msg_1"},
			"parts": []any{map[string]any{"type": "tool", "state": map[string]any{
				"input":  map[string]any{"destination": caller},
				"output": `{"status":"delivering","session_id":"` + caller + `"}`,
			}}}},
	})
	require.NoError(t, err)
	base := f.handler(t)
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/session/"+target+"/message" {
			_, _ = w.Write(transcript)
			return
		}
		base(w, r)
	})
	f.withPhraseReplica(t)
	withSubscriptionNotifier(t)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/session-archived":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"archived":["` + archivee + `"]}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(platform.Close)
	setupPodSessionEnv(t, platform)

	calls := []struct {
		tool string
		args map[string]any
	}{
		{"session_list", map[string]any{}},
		{"session_list", map[string]any{"include_archived": true}},
		{"session_read", map[string]any{"sessionId": testPhrase(target), "limit": 10}},
		{"session_metadata", map[string]any{"session_id": testPhrase(target)}},
		{"session_metadata", map[string]any{"all_sessions": true, "include_archived": true}},
		{"session_metadata", map[string]any{"lsp_injected_session": caller}},
		{"send_message", map[string]any{"destination": testPhrase(target), "message": "status?", "lsp_injected_session": caller}},
		{"rename_session", map[string]any{"sessionId": testPhrase(target), "title": "worker renamed"}},
		{"subscribe_session", map[string]any{"sessionId": testPhrase(target), "lsp_injected_session": caller}},
		{"list_subscriptions", map[string]any{"lsp_injected_session": caller}},
		{"list_subscriptions", map[string]any{"sessionId": testPhrase(caller)}},
		{"unsubscribe_session", map[string]any{"sessionId": testPhrase(target), "lsp_injected_session": caller}},
		{"abort_session", map[string]any{"sessionId": testPhrase(target)}},
		{"compact", map[string]any{"sessionId": testPhrase(target)}},
		{"session_archive", map[string]any{"sessionId": testPhrase(archivee), "archived": true}},
		{"create_session", map[string]any{"prompt": "delegated work", "subscribe": true, "lsp_injected_session": caller}},
		// Error envelopes too: a near-miss phrase names the live
		// session by its phrase only.
		{"session_read", map[string]any{"sessionId": testPhrase(target)[:len(testPhrase(target))-1]}},
	}
	for _, c := range calls {
		raw, result := callMCPRaw(t, c.tool, c.args)
		for _, id := range ids {
			assert.False(t, sessionref.ContainsHarnessID([]byte(raw), id),
				"%s(%v) leaked harness id %s: %s", c.tool, c.args, id, raw)
		}
		assert.NotContains(t, raw, "ses_", "%s(%v) leaked a ses_ token: %s", c.tool, c.args, raw)
		assert.NotContains(t, raw, "_deprecated", "%s: no *_deprecated flags", c.tool)
		assert.NotContains(t, raw, "DEPRECATED", "%s: no deprecation notice", c.tool)
		if c.tool == "session_read" && len(c.args) == 2 {
			require.Nil(t, result["isError"], "session_read must succeed: %s", raw)
			assert.Contains(t, raw, testPhrase(caller), "the transcript's free-text ids render as phrases")
			assert.Contains(t, raw, testPhrase(target), "the transcript's structured ids render as phrases")
		}
		if c.tool == "session_list" {
			assert.Contains(t, raw, testPhrase(target), "listing rows carry the phrase as id")
		}
	}

	// Join the detached deliveries (send_message + create_session's
	// first prompt) before the fake closes.
	f.awaitMsgDone(t, target, 1)
}
