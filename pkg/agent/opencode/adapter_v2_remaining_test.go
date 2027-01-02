// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// adapter_v2_remaining_test.go — the wire-shape pins for the #2269
// verbs' generation-dispatched V2 arms (the remaining-verbs story).
// The gate (pin_gate_test.go, full-surface since #2269) proves every
// verb SURVIVES a 2.x server; these pins prove the WIRE each ported
// verb speaks — route, payload, and response mapping — plus the V1
// byte-identity half of the story's contract:
//
//   - every V2 arm is reached through the REAL dispatch (the adapter
//     resolves via resolveWorkspaceClient → the /api/info body-read
//     probe pins the client 2.x — no hand-pinned construction), so
//     what is under test is the production path exactly;
//   - the V1 path for 1.x pods is BYTE-IDENTICAL to the pre-port
//     posture (TestAdapterV1Path_RemainingVerbs): same routes, same
//     order, same bodies, with the ONE generation probe at the resolve
//     and nothing else added (the rollback state unaffected).
//
// The fixture (v2WireFake) and its discipline are
// adapter_v2_arms_test.go's.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// armFormID/armPermissionID are the pending-ask fixtures on the arms
// fake's session ses_v2 (the 2.x id prefixes: frm_ / per_).
const (
	armFormID       = "frm_2"
	armPermissionID = "per_2"
)

// registerAskRoutes arms the fake with the 2.x pending-ask surface:
// the global form + permission lists (session ses_v2), the
// session-scoped reply/cancel routes, and the 1.x dialect's V1
// ask-surface twins (the rollback wire).
func registerAskRoutes(f *v2WireFake) {
	f.respond["GET /api/form"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[`+
			`{"id":"`+armFormID+`","sessionID":"ses_v2","title":"Pick one","fields":[`+
			`{"key":"choice","title":"Pick one","description":"Choose","type":"select","options":[{"value":"yes","label":"Yes"},{"value":"no","label":"No"}]}`+
			`]}`+
			`]}`)
	}
	f.respond["GET /api/permission/request"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[`+
			`{"id":"`+armPermissionID+`","sessionID":"ses_v2","action":"bash","resources":["**"],"save":["once"]}`+
			`]}`)
	}
	f.respond["POST /api/session/ses_v2/form/"+armFormID+"/reply"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusNoContent)
	}
	f.respond["DELETE /api/session/ses_v2/form/"+armFormID] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusNoContent)
	}
	f.respond["POST /api/session/ses_v2/permission/"+armPermissionID+"/reply"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusNoContent)
	}
	// The 1.x dialect's ask-surface wire (V1 shapes: bare arrays, the
	// que_ prefix, the sessionless reply/reject routes).
	f.respond["GET /question"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `[{"id":"que_1","sessionID":"ses_v1","questions":[{"question":"Pick?","header":"Pick","options":[{"label":"Yes","description":""}]}]}]`)
	}
	f.respond["GET /permission"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `[{"id":"per_1","sessionID":"ses_v1","permission":"bash","patterns":["**"]}]`)
	}
	f.respond["POST /question/que_1/reply"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusOK)
	}
	f.respond["POST /question/que_1/reject"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusOK)
	}
	f.respond["POST /permission/per_1/reply"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusOK)
	}
}

// --- The #2269 verbs' V2 wire shapes (2.x pods) --------------------

// TestAdapterV2Arms_RenameSession pins the rename arm: PATCH
// /api/session/:id (never the V1 PATCH that answered the HTML
// catch-all), the {title} body, and the 204 posture.
func TestAdapterV2Arms_RenameSession(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["PATCH /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusNoContent)
	}
	a := adapterAt(t, f)
	require.NoError(t, a.RenameSession(context.Background(), "u-1", "ws-1", "ses_v2", "renamed"))
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodPatch, "/api/session/ses_v2", `{"title":"renamed"}`},
	}, f.wire())
}

// TestAdapterV2Arms_DeleteSession pins the delete arm: DELETE
// /api/session/:id, 204 on hit — and the typed-404 IDEMPOTENT miss
// (the #2176 rule: an absent session is a no-op, not an error).
func TestAdapterV2Arms_DeleteSession(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["DELETE /api/session/ses_v2"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusNoContent)
	}
	f.respond["DELETE /api/session/ses_gone"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusNotFound, `{"_tag":"SessionNotFoundError","message":"session not found"}`)
	}
	a := adapterAt(t, f)
	require.NoError(t, a.DeleteSession(context.Background(), "u-1", "ws-1", "ses_v2"))
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodDelete, "/api/session/ses_v2", ""},
	}, f.wire())
	require.NoError(t, a.DeleteSession(context.Background(), "u-1", "ws-1", "ses_gone"), "the typed 404 is the idempotent miss (#2176)")
}

// TestAdapterV2Arms_CountMessages pins the count walk: the cursored
// GET /api/session/:id/message?limit=200 (the route's hard limit —
// 2.4.5 400s above 200; the BODY cursor replaces V1's X-Next-Cursor
// header), exhaustion = the cursor's alone (a short page with a next
// cursor keeps walking — never a silent undercount), and the
// raw-length decode (page of 2 + page of 1 ⇒ 3: counting needs
// lengths, not shapes).
func TestAdapterV2Arms_CountMessages(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": func(w http.ResponseWriter, q url.Values, _ string) {
			if q.Get("cursor") == "" {
				writeJSON(w, http.StatusOK, `{"data":[{"id":"m1"},{"id":"m2"}],"cursor":{"next":"c2"}}`)
				return
			}
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m3"}],"cursor":{"next":null}}`)
		},
	}
	a := adapterAt(t, f)
	n, err := a.CountMessages(context.Background(), "u-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2/message?limit=200", ""},
		{http.MethodGet, "/api/session/ses_v2/message?limit=200&cursor=c2", ""},
	}, f.wire())
}

// TestAdapterV2Arms_ListPending pins the pending-ask list arm: the
// global 2.x lists (GET /api/form + GET /api/permission/request —
// never the V1 /question + /permission HTML catch-alls), the form →
// InputRequest mapping (question from the field description, header
// from the title, the options' labels/descriptions, frm_ ids), the
// permission mapping (permission ← action, patterns ← resources,
// always ← save), and the ErrPendingUnavailable contract (a transport
// failure on a list route is "pending set unknown", never a phantom
// empty).
func TestAdapterV2Arms_ListPending(t *testing.T) {
	f := newV2WireFake(t, true)
	registerAskRoutes(f)
	a := adapterAt(t, f)
	pending, err := a.ListPending(context.Background(), "u-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	require.Len(t, pending, 2)
	q := pending[0]
	assert.Equal(t, armFormID, q.ID)
	assert.Equal(t, "ses_v2", q.SessionID)
	assert.Equal(t, session.InputQuestion, q.Kind)
	assert.Equal(t, "Choose", q.Question, "question = the field's description (the question tool's schema)")
	assert.Equal(t, "Pick one", q.Header)
	require.Len(t, q.Options, 2)
	assert.Equal(t, "Yes", q.Options[0].Label)
	p := pending[1]
	assert.Equal(t, armPermissionID, p.ID)
	assert.Equal(t, session.InputPermission, p.Kind)
	assert.Equal(t, "bash", p.Permission, "permission ← action")
	assert.Equal(t, []string{"**"}, p.Patterns, "patterns ← resources")
	assert.Equal(t, []string{"once"}, p.Always, "always ← save")
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/form", ""},
		{http.MethodGet, "/api/permission/request", ""},
	}, f.wire())

	// The error contract: a failed form-list fetch (a 502-class
	// answer, or a transport break) is ErrPendingUnavailable — the
	// pending set is UNKNOWN, never a phantom empty (PR #852 C1).
	f2 := newV2WireFake(t, true)
	registerAskRoutes(f2)
	f2.respond["GET /api/form"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusBadGateway, `{"_tag":"ServiceUnavailableError"}`)
	}
	a2 := adapterAt(t, f2)
	_, err = a2.ListPending(context.Background(), "u-1", "ws-1", "ses_v2")
	require.ErrorIs(t, err, ErrPendingUnavailable)
}

// TestAdapterV2Arms_ListPending_ListRoute404 pins the 404 half of
// the error contract (the review's round-0 finding): a 404 on a 2.x
// list route is the DOCUMENTED authoritative empty (pkg/agent/adapter.go's
// ListPending contract; the V1 arm's 404 skip, adapter.go:1106-1123) —
// NOT ErrPendingUnavailable. Route drift on a 2.x build must not flip
// every pending poll to unknown-with-warn where a 1.x pod degrades to
// the authoritative empty (generation-divergent pending-board
// behavior — the exact silent-misroute class this port exists to
// end).
func TestAdapterV2Arms_ListPending_ListRoute404(t *testing.T) {
	f := newV2WireFake(t, true)
	registerAskRoutes(f)
	// The form family's route is absent on this build: 404 with the
	// web app's error envelope (a 2.x build without the form API).
	f.respond["GET /api/form"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusNotFound, `{"_tag":"NotFoundError","message":"not found"}`)
	}
	a := adapterAt(t, f)
	pending, err := a.ListPending(context.Background(), "u-1", "ws-1", "ses_v2")
	require.NoError(t, err, "a 404 list route is the authoritative empty, never an error")
	// The permission family still lists (the 404 is per-route).
	require.Len(t, pending, 1)
	assert.Equal(t, armPermissionID, pending[0].ID)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/form", ""},
		{http.MethodGet, "/api/permission/request", ""},
	}, f.wire())

	// BOTH list routes 404 → the fully authoritative empty: zero
	// InputRequests, nil error (the V1 arm's own both-404 posture).
	f.respond["GET /api/permission/request"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusNotFound, `{"_tag":"NotFoundError","message":"not found"}`)
	}
	pending, err = a.ListPending(context.Background(), "u-1", "ws-1", "ses_v2")
	require.NoError(t, err, "both list routes 404 is the authoritative empty, never an error")
	assert.Empty(t, pending)
}

// TestAdapterV2Arms_AnswerQuestion pins the ask-reply arm: the form's
// session resolved from the global list (ONE read answers both the
// scope and the field keys), the reply posted on the SESSION-scoped
// route with FormReplyBodyV2's shape ({answer: {fieldKey: value}}),
// the answer groups flattened (the Act regime's discipline), and the
// selection mapped label → the option's machine value ("Yes" →
// "yes").
func TestAdapterV2Arms_AnswerQuestion(t *testing.T) {
	f := newV2WireFake(t, true)
	registerAskRoutes(f)
	a := adapterAt(t, f)
	require.NoError(t, a.AnswerQuestion(context.Background(), "u-1", "ws-1", armFormID, [][]string{{"Yes"}}))
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/form", ""},
		{http.MethodPost, "/api/session/ses_v2/form/" + armFormID + "/reply", `{"answer":{"choice":"yes"}}`},
	}, f.wire())
}

// TestAdapterV2Arms_AnswerQuestion_MultiGroup pins the answer-group
// flattening: V1's {answers: string[][]} flattens into ONE selection
// list for the first field (a silent Answers[1:] drop is data loss —
// the Act regime's own rule), a single selection rendering as the
// string Form.Value shape and several as the array shape.
func TestAdapterV2Arms_AnswerQuestion_MultiGroup(t *testing.T) {
	f := newV2WireFake(t, true)
	registerAskRoutes(f)
	var seenBody string
	f.respond["POST /api/session/ses_v2/form/"+armFormID+"/reply"] = func(_ http.ResponseWriter, body string) {
		seenBody = body
	}
	a := adapterAt(t, f)
	require.NoError(t, a.AnswerQuestion(context.Background(), "u-1", "ws-1", armFormID, [][]string{{"Yes"}, {"No"}}))
	assert.JSONEq(t, `{"answer":{"choice":["yes","no"]}}`, seenBody, "two groups flatten to the multiselect array value")
}

// TestAdapterV2Arms_ReplyPermission pins the permission-reply arm:
// the request's session resolved from the global list, the reply
// posted on the session-scoped route with the DECISION-key body
// (V1's `reply` renamed, values identical), the message riding the
// same key when non-empty.
func TestAdapterV2Arms_ReplyPermission(t *testing.T) {
	f := newV2WireFake(t, true)
	registerAskRoutes(f)
	var seenBody string
	f.respond["POST /api/session/ses_v2/permission/"+armPermissionID+"/reply"] = func(_ http.ResponseWriter, body string) {
		seenBody = body
	}
	a := adapterAt(t, f)
	require.NoError(t, a.ReplyPermission(context.Background(), "u-1", "ws-1", armPermissionID, "always", "needs bash"))
	assert.JSONEq(t, `{"decision":"always","message":"needs bash"}`, seenBody)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/permission/request", ""},
		{http.MethodPost, "/api/session/ses_v2/permission/" + armPermissionID + "/reply", seenBody},
	}, f.wire())
}

// TestAdapterV2Arms_RejectInput pins the dismiss arm's prefix
// discipline on the 2.x id vocabulary: a frm_ id cancels the form
// (DELETE the session-scoped form route); a per_ id answers the
// permission request with the reject decision; an unprefixed id
// probes the form surface first and falls through to the permission
// reply (the V1 probe order's parity).
func TestAdapterV2Arms_RejectInput(t *testing.T) {
	f := newV2WireFake(t, true)
	registerAskRoutes(f)
	a := adapterAt(t, f)
	ctx := context.Background()

	t.Run("frm_ cancels the form", func(t *testing.T) {
		f.mu.Lock()
		f.log = nil
		f.mu.Unlock()
		require.NoError(t, a.RejectInput(ctx, "u-1", "ws-1", armFormID))
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/api/form", ""},
			{http.MethodDelete, "/api/session/ses_v2/form/" + armFormID, ""},
		}, f.wire())
	})

	t.Run("per_ answers with the reject decision", func(t *testing.T) {
		f.mu.Lock()
		f.log = nil
		f.mu.Unlock()
		require.NoError(t, a.RejectInput(ctx, "u-1", "ws-1", armPermissionID))
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/api/permission/request", ""},
			{http.MethodPost, "/api/session/ses_v2/permission/" + armPermissionID + "/reply", `{"decision":"reject"}`},
		}, f.wire())
	})

	t.Run("unprefixed falls through to the permission reply", func(t *testing.T) {
		// The unprefixed id must resolve on the permission surface for
		// the fall-through to land; register it alongside per_.
		f.respond["GET /api/permission/request"] = func(w http.ResponseWriter, _ string) {
			writeJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[`+
				`{"id":"`+armPermissionID+`","sessionID":"ses_v2","action":"bash","resources":["**"],"save":["once"]},`+
				`{"id":"req_plain","sessionID":"ses_v2","action":"read","resources":["a.txt"]}`+
				`]}`)
		}
		f.respond["POST /api/session/ses_v2/permission/req_plain/reply"] = func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusNoContent)
		}
		f.mu.Lock()
		f.log = nil
		f.mu.Unlock()
		require.NoError(t, a.RejectInput(ctx, "u-1", "ws-1", "req_plain"))
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/api/form", ""},
			{http.MethodGet, "/api/permission/request", ""},
			{http.MethodPost, "/api/session/ses_v2/permission/req_plain/reply", `{"decision":"reject"}`},
		}, f.wire())
	})
}

// TestAdapterV2Arms_VerifyDelivery pins the delivery oracle's 2.x
// store read: GET /api/session/:id/message (the V2 store), the user
// anchor matching ⇒ delivered, everything older than the window ⇒
// definitively absent.
func TestAdapterV2Arms_VerifyDelivery(t *testing.T) {
	f := newV2WireFake(t, true)
	a := adapterAt(t, f)
	ctx := context.Background()
	delivered, definitive, err := a.VerifyDelivery(ctx, "u-1", "ws-1", "ses_v2", "hello", time.UnixMilli(0))
	require.NoError(t, err)
	assert.True(t, delivered, "the anchor user message 'hello' is in the V2 store")
	assert.True(t, definitive)
	// The newest exchange (msg_a, created=2) precedes the window start
	// at UnixMilli(4): absence is definitive, delivered=false.
	delivered, definitive, err = a.VerifyDelivery(ctx, "u-1", "ws-1", "ses_v2", "hello", time.UnixMilli(4).Add(2*time.Minute+time.Second))
	require.NoError(t, err)
	assert.False(t, delivered)
	assert.True(t, definitive, "everything in the store predates the window — absence is proven")
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2/message?limit=200", ""},
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2/message?limit=200", ""},
	}, f.wire())
}

// TestAdapterV2Arms_Stream pins the SSE arm: the subscription lands
// on GET /api/event (never the V1 /event HTML catch-all), the frames
// keep the data:-only line discipline, and the 2.x envelope +
// taxonomy translate to the platform's event set — busy from
// execution.started, the delta from session.text.delta, the ask from
// form.created, unknown types dropped silently.
func TestAdapterV2Arms_Stream(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/event"] = func(w http.ResponseWriter, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: session.execution.started\n" +
			"data: {\"id\":\"e1\",\"type\":\"session.execution.started\",\"data\":{\"sessionID\":\"ses_v2\"}}\n\n" +
			"data: {\"id\":\"e2\",\"type\":\"session.text.delta\",\"data\":{\"sessionID\":\"ses_v2\",\"delta\":\"Hi\"}}\n\n" +
			"data: {\"id\":\"e3\",\"type\":\"form.created\",\"data\":{\"form\":{\"id\":\"" + armFormID + "\",\"sessionID\":\"ses_v2\",\"title\":\"Pick one\",\"fields\":[{\"key\":\"choice\",\"title\":\"Pick one\",\"description\":\"Choose\",\"type\":\"select\",\"options\":[{\"value\":\"yes\",\"label\":\"Yes\"}]}]}}}\n\n" +
			"data: {\"id\":\"e4\",\"type\":\"mystery.future.event\",\"data\":{}}\n\n"))
	}
	a := adapterAt(t, f)
	ch, err := a.Stream(context.Background(), "u-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	var got []session.Event
	timeout := time.After(5 * time.Second)
collect:
	for {
		select {
		case evt, ok := <-ch:
			if !ok {
				break collect
			}
			got = append(got, evt)
		case <-timeout:
			t.Fatal("the stream did not deliver and close within 5s")
		}
	}
	require.Len(t, got, 3, "three translatable frames; the unknown type drops silently")
	assert.Equal(t, session.EventSessionStatus, got[0].Type)
	assert.Equal(t, session.StatusBusy, got[0].Status)
	assert.Equal(t, "ses_v2", got[0].SessionID)
	assert.Equal(t, session.EventPartDelta, got[1].Type)
	assert.Equal(t, "Hi", got[1].Delta)
	assert.Equal(t, session.EventInputRequest, got[2].Type)
	require.NotNil(t, got[2].Input)
	assert.Equal(t, armFormID, got[2].Input.ID)
	assert.Equal(t, "Choose", got[2].Input.Question)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/event", ""},
	}, f.wire())
}

// --- The Client verbs' 2.x wire shapes ------------------------------

// resolvedClientAt resolves a client through the REAL production path
// (resolveWorkspaceClient's /api/info probe — no hand-pinned
// construction) at the fake.
func resolvedClientAt(t *testing.T, f *v2WireFake) *Client {
	t.Helper()
	hostPort := f.URL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)
	pw, ip := staticResolver(parts[0], testPassword)
	c, rerr := resolveWorkspaceClient(context.Background(), ip, pw, port, f.Client(), nil, "u-1", "ws-1")
	require.NoError(t, rerr)
	return c
}

// TestClientV2Arms_StageCredentials pins setAuth's 2.x arm: POST
// /api/credential with the provider-slug-keyed body (id =
// integrationID = label = the slug, value = Credential.Key with the
// custom baseURL in the metadata, activate = true — V1's
// last-write-wins), and the replace path on conflict (DELETE +
// POST again — the 2.x CRUD has no value-update route).
func TestClientV2Arms_StageCredentials(t *testing.T) {
	f := newV2WireFake(t, true)
	// "repush" pre-exists: the re-push is the conflict path under test.
	created := map[string]string{"repush": "exists"}
	f.respond["POST /api/credential"] = func(w http.ResponseWriter, body string) {
		if strings.Contains(body, `"id":"repush"`) && created["repush"] == "exists" {
			writeJSON(w, http.StatusConflict, `{"_tag":"ConflictError","message":"credential exists"}`)
			return
		}
		var parsed struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(body), &parsed)
		created[parsed.ID] = "exists"
		writeJSON(w, http.StatusOK, `{"data":{"id":"`+parsed.ID+`","integrationID":"`+parsed.ID+`","label":"`+parsed.ID+`","active":true,"value":{"type":"key"}}`)
	}
	f.respond["DELETE /api/credential/repush"] = func(w http.ResponseWriter, _ string) {
		delete(created, "repush")
		w.WriteHeader(http.StatusNoContent)
	}
	c := resolvedClientAt(t, f)
	ctx := context.Background()

	require.NoError(t, c.StageCredentials(ctx, []secrets.LLMProviderData{
		{Slug: "newprov", Kind: "llm", APIKey: "sk-new"},
	}))
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodPost, "/api/credential", `{"id":"newprov","integrationID":"newprov","label":"newprov","value":{"type":"key","key":"sk-new"},"activate":true}`},
	}, f.wire())

	// The re-push: create conflicts, the arm replaces (DELETE + POST).
	require.NoError(t, c.StageCredentials(ctx, []secrets.LLMProviderData{
		{Slug: "repush", Kind: "llm", APIKey: "sk-fresh", BaseURL: "https://custom.example/v1"},
	}))
	// Wire after both pushes: [probe, POST newprov] + [POST repush
	// (409), DELETE repush, POST repush (created)].
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodPost, "/api/credential", `{"id":"newprov","integrationID":"newprov","label":"newprov","value":{"type":"key","key":"sk-new"},"activate":true}`},

		{http.MethodPost, "/api/credential", `{"id":"repush","integrationID":"repush","label":"repush","value":{"type":"key","key":"sk-fresh","metadata":{"baseURL":"https://custom.example/v1"}},"activate":true}`},
		{http.MethodDelete, "/api/credential/repush", ""},
		{http.MethodPost, "/api/credential", `{"id":"repush","integrationID":"repush","label":"repush","value":{"type":"key","key":"sk-fresh","metadata":{"baseURL":"https://custom.example/v1"}},"activate":true}`},
	},
		f.wire())
}

// TestClientV2Arms_StageCredentials_Definitive4xFailsFast pins the
// fail-fast half of setAuth's 2.x contract (the review's round-0
// finding): a DEFINITIVE non-409 4xx on POST /api/credential fails
// after ONE wire attempt — retryWithBackoff must not re-drive a
// verdict that can never succeed (the V1 arm's nonRetryableError
// posture, client.go:394-400; the arm's own doc claims it). The
// replace path's definitive 4xx fails fast the same way (the
// delete/recreate legs carry the same classification).
func TestClientV2Arms_StageCredentials_Definitive4xFailsFast(t *testing.T) {
	ctx := context.Background()
	f := newV2WireFake(t, true)
	posts := 0
	f.respond["POST /api/credential"] = func(w http.ResponseWriter, _ string) {
		posts++
		writeJSON(w, http.StatusBadRequest, `{"_tag":"InvalidRequestError","message":"key rejected"}`)
	}
	c := resolvedClientAt(t, f)

	start := time.Now()
	err := c.StageCredentials(ctx, []secrets.LLMProviderData{
		{Slug: "prov", Kind: "llm", APIKey: "sk-bad"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "400", "the definitive verdict's status stays diagnosable")
	assert.Equal(t, 1, posts, "a definitive 4xx must fail fast: ONE wire post, no re-drive")
	assert.Less(t, time.Since(start), 1500*time.Millisecond, "no backoff stall on a definitive verdict")
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodPost, "/api/credential", `{"id":"prov","integrationID":"prov","label":"prov","value":{"type":"key","key":"sk-bad"},"activate":true}`},
	}, f.wire())

	// The replace path's definitive leg: the create 409s (the entry
	// exists), the DELETE answers a definitive 4xx — the ladder must
	// stop there, not retry the whole create+replace cycle.
	f2 := newV2WireFake(t, true)
	createPosts, deletePosts := 0, 0
	f2.respond["POST /api/credential"] = func(w http.ResponseWriter, body string) {
		createPosts++
		if strings.Contains(body, `"id":"exists"`) {
			writeJSON(w, http.StatusConflict, `{"_tag":"ConflictError","message":"credential exists"}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"data":{"id":"fresh"}}`)
	}
	f2.respond["DELETE /api/credential/exists"] = func(w http.ResponseWriter, _ string) {
		deletePosts++
		writeJSON(w, http.StatusForbidden, `{"_tag":"PermissionDeniedError","message":"no"}`)
	}
	c2 := resolvedClientAt(t, f2)
	start = time.Now()
	err = c2.StageCredentials(ctx, []secrets.LLMProviderData{
		{Slug: "exists", Kind: "llm", APIKey: "sk-fresh"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403", "the definitive replace-leg verdict stays diagnosable")
	assert.Equal(t, 1, createPosts, "the replace ladder must not be re-driven on a definitive leg failure")
	assert.Equal(t, 1, deletePosts, "the failing DELETE ran exactly once")
	assert.Less(t, time.Since(start), 1500*time.Millisecond, "no backoff stall on the replace path's definitive verdict")
}

// TestClientV2Arms_PatchConfig pins PatchConfig's 2.x arm: PATCH
// /api/experimental/config with the translated body — the V1
// {"model": "prov/model"} becomes Config.Patch's
// {"agents": {"build": {"model": "prov/model"}}} (the global default
// model IS the build agent's model on 2.x), a native Config.Patch key
// (shell) passes verbatim, and an unmappable key is a LOUD refusal
// that never touches the wire (a silent drop is the never-landed
// class).
func TestClientV2Arms_PatchConfig(t *testing.T) {
	f := newV2WireFake(t, true)
	var seenBody string
	f.respond["PATCH /api/experimental/config"] = func(w http.ResponseWriter, body string) {
		seenBody = body
		w.WriteHeader(http.StatusNoContent)
	}
	c := resolvedClientAt(t, f)
	ctx := context.Background()

	require.NoError(t, c.PatchConfig(ctx, map[string]any{"model": "prov2/model-b"}))
	assert.JSONEq(t, `{"agents":{"build":{"model":"prov2/model-b"}}}`, seenBody)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodPatch, "/api/experimental/config", `{"agents":{"build":{"model":"prov2/model-b"}}}`},
	}, f.wire())

	require.NoError(t, c.PatchConfig(ctx, map[string]any{"shell": "/bin/zsh"}))
	assert.JSONEq(t, `{"shell":"/bin/zsh"}`, seenBody)

	before := len(f.wire())
	err := c.PatchConfig(ctx, map[string]any{"theme": "dark"})
	require.ErrorContains(t, err, "has no 2.x mapping")
	assert.Len(t, f.wire(), before, "the refused patch never touched the wire")
}

// TestClientV2Arms_DisposeInstance pins DisposeInstance's 2.x arm:
// POST /api/location/reload (the port decision — the V1
// POST /instance/dispose 405s on 2.x; the reload re-reads the
// configuration the staged credentials just wrote).
func TestClientV2Arms_DisposeInstance(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["POST /api/location/reload"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusNoContent)
	}
	c := resolvedClientAt(t, f)
	require.NoError(t, c.DisposeInstance(context.Background()))
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodPost, "/api/location/reload", ""},
	}, f.wire())
}

// TestClientV2Arms_ListModels pins the model-catalog arm: GET
// /api/model (never the V1 /provider HTML catch-all), the Model.Info
// entries parsed into the neutral catalog (provider grouping,
// enabled ⇒ connected, the first cost entry's input/output, vision
// from capabilities.input) — the ModelClient seam's typed
// interchange, unchanged in shape.
func TestClientV2Arms_ListModels(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respond["GET /api/model"] = func(w http.ResponseWriter, _ string) {
		writeJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[`+
			`{"id":"prov2/model-a","modelID":"model-a","providerID":"prov2","name":"Model A","enabled":true,`+
			`"limit":{"context":128000,"output":16384},`+
			`"capabilities":{"tools":true,"input":["text","image"],"output":["text"]},`+
			`"cost":[{"tier":{"type":"context","size":0},"input":1.5,"output":2.5}]},`+
			`{"id":"prov2/model-b","modelID":"model-b","providerID":"prov2","name":"Model B","enabled":false,`+
			`"limit":{"context":8192,"output":4096}}`+
			`]}`)
	}
	c := resolvedClientAt(t, f)
	ctx := context.Background()

	// The contract surface (AvailableModels — the adapter's verb).
	models, err := c.AvailableModels(ctx)
	require.NoError(t, err)
	require.Len(t, models, 1, "only the enabled model surfaces (enabled is the 2.x connected truth)")
	m := models[0]
	assert.Equal(t, "model-a", m.ID)
	assert.Equal(t, "prov2", m.Provider)
	assert.Equal(t, "Model A", m.DisplayName)
	assert.Equal(t, int64(128000), m.ContextWindow)
	assert.Equal(t, int64(16384), m.MaxOutput)

	// The catalog surface (the ModelClient seam's typed interchange).
	raw, err := c.ListModelsV2(ctx)
	require.NoError(t, err)
	cat, err := parseModelCatalogV2(raw)
	require.NoError(t, err)
	require.Len(t, cat.Providers, 1)
	assert.Equal(t, "prov2", cat.Providers[0].ID)
	require.Len(t, cat.Providers[0].Models, 2, "the catalog carries every model; enabled governs the contract view")
	entry, ok := cat.Providers[0].Models["model-a"]
	require.True(t, ok)
	assert.Equal(t, "Model A", entry.Name)
	require.NotNil(t, entry.SupportsVision)
	assert.True(t, *entry.SupportsVision)
	assert.InDelta(t, 1.5, entry.Cost.Input, 1e-9)
	assert.InDelta(t, 2.5, entry.Cost.Output, 1e-9)
	assert.Equal(t, []string{"prov2"}, cat.Connected, "connected = the providers with enabled models")
}

// --- V1 byte-identity (the rollback state's wire) ------------------

// TestAdapterV1Path_RemainingVerbs pins the rollback state's wire for
// the #2269 verbs on a 1.x pod: story 1's ONE generation probe at the
// resolve, then the V1 routes in the pre-port order and byte shape —
// NOTHING added by the 2.x arms (the five story-2 verbs' equivalent
// is TestAdapterV1Path_ByteIdentical).
func TestAdapterV1Path_RemainingVerbs(t *testing.T) {
	f := newV2WireFake(t, false)
	registerAskRoutes(f)
	f.respond["PATCH /session/ses_v1"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusOK)
	}
	f.respond["DELETE /session/ses_v1"] = func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusOK)
	}
	f.respond["GET /session/ses_v1/message"] = func(w http.ResponseWriter, _ string) {
		// V1 store shape: a BARE array, newest-first, with the
		// X-Next-Cursor header contract (absent = exhausted).
		writeJSON(w, http.StatusOK, `[{"id":"m1","info":{"role":"user","time":{"created":1700000000000}},"parts":[{"type":"text","text":"hello"}]}]`)
	}
	f.respond["GET /event"] = func(w http.ResponseWriter, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"e1\",\"type\":\"session.status\",\"properties\":{\"sessionID\":\"ses_v1\",\"status\":{\"type\":\"idle\"}}}\n\n"))
	}
	a := adapterAt(t, f)
	ctx := context.Background()

	t.Run("RenameSession", func(t *testing.T) {
		before := len(f.wire())
		require.NoError(t, a.RenameSession(ctx, "u-1", "ws-1", "ses_v1", "t1"))
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodPatch, "/session/ses_v1", `{"title":"t1"}`},
		}, f.wire()[before:])
	})

	t.Run("DeleteSession", func(t *testing.T) {
		before := len(f.wire())
		require.NoError(t, a.DeleteSession(ctx, "u-1", "ws-1", "ses_v1"))
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodDelete, "/session/ses_v1", ""},
		}, f.wire()[before:])
	})

	t.Run("CountMessages", func(t *testing.T) {
		before := len(f.wire())
		n, err := a.CountMessages(ctx, "u-1", "ws-1", "ses_v1")
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/session/ses_v1/message?limit=500", ""},
		}, f.wire()[before:])
	})

	t.Run("ListPending", func(t *testing.T) {
		before := len(f.wire())
		pending, err := a.ListPending(ctx, "u-1", "ws-1", "ses_v1")
		require.NoError(t, err)
		require.Len(t, pending, 2)
		assert.Equal(t, "que_1", pending[0].ID)
		assert.Equal(t, "per_1", pending[1].ID)
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/question", ""},
			{http.MethodGet, "/permission", ""},
		}, f.wire()[before:])
	})

	t.Run("AnswerQuestion", func(t *testing.T) {
		before := len(f.wire())
		require.NoError(t, a.AnswerQuestion(ctx, "u-1", "ws-1", "que_1", [][]string{{"Yes"}}))
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodPost, "/question/que_1/reply", `{"answers":[["Yes"]]}`},
		}, f.wire()[before:])
	})

	t.Run("ReplyPermission", func(t *testing.T) {
		before := len(f.wire())
		require.NoError(t, a.ReplyPermission(ctx, "u-1", "ws-1", "per_1", "once", "m"))
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodPost, "/permission/per_1/reply", `{"message":"m","reply":"once"}`},
		}, f.wire()[before:])
	})

	t.Run("RejectInput", func(t *testing.T) {
		before := len(f.wire())
		require.NoError(t, a.RejectInput(ctx, "u-1", "ws-1", "que_1"))
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodPost, "/question/que_1/reject", `{}`},
		}, f.wire()[before:])
	})

	t.Run("Stream", func(t *testing.T) {
		before := len(f.wire())
		ch, err := a.Stream(ctx, "u-1", "ws-1", "ses_v1")
		require.NoError(t, err)
		timeout := time.After(5 * time.Second)
		select {
		case evt, ok := <-ch:
			require.True(t, ok)
			assert.Equal(t, session.EventSessionStatus, evt.Type)
			assert.Equal(t, session.StatusIdle, evt.Status)
		case <-timeout:
			t.Fatal("the V1 stream did not deliver its frame within 5s")
		}
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/event", ""},
		}, f.wire()[before:])
	})

	t.Run("VerifyDelivery", func(t *testing.T) {
		before := len(f.wire())
		delivered, definitive, err := a.VerifyDelivery(ctx, "u-1", "ws-1", "ses_v1", "hello", time.UnixMilli(0))
		require.NoError(t, err)
		assert.True(t, delivered)
		assert.True(t, definitive)
		assert.Equal(t, []wireRecord{
			probeRecord,
			{http.MethodGet, "/session/ses_v1/message?limit=500", ""},
		}, f.wire()[before:])
	})
}

// TestSessionMessagesRawV2_ClampsToRouteLimit pins the seam's wire
// legality: the 2.x message route validates limit ≤ 200 (typed 400
// above — the 0.44.36 evidence: the count walk's V1-era 500 page
// 400'd on every page), so the seam clamps any larger caller limit
// down to the maximum instead of letting route validation fail the
// call. The fake enforces the route's own validation here — without
// the clamp this test fails with the live 400's exact shape.
func TestSessionMessagesRawV2_ClampsToRouteLimit(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": func(w http.ResponseWriter, q url.Values, _ string) {
			if l := q.Get("limit"); l != "" {
				if n, err := strconv.Atoi(l); err != nil || n < 1 || n > 200 {
					writeJSON(w, http.StatusBadRequest, `{"_tag":"InvalidRequestError","message":"Expected a value less than or equal to 200\n  at [\"limit\"]","kind":"Query"}`)
					return
				}
			}
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m1"}],"cursor":{"next":null}}`)
		},
	}
	c := NewClient(f.URL, testPassword, zap.NewNop(), WithHTTPClient(f.Client())).withServerGeneration(true)
	raw, next, err := c.sessionMessagesRawV2(context.Background(), "ses_v2", 500, "")
	require.NoError(t, err, "the seam must clamp the V1-era 500 to the route's 200 hard max — the 0.44.36 count walk 400'd every page")
	require.NotEmpty(t, raw)
	require.Equal(t, "", next)
	recs := f.wire()
	require.Len(t, recs, 1)
	assert.Equal(t, "GET /api/session/ses_v2/message?limit=200", recs[0].method+" "+recs[0].uri,
		"the wire carries the clamped limit, never the caller's 500")
}

// TestAdapterV2Arms_GetHistory_Paged pins the paged full-history walk:
// the 2.x store is CURSORED, so a complete read pages at the legal
// limit until the body cursor exhausts. The one-shot read 0.44.36
// shipped saw only the route's first page — a big session's history
// silently truncated to the newest page.
func TestAdapterV2Arms_GetHistory_Paged(t *testing.T) {
	paging := func(w http.ResponseWriter, q url.Values, _ string) {
		switch q.Get("cursor") {
		case "":
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m9","type":"assistant","time":{"created":9}},{"id":"m8","type":"assistant","time":{"created":8}},{"id":"m7","type":"assistant","time":{"created":7}}],"cursor":{"next":"c1"}}`)
		case "c1":
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m6","type":"assistant","time":{"created":6}},{"id":"m5","type":"assistant","time":{"created":5}},{"id":"m4","type":"assistant","time":{"created":4}}],"cursor":{"next":"c2"}}`)
		case "c2":
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m3","type":"assistant","time":{"created":3}},{"id":"m2","type":"assistant","time":{"created":2}},{"id":"m1","type":"assistant","time":{"created":1}}],"cursor":{"next":null}}`)
		}
	}
	f := newV2WireFake(t, true)
	f.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": paging,
	}
	a := adapterAt(t, f)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_v2")
	require.NoError(t, err)
	require.Len(t, msgs, 9, "the full history walks EVERY page — a one-page read silently truncates")
	assert.Equal(t, "m1", msgs[0].ID, "chronological order after the newest-first page walk")
	assert.Equal(t, "m9", msgs[8].ID)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2/message?limit=200", ""},
		{http.MethodGet, "/api/session/ses_v2/message?limit=200&cursor=c1", ""},
		{http.MethodGet, "/api/session/ses_v2/message?limit=200&cursor=c2", ""},
		interruptedRowRecord, // #2596: the tail is an open turn (no idle record), so the liveness check reads the row (idle: it stops there)
	}, f.wire(), "the walk pages at the route's hard limit until the body cursor exhausts")

	// The newest-N form stops paging the moment enough rows are in
	// hand — older pages cannot change the newest-N answer.
	f2 := newV2WireFake(t, true)
	f2.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": paging,
	}
	a2 := adapterAt(t, f2)
	page, err := a2.GetHistoryPage(context.Background(), "u-1", "ws-1", "ses_v2", 4)
	require.NoError(t, err)
	require.Len(t, page, 4, "the newest 4 of the 9-row paged store")
	assert.Equal(t, "m6", page[0].ID)
	assert.Equal(t, "m9", page[3].ID)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2/message?limit=200", ""},
		{http.MethodGet, "/api/session/ses_v2/message?limit=200&cursor=c1", ""},
		interruptedRowRecord,
	}, f2.wire(), "two pages collect ≥ limit rows — the walk stops there (page 3 is not needed)")
}

// TestAdapterV2Arms_VerifyDelivery_Paged pins the delivery oracle's
// paged walk: the anchor sits on the SECOND page (a delivery burst
// pushed it past the first page — the one-shot read would have
// falsely proven absence and re-sent), and the floor-crossing
// shortcut ends the walk after ONE page when the whole page predates
// the send window.
func TestAdapterV2Arms_VerifyDelivery_Paged(t *testing.T) {
	paging := func(w http.ResponseWriter, q url.Values, _ string) {
		switch q.Get("cursor") {
		case "":
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m5","type":"assistant","time":{"created":5}},{"id":"m4","type":"assistant","time":{"created":4}}],"cursor":{"next":"c1"}}`)
		case "c1":
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m_hello","type":"user","time":{"created":2},"text":"hello"},{"id":"m1","type":"assistant","time":{"created":1}}],"cursor":{"next":null}}`)
		}
	}
	f := newV2WireFake(t, true)
	f.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": paging,
	}
	a := adapterAt(t, f)
	// The anchor is on page 2: the walk must page to find it.
	delivered, definitive, err := a.VerifyDelivery(context.Background(), "u-1", "ws-1", "ses_v2", "hello", time.UnixMilli(0))
	require.NoError(t, err)
	assert.True(t, delivered, "the anchor on the second page must verify as delivered")
	assert.True(t, definitive)
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2/message?limit=200", ""},
		{http.MethodGet, "/api/session/ses_v2/message?limit=200&cursor=c1", ""},
	}, f.wire(), "the oracle pages past the first page to reach the in-window anchor")

	// The whole first page predates the window: absence is proven
	// after ONE page — the walk does not page further.
	f2 := newV2WireFake(t, true)
	f2.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": paging,
	}
	a2 := adapterAt(t, f2)
	delivered, definitive, err = a2.VerifyDelivery(context.Background(), "u-1", "ws-1", "ses_v2", "hello", time.UnixMilli(4).Add(2*time.Minute+time.Second))
	require.NoError(t, err)
	assert.False(t, delivered)
	assert.True(t, definitive, "the page's oldest row predates the window — absence is proven without paging on")
	assert.Equal(t, []wireRecord{
		probeRecord,
		{http.MethodGet, "/api/session/ses_v2/message?limit=200", ""},
	}, f2.wire(), "the floor-crossing ends the walk after the first page")
}

// TestSessionMessagesRawV2_PreservesOpaqueCursor pins the cursor's
// round-trip: the 2.x cursor is OPAQUE (the OpenAPI marks it a bare
// string — no charset guarantee), and cursor-following is load-bearing
// on every history/count/verify walk. A token carrying +, & or %
// must reach the handler VERBATIM (QueryEscape on emission) or the
// walk follows a corrupted cursor after page 1.
func TestSessionMessagesRawV2_PreservesOpaqueCursor(t *testing.T) {
	var gotCursor string
	f := newV2WireFake(t, true)
	f.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": func(w http.ResponseWriter, q url.Values, _ string) {
			gotCursor = q.Get("cursor")
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m1"}],"cursor":{"next":null}}`)
		},
	}
	c := NewClient(f.URL, testPassword, zap.NewNop(), WithHTTPClient(f.Client())).withServerGeneration(true)
	const opaque = "eyJpZCI6Im1zZ19vYm8rMTIzJmlkPTQmJSM/NTYiLCJvcmRlciI6ImRlc2MifQ"
	_, _, err := c.sessionMessagesRawV2(context.Background(), "ses_v2", 20, opaque)
	require.NoError(t, err)
	assert.Equal(t, opaque, gotCursor, "the opaque cursor must round-trip verbatim — an unescaped +, & or % corrupts the page-2 fetch")
}

// TestAdapterV2Arms_GetHistory_CeilingRefuses pins the paged history
// walk's loud refusal: an always-continuing store (a non-null cursor
// on every page) must NEVER serve a silently truncated transcript —
// the error names the session and the ceiling.
func TestAdapterV2Arms_GetHistory_CeilingRefuses(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": func(w http.ResponseWriter, _ url.Values, _ string) {
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m_x","type":"assistant","time":{"created":9}}],"cursor":{"next":"more"}}`)
		},
	}
	a := adapterAt(t, f)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_v2")
	require.Error(t, err, "the ceiling exhausted with a continuation cursor in hand must refuse, never serve a truncated page")
	assert.Nil(t, msgs)
	assert.Contains(t, err.Error(), "refusing to serve a silently truncated transcript")
}

// TestAdapterV2Arms_CountMessages_Ceiling pins the 2.x count walk's
// truncation verdict: an always-continuing store ends the walk at the
// page budget with the V1 arm's own posture (#1481 — the total is a
// floor, never persisted as ground truth).
func TestAdapterV2Arms_CountMessages_Ceiling(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": func(w http.ResponseWriter, _ url.Values, _ string) {
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m1"}],"cursor":{"next":"more"}}`)
		},
	}
	a := adapterAt(t, f)
	n, err := a.CountMessages(context.Background(), "u-1", "ws-1", "ses_v2")
	require.ErrorIs(t, err, agent.ErrMessageCountTruncated, "the budget exhaustion is the #1481 floor verdict, never a silent undercount")
	assert.Equal(t, 100, n, "one row per page across the 100-page budget — the floor the caller may keep")
}

// TestAdapterV2Arms_VerifyDelivery_BudgetInconclusive pins the 2.x
// delivery oracle's budget verdict: an always-continuing in-window
// store ends INCONCLUSIVE (delivered=false, definitive=false) — never
// a guessed absence (a false definitive would re-send and duplicate
// the message, #987/#2275).
func TestAdapterV2Arms_VerifyDelivery_BudgetInconclusive(t *testing.T) {
	f := newV2WireFake(t, true)
	f.respondQuery = map[string]func(w http.ResponseWriter, q url.Values, body string){
		"GET /api/session/ses_v2/message": func(w http.ResponseWriter, _ url.Values, _ string) {
			writeJSON(w, http.StatusOK, `{"data":[{"id":"m_x","type":"assistant","time":{"created":9}}],"cursor":{"next":"more"}}`)
		},
	}
	a := adapterAt(t, f)
	delivered, definitive, err := a.VerifyDelivery(context.Background(), "u-1", "ws-1", "ses_v2", "hello", time.UnixMilli(0))
	require.NoError(t, err)
	assert.False(t, delivered)
	assert.False(t, definitive, "budget exhaustion is inconclusive — a guessed absence re-sends and duplicates")
}
