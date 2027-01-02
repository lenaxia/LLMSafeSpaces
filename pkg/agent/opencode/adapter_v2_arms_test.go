// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_v2_arms_test.go — the wire-shape pins for the Adapter's
// generation-dispatched V2 arms (the opencode 2.x port lane, story 2:
// "the Adapter onto the dual-stack arms"). The gate (pin_gate_test.go)
// proves the five verbs SURVIVE a 2.x server; these pins prove the
// WIRE each verb speaks — route, payload, and response mapping — plus
// the other half of the story's contract:
//
//   - every V2 arm is reached through the REAL dispatch (the adapter
//     resolves via resolveWorkspaceClient → the /api/info body-read
//     probe pins the client 2.x — no hand-pinned construction), so
//     what is under test is the production path exactly;
//   - the V1 path for 1.x pods is BYTE-IDENTICAL to the pre-dispatch
//     posture: the same routes, the same order, the same bodies, with
//     story 1's ONE generation probe at the resolve and nothing else
//     added (the rollback state unaffected).
//
// The fixture (v2WireFake) is one fake speaking BOTH dialects: gen2x
// answers /api/info with the live-observed 2.x JSON ({"version":…});
// gen2x=false answers the live-observed 1.18.x HTML catch-all (the
// silent-200 trap — the probe must read the BODY, never the status).
// Every request is recorded with its full RequestURI and body, so the
// pins assert exact wire sequences, not just membership.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// wireRecord is one observed request: method, full request URI
// (path + query), and the raw body.
type wireRecord struct {
	method string
	uri    string
	body   string
}

func (r wireRecord) String() string { return r.method + " " + r.uri + " " + r.body }

// v2WireFake is a dual-dialect opencode stand-in with a full wire
// log. gen2x selects the dialect on /api/info (the probe's only
// discriminator); route payloads are registered per test through
// respond (keyed "METHOD /path" — the query is stripped for keying
// but recorded in the log) or respondQuery (same keying, the handler
// receives the parsed query — the cursor-walk pins need
// query-sensitive pages). Unregistered /api/* routes 404; on the
// 1.x dialect the deleted-V1-group fallthrough mirrors the live 2.x
// server (POST → 405, other verbs → the HTML catch-all) so a
// mis-routed V1 call fails loudly, exactly as production did.
type v2WireFake struct {
	*httptest.Server
	mu           sync.Mutex
	log          []wireRecord
	gen2x        bool
	respond      map[string]func(w http.ResponseWriter, body string)
	respondQuery map[string]func(w http.ResponseWriter, q url.Values, body string)
}

func newV2WireFake(t *testing.T, gen2x bool) *v2WireFake {
	t.Helper()
	f := &v2WireFake{
		gen2x: gen2x,
		respond: map[string]func(w http.ResponseWriter, body string){
			// The MCP-status routes the #1312 create wait polls (the
			// wait moved from the service's raw create onto the seam):
			// all-connected on both generations, so the wait settles in
			// one poll and the wire pins below see exactly one GET.
			"GET /mcp": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"llmsafespaces":{"status":"connected"}}`)
			},
			"GET /api/mcp": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[{"name":"llmsafespaces","status":{"status":"connected"}}]}`)
			},
			"POST /api/session": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v2","title":"t2","time":{"created":1700000000000,"updated":1700000001000,"busy":1700000002000,"idle":1700000001500},"cost":0.5,"tokens":{"input":10,"output":20}}}`)
			},
			"GET /api/session": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":[{"id":"ses_v2","title":"gate","time":{"created":1700000000000,"updated":1700000001000,"busy":0,"idle":1700000001500}}],"cursor":{"next":null}}`)
			},
			"GET /api/session/ses_v2": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v2","title":"gate","time":{"created":1700000000000,"updated":1700000001000,"busy":0,"idle":1700000001500}}}`)
			},
			"GET /api/session/ses_v2/message": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":[`+
					`{"id":"msg_b","type":"assistant","time":{"created":4,"completed":5},"content":[{"type":"text","id":"pt_b","text":"B"}],"finish":"stop"},`+
					`{"id":"msg_a","type":"assistant","time":{"created":2,"completed":3},"content":[{"type":"text","id":"pt_a","text":"A"}],"finish":"stop"},`+
					`{"id":"msg_u","type":"user","time":{"created":1},"text":"hello"}`+
					`],"cursor":{"next":null}}`)
			},
			"POST /api/session/ses_v2/prompt": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":{"id":"msg_u","sessionID":"ses_v2"}}`)
			},
			"POST /api/session/ses_v2/model": func(w http.ResponseWriter, _ string) {
				w.WriteHeader(http.StatusNoContent)
			},
			// The 1.x dialect's V1 routes (the rollback wire).
			"POST /session": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v1","title":"t1","status":{"type":"idle"}}}`)
			},
			"GET /session": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":[{"id":"ses_v1","title":"gate","status":{"type":"idle"}}]}`)
			},
			"GET /session/ses_v1": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":{"id":"ses_v1","title":"gate","status":{"type":"idle"}}}`)
			},
			"GET /session/ses_v1/message": func(w http.ResponseWriter, _ string) {
				// V1 store shape: a BARE array (the 2.x {data,cursor}
				// envelope is the V2 store's).
				writeJSON(w, http.StatusOK, `[{"id":"m1","info":{"role":"user"},"parts":[{"type":"text","text":"hello"}]}]`)
			},
			"POST /session/ses_v1/message": func(w http.ResponseWriter, _ string) {
				writeJSON(w, http.StatusOK, `{"data":{"id":"m1","info":{"role":"assistant"},"parts":[{"type":"text","text":"hi"}]}}`)
			},
		},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec := wireRecord{r.Method, r.URL.RequestURI(), ""}
		if r.Method != http.MethodGet {
			rec.body = string(body)
		}
		f.mu.Lock()
		f.log = append(f.log, rec)
		f.mu.Unlock()
		if f.respondQuery != nil {
			if h, ok := f.respondQuery[r.Method+" "+r.URL.Path]; ok {
				h(w, r.URL.Query(), rec.body)
				return
			}
		}
		if h, ok := f.respond[r.Method+" "+r.URL.Path]; ok {
			h(w, rec.body)
			return
		}
		switch {
		case r.URL.Path == "/api/info":
			if f.gen2x {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"version":"2.4.5","pid":421}`))
				return
			}
			// 1.18.x: the web-app HTML catch-all — 200 text/html, the
			// silent-200 trap (live-probed on the 1.18.35 binary).
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html><html><body>opencode</body></html>"))
			return
		case strings.HasPrefix(r.URL.Path, "/api/"):
			writeJSON(w, http.StatusNotFound, `{"_tag":"RouteNotFound"}`)
		default:
			// The deleted V1 route group as the live 2.x server answers
			// it: POST → 405, everything else → the HTML catch-all.
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html><html><body>opencode</body></html>"))
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// wire returns a copy of the full request log (method + URI + body).
func (f *v2WireFake) wire() []wireRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]wireRecord, len(f.log))
	copy(out, f.log)
	return out
}

// adapterAt wires an Adapter whose resolutions and calls land at the
// fake — the REAL production path (resolveWorkspaceClient's probe
// pins the generation; no hand-pinned client anywhere).
func adapterAt(t *testing.T, f *v2WireFake) *Adapter {
	t.Helper()
	hostPort := f.URL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)
	pw, ip := staticResolver(parts[0], testPassword)
	return NewAdapter(pw, ip, zap.NewNop(),
		WithAdapterHTTPClient(f.Client()),
		WithAdapterPort(port))
}

// probeRecord is the one generation probe a resolved client costs
// (generation.go — the /api/info body read).
var probeRecord = wireRecord{http.MethodGet, "/api/info", ""}

// activeRegistryRecord is the 2.x live-registry read (#2596): a busy
// row or an open transcript tail costs one, to tell a running turn from
// one whose process died.
var activeRegistryRecord = wireRecord{http.MethodGet, "/api/session/active", ""}

// interruptedRowRecord is the first read of the open-tail liveness
// check (interruptedTurnV2 brackets the registry read with two row
// reads; a row that reads idle stops there, no registry read).
var interruptedRowRecord = wireRecord{http.MethodGet, "/api/session/ses_v2", ""}

// mcpWaitRecordV1/mcpWaitRecordV2 are the #1312 MCP-startup wait's
// single poll on the create path (the wait moved from the service's
// raw create onto the seam — all-connected fakes settle in one GET).
var (
	mcpWaitRecordV1 = wireRecord{http.MethodGet, "/mcp", ""}
	mcpWaitRecordV2 = wireRecord{http.MethodGet, "/api/mcp", ""}
)

// --- The five verbs' V2 wire shapes (2.x pods) --------------------

// TestAdapterV2Arms_CreateSession pins the create arm: POST /api/session
// (never the deleted V1 POST /session), the port's body shape, and the
// row → session.Session mapping (status from the execution markers,
// started/completed from created/idle, cost from the row's accounting).
// The #1312 MCP-startup wait rides first (GET /api/mcp — the wait's
// 2.x status route, moved from the service's raw create onto the seam).
func TestAdapterV2Arms_CreateSession(t *testing.T) {
	f := newV2WireFake(t, true)
	a := adapterAt(t, f)
	s, err := a.CreateSession(context.Background(), "u-1", "ws-1", "t2")
	require.NoError(t, err)
	require.NotNil(t, s)
	assert.Equal(t, []wireRecord{
		probeRecord,
		mcpWaitRecordV2,
		{http.MethodPost, "/api/session", `{"title":"t2"}`},
	}, f.wire(), "the create arm's exact wire (probe + the moved MCP wait + the create)")
	assert.Equal(t, "ses_v2", s.ID)
	assert.Equal(t, "ws-1", s.WorkspaceID)
	assert.Equal(t, "t2", s.Title)
	assert.Equal(t, session.StatusBusy, s.Status, "busy marker (1700000002000) newer than idle (1700000001500) ⇒ a running turn")
	require.NotNil(t, s.Time)
	assert.Equal(t, int64(1700000000000), s.Time.StartedAt.UnixMilli(), "started = created")
	require.NotNil(t, s.Time.CompletedAt)
	assert.Equal(t, int64(1700000001500), s.Time.CompletedAt.UnixMilli(), "completed = the idle marker (the last execution end)")
	require.NotNil(t, s.Cost)
	assert.Equal(t, int64(10), s.Cost.InputTokens)
	assert.Equal(t, int64(20), s.Cost.OutputTokens)
	assert.Equal(t, int64(30), s.Cost.TotalTokens)
	assert.InDelta(t, 0.5, s.Cost.CostUSD, 1e-9)
}

// TestAdapterV2Arms_GetSession pins the by-ID resolve: GET
// /api/session/:id (never the V1 GET that answers the HTML catch-all),
// and the typed not-found verdict on the 2.x error tag — the #1340
// verdict the V1 arm produces via httpSessionError.
func TestAdapterV2Arms_GetSession(t *testing.T) {
	f := newV2WireFake(t, true)
	a := adapterAt(t, f)
	s, err := a.GetSession(context.Background(), "u-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	require.NotNil(t, s)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2", ""},
	}, f.wire())
	assert.Equal(t, "ses_v2", s.ID)
	assert.Equal(t, session.StatusIdle, s.Status, "no busy marker ⇒ idle")

	t.Run("typed not-found verdict", func(t *testing.T) {
		f.respond["GET /api/session/ses_missing"] = func(w http.ResponseWriter, _ string) {
			writeJSON(w, http.StatusNotFound, `{"_tag":"SessionNotFoundError","message":"session not found"}`)
		}
		_, err := a.GetSession(context.Background(), "u-1", "ws-1", "ses_missing")
		require.Error(t, err)
		assert.True(t, errors.Is(err, agent.ErrSessionNotFound),
			"the 2.x tagged 404 must surface the shared not-found sentinel, got: %v", err)
	})
}

// TestAdapterV2Arms_ListSessions pins the list arm: the CURSOR walk
// over GET /api/session pages to exhaustion (V1 returned the full
// array; 2.x pages at 50 with observable exhaustion) and the row
// mapping.
func TestAdapterV2Arms_ListSessions(t *testing.T) {
	f := newV2WireFake(t, true)
	// Page one carries a continuation cursor; page two (requested as
	// /api/session?cursor=c2) ends the walk. The handler key is
	// path-only — the query rides the log, the dispatch counts pages.
	calls := 0
	f.respond["GET /api/session"] = func(w http.ResponseWriter, _ string) {
		calls++
		if calls == 1 {
			writeJSON(w, http.StatusOK, `{"data":[{"id":"ses_v2","title":"gate","time":{"created":1700000000000,"updated":1700000001000,"busy":0,"idle":1700000001500}}],"cursor":{"next":"c2"}}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"data":[{"id":"ses_v3","title":"page2","time":{"created":1700000003000,"updated":1700000004000}}],"cursor":{"next":null}}`)
	}
	a := adapterAt(t, f)
	list, err := a.ListSessions(context.Background(), "u-1", "ws-1")
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "ses_v2", list[0].ID)
	assert.Equal(t, "ws-1", list[0].WorkspaceID)
	assert.Equal(t, session.StatusIdle, list[0].Status)
	assert.Equal(t, "ses_v3", list[1].ID)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session", ""},
		{http.MethodGet, "/api/session?cursor=c2", ""},
	}, f.wire(), "the cursor walk to exhaustion")
}

// TestAdapterV2Arms_GetHistoryPage pins the history arm: the paged
// GET /api/session/:id/message?limit=200 (the 2.x store is CURSORED —
// the walk pages at the route's legal limit until the body cursor
// exhausts), newest-first reversed into the platform's oldest-first
// order, the limit applied to the NEWEST N, and the message mapping
// (user text part, assistant text part with part ids, model
// attribution).
func TestAdapterV2Arms_GetHistoryPage(t *testing.T) {
	f := newV2WireFake(t, true)
	a := adapterAt(t, f)
	msgs, err := a.GetHistoryPage(context.Background(), "u-1", "ws-1", "ses_v2", 2)
	require.NoError(t, err)
	require.Len(t, msgs, 2, "newest 2 of the 3-row store")
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2/message?limit=200", ""},
		interruptedRowRecord, // #2596: the fixture's tail has no idle record (an open turn), so the liveness check reads the row (idle: it stops there)
	}, f.wire(), "the V2 store read pages at the route's hard limit; the newest-N slice is client-side")
	// Chronological order, oldest of the newest page first.
	assert.Equal(t, "msg_a", msgs[0].ID)
	assert.Equal(t, session.MessageAssistant, msgs[0].Type)
	require.Len(t, msgs[0].Parts, 1)
	assert.Equal(t, session.PartText, msgs[0].Parts[0].Type)
	assert.Equal(t, "A", msgs[0].Parts[0].Text)
	assert.Equal(t, "pt_a", msgs[0].Parts[0].ID)
	assert.Equal(t, "msg_b", msgs[1].ID)
}

// TestAdapterV2Arms_GetHistory pins the full-list form: limit 0 keeps
// every row (the user message included, mapped from the 2.x top-level
// text field).
func TestAdapterV2Arms_GetHistory(t *testing.T) {
	f := newV2WireFake(t, true)
	a := adapterAt(t, f)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	require.Len(t, msgs, 3)
	assert.Equal(t, "msg_u", msgs[0].ID)
	assert.Equal(t, session.MessageUser, msgs[0].Type)
	require.Len(t, msgs[0].Parts, 1)
	assert.Equal(t, "hello", msgs[0].Parts[0].Text)
}

// TestAdapterV2Arms_Send pins the synchronous-send translation: the
// model override lands on the SESSION route FIRST (2.x has no
// per-prompt override), the prompt body is the flat {text, delivery}
// inbox shape with the Admission knob mapping SendAsync's, and the
// completed exchange is the turn's TERMINAL assistant message awaited
// over the message store (the V1 blocking POST's contract, preserved).
func TestAdapterV2Arms_Send(t *testing.T) {
	f := newV2WireFake(t, true)
	a := adapterAt(t, f)
	msg, err := a.Send(context.Background(), "u-1", "ws-1", "ses_v2", "hello", session.SendOpts{})
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodPost, "/api/session/ses_v2/prompt", `{"text":"hello","delivery":"queue"}`},
		{http.MethodGet, "/api/session/ses_v2/message", ""},
	}, f.wire(), "prompt (queue delivery, the V1 blocking posture) then the ONE store poll that finds the terminal exchange")
	assert.Equal(t, "msg_b", msg.ID, "the turn's terminal assistant message — newest finished exchange above the anchor")
	require.Len(t, msg.Parts, 1)
	assert.Equal(t, "B", msg.Parts[0].Text)

	t.Run("per-message model selection lands on the session route first", func(t *testing.T) {
		f2 := newV2WireFake(t, true)
		a2 := adapterAt(t, f2)
		msg, err := a2.Send(context.Background(), "u-1", "ws-1", "ses_v2", "hello",
			session.SendOpts{Model: &session.ModelRef{ID: "gpt-4o", Provider: "openai"}})
		require.NoError(t, err)
		require.NotNil(t, msg)
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodPost, "/api/session/ses_v2/model", `{"model":{"id":"gpt-4o","providerID":"openai"}}`},
			{http.MethodPost, "/api/session/ses_v2/prompt", `{"text":"hello","delivery":"queue"}`},
			{http.MethodGet, "/api/session/ses_v2/message", ""},
		}, f2.wire(), "the session model set PRECEDES the admission (the SetSessionModel/SPA discipline)")
	})

	t.Run("steer admission maps to steer delivery", func(t *testing.T) {
		f3 := newV2WireFake(t, true)
		a3 := adapterAt(t, f3)
		_, err := a3.Send(context.Background(), "u-1", "ws-1", "ses_v2", "hello",
			session.SendOpts{Admission: session.AdmissionSteer})
		require.NoError(t, err)
		prompt := f3.wire()[1]
		assert.Equal(t, `{"text":"hello","delivery":"steer"}`, prompt.body,
			"the Admission knob maps exactly as SendAsync's (steer cuts into the running turn)")
	})
}

// --- The 1.x half: the V1 path byte-identical ----------------------

// TestAdapterV1Path_ByteIdentical pins the rollback state's wire for
// the five dispatched verbs on a 1.x pod: story 1's ONE generation
// probe at the resolve, then the V1 routes in the pre-dispatch order
// and byte shape — NOTHING added by the 2.x arms. (This pin is run
// unchanged on the pre-dispatch tree for the story's identity
// evidence: same assertions, same result.)
//
// The raw-create seam story (#2255 lane, story 3) added ONE V1 record
// to the create sequence: the #1312 MCP-startup wait's single GET
// /mcp poll — moved here from the service's raw create, where the
// same poll ran before the same POST. The PLATFORM wire (what the
// 1.x pod sees from the session-create flow) is unchanged by the
// move; this pin's create rows now document the seam's honest wire.
func TestAdapterV1Path_ByteIdentical(t *testing.T) {
	f := newV2WireFake(t, false)
	a := adapterAt(t, f)
	ctx := context.Background()

	t.Run("CreateSession titled", func(t *testing.T) {
		before := len(f.wire())
		_, err := a.CreateSession(ctx, "u-1", "ws-1", "t1")
		require.NoError(t, err)
		assert.Equal(t, []wireRecord{
			probeRecord,
			mcpWaitRecordV1,
			{http.MethodPost, "/session", `{"title":"t1"}`},
		}, f.wire()[before:])
	})

	t.Run("CreateSession untitled omits the key", func(t *testing.T) {
		before := len(f.wire())
		_, err := a.CreateSession(ctx, "u-1", "ws-1", "")
		require.NoError(t, err)
		assert.Equal(t, []wireRecord{
			probeRecord,
			mcpWaitRecordV1,
			{http.MethodPost, "/session", `{}`},
		}, f.wire()[before:])
	})

	t.Run("GetSession", func(t *testing.T) {
		before := len(f.wire())
		_, err := a.GetSession(ctx, "u-1", "ws-1", "ses_v1")
		require.NoError(t, err)
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/session/ses_v1", ""},
		}, f.wire()[before:])
	})

	t.Run("ListSessions", func(t *testing.T) {
		before := len(f.wire())
		_, err := a.ListSessions(ctx, "u-1", "ws-1")
		require.NoError(t, err)
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/session", ""},
		}, f.wire()[before:])
	})

	t.Run("GetHistoryPage", func(t *testing.T) {
		before := len(f.wire())
		_, err := a.GetHistoryPage(ctx, "u-1", "ws-1", "ses_v1", 50)
		require.NoError(t, err)
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/session/ses_v1/message?limit=50", ""},
		}, f.wire()[before:])
	})

	t.Run("Send", func(t *testing.T) {
		before := len(f.wire())
		_, err := a.Send(ctx, "u-1", "ws-1", "ses_v1", "hello", session.SendOpts{})
		require.NoError(t, err)
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodPost, "/session/ses_v1/message", `{"parts":[{"text":"hello","type":"text"}]}`},
		}, f.wire()[before:])
	})
}
