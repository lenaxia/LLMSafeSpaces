// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/require"
)

// permission_ask_bound_wiring_test.go — the #2191 leg-consumption pin:
// the deny-bound knob resolves once at the authority construction entry
// (sessionstate.New) and the OPENCODE harness leg consumes that single
// site through its production wiring (newStateAuthority — the real boot
// probes, the real actor). Pre-#2191 the leg resolved the env knob
// itself; post-#2191 the leg leaves Config.PermissionAskBound unset and
// the construction site resolves it. The pin guards the consumption: an
// env-set bound must reach the leg-constructed authority — the mutation
// class it reddens under is a leg that hardcodes or ignores the knob
// (the drift the round-2 audit flagged).
//
// The pi leg carries the same construction (newPiStateAuthority also
// leaves the field to New) but is a permission-less harness by design —
// its actor has no answer_question surface (errPiActionUnsupported) —
// so a deny can never fire there; its consumption is structural (the
// Config literal no longer resolves the knob), covered by the
// construction pins in the sessionstate package.

// TestPin_2191_OpencodeLegConsumesConstructionResolution: env
// LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND=1 → the production-wired
// opencode leg's authority denies a board worker's aged ask at the
// env-resolved bound, forwarding the reject reply (with the deny
// feedback naming the resolved bound) to the harness.
func TestPin_2191_OpencodeLegConsumesConstructionResolution(t *testing.T) {
	var mu sync.Mutex
	var replies []map[string]any

	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/global/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"healthy": true, "version": "1.18.15"})
		case strings.HasPrefix(r.URL.Path, "/api/session/"):
			// The V2 namespace is absent on the pinned harness shape
			// (the with2145Harness posture): only the switchAgent probe
			// consults it; answer_question is declared unconditionally.
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/permission/") && strings.HasSuffix(r.URL.Path, "/reply"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			replies = append(replies, body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && (r.URL.Path == "/question" || r.URL.Path == "/permission"):
			// The honest post-reply registry: the ask was dropped when
			// the reply landed (the deny forward happened first — the
			// arm runs before the lease diff in every pass).
			_, _ = w.Write([]byte("[]"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	t.Setenv("LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND", "1")
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", t.TempDir())
	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, password, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	sid := "ses_w2191_leg"
	boardWorkerSessions.record(sid) // the spawner-minted claim
	authority.IngestForTest(&abiv1.Event{
		Type:      abiv1.EventType_EVENT_TYPE_INPUT_REQUEST,
		SessionId: sid,
		Input: &abiv1.InputRequest{
			Id: "per_w2191", Kind: abiv1.InputKind_INPUT_KIND_PERMISSION,
			Permission: "bash", Tool: &abiv1.ToolRef{CallId: "call_w2191"},
		},
	})
	time.Sleep(1300 * time.Millisecond) // past the 1s env-resolved bound

	stats := authority.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied,
		"the env knob reached the leg's authority through the construction site")

	mu.Lock()
	require.Len(t, replies, 1, "exactly one deny forward through the production actor")
	reply, message := replies[0]["reply"], replies[0]["message"]
	mu.Unlock()
	require.Equal(t, "reject", reply, "the bound resolves DENIED")
	msg, _ := message.(string)
	require.Contains(t, msg, "1s", "the deny feedback names the construction-resolved bound")

	// The resolution folds (the production shape: the harness's
	// INPUT_RESOLVED event lands on the stream after the reply; the
	// fold is idempotent with the lease diff's resolve-by-absence).
	authority.IngestForTest(&abiv1.Event{
		Type:      abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED,
		SessionId: sid,
		Input:     &abiv1.InputRequest{Id: "per_w2191"},
	})
	st := authority.State()
	require.NotNil(t, st.Sessions[sid], "the session stays projected")
	require.Empty(t, st.Sessions[sid].PendingInputs, "the resolution folded — the turn proceeds")
	require.EqualValues(t, 1, authority.Metrics().PermissionAskDenied, "the cumulative metric counts the deny")
}

// --- the 2.x-generation twins (#2238, the 2.4.5 port's fold-wiring leg) --
//
// The same production wiring (newStateAuthority — the real probes, the
// real actor, the real ABITranslator parser) against a 2.x-shaped
// harness. The V1 pin above stays unchanged in the same file: the
// dual-stack contract — the V1 wire byte-identical, the 2.x arms
// dispatched at construction (the /api/info body-read verdict) and
// routed through the seam (DialectV2's paths + ask_v2.go's bodies).
//
// The ingested frames are VERBATIM lines from the spike's live 2.4.5
// asks capture (pkg/agent/opencode/testdata/
// sse_events_2_4_5_asks_live.jsonl) — the fold's event consumption is
// pinned generation-neutral end to end: the raw 2.x SSE frame enters
// through the SAME Ingest seam the tracker's onRawEvent feeds
// (authority.Ingest), crosses the real parser, and projects.

// v2AskWiringServer serves the 2.x ask surface: the generation probe
// (JSON /api/info), the {data}-enveloped ask lists, and the recorded
// reply routes. The reply records (path + decoded body) land in the
// caller's slices under mu.
func v2AskWiringServer(t *testing.T, replies *[]string, bodies *[]map[string]any, listHits *[]string, formDetail string) {
	t.Helper()
	var mu sync.Mutex
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			// The generation discriminator: 2.x answers JSON with a
			// version string; 1.18.x answers the web-app HTML
			// catch-all (the pin resolves V1 — the test above's shape).
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "2.4.5"})
		case r.Method == http.MethodGet && r.URL.Path == "/session":
			_, _ = w.Write([]byte("[]"))
		case r.Method == http.MethodGet && (r.URL.Path == "/api/form" || r.URL.Path == "/api/permission/request"):
			mu.Lock()
			*listHits = append(*listHits, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/form/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(formDetail))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reply"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			*replies = append(*replies, r.URL.Path)
			*bodies = append(*bodies, body)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// Verbatim permission.asked / permission.replied frames from the spike
// capture (ses_0001 / per_0001, the .env read ask + its reply).
const v2PermissionAskedFrame = `{"id":"evt_0014","created":1796691981089,"type":"permission.asked","location":{"directory":"/tmp/opencode/port-245-spike"},"data":{"id":"per_0001","sessionID":"ses_0001","action":"read","resources":[".env"],"save":["*"],"source":{"type":"tool","messageID":"msg_0002","id":"call_mock_1"}}}`

const v2PermissionRepliedFrame = `{"id":"evt_0015","created":1796691982119,"type":"permission.replied","location":{"directory":"/tmp/opencode/port-245-spike"},"data":{"sessionID":"ses_0001","requestID":"per_0001","reply":"once"}}`

// TestPin_2238_V2DenyForwardRidesPermissionDecision: the #2127 deny
// bound on the 2.x arm — the raw 2.x permission.asked frame (action/
// resources, no V1 permission/patterns) projects through the real
// parser, the aged ask denies at the env-resolved bound, and the
// forward lands on the SESSION-SCOPED permission reply route with the
// renamed decision key (V1's `reply` → 2.x `decision`). The ask lists
// ride the 2.x routes behind the {data} envelope.
func TestPin_2238_V2DenyForwardRidesPermissionDecision(t *testing.T) {
	var replies []string
	var bodies []map[string]any
	var listHits []string
	v2AskWiringServer(t, &replies, &bodies, &listHits, "")

	t.Setenv("LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND", "1")
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", t.TempDir())
	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, password, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	boardWorkerSessions.record("ses_0001") // the spawner-minted claim
	authority.Ingest([]byte(v2PermissionAskedFrame))
	time.Sleep(1300 * time.Millisecond) // past the 1s env-resolved bound

	stats := authority.Reconcile(context.Background())
	require.Equal(t, 1, stats.PermissionAskDenied,
		"the 2.x permission.asked frame projected through the real parser and the bound denied it")

	require.Len(t, replies, 1, "exactly one deny forward through the production actor")
	require.Equal(t, "/api/session/ses_0001/permission/per_0001/reply", replies[0],
		"the 2.x reply route is session-scoped")
	require.Equal(t, "reject", bodies[0]["decision"], "the deny decision rides the renamed key")
	msg, _ := bodies[0]["message"].(string)
	require.Contains(t, msg, "1s", "the deny feedback names the construction-resolved bound")

	// The store's ask lists rode the 2.x routes (the construction-pinned
	// arm) — the lease diff's resolve-by-absence leg ran against
	// /api/form + /api/permission/request, never the V1 routes.
	require.Contains(t, listHits, "/api/form")
	require.Contains(t, listHits, "/api/permission/request")

	// The resolution folds from the RAW 2.x frame (permission.replied —
	// requestID key): the fold stays generation-neutral on the clear
	// half too.
	authority.Ingest([]byte(v2PermissionRepliedFrame))
	st := authority.State()
	require.NotNil(t, st.Sessions["ses_0001"], "the session stays projected")
	require.Empty(t, st.Sessions["ses_0001"].PendingInputs, "the 2.x resolution folded")
	require.EqualValues(t, 1, authority.Metrics().PermissionAskDenied)
}

// Verbatim form.created / form.replied frames from the spike capture
// (ses_0002 / frm_0001, the question-tool ask + its answer).
const v2FormCreatedFrame = `{"id":"evt_0039","created":1796691983587,"type":"form.created","location":{"directory":"/tmp/opencode/port-245-spike"},"data":{"form":{"id":"frm_0001","sessionID":"ses_0002","title":"Questions","metadata":{"kind":"question","tool":{"messageID":"msg_0005","id":"call_mock_1"}},"fields":[{"key":"q0","title":"Flavor","description":"Pick a flavor for the port","type":"string","options":[{"value":"Dual-stack first (Recommended)","label":"Dual-stack first (Recommended)","description":"Keep 1.18.35 alive behind a version check"},{"value":"Hard cut","label":"Hard cut","description":"Port everything, flip at the soak"}],"custom":true}]}}}`

const v2FormRepliedFrame = `{"id":"evt_0060","created":1796692112962,"type":"form.replied","location":{"directory":"/tmp/opencode/port-245-spike"},"data":{"id":"frm_0001","sessionID":"ses_0002","answer":{"q0":"Dual-stack first (Recommended)"}}}`

// The form-detail body the 2.x route serves for frm_0001 ({data:
// Form.Detail} — the fixture's form record, enveloped).
const v2FormDetailBody = `{"data":{"id":"frm_0001","sessionID":"ses_0002","title":"Questions","metadata":{"kind":"question","tool":{"messageID":"msg_0005","id":"call_mock_1"}},"fields":[{"key":"q0","title":"Flavor","description":"Pick a flavor for the port","type":"string","options":[{"value":"Dual-stack first (Recommended)","label":"Dual-stack first (Recommended)","description":"Keep 1.18.35 alive behind a version check"},{"value":"Hard cut","label":"Hard cut","description":"Port everything, flip at the soak"}],"custom":true}]}}`

// TestPin_2238_V2QuestionAnswerThroughForms: the fold's question answer
// path on the 2.x arm — the raw form.created frame projects the pending
// QUESTION (the real parser's form arm), the Act answer routes through
// the seam (the form-detail read for the field key, then the
// {answer: {fieldKey: value}} reply POST), and the raw form.replied
// frame folds the resolution. The V1 half of this path is pinned by the
// unchanged V1 tests (the {answers: [[…]]} wire).
func TestPin_2238_V2QuestionAnswerThroughForms(t *testing.T) {
	var replies []string
	var bodies []map[string]any
	var listHits []string
	v2AskWiringServer(t, &replies, &bodies, &listHits, v2FormDetailBody)

	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", t.TempDir())
	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, password, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	authority.Ingest([]byte(v2FormCreatedFrame))
	st := authority.State()
	require.NotNil(t, st.Sessions["ses_0002"], "the form ask projected a session record")
	require.Len(t, st.Sessions["ses_0002"].PendingInputs, 1, "the pending QUESTION folded from the raw 2.x frame")
	require.Equal(t, "frm_0001", st.Sessions["ses_0002"].PendingInputs[0].GetId())

	res, err := authority.Act(context.Background(), connect.NewRequest(&abiv1.ActionRequest{
		SessionId: "ses_0002",
		Action: &abiv1.ActionRequest_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputAction{
			InputId:   "frm_0001",
			OptionIds: []string{"Dual-stack first (Recommended)"},
		}},
	}))
	require.NoError(t, err)
	require.Equal(t, "frm_0001", res.Msg.GetAnswerQuestion().GetInputId())

	// The reply went through the seam: the SESSION-SCOPED form route
	// with the {answer: {q0: value}} body (the field key read from the
	// form-detail route).
	require.Len(t, replies, 1)
	require.Equal(t, "/api/session/ses_0002/form/frm_0001/reply", replies[0])
	require.Equal(t, map[string]any{
		"answer": map[string]any{"q0": "Dual-stack first (Recommended)"},
	}, bodies[0])

	// The resolution folds from the raw form.replied frame.
	authority.Ingest([]byte(v2FormRepliedFrame))
	st = authority.State()
	require.Empty(t, st.Sessions["ses_0002"].PendingInputs, "the 2.x form resolution folded")
}

// --- #2238 r2: the fold's STORE-EVIDENCE arms — the same dual-stack pins --
//
// The store reader's other generation-dispatched arms (the live-turn
// registry read and the message-evidence walk) get the same pin
// treatment as the ask surface above: the 2.x arms dispatched on the
// construction-pinned verdict, the V1 arms byte-identical. The V1 wire
// itself is pinned by the unchanged V1 stubs (messagePresenceStub's
// X-Next-Cursor pages, the SessionStates drift pins, TestPin_2191) —
// the pins here pin the DISPATCH boundary: which routes each
// generation's store read actually consults.

// v2StoreEvidenceServer serves the 2.x store surfaces the fold's
// reader arms read: the generation probe (JSON /api/info), the V1
// session list (the client's own ListSessions arm — unpinned in these
// pins; the client-leg latch is a different leg's wiring), the
// presence-only active map, and the body-cursored message history.
// Every request's path+query lands in hits under mu.
func v2StoreEvidenceServer(t *testing.T, hits *[]string, active, msgPage1, msgPage2 string) {
	t.Helper()
	var mu sync.Mutex
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		*hits = append(*hits, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "2.4.5"})
		case r.Method == http.MethodGet && r.URL.Path == "/session":
			_, _ = w.Write([]byte(`[{"id":"ses_ev","title":"t"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/active":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(active))
		case r.Method == http.MethodGet && r.URL.Path == "/session/status":
			// POISON: the 2.x arm must never consult the V1 registry.
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodGet && (r.URL.Path == "/api/form" || r.URL.Path == "/api/permission/request"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/ses_ev/message":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(msgPage1))
				return
			}
			_, _ = w.Write([]byte(msgPage2))
		case r.Method == http.MethodGet && r.URL.Path == "/session/ses_ev/message":
			// POISON: the 2.x arm must never page the V1 route.
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// v2MsgPage1 / v2MsgPage2 are the body-cursored typed-union pages of
// the 2.x message history for ses_ev: page 1 carries an assistant item
// (msg_ev_a — one text part + one TOOL content part) and a user item
// (msg_ev_u) with cursor.next pointing deeper; page 2 carries one more
// assistant item and NO next cursor (exhaustion — absence proven /
// count complete). The item shapes follow the pinned 2.4.5 spec
// (Session.Message.Info's union: top-level id + type; the assistant
// items' content[] parts).
const v2MsgPage1 = `{"data":[{"id":"msg_ev_a","type":"assistant","content":[{"type":"text","id":"pt_t0","text":"the turn's reply"},{"type":"tool","id":"pt_tool0","name":"bash"}]},{"id":"msg_ev_u","type":"user","text":"hi"}],"cursor":{"next":"pg2"}}`

const v2MsgPage2 = `{"data":[{"id":"msg_ev_b","type":"assistant","content":[{"type":"text","id":"pt_t1","text":"second turn"}]}],"cursor":{"next":null}}`

// TestPin_2238_V2MessageEvidenceWalk: the message-evidence walk's 2.x
// arm — the presence scan pages the BODY-CURSOR route (cursor.next
// rides the envelope, never the X-Next-Cursor header; the opaque
// cursor passes verbatim), membership reads the typed union's
// top-level ids, absence is proven only at cursor exhaustion, and the
// recount counts assistant items + TOOL content parts. The V1 walk's
// wire stays pinned by messagePresenceStub's before/X-Next-Cursor
// pages (byte-identical — those tests are unchanged).
func TestPin_2238_V2MessageEvidenceWalk(t *testing.T) {
	var hits []string
	v2StoreEvidenceServer(t, &hits, `{"data":{}}`, v2MsgPage1, v2MsgPage2)

	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}

	// Presence: msg_ev_a is found (page 1), msg_ev_gone is ABSENT —
	// proven only after page 2's cursor exhaustion, so the walk pages
	// both.
	present, err := r.MessagePresence(context.Background(), "ses_ev", []string{"msg_ev_a", "msg_ev_gone"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"msg_ev_a": true, "msg_ev_gone": false}, present)

	// The presence tail (tsk-windy-magnet-pearls): ONE page of the newest
	// records, never the body cursor — page 1's assistant item (one TOOL
	// content part) and user item, chronological.
	tail, err := r.SessionPresenceTail(context.Background(), "ses_ev", sessionstate.PresenceTailLimit)
	require.NoError(t, err)
	require.Len(t, tail.Messages, 2, "the tail is the newest page only")
	require.Equal(t, "assistant", tail.Messages[len(tail.Messages)-1].Kind)
	require.Len(t, tail.Messages[len(tail.Messages)-1].Tools, 1, "the TOOL content part rides the tail")

	// The dispatch boundary: the presence walk paged the 2.x route (the
	// first page, then the opaque body cursor one page deeper); the tail
	// read ONE page at the tail limit; the V1 message route was never
	// consulted.
	firstPages, cursorPages, tailPages := 0, 0, 0
	for _, h := range hits {
		switch h {
		case "/api/session/ses_ev/message?limit=50":
			firstPages++
		case "/api/session/ses_ev/message?limit=50&cursor=pg2":
			cursorPages++
		case "/api/session/ses_ev/message?limit=10":
			tailPages++
		}
	}
	require.Equal(t, 1, firstPages, "the presence walk opened the 2.x first page")
	require.Equal(t, 1, cursorPages, "the presence walk followed the body cursor one page deeper (the opaque cursor passes verbatim)")
	require.Equal(t, 1, tailPages, "the presence tail is ONE page of the newest records — never a history walk")
	require.NotContains(t, hits, "/session/ses_ev/message?limit=50", "the V1 evidence route stays unconsulted on the 2.x arm")
}

// TestPin_2238_V2LiveRegistryRead: the live-turn registry's 2.x arm —
// the #1722 settle-gate evidence reads the presence-only active map
// (GET /api/session/active; presence renders as the lane-6 live-turn
// word), never V1's GET /session/status. A session present in the
// active map seeds LiveBusy.
func TestPin_2238_V2LiveRegistryRead(t *testing.T) {
	var hits []string
	v2StoreEvidenceServer(t, &hits, `{"data":{"ses_ev":{"type":"running"}}}`, v2MsgPage1, v2MsgPage2)

	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}

	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err)
	require.NotNil(t, seeds["ses_ev"])
	require.True(t, seeds["ses_ev"].LiveBusy, "the active map's presence seeds the live-busy verdict")

	require.Contains(t, hits, "/api/session/active?", "the registry read rode the 2.x active map")
	require.NotContains(t, hits, "/session/status", "the V1 registry route stays unconsulted on the 2.x arm")
	// The ask lists rode their 2.x arms too — one verdict, one pass.
	require.Contains(t, hits, "/api/form?")
	require.Contains(t, hits, "/api/permission/request?")
}

// TestPin_2238_V1StoreArmsUnchanged: the dispatch boundary's V1 half —
// the probe's body-read discrimination (200 + the 1.18.x HTML
// catch-all ⇒ the 1.x line, definitively) latches the V1 verdict, and
// every store arm then consults the V1 routes: the five-value
// /session/status registry and the /question + /permission bare-array
// lists. The V1 evidence pages themselves are pinned by the unchanged
// messagePresenceStub family (byte-identical wire).
func TestPin_2238_V1StoreArmsUnchanged(t *testing.T) {
	var hits []string
	var mu sync.Mutex
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		hits = append(hits, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			// The REAL 1.18.x shape: the web-app HTML catch-all answers
			// 200 here — only the decoded body discriminates.
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><html><body>opencode</body></html>`))
		case r.Method == http.MethodGet && r.URL.Path == "/session":
			_, _ = w.Write([]byte(`[{"id":"ses_v1","title":"t"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/session/status":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ses_v1":{"type":"busy"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/active":
			// POISON: the V1 arm must never consult the 2.x registry.
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodGet && (r.URL.Path == "/question" || r.URL.Path == "/permission"):
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/session/ses_v1/message":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}

	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err)
	require.True(t, seeds["ses_v1"].LiveBusy, "the V1 five-value registry's busy seeds the live-busy verdict")

	require.Contains(t, hits, "/session/status?", "the V1 registry route stays the V1 arm's read")
	require.Contains(t, hits, "/question?", "the V1 ask list stays the V1 arm's read")
	require.Contains(t, hits, "/permission?", "the V1 permission list stays the V1 arm's read")
	require.NotContains(t, hits, "/api/session/active", "the 2.x registry route stays unconsulted on the V1 arm")
	require.NotContains(t, hits, "/api/form", "the 2.x ask lists stay unconsulted on the V1 arm")

	// The evidence walk on the V1 arm: the before/X-Next-Cursor pages
	// (the stub serves the V1 shape — an empty page, cursor exhausted).
	present, err := r.MessagePresence(context.Background(), "ses_v1", []string{"msg_gone"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"msg_gone": false}, present)
	require.Contains(t, hits, "/session/ses_v1/message?limit=50", "the V1 evidence route stays the V1 arm's page")
}
