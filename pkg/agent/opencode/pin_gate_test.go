// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// pin_gate_test.go — the runtime pin cannot outrun the ported consumer
// surface (the 0.44.34 incident, 2026-12-09; the full-surface
// extension, #2269).
//
// The incident: the automated bump advanced
// runtimes/opencode/Dockerfile to opencode 2.4.5 while the API-side
// consumers were never ported — the raw session-create in
// api/internal/services/workspace/workspace_service.go POSTed the V1
// route (deleted in 2.x → 405 → `internal_error: session_create_failed
// (opencode returned 405)` on every NEW chat), and the Adapter's V1 GET
// routes answered the 2.x web-app HTML catch-all (every OLD chat read
// as session-gone at the by-ID resolve, the frontend re-created, and
// died on the same 405). The pod-side port (#2234/#2238) was complete;
// the API side was not — and nothing failed, because the port's own
// guard (port_regression_test.go LEG 1) scans only three consumer dirs
// and never saw api/internal/services, and the Adapter constructs its
// clients without the server-generation pin.
//
// This gate closes the CLASS, not the symptom: while the Dockerfile
// pin's major version is 1, the V1 wire is the live platform contract
// and the gate is disarmed. The moment any PR (including the bump
// workflow's) advances the pin to 2.x, the gate ARMS and reproduces the
// incident's exact wire shape against a fake 2.x server: the FULL
// adapter surface — every verb in agent.Adapter and every verb in the
// seam's AgentClient contract, not just the five the original gate
// covered (#2269: the reviewer found eleven more verbs still speaking
// the deleted V1 routes after the five-verb gate passed) — must
// succeed through the Adapter, and no raw V1 opencode URL may remain
// outside the seam packages. Only a real API-side port passes. A 2.x
// bump therefore cannot merge until the platform can talk to the
// binary it pins.
//
// The coverage side is UNCONDITIONAL (#2269's class fix): the arm
// table below must list EVERY method of agent.Adapter and AgentClient
// — a skipped verb fails the gate even while the pin is 1.x — checked
// structurally by reflection (TestPinGateCoversFullAdapterSurface),
// so no future port can claim completeness while skipping verbs: add
// an interface method without a gate row and the gate goes red.
//
// The fake speaks the 2.x wire exactly as the pinned binary does
// (spike-verified, docs/migration/opencode-2.4.5-port-spike.md):
//   - GET /api/info → 200 JSON {"version":"2.4.5"} (the generation
//     discriminator; 1.18.x answers 200 HTML here — never a probe off
//     the status code);
//   - V1 POST routes → 405 (the route group is deleted, not
//     deprecated);
//   - V1 GET routes → 200 text/html (the SPA catch-all trap).

// The gate's arm predicate is the pin value in the Dockerfile. While
// that pin is 1.x the gate is DISARMED (PR #2256's design — the V1
// wire is the live platform contract). To exercise the 2.x arms
// BEFORE the pin advances (the port lane's story sequencing — the
// Adapter-arms story must prove its arms green, the pin re-advance is
// the FINAL story's move), the behavioral test also arms under
// OPENCODE_PIN_GATE_FAKE_2X=1: the arms run against the fake 2.x
// server exactly as they will under the advanced pin — the Adapter
// resolves through the same generation probe (GET /api/info, one
// bounded body read per resolution, generation.go), so the fake-2.x
// run drives the REAL dispatch. The fake mode never changes the
// merge-time predicate: a 2.x bump still cannot merge until the
// Dockerfile pin itself arms the gate for everyone. Since the
// raw-create seam story landed (the service's raw V1 create moved
// behind the Adapter), the STRUCTURAL arm drills under fake-2.x too —
// the scan that flagged api/internal/services is exercised early,
// and its green-at-fake-2x is the lane's seam proof.

// dockerfilePinRel is the runtime pin's home, relative to this
// package's test working directory (repo root is three levels up —
// the same convention as port_regression_test.go's scan paths).
const dockerfilePinRel = "../../../runtimes/opencode/Dockerfile"

var dockerfilePinRe = regexp.MustCompile(`(?m)^ARG OPENCODE_VERSION=([0-9]+)\.[0-9]+\.[0-9]+`)

// pinnedOpencodeMajor reads the Dockerfile's OPENCODE_VERSION pin and
// returns its major version. A missing or unparseable pin is fatal:
// the pin is the contract this gate enforces, and a silent skip here
// would disarm it exactly when it is needed.
func pinnedOpencodeMajor(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(dockerfilePinRel)
	if err != nil {
		t.Fatalf("read runtime pin %s: %v — the pin file must exist and be readable; an unreadable pin silently disarms the 2.x gate", dockerfilePinRel, err)
	}
	m := dockerfilePinRe.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("parse runtime pin: no ARG OPENCODE_VERSION=<major.minor.patch> line in %s", dockerfilePinRel)
	}
	major, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatalf("parse runtime pin major %q: %v", m[1], err)
	}
	return major
}

// pinGateFake2xEnv is the fake-2.x mode switch (see the file doc):
// OPENCODE_PIN_GATE_FAKE_2X=1 arms the behavioral arms against
// the fake 2.x server while the Dockerfile pin is still 1.x — the
// lane's story-2 exercise. The pin value stays the authoritative
// merge-time predicate; this is a local, opt-in drill of the exact
// same arms.
const pinGateFake2xEnv = "OPENCODE_PIN_GATE_FAKE_2X"

// pinGateFake2x reports whether the gate is being drilled in fake-2.x
// mode (the env var above, truthy values "1"/"true"/"yes").
func pinGateFake2x() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(pinGateFake2xEnv))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// fake2xServer is a minimal opencode 2.x HttpApi: the /api/* routes the
// adapter surface needs, the generation discriminator on
// /api/info, and the deleted-V1-group behavior (POST → 405, GET → the
// HTML catch-all) that produced the incident.
type fake2xServer struct {
	*httptest.Server
	requests []string
}

const gateSessionID = "ses_gate"

// gateFormID/gatePermissionID are the pending-ask fixtures the form/
// permission arms drive (the #2269 ask-surface verbs): one pending
// form (frm_) and one pending permission request (per_), both on the
// gate session — the 2.x ids' own prefixes.
const (
	gateFormID       = "frm_gate"
	gatePermissionID = "per_gate"
)

func newFake2xServer(t *testing.T) *fake2xServer {
	t.Helper()
	f := &fake2xServer{}
	serveJSON := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		if pw != testPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Full request URI (path + query): the clamp pins assert the
		// LIMIT that rides the wire, not just the route.
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		p := r.URL.Path
		switch {
		case p == "/api/info" && r.Method == http.MethodGet:
			serveJSON(w, http.StatusOK, `{"version":"2.4.5","pid":421}`)
		case p == "/api/mcp" && r.Method == http.MethodGet:
			// The MCP-status route the create path's #1312 wait polls
			// (the wait moved from the service's raw create onto the
			// seam): all-connected, so the wait settles in one poll.
			serveJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[{"name":"llmsafespaces","status":{"status":"connected"}}]}`)
		case p == "/api/session" && r.Method == http.MethodPost:
			serveJSON(w, http.StatusOK, `{"data":{"id":"`+gateSessionID+`","title":"","time":{"created":1700000000,"updated":1700000000}}}`)
		case p == "/api/session" && r.Method == http.MethodGet:
			serveJSON(w, http.StatusOK, `{"data":[{"id":"`+gateSessionID+`","title":"gate","time":{"created":1700000000,"updated":1700000000}}],"cursor":{"next":null}}`)
		case p == "/api/session/"+gateSessionID && r.Method == http.MethodGet:
			serveJSON(w, http.StatusOK, `{"data":{"id":"`+gateSessionID+`","title":"gate","time":{"created":1700000000,"updated":1700000000}}}`)
		case p == "/api/session/"+gateSessionID+"/message" && r.Method == http.MethodGet:
			// The 2.x message route's limit validation, as the pinned
			// binary answers it: limit ≤ 200 (typed 400 above — the
			// 0.44.36 count-walk evidence: every limit=500 page 400'd).
			// The seam must clamp, never send an over-limit page.
			if l := r.URL.Query().Get("limit"); l != "" {
				if n, err := strconv.Atoi(l); err != nil || n < 1 || n > 200 {
					serveJSON(w, http.StatusBadRequest, `{"_tag":"InvalidRequestError","message":"Expected a value less than or equal to 200\n  at [\"limit\"]","kind":"Query"}`)
					return
				}
			}
			// Newest-first, the 2.x typed-union store: the terminal
			// assistant exchange above the user anchor row.
			serveJSON(w, http.StatusOK, `{"data":[`+
				`{"id":"msg_a","type":"assistant","time":{"created":2,"completed":3},"content":[{"type":"text","id":"pt_1","text":"Hi"}],"finish":"stop"},`+
				`{"id":"msg_u","type":"user","time":{"created":1},"text":"hello"}`+
				`],"cursor":{"next":null}}`)
		case p == "/api/session/"+gateSessionID+"/prompt" && r.Method == http.MethodPost:
			// The inbox admission response: the id anchors the turn.
			serveJSON(w, http.StatusOK, `{"data":{"admittedSeq":1,"id":"msg_u","sessionID":"`+gateSessionID+`"}}`)
		case p == "/api/session/"+gateSessionID && r.Method == http.MethodPatch:
			// RenameSession's 2.x arm (PATCH /api/session/:id → 204).
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/session/"+gateSessionID && r.Method == http.MethodDelete:
			// DeleteSession's 2.x arm (DELETE /api/session/:id → 204).
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/session/"+gateSessionID+"/model" && r.Method == http.MethodPost:
			// SetSessionModel/SetModel model routes (204). The capability
			// probe also posts the empty-model object here (a 204 leaves
			// it indeterminate — the pinned-floor id-key default applies,
			// which is the correct 2.x shape anyway).
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/session/"+gateSessionID+"/interrupt" && r.Method == http.MethodPost:
			// Abort's 2.x arm (POST /api/session/:id/interrupt → 200
			// {"interrupted":bool}).
			serveJSON(w, http.StatusOK, `{"interrupted":false}`)
		case p == "/api/session/active" && r.Method == http.MethodGet:
			// GetSessionStatuses' 2.x arm: the presence map (a running
			// entry for the gate session).
			serveJSON(w, http.StatusOK, `{"data":{"`+gateSessionID+`":{"type":"running"}}}`)
		case p == "/api/form" && r.Method == http.MethodGet:
			// The global pending-form list (ListPending's question arm and
			// the ask verbs' session resolution source).
			serveJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[`+
				`{"id":"`+gateFormID+`","sessionID":"`+gateSessionID+`","title":"Pick one","fields":[`+
				`{"key":"choice","title":"Pick one","description":"Choose","type":"select","options":[{"value":"yes","label":"Yes"}]}]}`+
				`]}`)
		case p == "/api/permission/request" && r.Method == http.MethodGet:
			// The global pending-permission list (ListPending's permission
			// arm and the permission verbs' session resolution source).
			serveJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[`+
				`{"id":"`+gatePermissionID+`","sessionID":"`+gateSessionID+`","action":"bash","resources":["**"]}`+
				`]}`)
		case p == "/api/session/"+gateSessionID+"/form/"+gateFormID+"/reply" && r.Method == http.MethodPost:
			// AnswerQuestion's 2.x arm (session-scoped form reply → 204).
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/session/"+gateSessionID+"/form/"+gateFormID && r.Method == http.MethodDelete:
			// RejectInput's form-cancel arm (DELETE the form → 204).
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/session/"+gateSessionID+"/permission/"+gatePermissionID+"/reply" && r.Method == http.MethodPost:
			// ReplyPermission/RejectInput's permission-reply arm (the
			// decision-key body) → 204.
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/model" && r.Method == http.MethodGet:
			// ListModels' 2.x arm: the per-model catalog (Model.Info
			// entries — enabled marks the connected providers).
			serveJSON(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[`+
				`{"id":"gateprov/gate-model","modelID":"gate-model","providerID":"gateprov","name":"Gate Model","enabled":true,`+
				`"limit":{"context":128000,"output":16384},"capabilities":{"tools":true,"input":["text","image"],"output":["text"]}}`+
				`]}`)
		case p == "/api/experimental/config" && r.Method == http.MethodPatch:
			// PatchConfig's 2.x arm (the experimental write route → 204).
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/credential" && r.Method == http.MethodPost:
			// setAuth's 2.x arm: credential create (the provider-slug
			// keyed entry) → the created entry.
			serveJSON(w, http.StatusOK, `{"data":{"id":"gateprov","integrationID":"gateprov","label":"gateprov","active":true,`+
				`"value":{"type":"key","key":"sk-gate"}}}`)
		case p == "/api/location/reload" && r.Method == http.MethodPost:
			// DisposeInstance's 2.x arm: the location reload (the
			// instance-dispose port decision — configuration reload) → 204.
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/event" && r.Method == http.MethodGet:
			// Stream's 2.x arm: data:-only SSE frames (the same framing
			// as V1; the payload envelope moves type→data). One lifecycle
			// start, one delta, one pending form — the translated set the
			// stream arm asserts.
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"id":"e1","type":"session.execution.started","data":{"sessionID":"`+gateSessionID+`"}}`+"\n\n"+
				`data: {"id":"e2","type":"session.text.delta","data":{"sessionID":"`+gateSessionID+`","ordinal":1,"delta":"Hi"}}`+"\n\n"+
				`data: {"id":"e3","type":"form.created","data":{"form":{"id":"`+gateFormID+`","sessionID":"`+gateSessionID+`","title":"Pick one","fields":[{"key":"choice","title":"Pick one","description":"Choose","type":"select","options":[{"value":"yes","label":"Yes"}]}]}}}`+"\n\n")
		case strings.HasPrefix(p, "/api/"):
			serveJSON(w, http.StatusNotFound, `{"name":"NotFoundError"}`)
		default:
			// The deleted V1 route group. POSTs answered 405 (the live
			// incident: session_create_failed "opencode returned 405");
			// every other verb fell through to the web-app HTML
			// catch-all — 200 text/html, the silent trap that made old
			// sessions read as gone.
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "<!doctype html><html><body>opencode</body></html>")
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// requireV2Route asserts one verb's request slice dialed the 2.x
// route and never the V1 route — the wire-level half of each arm.
// The generation probe (GET /api/info) is resolution traffic and
// rides along; the V1 route would be the incident's own shape. An
// empty v1 means the verb has no deleted-V1 twin to forbid (the
// route exists on both generations). Route matching is QUERY-STRIPPED
// (the arms assert routes; the limit-sensitive rows assert the query
// explicitly — the clamp and the registry-construction count row).
func requireV2Route(t *testing.T, srv *fake2xServer, v2, v1 string) {
	t.Helper()
	stripQuery := func(s string) string {
		if i := strings.Index(s, "?"); i >= 0 {
			return s[:i]
		}
		return s
	}
	strip := func(in []string) []string {
		out := make([]string, len(in))
		for i, s := range in {
			out[i] = stripQuery(s)
		}
		return out
	}
	require.Contains(t, strip(srv.requests), stripQuery(v2), "the verb must ride its V2 arm (%s)", v2)
	if v1 != "" {
		require.NotContains(t, strip(srv.requests), stripQuery(v1), "the verb dialed the V1 route %s — the route group deleted in 2.x (POST 405s, GETs hit the HTML catch-all), the 0.44.34 incident shape", v1)
	}
}

// pinGateArm is ONE verb's row of the pin gate's full-surface table
// (#2269): the agent.Adapter method's name, whether it dials the
// opencode wire (a no-wire row carries its rationale — pure event
// translation or local computation), and the arm that drives it
// against the fake 2.x server when the gate is armed. The coverage
// guard (TestPinGateCoversFullAdapterSurface) reflects the interface
// against this table — a verb added to agent.Adapter without a row
// fails the gate, which is exactly the class fix #2269 demands: the
// original five-verb gate passed while eleven more verbs still spoke
// the deleted V1 routes.
type pinGateArm struct {
	name  string // the agent.Adapter method name
	wire  bool   // true: dials the opencode wire; the drive must prove the V2 arm
	why   string // wire=false: why no wire (documented, asserted non-empty)
	drive func(t *testing.T, a *Adapter, srv *fake2xServer)
}

// pinGateArms — EVERY agent.Adapter method, wire or not. The five
// story-2 verbs keep their incident annotations; the #2269 verbs
// carry theirs (the issue's own risk column); the no-wire rows state
// their rationale. A verb missing here is a verb the port can skip.
var pinGateArms = []pinGateArm{
	{
		name: "CreateSession", wire: true,
		// The reported incident: NEW chats. The raw 405 (or the
		// Adapter's V1 POST) is the exact `session_create_failed
		// (opencode returned 405)` users saw on 0.44.34.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			s, err := a.CreateSession(context.Background(), "u-1", "ws-gate", "")
			require.NoError(t, err,
				"0.44.34 incident shape: session create against a 2.x server hit the deleted V1 route (internal_error: session_create_failed, opencode returned 405)")
			require.NotNil(t, s)
			require.NotEmpty(t, s.ID)
			requireV2Route(t, srv, "POST /api/session", "POST /session")
		},
	},
	{
		name: "GetSession", wire: true,
		// OLD chats: the by-ID resolve. On 0.44.34 the V1 GET answered
		// the HTML catch-all, the resolve errored, the frontend read the
		// session as gone and re-created — dying on the create 405.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			s, err := a.GetSession(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err,
				"the by-ID resolve must not read the HTML catch-all as a failure (the old-chat half of the incident)")
			require.NotNil(t, s)
			require.Equal(t, gateSessionID, s.ID)
			requireV2Route(t, srv, "GET /api/session/"+gateSessionID, "GET /session/"+gateSessionID)
		},
	},
	{
		name: "ListSessions", wire: true,
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			list, err := a.ListSessions(context.Background(), "u-1", "ws-gate")
			require.NoError(t, err, "the sidebar list must not parse the HTML catch-all")
			require.NotEmpty(t, list)
			requireV2Route(t, srv, "GET /api/session", "GET /session")
		},
	},
	{
		name: "RenameSession", wire: true,
		// #2269: the rename PATCH answered the 2.x HTML catch-all with
		// 200 — a silently-ignored rename (the issue's silent-success
		// class).
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			err := a.RenameSession(context.Background(), "u-1", "ws-gate", gateSessionID, "renamed")
			require.NoError(t, err, "the rename must ride PATCH /api/session/:id — the V1 PATCH answered the 2.x HTML catch-all, a silent never-landed rename")
			requireV2Route(t, srv, "PATCH /api/session/"+gateSessionID, "PATCH /session/"+gateSessionID)
		},
	},
	{
		name: "DeleteSession", wire: true,
		// #2269 (HardDeleteSession): the V1 DELETE hit the HTML
		// catch-all 200 — the delete reported success against a route
		// that does not exist on 2.x.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			err := a.DeleteSession(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err, "the hard delete must ride DELETE /api/session/:id — the V1 DELETE answered the 2.x HTML catch-all, a phantom success")
			requireV2Route(t, srv, "DELETE /api/session/"+gateSessionID, "DELETE /session/"+gateSessionID)
		},
	},
	{
		name: "Send", wire: true,
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			msg, err := a.Send(context.Background(), "u-1", "ws-gate", gateSessionID, "hello", session.SendOpts{})
			require.NoError(t, err, "synchronous send must not hit the deleted V1 message route")
			require.NotNil(t, msg)
			requireV2Route(t, srv, "POST /api/session/"+gateSessionID+"/prompt", "POST /session/"+gateSessionID+"/message")
		},
	},
	{
		name: "SendAsync", wire: true,
		// The inbox admission (Epic 63 delivery): the 2.x arm is the
		// flat prompt body — the V1 message POST 405s.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			id, err := a.SendAsync(context.Background(), "u-1", "ws-gate", gateSessionID, "async hello", session.SendOpts{})
			require.NoError(t, err, "async delivery must not hit the deleted V1 message route")
			require.NotEmpty(t, id)
			requireV2Route(t, srv, "POST /api/session/"+gateSessionID+"/prompt", "POST /session/"+gateSessionID+"/message")
		},
	},
	{
		name: "Abort", wire: true,
		// The 2.x rewrite restored the interrupt surface as a real
		// route; the V1 /abort route group is deleted (405).
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			err := a.Abort(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err, "the interrupt must ride POST /api/session/:id/interrupt — the V1 /abort route is deleted on 2.x")
			requireV2Route(t, srv, "POST /api/session/"+gateSessionID+"/interrupt", "POST /session/"+gateSessionID+"/abort")
		},
	},
	{
		name: "SetSessionModel", wire: true,
		// The session model route exists on BOTH generations (the
		// 1.18.15 floor's own route) — no deleted-V1 twin; the arm pins
		// the route the V2 send path depends on (no per-prompt model
		// exists on 2.x, #1119 class).
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			err := a.SetSessionModel(context.Background(), "u-1", "ws-gate", gateSessionID, &session.ModelRef{ID: "gate-model", Provider: "gateprov"})
			require.NoError(t, err, "the session-model set must ride POST /api/session/:id/model")
			requireV2Route(t, srv, "POST /api/session/"+gateSessionID+"/model", "")
		},
	},
	{
		name: "SessionModelRef", wire: true,
		// The DEDICATED model read (design 0077 §2.3): the only honest
		// model read — the 2.x ROW carries none (the anti-fabrication
		// posture) so the arm folds the message store. The gate drives
		// the V2 dispatch (the fold's store read rides the 2.x route);
		// the canned store's assistant row carries no model, so the
		// honest-absence verdict (nil, nil) is the gate's answer — the
		// model-bearing shapes are pinned in
		// adapter_session_modelref_test.go.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			ref, err := a.SessionModelRef(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err, "the dedicated read must ride the 2.x message store")
			require.Nil(t, ref, "the canned store carries no model — honest absence, never a fabrication")
			requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")
		},
	},
	{
		name: "VerifyDelivery", wire: true,
		// The outbox's ambiguity oracle walks the message store — on
		// 2.x that walk must read the V2 store (the V1 walk parses
		// the HTML catch-all).
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			delivered, _, err := a.VerifyDelivery(context.Background(), "u-1", "ws-gate", gateSessionID, "hello", time.UnixMilli(0))
			require.NoError(t, err, "the delivery oracle must read the 2.x message store, not the HTML catch-all")
			require.True(t, delivered, "the anchor user message 'hello' must verify as delivered")
			requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")
		},
	},
	{
		name: "GetHistory", wire: true,
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			msgs, err := a.GetHistory(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err, "history must read the 2.x message store")
			require.NotEmpty(t, msgs)
			requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")
		},
	},
	{
		name: "GetHistoryPage", wire: true,
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			msgs, err := a.GetHistoryPage(context.Background(), "u-1", "ws-gate", gateSessionID, 50)
			require.NoError(t, err, "history must read the 2.x message store")
			require.NotEmpty(t, msgs)
			requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")
		},
	},
	{
		name: "CountMessages", wire: true,
		// #2269: the count walk rode the V1 pagination (X-Next-Cursor
		// header); on 2.x the GET answers the HTML catch-all and the
		// count page decode fails.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			n, err := a.CountMessages(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err, "the count walk must read the 2.x cursored message store, not the HTML catch-all")
			require.Equal(t, 2, n, "the fake's store carries two messages (msg_a, msg_u)")
			requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")
		},
	},
	{
		name: "Stream", wire: true,
		// The SSE plane: V1 GET /event answers the 2.x HTML catch-all —
		// a 200 that yields zero events, the silent zombie stream. The
		// 2.x arm rides GET /api/event with the same data: framing.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			ch, err := a.Stream(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err, "the event stream must subscribe GET /api/event — the V1 /event answers the HTML catch-all, a silent zero-event stream")
			require.NotNil(t, ch)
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
					t.Fatal("the stream delivered no events within 5s — the V1 /event arm's exact silent failure")
				}
			}
			require.GreaterOrEqual(t, len(got), 3, "the fake's three frames must translate")
			var sawDelta, sawInput bool
			for _, evt := range got {
				if evt.Type == session.EventPartDelta && evt.Delta == "Hi" {
					sawDelta = true
				}
				if evt.Type == session.EventInputRequest && evt.Input != nil && evt.Input.ID == gateFormID {
					sawInput = true
				}
			}
			require.True(t, sawDelta, "the session.text.delta frame must translate to a PartDelta carrying the delta text")
			require.True(t, sawInput, "the form.created frame must translate to an InputRequest carrying the form id")
			requireV2Route(t, srv, "GET /api/event", "GET /event")
		},
	},
	{
		name: "ListPending", wire: true,
		// #2269 (proxy_inbox + board_pending_input): the V1 /question +
		// /permission lists answered the HTML catch-all — the pending
		// set parse failed (ErrPendingUnavailable, pending set
		// unknown).
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			pending, err := a.ListPending(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err, "the pending-ask list must read the 2.x form + permission lists, not the HTML catch-all")
			require.Len(t, pending, 2, "the fake carries one pending form and one pending permission")
			requireV2Route(t, srv, "GET /api/form", "GET /question")
			requireV2Route(t, srv, "GET /api/permission/request", "GET /permission")
		},
	},
	{
		name: "RejectInput", wire: true,
		// #2269: the question-reject POST 405s on 2.x (the ask dismiss
		// flow hard-fails).
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			err := a.RejectInput(context.Background(), "u-1", "ws-gate", gateFormID)
			require.NoError(t, err, "the ask dismiss must ride DELETE /api/session/:id/form/:formID — the V1 reject POST 405s on 2.x")
			requireV2Route(t, srv, "DELETE /api/session/"+gateSessionID+"/form/"+gateFormID, "POST /question/"+gateFormID+"/reject")
		},
	},
	{
		name: "AnswerQuestion", wire: true,
		// #2269: the reply POST 405s on 2.x — the ask/answer interaction
		// flow hard-fails.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			err := a.AnswerQuestion(context.Background(), "u-1", "ws-gate", gateFormID, [][]string{{"yes"}})
			require.NoError(t, err, "the ask reply must ride POST /api/session/:id/form/:formID/reply — the V1 reply POST 405s on 2.x")
			requireV2Route(t, srv, "POST /api/session/"+gateSessionID+"/form/"+gateFormID+"/reply", "POST /question/"+gateFormID+"/reply")
		},
	},
	{
		name: "ReplyPermission", wire: true,
		// #2269: the permission reply POST 405s on 2.x.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			err := a.ReplyPermission(context.Background(), "u-1", "ws-gate", gatePermissionID, "once", "")
			require.NoError(t, err, "the permission reply must ride POST /api/session/:id/permission/:requestID/reply — the V1 reply POST 405s on 2.x")
			requireV2Route(t, srv, "POST /api/session/"+gateSessionID+"/permission/"+gatePermissionID+"/reply", "POST /permission/"+gatePermissionID+"/reply")
		},
	},
	{
		name: "ListAvailableModels", wire: true,
		// #2269 (client.go ListModels + models_client_factory): the V1
		// GET /provider answered the HTML catch-all — the catalog parse
		// failed. The 2.x catalog is GET /api/model (Model.Info).
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			models, err := a.ListAvailableModels(context.Background(), "u-1", "ws-gate")
			require.NoError(t, err, "the model catalog must read GET /api/model, not the /provider HTML catch-all")
			require.NotEmpty(t, models)
			require.Equal(t, "gateprov", models[0].Provider)
			requireV2Route(t, srv, "GET /api/model", "GET /provider")
		},
	},
	{
		name: "SetModel", wire: true,
		// #2269 (PatchConfig): the V1 PATCH /global/config answered the
		// HTML catch-all 200 — the model patch reported success without
		// landing.
		drive: func(t *testing.T, a *Adapter, srv *fake2xServer) {
			err := a.SetModel(context.Background(), "u-1", "ws-gate", "", session.ModelRef{ID: "gate-model", Provider: "gateprov"})
			require.NoError(t, err, "the default-model patch must ride PATCH /api/experimental/config — the V1 PATCH /global/config answered the 2.x HTML catch-all, a silent never-landed patch")
			requireV2Route(t, srv, "PATCH /api/experimental/config", "PATCH /global/config")
		},
	},
	{
		name: "ContextUsageFromEvent", wire: false,
		why: "pure event-data translation (wire.Tokens decode over the event payload) — no HTTP wire",
	},
	{
		name: "ClientEventsFromEvent", wire: false,
		why: "pure event-data classification (client_events.go) — no HTTP wire",
	},
	{
		name: "RetryFromEvent", wire: false,
		why: "pure event-data classification (the retry policy's event arm) — no HTTP wire",
	},
	{
		name: "Capabilities", wire: false,
		why: "the static capability declaration (no pod round-trip; the capability PROBE rides the send arms' routes)",
	},
	{
		name: "FormatProviderConfig", wire: false,
		why: "local config formatting (OpenCodeAgent delegation, file-level) — no HTTP wire",
	},
	{
		name: "ValidateCredentials", wire: false,
		why: "local config validation (OpenCodeAgent delegation, file-level) — no HTTP wire",
	},
	{
		name: "Release", wire: false,
		why: "the #2265 fleet lifecycle's pod-side leg: for the opencode class there is nothing to stop (one multi-session HTTP server, sessions are records — the platform archive marker already removes the session from every active surface). No-op success by contract; no HTTP wire.",
	},
}

// pinGateClientArm is one row of the seam's CLIENT contract surface
// (AgentClient — the models-client-factory / reload-arm consumers'
// contract). #2269's table includes the client-level verbs (setAuth,
// PatchConfig, DisposeInstance, ListModels) that live on the Client,
// not agent.Adapter; the coverage guard reflects the AgentClient
// interface against this table the same way it does agent.Adapter.
type pinGateClientArm struct {
	name  string
	drive func(t *testing.T, wc *WorkspaceClient, srv *fake2xServer)
}

// pinGateClientArms — EVERY AgentClient method. ListModels and
// PatchConfig also have agent.Adapter rows (ListAvailableModels,
// SetModel) — the client rows pin the WorkspaceClient arm the API's
// models-client-factory consumer actually holds.
var pinGateClientArms = []pinGateClientArm{
	{
		name: "ListModels",
		drive: func(t *testing.T, wc *WorkspaceClient, srv *fake2xServer) {
			cat, err := wc.ListModels(context.Background(), "u-1", "ws-gate")
			require.NoError(t, err, "the typed catalog must read GET /api/model, not the /provider HTML catch-all")
			require.NotNil(t, cat)
			require.NotEmpty(t, cat.Providers, "the fake's catalog carries one provider")
			requireV2Route(t, srv, "GET /api/model", "GET /provider")
		},
	},
	{
		name: "PatchConfig",
		drive: func(t *testing.T, wc *WorkspaceClient, srv *fake2xServer) {
			err := wc.PatchConfig(context.Background(), "u-1", "ws-gate", map[string]any{"model": "gateprov/gate-model"})
			require.NoError(t, err, "the config patch must ride PATCH /api/experimental/config")
			requireV2Route(t, srv, "PATCH /api/experimental/config", "PATCH /global/config")
		},
	},
	{
		name: "DisposeInstance",
		// The #2269 port decision: V1's instance dispose (invalidate
		// the instance state caches so fresh auth is picked up) maps to
		// the 2.x location reload (POST /api/location/reload — reload
		// configuration; the portRoutes row updated with the decision).
		drive: func(t *testing.T, wc *WorkspaceClient, srv *fake2xServer) {
			err := wc.DisposeInstance(context.Background(), "u-1", "ws-gate")
			require.NoError(t, err, "the reload arm must ride POST /api/location/reload — the V1 POST /instance/dispose 405s on 2.x")
			requireV2Route(t, srv, "POST /api/location/reload", "POST /instance/dispose")
		},
	},
	{
		name: "Release",
		// The #2265 fleet lifecycle's pod-side leg: for the opencode class
		// there is NOTHING TO STOP (one multi-session HTTP server, sessions
		// are records — the platform archive marker already removes the
		// session from every active surface). No-op success by contract;
		// the gate row exists so the full-surface scan knows the verb is
		// accounted for (a verb outside the gate is a verb a future port
		// can silently skip — the #2269 class). The verb lives on both
		// the Adapter and the seam's WorkspaceClient (added #2273-era);
		// the drive exercises the seam's no-op path.
		drive: func(t *testing.T, wc *WorkspaceClient, srv *fake2xServer) {
			err := wc.Release(context.Background(), "u-1", "ws-gate", gateSessionID)
			require.NoError(t, err, "the no-op release must succeed without any wire call")
		},
	},
	{
		name: "GetSessionStatuses",
		drive: func(t *testing.T, wc *WorkspaceClient, srv *fake2xServer) {
			m, err := wc.GetSessionStatuses(context.Background(), "u-1", "ws-gate")
			require.NoError(t, err, "the status registry must read GET /api/session/active")
			require.Contains(t, m, gateSessionID)
			requireV2Route(t, srv, "GET /api/session/active", "GET /session/status")
		},
	},
	{
		name: "StageCredentials",
		// #2269 (setAuth): the V1 PUT /auth/:slug answered the 2.x HTML
		// catch-all 200 — credential reload reported success without
		// landing. The 2.x arm rides the credential CRUD
		// (POST /api/credential).
		drive: func(t *testing.T, wc *WorkspaceClient, srv *fake2xServer) {
			err := wc.StageCredentials(context.Background(), "u-1", "ws-gate", []secrets.LLMProviderData{
				{Slug: "gateprov", Kind: "llm", APIKey: "sk-gate"},
			})
			require.NoError(t, err, "the credential stage must ride POST /api/credential — the V1 PUT /auth/:slug answered the 2.x HTML catch-all, a silent never-landed credential")
			requireV2Route(t, srv, "POST /api/credential", "PUT /auth/gateprov")
		},
	},
}

// newGateWorkspaceClient wires a WorkspaceClient whose resolutions land
// at the fake — the models-client-factory consumer's arm, resolved
// through the REAL production path (resolveWorkspaceClient's probe
// pins the generation; no hand-pinned client).
func newGateWorkspaceClient(t *testing.T, srv *httptest.Server) *WorkspaceClient {
	t.Helper()
	hostPort := srv.URL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)
	pw, ip := staticResolver(parts[0], testPassword)
	wc := NewWorkspaceClient(pw, ip, zap.NewNop(), WithWorkspaceHTTPClient(srv.Client()))
	wc.agentPort = port
	return wc
}

// TestRuntimePinCannotOutrunSeamClientSurface — the behavioral arm for
// the seam's CLIENT contract (AgentClient): the #2269 rows that live
// on the Client, not agent.Adapter. Same pin predicate, same fake, the
// same real resolve probe — the WorkspaceClient resolves each call.
func TestRuntimePinCannotOutrunSeamClientSurface(t *testing.T) {
	if pinnedOpencodeMajor(t) < 2 && !pinGateFake2x() {
		t.Log("opencode runtime pin is 1.x — the V1 wire is the live platform contract; the 2.x client gate is disarmed")
		return
	}
	if pinnedOpencodeMajor(t) < 2 {
		t.Log("fake-2.x mode: drilling the seam-client arms against the fake 2.x server; the pin value stays the merge-time predicate")
	}

	srv := newFake2xServer(t)
	wc := newGateWorkspaceClient(t, srv.Server)
	for _, arm := range pinGateClientArms {
		t.Run(arm.name, func(t *testing.T) {
			srv.requests = nil // per-arm wire isolation (see the adapter arms loop)
			require.NotNil(t, arm.drive, "client row without a drive — the gate cannot exercise %s", arm.name)
			arm.drive(t, wc, srv)
		})
	}
}

// TestPinGateCoversFullAdapterSurface — #2269's class fix: the gate's
// arm tables must cover EVERY method of agent.Adapter and AgentClient
// — the two contracts that define the adapter surface. The check is
// reflection-driven and UNCONDITIONAL (it holds whatever the pin
// reads): a verb added to either interface without a gate row fails
// here, and a row whose method vanished (interface churn) fails too.
// This is the structural teeth the five-verb gate lacked: the #2269
// reviewer found eleven unported verbs precisely because nothing
// forced the gate to look at them.
func TestPinGateCoversFullAdapterSurface(t *testing.T) {
	adapterMethods := map[string]bool{}
	ta := reflect.TypeOf((*agent.Adapter)(nil)).Elem()
	for i := 0; i < ta.NumMethod(); i++ {
		adapterMethods[ta.Method(i).Name] = true
	}
	rows := map[string]bool{}
	for _, arm := range pinGateArms {
		if rows[arm.name] {
			t.Errorf("duplicate pin-gate row for %q", arm.name)
		}
		rows[arm.name] = true
		if !arm.wire && strings.TrimSpace(arm.why) == "" {
			t.Errorf("pin-gate row %q is wire=false with NO rationale — every no-wire verdict must be documented", arm.name)
		}
		if arm.wire && arm.drive == nil {
			t.Errorf("pin-gate row %q is wire=true with NO drive — the gate cannot exercise it", arm.name)
		}
	}
	for name := range adapterMethods {
		if !rows[name] {
			t.Errorf("PIN-GATE GAP: agent.Adapter verb %q has no gate row — a verb outside the gate is a verb a future port can silently skip (#2269's class)", name)
		}
	}
	for name := range rows {
		if !adapterMethods[name] {
			t.Errorf("PIN-GATE STALE ROW: %q is not an agent.Adapter method — the interface changed under the gate", name)
		}
	}

	clientMethods := map[string]bool{}
	tc := reflect.TypeOf((*AgentClient)(nil)).Elem()
	for i := 0; i < tc.NumMethod(); i++ {
		clientMethods[tc.Method(i).Name] = true
	}
	clientRows := map[string]bool{}
	for _, arm := range pinGateClientArms {
		if clientRows[arm.name] {
			t.Errorf("duplicate client-gate row for %q", arm.name)
		}
		clientRows[arm.name] = true
		if arm.drive == nil {
			t.Errorf("client-gate row %q has NO drive — the gate cannot exercise it", arm.name)
		}
	}
	for name := range clientMethods {
		if !clientRows[name] {
			t.Errorf("PIN-GATE GAP: AgentClient verb %q has no gate row — a seam-client verb outside the gate is a verb a future port can silently skip (#2269's class)", name)
		}
	}
	for name := range clientRows {
		if !clientMethods[name] {
			t.Errorf("PIN-GATE STALE ROW: %q is not an AgentClient method — the interface changed under the gate", name)
		}
	}
}

// TestRuntimePinCannotOutrunAPIConsumers — the behavioral arm. See the
// file doc. Born-red on the 0.44.34 tree (pin 2.4.5, Adapter
// V1-only): every arm below failed exactly as production did. Drills
// in fake-2.x mode under OPENCODE_PIN_GATE_FAKE_2X=1 (pin 1.x): the
// arms are the same, the server is the same fake, the Adapter's
// dispatch is the same real resolve probe. Since #2269 the table
// covers the FULL agent.Adapter surface — every wire verb rides its
// V2 arm (the no-wire rows are documented in the table, checked by
// TestPinGateCoversFullAdapterSurface).
func TestRuntimePinCannotOutrunAPIConsumers(t *testing.T) {
	if pinnedOpencodeMajor(t) < 2 && !pinGateFake2x() {
		t.Log("opencode runtime pin is 1.x — the V1 wire is the live platform contract; the 2.x consumer gate is disarmed")
		return
	}
	if pinnedOpencodeMajor(t) < 2 {
		t.Log("fake-2.x mode: drilling the full-surface 2.x arms against the fake 2.x server while the Dockerfile pin is 1.x; the pin value stays the merge-time predicate")
	}

	srv := newFake2xServer(t)
	a := newTestAdapter(t, srv.Server)

	for _, arm := range pinGateArms {
		if !arm.wire {
			continue
		}
		t.Run(arm.name, func(t *testing.T) {
			// Each arm's wire assertions see ONLY its own traffic: the
			// request log resets per arm so one verb's V1 hit cannot
			// bleed into the next verb's NotContains (the born-red
			// evidence must name the verb that dialed the V1 route).
			srv.requests = nil
			require.NotNil(t, arm.drive, "wire row without a drive — the gate cannot exercise %s", arm.name)
			arm.drive(t, a, srv)
		})
	}
}

// TestPinGateRegistryConstructionSpeaksThePinnedGeneration — #2276's
// class fix: every behavioral arm above drives the shared Adapter
// directly (newTestAdapter), but production never holds that value —
// app.go registers the factory (opencode.RegisterAdapter) and the
// HarnessRouter serves agent.NewAdapterForType's product. The 0.44.36
// factory wrapped the base in NewAdapterV1: the arms stayed green
// while every production history read rode the wrapper's hardwired V1
// store into the 2.x HTML catch-all (the "can't get history" 502s —
// issue #2276). This row drives the STORE verbs through the
// registry-built adapter: the construction production actually serves.
// Born-red on the 0.44.36 tree: the type assertion fails (the factory
// returned *AdapterV1) and, drive-wise, GetHistory parses the HTML
// catch-all.
func TestPinGateRegistryConstructionSpeaksThePinnedGeneration(t *testing.T) {
	if pinnedOpencodeMajor(t) < 2 && !pinGateFake2x() {
		t.Log("opencode runtime pin is 1.x — the V1 wire is the live platform contract; the registry-construction gate is disarmed")
		return
	}
	if pinnedOpencodeMajor(t) < 2 {
		t.Log("fake-2.x mode: drilling the registry-built adapter against the fake 2.x server; the pin value stays the merge-time predicate")
	}

	srv := newFake2xServer(t)
	hostPort := srv.URL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)
	pw, ip := staticResolver(parts[0], testPassword)

	RegisterAdapter() // app.go's exact production call
	t.Cleanup(func() { agent.UnregisterAdapter(agent.AgentTypeOpenCode) })

	a, err := agent.NewAdapterForType(agent.AgentTypeOpenCode, agent.AdapterFactoryDeps{
		PasswordResolver: pw,
		PodResolver:      ip,
		Logger:           zap.NewNop(),
	})
	require.NoError(t, err, "the registry must construct the opencode adapter")

	// Test plumbing only: the registry factory takes no port option
	// (production's default agentd.AgentPort is correct there); the
	// fake listens on a random port.
	base, ok := a.(*Adapter)
	require.True(t, ok, "the registry must hand out the SHARED dispatching adapter — a store-hardwired wrapper (0.44.36's NewAdapterV1) is exactly the wrap-the-dispatch-away regression this row exists to catch")
	base.port = port

	ctx := context.Background()
	srv.requests = nil
	msgs, err := a.GetHistory(ctx, "u-1", "ws-gate", gateSessionID)
	require.NoError(t, err, "0.44.36 incident shape: history through the registry-built adapter read the wrapper's hardwired V1 store into the 2.x HTML catch-all — every chat 502'd 'failed to fetch history'")
	require.NotEmpty(t, msgs)
	requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")

	srv.requests = nil
	page, err := a.GetHistoryPage(ctx, "u-1", "ws-gate", gateSessionID, 50)
	require.NoError(t, err, "the session-load hot path must read the 2.x message store")
	require.NotEmpty(t, page)
	requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")

	srv.requests = nil
	n, err := a.CountMessages(ctx, "u-1", "ws-gate", gateSessionID)
	require.NoError(t, err, "the count walk must page the 2.x store at the legal limit (0.44.36: limit=500 400'd every page)")
	require.Equal(t, 2, n)
	requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")
	// The limit pin itself: the walk's first page rides the route's
	// 200 hard max — the clamped shape, never the V1-era 500 (the
	// fake validates limit ≤ 200 like the pinned binary).
	require.Contains(t, srv.requests, "GET /api/session/"+gateSessionID+"/message?limit=200")

	srv.requests = nil
	delivered, _, err := a.VerifyDelivery(ctx, "u-1", "ws-gate", gateSessionID, "hello", time.UnixMilli(0))
	require.NoError(t, err, "the delivery oracle must read the 2.x message store")
	require.True(t, delivered, "the anchor user message 'hello' must verify as delivered through the registry-built adapter")
	requireV2Route(t, srv, "GET /api/session/"+gateSessionID+"/message", "GET /session/"+gateSessionID+"/message")
}

// quotedURLRe matches any quoted http(s):// string literal. The path
// extraction happens in Go (split at the first "/" after the scheme
// host), which handles the Sprintf-embedded form the port's LEG 1
// root scanner could not see: the raw service path builds its URL as
// "http://%s:%d/session", so a literal-prefixed-with-"/" scan walks
// past it. Quoted-URL matching is collision-free against the API's own
// gin routes (platform paths are registered bare, not as URLs).
var quotedURLRe = regexp.MustCompile(`"https?://[^"]+"`)

// v1WireRootsExt is v1RouteRoots (port_regression_test.go) plus the
// routes the LEG 1 inventory missed because its scan never covered
// api/internal/services: /mcp (the workspace service's MCP-wait poll —
// moved to /api/mcp in 2.x).
var v1WireRootsExt = func() map[string]bool {
	m := map[string]bool{}
	for k, v := range v1RouteRoots {
		m[k] = v
	}
	m["mcp"] = true
	return m
}()

// seamDirs are the packages allowed to know opencode's wire: the seam
// itself (bilingual by design — it carries the V1 arms for 1.x pins)
// and the pod-side agentd consumer (dual-stack, generation-pinned by
// the supervisor's binary verification, pinned by its own suites).
var seamDirs = map[string]bool{
	"pkg/agent/opencode":   true,
	"cmd/workspace-agentd": true,
}

// TestRuntimePinCannotOutrunRawServiceWire — the structural arm: at a
// 2.x pin, no raw opencode V1 URL may be built outside the seam
// packages. The 0.44.34 literal
// api/internal/services/workspace/workspace_service.go
// "http://%s:%d/session" is the canonical hit.
//
// The predicate is the Dockerfile pin (the merge-time verdict), and
// — since the raw-create seam story landed the service's create
// behind the Adapter — ALSO the fake-2x drill
// (OPENCODE_PIN_GATE_FAKE_2X=1): the scan that reproduced the
// incident's blind spot (the port's LEG 1 literal scan never covered
// api/internal/services; this walk covers the WHOLE tree, the seam
// packages excepted) is exercised before the pin advances. Born-red
// on the pre-seam tree: the drill flags exactly workspace_service.go's
// raw POST /session and the /mcp MCP-wait poll; green once both moved
// behind the seam. The pin advance (the final story) arms it for the
// merge.
func TestRuntimePinCannotOutrunRawServiceWire(t *testing.T) {
	if pinnedOpencodeMajor(t) < 2 && !pinGateFake2x() {
		t.Log("opencode runtime pin is 1.x — raw V1 pod URLs are the live wire; the structural gate is disarmed")
		return
	}
	if pinnedOpencodeMajor(t) < 2 {
		t.Log("fake-2.x mode: drilling the structural scan (no raw V1 pod URL outside the seam) while the Dockerfile pin is 1.x; the pin value stays the merge-time predicate")
	}
	root := filepath.Clean("../../..")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			// Skip the seam packages (bilingual by design) and trees
			// that cannot carry Go wire literals.
			if seamDirs[rel] || strings.HasPrefix(rel, ".") || rel == "node_modules" || rel == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for i, line := range strings.Split(string(raw), "\n") {
			for _, m := range quotedURLRe.FindAllString(line, -1) {
				lit := strings.Trim(m, `"`)
				rest := strings.TrimPrefix(strings.TrimPrefix(lit, "http://"), "https://")
				slash := strings.Index(rest, "/")
				if slash < 0 {
					continue
				}
				// Only pod-dial targets count: an IP, localhost, or a
				// Sprintf placeholder. A fixed external hostname
				// (e.g. an SDK canary's https://mcp.example.com/mcp)
				// is not an opencode wire call.
				host := rest[:slash]
				if c := strings.LastIndex(host, ":"); c >= 0 {
					host = host[:c]
				}
				if !isPodDialHost(host) {
					continue
				}
				firstSeg := rest[slash+1:]
				if j := strings.IndexAny(firstSeg, "/?"); j >= 0 {
					firstSeg = firstSeg[:j]
				}
				if v1WireRootsExt[firstSeg] {
					t.Errorf("raw opencode V1 wire outside the seam: %s:%d builds %q — at a 2.x runtime pin every opencode URL must come from pkg/agent/opencode (0.44.34 incident class)", rel, i+1, m)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("structural scan: %v — the scan must run; a silent skip disarms the gate", err)
	}
}

// isPodDialHost reports whether a URL host is an agent-pod dial target
// (IP literal, localhost, or a Sprintf placeholder) rather than a
// fixed external hostname.
func isPodDialHost(host string) bool {
	host = strings.Trim(host, "[]")
	if host == "" || host == "localhost" || strings.ContainsAny(host, "%") {
		return true
	}
	return net.ParseIP(host) != nil
}
