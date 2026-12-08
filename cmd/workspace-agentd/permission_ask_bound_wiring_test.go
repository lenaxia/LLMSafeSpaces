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
