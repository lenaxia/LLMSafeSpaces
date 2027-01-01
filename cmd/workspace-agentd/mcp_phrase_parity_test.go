package main

// mcp_phrase_parity_test.go — #1816 platform-MCP phrase parity pins
// (red-first): the §2 notice closure on the tools the #1806 round left
// shape-constrained (session_read's array output, session_metadata,
// send_message's origin ref), the harness-id leaks in error/warning
// strings, and the full-chain phrase-targeted send_message + abort
// through the REAL agentd MCP HTTP surface (mcpHandler tools/call).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- §2 notice parity (the #1756 one-release window) ------------------------

// callMCPEnvelope drives one tools/call through the REAL mcpHandler
// (auth + strict params decode + dispatch) and returns the decoded
// JSON-RPC result object.
func callMCPEnvelope(t *testing.T, password, tool string, args map[string]any) map[string]any {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": tool, "arguments": args})
	require.NoError(t, err)
	req := mcpRequest{JSONRPC: "2.0", ID: 42, Method: "tools/call", Params: params}
	body, err := json.Marshal(req)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	r := mcpAuthedRequest(body)
	mcpHandler(password)(w, r)

	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	var resp mcpResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	result, ok := resp.Result.(map[string]any)
	require.True(t, ok, "result must be an object, got %T", resp.Result)
	return result
}

// envelopeTextBlocks returns the text content blocks of one envelope.
func envelopeTextBlocks(t *testing.T, result map[string]any) []string {
	t.Helper()
	content, ok := result["content"].([]any)
	require.True(t, ok, "content must be an array, got %T", result["content"])
	out := make([]string, 0, len(content))
	for _, c := range content {
		m, ok := c.(map[string]any)
		require.True(t, ok)
		txt, _ := m["text"].(string)
		out = append(out, txt)
	}
	return out
}

// TestMCPEnvelope_RetiredSessionRefRefused: a full-harness-id
// session_id input to ANY session tool is REFUSED (owner decision
// 2026-12-31: the #1756 one-release window is over) with the typed
// session_id_format_retired error as the only content block — the
// envelope check covers array-shaped (session_read) and object-shaped
// tools uniformly, and nothing reaches the harness.
func TestMCPEnvelope_RetiredSessionRefRefused(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("readme")
	s2 := f.newSession("meta")
	withAgentServer(t, f.handler(t))
	withPhrases(t, s1, s2)

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"session_read", map[string]any{"session_id": s1, "limit": 5}},
		{"session_metadata", map[string]any{"session_id": s2}},
		{"abort_session", map[string]any{"session_id": s1}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			result := callMCPEnvelope(t, mcpTestPassword, tc.tool, tc.args)
			isErr, _ := result["isError"].(bool)
			require.True(t, isErr, "a retired-form session ref refuses")
			blocks := envelopeTextBlocks(t, result)
			require.Len(t, blocks, 1, "the refusal is the only block — no deprecation notice")
			assert.Contains(t, blocks[0], "session_id_format_retired")
			assert.Contains(t, blocks[0], "phrase", "the refusal points at the canonical phrase form")
			assert.NotContains(t, blocks[0], "DEPRECATED")
			assert.NotContains(t, blocks[0], s1, "the retired value is never echoed")
			assert.NotContains(t, blocks[0], s2)
		})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Empty(t, f.aborted, "a refused abort never reaches the harness")
}

// TestMCPEnvelope_PhraseRefCarriesNoNotice: the phrase form (the
// canonical address) never attaches the notice block.
func TestMCPEnvelope_PhraseRefCarriesNoNotice(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("warm")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("amber-falcon-naps", s1)

	result := callMCPEnvelope(t, mcpTestPassword, "session_read", map[string]any{
		"session_id": "amber-falcon-naps", "limit": 2,
	})
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	assert.NotContains(t, blocks[0], "Error:", "the phrase-addressed read must succeed: %s", blocks[0])
	require.Len(t, blocks, 1, "a phrase ref carries NO notice block")
	assert.NotContains(t, blocks[0], "DEPRECATED")
}

// TestMCPEnvelope_SendMessageInjectedHarnessOriginAccepted: the
// platform-injected origin (#1849: the agent never types its own
// return address) is INTERNAL plumbing — a harness-id origin is
// accepted (never the retired-form refusal) and the result renders it
// as the phrase; no *_deprecated flag, no notice block, no raw id.
func TestMCPEnvelope_SendMessageInjectedHarnessOriginAccepted(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	origin := f.newSession("origin")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("calm-otter-naps", target)
	store.put("quiet-heron-waits", origin)

	result := callMCPEnvelope(t, mcpTestPassword, "send_message", map[string]any{
		"session_id":           "calm-otter-naps",
		"message":              "hello",
		"lsp_injected_session": origin,
	})
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	assert.NotContains(t, blocks[0], "Error:", "send must succeed: %s", blocks[0])
	require.Len(t, blocks, 1, "injected harness origin: NO envelope notice — the agent never typed it")
	assert.Contains(t, blocks[0], `"origin":"quiet-heron-waits"`, "the injected origin renders as its phrase")
	assert.NotContains(t, blocks[0], "deprecated")
	assert.NotContains(t, blocks[0], origin, "the raw origin id never reaches the output")
	assert.Contains(t, blocks[0], `"origin_mode":"injected"`)
	f.awaitMsgDone(t, target, 1)
}

// --- emission closure: no raw harness ids in strings when a phrase is known --

// TestMCPSendMessage_RecoveryWarningEmitsPhrase: the #1530 duplicated-JSON
// recovery warning embeds session ids — those must be PHRASES, matching
// the result fields beside them (#1816 A4); no harness id leaks, not
// even the fragment's embedded (harness-form) origin.
func TestMCPSendMessage_RecoveryWarningEmitsPhrase(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	other := f.newSession("other")
	origin := f.newSession("origin")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("amber-falcon-naps", target)
	store.put("calm-otter-naps", other)
	store.put("quiet-heron-waits", origin)

	// The #1530 duplicated-argument shape: TARGET + the injected-session
	// fragment mark + a DIFFERENT embedded origin + trailing quote/brace.
	mangled := "amber-falcon-naps" + `","lsp_injected_session":"` + other + `"}`
	out, err := mcpSendMessage(context.Background(), mcpTestPassword, mangled, "hi", origin)
	require.NoError(t, err)
	assert.Contains(t, out, `"session_id":"amber-falcon-naps"`, "the recovered target ships as the phrase")
	assert.Contains(t, out, "calm-otter-naps", "the embedded origin renders as its phrase in the warning")
	assert.Contains(t, out, "quiet-heron-waits", "the resolved origin renders as its phrase")
	for _, id := range []string{target, other, origin} {
		assert.NotContains(t, out, id, "no harness id leaks into the result")
	}
	f.awaitMsgDone(t, target, 1)
}

// TestMCPSendMessage_RecoveredRetiredTargetRefused: a #1530 fragment
// whose leading id is a full harness id recovers to a RETIRED form —
// refused like any other full-id target, nothing delivered.
func TestMCPSendMessage_RecoveredRetiredTargetRefused(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	other := f.newSession("other")
	withAgentServer(t, f.handler(t))
	withPhrases(t, target, other)

	mangled := target + `","lsp_injected_session":"` + other + `"}`
	_, err := mcpSendMessage(context.Background(), mcpTestPassword, mangled, "hi", other)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session_id_format_retired")
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Empty(t, f.sentBodies[target], "nothing is delivered to a refused target")
}

// TestMCPSendMessage_PhraseTargetDuplicatedFragmentRecovers: the #1530
// recovery accepts a 3-word-phrase leading id too — phrases are the
// canonical address now, and the emission slip follows the address
// form the caller sees in context (#1816).
func TestMCPSendMessage_PhraseTargetDuplicatedFragmentRecovers(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	other := f.newSession("other")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("amber-falcon-naps", target)
	store.put("calm-otter-naps", other)

	mangled := "amber-falcon-naps" + `","lsp_injected_session":"` + "calm-otter-naps" + `"}`
	out, err := mcpSendMessage(context.Background(), mcpTestPassword, mangled, "hi", other)
	require.NoError(t, err)
	assert.Contains(t, out, `"session_id":"amber-falcon-naps"`, "the recovered phrase target ships as the phrase")
	assert.Contains(t, out, "duplicated-argument fragment", "the recovery warning must be present")
	f.awaitMsgDone(t, target, 1)
}

// TestResolveSingleBusySession_MultipleBusyErrorEmitsPhrases: the
// ambiguity error joins session ids — warm-replica phrases, never raw
// harness ids (#1816 A5).
func TestResolveSingleBusySession_MultipleBusyErrorEmitsPhrases(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("busy-one")
	s2 := f.newSession("busy-two")
	f.busySet[s1] = true
	f.busySet[s2] = true
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("amber-falcon-naps", s1)
	store.put("calm-otter-naps", s2)

	_, err := resolveSingleBusySession(context.Background(), seamClientWithPassword(mcpTestPassword))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "amber-falcon-naps")
	assert.Contains(t, err.Error(), "calm-otter-naps")
	assert.NotContains(t, err.Error(), s1, "harness ids never surface when phrases are known")
	assert.NotContains(t, err.Error(), s2, "harness ids never surface when phrases are known")
}

// --- full chain: phrase-targeted send_message + abort through the REAL MCP --

// TestRealMCP_PhraseTargetedSendMessageAndAbort is the #1816 acceptance
// e2e at the unit tier: the REAL mcpHandler HTTP dispatch (auth, strict
// params, tools/call routing) with a warm phrase replica — send_message
// addressed by 3-word phrase DELIVERS to the harness session, and
// abort_session addressed by phrase ABORTS it. The integration-tier
// twin (real opencode binary) lives in
// mcp_phrase_e2e_integration_test.go.
func TestRealMCP_PhraseTargetedSendMessageAndAbort(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("phrase-target")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("amber-falcon-glides", target)

	// send_message by phrase through the real envelope.
	result := callMCPEnvelope(t, mcpTestPassword, "send_message", map[string]any{
		"session_id":           "Amber-Falcon-Glides", // case-insensitive phrase form
		"message":              "phrase hello",
		"lsp_injected_session": "amber-falcon-glides", // self-send: resolves, warns, still delivers
	})
	blocks := envelopeTextBlocks(t, result)
	require.NotEmpty(t, blocks)
	assert.NotContains(t, blocks[0], "Error:", "phrase-targeted send must deliver: %s", blocks[0])
	assert.Contains(t, blocks[0], `"status"`)
	assert.Contains(t, blocks[0], `"session_id":"amber-falcon-glides"`)
	assert.Len(t, blocks, 1, "phrase target + phrase origin carry no notice block")
	f.awaitMsgDone(t, target, 1)

	// abort by phrase through the real envelope.
	result2 := callMCPEnvelope(t, mcpTestPassword, "abort_session", map[string]any{
		"session_id": "amber-falcon-glides",
	})
	blocks2 := envelopeTextBlocks(t, result2)
	require.NotEmpty(t, blocks2)
	assert.NotContains(t, blocks2[0], "Error:", "phrase-targeted abort must succeed: %s", blocks2[0])
	assert.Contains(t, blocks2[0], "amber-falcon-glides")
	f.mu.Lock()
	aborted := append([]string{}, f.aborted...)
	f.mu.Unlock()
	assert.Contains(t, aborted, target, "abort must reach the harness session behind the phrase")
}

// TestMCPPhraseInput_CaseInsensitiveNormalization pins that the
// phrase input normalizes (the store keys are lowercase; mixed-case
// input still delivers).
func TestMCPPhraseInput_CaseInsensitiveNormalization(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("case-target")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("amber-falcon-glides", target)

	out, err := mcpSendMessage(context.Background(), mcpTestPassword, "AMBER-FALCON-GLIDES", "upper", target)
	require.NoError(t, err)
	assert.Contains(t, out, "amber-falcon-glides")
	f.awaitMsgDone(t, target, 1)
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Equal(t, 1, len(f.sentBodies[target]), "mixed-case phrase must resolve to the harness session")
}

// TestMCPEnvelope_BoardDeclaredSessionIDRefused: the board manager
// tools' camelCase `sessionId` declared fallback is a caller-typed
// session ref — a retired full-id form refuses at the ENVELOPE layer
// before any board seam call, like every other surface.
func TestMCPEnvelope_BoardDeclaredSessionIDRefused(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("board-declared")
	withAgentServer(t, f.handler(t))

	result := callMCPEnvelope(t, mcpTestPassword, "board_create_project", map[string]any{
		"name": "p1", "sessionId": s1,
	})
	isErr, _ := result["isError"].(bool)
	require.True(t, isErr)
	blocks := envelopeTextBlocks(t, result)
	require.Len(t, blocks, 1, "the refusal is the only block — no deprecation notice")
	assert.Contains(t, blocks[0], "Error: session_id_format_retired")
	assert.NotContains(t, blocks[0], "DEPRECATED")
}

// TestMCPEnvelope_BoardIdentityAliasStrippedAndResolved (r4/r5 review
// TDD gate): the board manager identity reads the snake session_id
// alias on camel ABSENCE (one-release policy) and boardWireBody
// strips BOTH spellings from the platform wire — the identity-key
// wire leak class this PR exists to kill. Mutation-verified unpinned
// before this test.
func TestMCPEnvelope_BoardIdentityAliasStrippedAndResolved(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("board-alias")
	withAgentServer(t, f.handler(t))
	withPhrases(t, s1)

	// Snake alias resolves as the caller identity when sessionId is absent
	// (attribution-only resolution — ruling 2026-10-27 /
	// tsk-copper-refectory-generates: identity never refuses the call).
	sid := boardManagerSession(context.Background(), mcpTestPassword, "board_create_project",
		map[string]any{"session_id": testPhrase(s1)})
	assert.Equal(t, s1, sid, "the snake identity alias resolves on camel absence")

	// A retired (full-id) declared ref degrades to empty attribution —
	// identity resolution never refuses the call, but never accepts the
	// retired form either.
	sid = boardManagerSession(context.Background(), mcpTestPassword, "board_create_project",
		map[string]any{"session_id": s1})
	assert.Empty(t, sid, "a retired-form declared ref is not attributed")

	// boardWireBody strips BOTH identity spellings + the injected stamp.
	wire := boardWireBody(map[string]any{
		"name": "p-alias", "session_id": "ses-x", "sessionId": "ses-y",
		"lsp_injected_session": "ses-z",
	})
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(wire, &got))
	assert.NotContains(t, got, "session_id", "the snake identity spelling never rides the wire")
	assert.NotContains(t, got, "sessionId", "the camel identity spelling never rides the wire")
	assert.NotContains(t, got, "lsp_injected_session", "the injected stamp never rides the wire")
	assert.Contains(t, string(got["name"]), "p-alias", "payload fields pass through")
}

// Presence policy on the identity alias: an explicitly-present camel
// sessionId wins; the snake alias never overrides it; and a
// present-but-MISTYPED sessionId DEGRADES TO EMPTY ATTRIBUTION
// instead of consulting the alias (r5/r6 review corner: the presence
// policy is absence-only, narrower than argStr's wrong-type case —
// and post-repeal, ruling 2026-10-27 / tsk-copper-refectory-generates,
// identity resolution can never refuse the call).
func TestBoardManagerIdentity_CamelPresenceWins(t *testing.T) {
	t.Run("mistyped camel degrades to empty attribution, never consults the alias", func(t *testing.T) {
		f := newFakeAgent()
		s2 := f.newSession("board-snake")
		withAgentServer(t, f.handler(t))

		sid := boardManagerSession(context.Background(), mcpTestPassword, "board_create_project",
			map[string]any{"sessionId": 42, "session_id": s2})
		assert.Empty(t, sid, "a mistyped sessionId degrades to empty audit attribution — the manager call still proceeds")
	})
	f := newFakeAgent()
	s1 := f.newSession("board-camel")
	s2 := f.newSession("board-snake")
	withAgentServer(t, f.handler(t))
	withPhrases(t, s1, s2)

	sid := boardManagerSession(context.Background(), mcpTestPassword, "board_create_project",
		map[string]any{"sessionId": testPhrase(s1), "session_id": testPhrase(s2)})
	assert.Equal(t, s1, sid, "present camel sessionId is authoritative; the alias never overrides")
}

// TestMCPSendMessage_SameSessionEmbeddedOriginNoMismatchClause (r2 f1):
// a #1530 fragment whose embedded origin is the SAME session as the
// resolved origin (typed in the other id space — a phrase beside a
// harness id) must NOT emit the "differs from the resolved origin"
// clause: the comparison is canonical-to-canonical, never raw-form to
// canonical.
func TestMCPSendMessage_SameSessionEmbeddedOriginNoMismatchClause(t *testing.T) {
	f := newFakeAgent()
	target := f.newSession("target")
	origin := f.newSession("origin")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("calm-otter-naps", origin)
	store.put("amber-falcon-naps", target)

	// Fragment: phrase target + embedded origin as the PHRASE of the
	// SAME session as the (harness-id) injected origin.
	mangled := "amber-falcon-naps" + `","lsp_injected_session":"calm-otter-naps"}`
	out, err := mcpSendMessage(context.Background(), mcpTestPassword, mangled, "hi", origin)
	require.NoError(t, err)
	assert.Contains(t, out, "duplicated-argument fragment", "the recovery warning is present")
	assert.NotContains(t, out, "differs from the resolved origin",
		"a same-session embedded origin (phrase form of the same session) is NOT a mismatch")
	f.awaitMsgDone(t, target, 1)
}

// TestSuggestClause_WarmReplicaRendersPhraseOnly (r2 f2): the
// did-you-mean clause leads with the phrase and NEVER parenthesizes
// the harness id when the replica knows it — the re-copy affordance is
// the phrase (#1756 §1 emission closure).
func TestSuggestClause_WarmReplicaRendersPhraseOnly(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("Worker: 1691")
	withAgentServer(t, f.handler(t))
	store := withShortIDStore(t)
	store.put("calm-otter-naps", s1)

	clause := sessionSuggestClause(context.Background(), seamClientWithPassword(mcpTestPassword), "calm-otter-napz")
	require.NotEmpty(t, clause, "the near-miss must suggest")
	assert.Contains(t, clause, "calm-otter-naps")
	assert.NotContains(t, clause, s1, "the harness id must not ride the clause when the phrase is known")
}
