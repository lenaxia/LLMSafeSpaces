package main

// mcp_board_subscriptions_test.go — design 0076 §9's MCP surface pins:
// the unified board-entity watch pair (subscribe_board /
// unsubscribe_board — NOT three per-entity tools) and list_subscriptions
// EXTENDED (the board section). Every case drives the REAL mcpHandler
// HTTP surface (callMCPEnvelope pattern, mcp_phrase_parity_test.go) so
// the catalog entries, dispatch cases, AND handlers are exercised
// together — a dispatch typo 32601s at the wire while unit tests still
// pass.
//
// Coverage map (charter pins → tests):
//   - catalog + annotations + loud-refusal prose + the unified schema:
//     TestBoardSubscriptionTools_CatalogShape
//   - the story/task wire mapping + verbatim wire discipline +
//     sessionId (the resolved caller) riding the wire:
//     TestSubscribeBoard_WireDisciplineAndEntityMapping
//   - events omitted rides absent, events verbatim rides verbatim:
//     TestSubscribeBoard_EventsOnTheWire
//   - invalid entity refused loudly pre-wire; no platform traffic:
//     TestSubscribeBoard_InvalidEntityRefused
//   - no caller identity (#1849 injected-only posture, ahead of the
//     automation deps): TestSubscribeBoard_NoCallerIdentityRefused
//   - subtask callers refused (the §4.6 subscriber side, lineage over
//     the seam, no platform traffic): TestSubscribeBoard_SubtaskCallerRefused
//   - the platform's near-miss refusal (the #1663 machinery) passes
//     through verbatim: TestSubscribeBoard_PlatformNearMissSurfaces
//   - unsubscribe wire discipline + the idempotent not_subscribed
//     contract: TestUnsubscribeBoard_WireDisciplineAndIdempotence
//   - the extended listing shows BOTH families (session registry +
//     board edges, ONE consult, sessionId on the query):
//     TestListSubscriptions_BoardSectionMergesBothFamilies
//   - the board consult degrades LOUDLY (board_warning, the session
//     half still answers): TestListSubscriptions_BoardConsultDegradesLoudly

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupBoardSubscriptionEnv points the automation seam at one fake
// platform API (the setupRenameWorkspaceEnv shape) — WORKSPACE_ID, the
// API URL, and the SA token file automationDeps reads.
func setupBoardSubscriptionEnv(t *testing.T, apiSrv *httptest.Server) {
	t.Helper()
	t.Setenv("WORKSPACE_ID", "ws-1")
	t.Setenv("LLMSAFESPACE_API_URL", apiSrv.URL)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("sa-token"), 0o600))
	t.Setenv("LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE", token)
}

// boardSubsAPIFixture is the fake platform automation seam: it answers
// the design 0076 §9 subscription routes, records every request
// (method, path, query, body), and replays configured responses. The
// default handlers arm a 200 subscribe / a one-row board list / the
// idempotent not_subscribed DELETE — tests override per leg.
type boardSubsAPIFixture struct {
	mu      sync.Mutex
	hits    []boardSubsAPIHit
	respond map[string]func(hit boardSubsAPIHit) (int, string)
	srv     *httptest.Server
}

type boardSubsAPIHit struct {
	Method string
	Path   string
	Query  string
	Body   string
}

func newBoardSubsAPIFixture(t *testing.T) *boardSubsAPIFixture {
	t.Helper()
	f := &boardSubsAPIFixture{respond: map[string]func(hit boardSubsAPIHit) (int, string){}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		hit := boardSubsAPIHit{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(buf)}
		f.mu.Lock()
		f.hits = append(f.hits, hit)
		respond := f.respond[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if respond != nil {
			code, body := respond(hit)
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/automation/board/subscriptions":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"subscribed","id":"sub-1","entity_kind":"task","entity_id":"uuid-1","short_id":"tsk-amber-falcon-glides","subscriber":"` + r.URL.Query().Get("sessionId") + `","events":["stage_changed"],"created_at":"2026-12-10T00:00:00Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/automation/board/subscriptions":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"count":1,"subscriptions":[{"id":"sub-1","project_id":"p1","entity_kind":"task","entity_id":"uuid-1","short_id":"tsk-amber-falcon-glides","subscriber":"ses-raw","events":["stage_changed"],"created_at":"2026-12-10T00:00:00Z"}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/internal/v1/automation/board/subscriptions":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"unsubscribed"}`))
		default:
			t.Errorf("unexpected platform request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// on configures one leg's response (method + path keyed).
func (f *boardSubsAPIFixture) on(method, path string, code int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.respond[method+" "+path] = func(hit boardSubsAPIHit) (int, string) { return code, body }
}

// hitsOf returns the recorded hits for one method+path.
func (f *boardSubsAPIFixture) hitsOf(method, path string) []boardSubsAPIHit {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []boardSubsAPIHit
	for _, h := range f.hits {
		if h.Method == method && h.Path == path {
			out = append(out, h)
		}
	}
	return out
}

// ---- catalog shape ----

// TestBoardSubscriptionTools_CatalogShape: the unified pair is
// registered in the manager-tool family (beside subscribe_session's
// manager-set membership) with idempotent annotations, the
// loud-refusal prose stated plainly (the declaration discipline), and
// the ONE-verb schema — entity (enum story|task|epic|project),
// entityId, optional events. NOT three per-entity tools: exactly two
// new names, entity-typed.
func TestBoardSubscriptionTools_CatalogShape(t *testing.T) {
	t.Parallel()

	byName := map[string]mcpTool{}
	for _, tl := range boardManagerTools() {
		byName[tl.Name] = tl
	}
	sub, ok := byName["subscribe_board"]
	require.True(t, ok, "subscribe_board in the manager tool family")
	unsub, ok := byName["unsubscribe_board"]
	require.True(t, ok, "unsubscribe_board in the manager tool family")

	// Annotations: mutating-but-idempotent edge tools.
	require.NotNil(t, sub.Annotations)
	assert.False(t, *sub.Annotations.ReadOnlyHint)
	assert.True(t, *sub.Annotations.IdempotentHint)
	require.NotNil(t, unsub.Annotations)
	assert.False(t, *unsub.Annotations.ReadOnlyHint)
	assert.True(t, *unsub.Annotations.IdempotentHint)

	// The declaration discipline: the loud-refusal list, the
	// idempotence note, and the advisory semantics stated plainly.
	for _, want := range []string{
		"be woken",                           // what it's for
		"did-you-mean",                       // the near-miss refusal named
		"TERMINAL entity",                    // terminal refusal named
		"subtask-session caller",             // subtask refusal named
		"more than 32 subscribers",           // the cap named
		"ADVISORY",                           // semantics stated
		"at-least-once",                      // loss semantics stated
		"a repeat of the id is a redelivery", // dedup belt stated
		"Re-subscribing is idempotent",       // idempotence stated
		"actor self-suppression",             // suppression named
		// The ONE semantics, VERBATIM (2026-12-13's owner design
		// session — the charter's one-sentence rule in the tool
		// description itself):
		"Failures and questions wake you wherever they happen; done wakes you only on the thing you subscribed to.",
		"question",                        // the exception class named
		"gaps",                            // the epic's exception named
		"stage_changed",                   // the retired progress name named (loud refusal)
		"story",                           // story/task spelling named
		"epic/project watches only",       // the interference sentence SCOPED (round-2: a story watch hears no lifecycle interference — the task admission set cannot admit paused/resumed)
		"hears no lifecycle interference", // the scoping's plain statement
	} {
		assert.Contains(t, sub.Description, want)
	}
	assert.Contains(t, unsub.Description, "not_subscribed", "idempotence stated")
	assert.Contains(t, unsub.Description, "Idempotent by design")

	// Schema: the UNIFIED form — entity (enum with both spellings),
	// entityId required, optional events. No per-entity shape.
	subSchema, ok := sub.InputSchema.(map[string]any)
	require.True(t, ok, "subscribe_board schema must be a map (the generated-manager family's shape)")
	props := subSchema["properties"].(map[string]any)
	require.Contains(t, props, "entity")
	require.Contains(t, props, "entityId")
	require.Contains(t, props, "events")
	require.Contains(t, subSchema, "required")
	entity := props["entity"].(map[string]any)
	assert.Equal(t, []string{"story", "task", "epic", "project"}, entity["enum"], "both spellings advertised")
	unsubSchema, ok := unsub.InputSchema.(map[string]any)
	require.True(t, ok)
	uprops := unsubSchema["properties"].(map[string]any)
	require.Contains(t, uprops, "entity")
	require.Contains(t, uprops, "entityId")

	// The extended listing's description names the board section (the
	// introspection contract: BOTH families).
	listed := false
	for _, tl := range mcpToolCatalog() {
		if tl.Name == "list_subscriptions" {
			listed = true
			assert.Contains(t, tl.Description, "board section")
			assert.Contains(t, tl.Description, "subscribe_board")
		}
	}
	assert.True(t, listed, "list_subscriptions in the catalog")
}

// ---- the wire discipline ----

// TestSubscribeBoard_WireDisciplineAndEntityMapping: a header-carrying
// (pi-shaped) connection subscribes — the wire carries the entity
// MAPPED to the wire enum ("story"→"task", case-insensitive; "task",
// "epic", "project" verbatim), the entityId verbatim, the caller's
// RESOLVED session id stamped as sessionId, the workspace stamped, the
// SA token on the Authorization header — and the platform's response
// body passes through to the tool surface verbatim.
func TestSubscribeBoard_WireDisciplineAndEntityMapping(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("pi-shaped board subscriber")
	withAgentServer(t, f.handler(t))
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)

	for _, tc := range []struct {
		spell    string
		wireKind string
	}{
		{"story", "task"},
		{"STORY", "task"},
		{"Task", "task"},
		{"epic", "epic"},
		{"project", "project"},
	} {
		result := callMCPEnvelopeWithHeader(t, mcpTestPassword, "subscribe_board", map[string]any{
			"entity":   tc.spell,
			"entityId": "tsk-amber-falcon-glides",
		}, caller)
		isErr, _ := result["isError"].(bool)
		require.False(t, isErr, "spelling %q: subscribe_board must deliver", tc.spell)
		blocks := envelopeTextBlocks(t, result)
		require.NotEmpty(t, blocks)
		var out map[string]any
		require.NoError(t, json.Unmarshal([]byte(blocks[0]), &out), "block: %s", blocks[0])
		assert.Equal(t, "subscribed", out["status"], "spelling %q", tc.spell)

		hits := api.hitsOf(http.MethodPost, "/internal/v1/automation/board/subscriptions")
		require.NotEmpty(t, hits, "spelling %q: the POST must reach the platform", tc.spell)
		hit := hits[len(hits)-1]
		var wire map[string]any
		require.NoError(t, json.Unmarshal([]byte(hit.Body), &wire), "wire body: %s", hit.Body)
		assert.Equal(t, tc.wireKind, wire["entity"], "spelling %q maps to the wire enum", tc.spell)
		assert.Equal(t, "tsk-amber-falcon-glides", wire["entityId"], "the entity id rides verbatim")
		assert.Equal(t, caller, wire["sessionId"], "the RESOLVED caller is the subscriber on the wire")
		assert.Equal(t, "ws-1", wire["workspaceID"], "the pod's workspace rides the wire")
		assert.NotContains(t, wire, "lsp_injected_session", "the injected stamp never rides the platform wire")
	}
}

// TestSubscribeBoard_EventsOnTheWire: events ride verbatim when given
// and ride ABSENT when omitted (the wire never carries a null/empty
// distinction the platform did not ask for).
func TestSubscribeBoard_EventsOnTheWire(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("events caller")
	withAgentServer(t, f.handler(t))
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)

	out := callMCPExpectOK(t, "subscribe_board", map[string]any{
		"entity":               "epic",
		"entityId":             "epc-steel-heron-vows",
		"events":               []any{"gaps", "completed"},
		"lsp_injected_session": caller,
	})
	assert.Equal(t, "subscribed", out["status"])
	hits := api.hitsOf(http.MethodPost, "/internal/v1/automation/board/subscriptions")
	require.NotEmpty(t, hits)
	var wire map[string]any
	require.NoError(t, json.Unmarshal([]byte(hits[len(hits)-1].Body), &wire))
	assert.Equal(t, []any{"gaps", "completed"}, wire["events"], "the event set rides verbatim")

	_ = callMCPExpectOK(t, "subscribe_board", map[string]any{
		"entity":               "project",
		"entityId":             "prj-inky-nickel-cheers",
		"lsp_injected_session": caller,
	})
	hits = api.hitsOf(http.MethodPost, "/internal/v1/automation/board/subscriptions")
	var wire2 map[string]any
	require.NoError(t, json.Unmarshal([]byte(hits[len(hits)-1].Body), &wire2))
	assert.NotContains(t, wire2, "events", "omitted events ride absent, never null")

	// A bad event name is a LOUD refusal with zero platform traffic
	// (0071's discipline: no seam traffic on a bad event name).
	before := len(api.hitsOf(http.MethodPost, "/internal/v1/automation/board/subscriptions"))
	errText := callMCPExpectError(t, "subscribe_board", map[string]any{
		"entity":               "story",
		"entityId":             "tsk-amber-falcon-glides",
		"events":               []any{"created"},
		"lsp_injected_session": caller,
	})
	assert.Contains(t, errText, "created")
	assert.Contains(t, errText, "question", "the refusal names the story admission set (failed, question, done)")
	after := api.hitsOf(http.MethodPost, "/internal/v1/automation/board/subscriptions")
	assert.Len(t, after, before, "a bad event name must not spend a wire round trip")
}

// ---- the identity posture ----

// TestSubscribeBoard_NoCallerIdentityRefused: the #1849 injected-only
// posture — no injected session (no header, no plugin stamp) refuses
// with the loud degraded-pod diagnosis, AHEAD of the automation deps
// (the identity refusal is the loudest diagnosis; a wrong guess would
// register a wrong durable edge).
func TestSubscribeBoard_NoCallerIdentityRefused(t *testing.T) {
	// The automation env is deliberately ABSENT: the identity refusal
	// must fire before automationDeps is ever consulted.
	t.Setenv("WORKSPACE_ID", "")
	t.Setenv("LLMSAFESPACE_API_URL", "")
	f := newFakeAgent()
	withAgentServer(t, f.handler(t))

	for _, tool := range []string{"subscribe_board", "unsubscribe_board"} {
		errText := callMCPExpectError(t, tool, map[string]any{
			"entity":   "story",
			"entityId": "tsk-amber-falcon-glides",
		})
		assert.Contains(t, errText, "no caller identity", "%s refuses without injected identity", tool)
		assert.NotContains(t, errText, "WORKSPACE_ID", "the identity refusal precedes the automation-deps error")
	}
}

// TestSubscribeBoard_SubtaskCallerRefused: a subtask-session caller
// refuses LOUDLY (§4.6's subscriber side — subtasks return
// synchronously to their parent and never take wake-up turns) with
// zero platform traffic.
func TestSubscribeBoard_SubtaskCallerRefused(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	parent := f.newSession("orchestrator")
	child := f.newSubtaskSession(parent, "subtask board watcher")
	withAgentServer(t, f.handler(t))
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)

	errText := callMCPExpectError(t, "subscribe_board", map[string]any{
		"entity":               "story",
		"entityId":             "tsk-amber-falcon-glides",
		"lsp_injected_session": child,
	})
	assert.Contains(t, errText, "subtask")
	assert.Contains(t, errText, "never take wake-up turns")
	assert.Empty(t, api.hitsOf(http.MethodPost, "/internal/v1/automation/board/subscriptions"),
		"the subtask refusal must not spend a wire round trip")
}

// ---- the entity vocabulary ----

// TestSubscribeBoard_InvalidEntityRefused: an entity outside the
// closed set is a loud refusal naming the set — pre-wire, zero
// platform traffic.
func TestSubscribeBoard_InvalidEntityRefused(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("vocab caller")
	withAgentServer(t, f.handler(t))
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)

	for _, spell := range []string{"sprint", "column", "session"} {
		errText := callMCPExpectError(t, "subscribe_board", map[string]any{
			"entity":               spell,
			"entityId":             "tsk-amber-falcon-glides",
			"lsp_injected_session": caller,
		})
		assert.Contains(t, errText, "story|task|epic|project", "spelling %q names the closed set", spell)
	}
	// The missing entity refuses with the required-args diagnosis.
	errText := callMCPExpectError(t, "subscribe_board", map[string]any{
		"entityId":             "tsk-amber-falcon-glides",
		"lsp_injected_session": caller,
	})
	assert.Contains(t, errText, "entity is required")
	// The missing entityId refuses the same way.
	errText = callMCPExpectError(t, "subscribe_board", map[string]any{
		"entity":               "story",
		"lsp_injected_session": caller,
	})
	assert.Contains(t, errText, "entityId is required")
	assert.Empty(t, api.hitsOf(http.MethodPost, "/internal/v1/automation/board/subscriptions"))
}

// TestSubscribeBoard_PlatformNearMissSurfaces: the platform's
// near-miss refusal (the #1663 machinery's did-you-mean body) surfaces
// VERBATIM at the tool surface — the agentd re-models nothing.
func TestSubscribeBoard_PlatformNearMissSurfaces(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("near-miss caller")
	withAgentServer(t, f.handler(t))
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)
	api.on(http.MethodPost, "/internal/v1/automation/board/subscriptions", http.StatusNotFound,
		`{"error":"board: task \"tsk-amber-falcon-glide\" not found","code":"not_found","suggestions":["tsk-amber-falcon-glides"]}`)

	errText := callMCPExpectError(t, "subscribe_board", map[string]any{
		"entity":               "story",
		"entityId":             "tsk-amber-falcon-glide",
		"lsp_injected_session": caller,
	})
	assert.Contains(t, errText, "tsk-amber-falcon-glides", "the did-you-mean surfaces at the tool layer")
	assert.Contains(t, errText, "not found")
}

// ---- unsubscribe ----

// TestUnsubscribeBoard_WireDisciplineAndIdempotence: the DELETE is
// entity-addressed on the query (entity wire-kind + entityId), the
// resolved caller rides the query as the subscriber, and the
// platform's not_subscribed answer (the idempotent-miss contract)
// passes through cleanly — unsubscribing twice is never an error.
func TestUnsubscribeBoard_WireDisciplineAndIdempotence(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("unsubscriber")
	withAgentServer(t, f.handler(t))
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)
	api.on(http.MethodDelete, "/internal/v1/automation/board/subscriptions", http.StatusOK, `{"status":"not_subscribed"}`)

	for i := 0; i < 2; i++ {
		out := callMCPExpectOK(t, "unsubscribe_board", map[string]any{
			"entity":               "story",
			"entityId":             "tsk-amber-falcon-glides",
			"lsp_injected_session": caller,
		})
		assert.Equal(t, "not_subscribed", out["status"], "the idempotent-miss contract passes through (call %d)", i)
	}
	hits := api.hitsOf(http.MethodDelete, "/internal/v1/automation/board/subscriptions")
	require.Len(t, hits, 2)
	q := hits[0].Query
	assert.Contains(t, q, "entity=task", "the wire kind rides the query")
	assert.Contains(t, q, "entityId=tsk-amber-falcon-glides")
	assert.Contains(t, q, "sessionId="+caller, "the resolved subscriber rides the query")
	assert.Contains(t, q, "workspaceID=ws-1")
}

// ---- the extended listing ----

// TestListSubscriptions_BoardSectionMergesBothFamilies: the EXTENDED
// list shows BOTH families — the local session registry (the caller's
// session watches) and, from ONE internal-seam consult with the
// caller's sessionId on the query, the caller's board edges — merged
// in one response.
func TestListSubscriptions_BoardSectionMergesBothFamilies(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("merged-view caller")
	watched := f.newSession("watched worker")
	withAgentServer(t, f.handler(t))
	withSubscriptionNotifier(t)
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)
	withPhrases(t, caller, watched)

	// Arm the session-family edge first (the caller's own watch).
	sub := callMCPExpectOK(t, "subscribe_session", map[string]any{
		"sessionId":            testPhrase(watched),
		"lsp_injected_session": caller,
	})
	assert.Equal(t, "subscribed", sub["status"])

	listed := callMCPEnvelopeWithHeader(t, mcpTestPassword, "list_subscriptions", map[string]any{}, caller)
	isErr, _ := listed["isError"].(bool)
	require.False(t, isErr, "list_subscriptions must answer the merged view")
	lblocks := envelopeTextBlocks(t, listed)
	require.NotEmpty(t, lblocks)
	var out struct {
		Count         int `json:"count"`
		Subscriptions []struct {
			SessionID string   `json:"session_id"`
			Events    []string `json:"events"`
		} `json:"subscriptions"`
		Board []struct {
			Entity    string   `json:"entity"`
			EntityID  string   `json:"entity_id"`
			ProjectID string   `json:"project_id"`
			Events    []string `json:"events"`
		} `json:"board"`
	}
	// re-marshal to reach the typed fields.
	require.NoError(t, json.Unmarshal([]byte(lblocks[0]), &out), "block: %s", lblocks[0])

	require.Equal(t, 1, out.Count, "the session half answers")
	require.Len(t, out.Subscriptions, 1)
	assert.Equal(t, testPhrase(watched), out.Subscriptions[0].SessionID, "the watched session renders as its phrase")

	require.Len(t, out.Board, 1, "the board half answers (the board section)")
	assert.Equal(t, "task", out.Board[0].Entity, "the wire kind renders")
	assert.Equal(t, "tsk-amber-falcon-glides", out.Board[0].EntityID, "the agent-facing short id renders")
	assert.Equal(t, []string{"stage_changed"}, out.Board[0].Events, "the event set renders, never null")

	// The ONE consult addressed the caller by sessionId on the query.
	hits := api.hitsOf(http.MethodGet, "/internal/v1/automation/board/subscriptions")
	require.Len(t, hits, 1, "exactly ONE board consult")
	assert.Contains(t, hits[0].Query, "sessionId="+caller)
	assert.Contains(t, hits[0].Query, "workspaceID=ws-1")
}

// TestListSubscriptions_BoardConsultDegradesLoudly: a failing board
// consult degrades LOUDLY — the board section answers empty, a
// board_warning names the seam's refusal, and the session half still
// answers (the missing half is never silent).
func TestListSubscriptions_BoardConsultDegradesLoudly(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("degraded consult caller")
	withAgentServer(t, f.handler(t))
	withSubscriptionNotifier(t)
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)
	api.on(http.MethodGet, "/internal/v1/automation/board/subscriptions", http.StatusInternalServerError, `{"error":"boom"}`)
	watched := f.newSession("watched 2")
	withPhrases(t, caller, watched)

	_ = callMCPExpectOK(t, "subscribe_session", map[string]any{
		"sessionId":            testPhrase(watched),
		"lsp_injected_session": caller,
	})

	listed := callMCPExpectOK(t, "list_subscriptions", map[string]any{
		"lsp_injected_session": caller,
	})
	warn, _ := listed["board_warning"].(string)
	assert.NotEmpty(t, warn, "the degraded consult is loud")
	assert.Contains(t, warn, "boom")
	board, _ := listed["board"].([]any)
	assert.Empty(t, board, "the board half answers empty on a failed consult")
	count, _ := listed["count"].(float64)
	assert.EqualValues(t, 1, count, "the session half still answers")
	subs, _ := listed["subscriptions"].([]any)
	assert.Len(t, subs, 1)
}

// TestListSubscriptions_BoardSectionWhenTargetNamed: with a sessionId
// argument, the caller inspects ANOTHER session's merged view — the
// session registry answers that session's edges and the board consult
// addresses THAT session on the query (the same merged contract, the
// addressed form).
func TestListSubscriptions_BoardSectionWhenTargetNamed(t *testing.T) {
	resetCallerSessionCache()
	t.Cleanup(resetCallerSessionCache)
	f := newFakeAgent()
	caller := f.newSession("inspecting caller")
	target := f.newSession("inspected manager")
	withAgentServer(t, f.handler(t))
	withSubscriptionNotifier(t)
	api := newBoardSubsAPIFixture(t)
	setupBoardSubscriptionEnv(t, api.srv)

	watched := f.newSession("watched 3")
	withPhrases(t, caller, target, watched)
	// The caller arms its own session edge first (the inspected half).
	_ = callMCPExpectOK(t, "subscribe_session", map[string]any{
		"sessionId":            testPhrase(watched),
		"lsp_injected_session": target,
	})

	out := callMCPExpectOK(t, "list_subscriptions", map[string]any{
		"session_id":           testPhrase(target),
		"lsp_injected_session": caller,
	})
	count, _ := out["count"].(float64)
	assert.EqualValues(t, 1, count, "the addressed session's edges answer")
	board, _ := out["board"].([]any)
	assert.Len(t, board, 1, "the addressed session's board edges consult too")
	hits := api.hitsOf(http.MethodGet, "/internal/v1/automation/board/subscriptions")
	require.Len(t, hits, 1)
	assert.Contains(t, hits[0].Query, "sessionId="+target, "the consult addresses the NAMED session, not the caller")
}
