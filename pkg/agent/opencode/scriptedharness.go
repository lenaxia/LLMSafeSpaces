// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package opencode

// scriptedharness.go — the opencode leg's EXPORTED scripted harness
// double for the harness-behavior contract suites (tests/harness/…,
// tests/harness/README.md's construction note: the per-harness doubles
// are the adapters' domain — the suite imports this constructor instead
// of duplicating opencode's wire shapes). The in-package fakes
// (fakeOpencode, v2WireFake) stay the in-package pins' rigs; this double
// is the SCRIPTED variant the contract suites arm per attempt: one
// ScriptedTurn per prompt attempt (the settled reply or one failure
// class of the L1 closed enum), served over the REAL production path —
// the generation probe pins the V1 dialect and Send rides the
// synchronous V1 message route (the declared witness.settle binding:
// the sync response IS the settle evidence).
//
// Wire knowledge stays HERE (the adapter's domain): the route shapes,
// the message wire (info/parts/error), the auth. A contract suite sees
// only ScriptedTurn + the Adapter this harness wires.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"go.uber.org/zap"
)

// ScriptedTurn is one scripted prompt outcome in the harness-agnostic
// contract vocabulary (the same fields every in-tree scripted double
// accepts; each adapter translates it into its own wire):
//
//	Text        settled — the assistant's reply text (a text part rides the
//	             response and the transcript).
//	Verbatim    failed — the verbatim provider error text; the V1 message
//	             wire carries it on the message-level error object.
//	ZeroPart    the born-red silence class — the empty-completion shape
//	             (parts=[], NO error object, clean record): the
//	             translation must repair it into a typed failure.
//	Partial     the partial-stream death — content WAS emitted, then the
//	             stream broke; the error object rides the PARTIAL
//	             message and the content must survive.
//	PartialText the partial arm's emitted content (scriptedPartialText
//	             when empty).
//	Tool        the tool-call arm (the meta-action suite's edit-execution
//	             leg): the assistant's turn carries ONE tool part —
//	             IsError discriminates the apply arm from the typed
//	             part-level failure arm (MA-1, docs/harness-behavior-
//	             contract.md §2.11). The flat 1.18.10+ state shape rides
//	             (input/output/error INSIDE state).
type ScriptedTurn struct {
	Text        string
	Verbatim    string
	ZeroPart    bool
	Partial     bool
	PartialText string
	Tool        *ScriptedToolCall
}

// ScriptedToolCall is one scripted tool call. opencode's V1 wire: the
// message part is {"type":"tool","callID":…,"tool":"<name>","state":{
// status,input,output,error,time}} — the flat 1.18.10+ state shape the
// adapter decodes (translate.go's flat-shape arm). IsError renders the
// status "error" with the verbatim harness message under state.error.
type ScriptedToolCall struct {
	Name    string // the tool name (e.g. "edit")
	Args    string // the arguments JSON object text (e.g. {"path":…, "oldString":…})
	Result  string // the output text (the joined content the renderer shows)
	IsError bool   // true = the typed part-level failure arm (TOOL_STATUS_ERROR)
}

// scriptedPartialText is the DEFAULT partial content a Partial turn
// emits before the scripted stream break (the preservation arm asserts
// it survives the translation); a turn's PartialText overrides it.
const scriptedPartialText = "the answer begins — partial"

func (t ScriptedTurn) partialText() string {
	if t.PartialText != "" {
		return t.PartialText
	}
	return scriptedPartialText
}

// wirePart renders the tool call as one V1 flat-state tool part (the
// 1.18.10+ shape: status/input/output/error live INSIDE state). The
// callID is deterministic per attempt so the suite can key its
// assertions; time.start/end ride epoch-millis like the real wire.
func (t *ScriptedToolCall) wirePart(n int) string {
	args := "{}"
	if t.Args != "" {
		args = t.Args
	}
	state := map[string]any{
		"status": "completed",
		"input":  json.RawMessage(args),
		"output": t.Result,
		"time":   map[string]int64{"start": 1700000000000, "end": 1700000000001},
	}
	if t.IsError {
		state["status"] = "error"
		state["error"] = t.Result
	}
	obj, _ := json.Marshal(map[string]any{
		"type":   "tool",
		"callID": "call_scripted_" + strconv.Itoa(n),
		"tool":   t.Name,
		"state":  state,
	})
	return string(obj)
}

// scriptedHarnessPassword is the basic-auth password the harness
// requires and its adapter is wired with.
const scriptedHarnessPassword = "scripted-harness-pw"

// ScriptedHarness is an httptest.Server speaking the opencode 1.18.x
// (V1) wire whose message-route outcomes are scripted per attempt.
type ScriptedHarness struct {
	*httptest.Server

	mu       sync.Mutex
	session  string
	script   func(attempt int) ScriptedTurn
	attempts atomic.Int32
	bodies   []string

	// The scripted ask registry (the pending-input surface): the question
	// and permission lists the production ListPending polls (GET /question
	// + GET /permission, the V1 dialect). nil = the endpoint is not
	// implemented on this scripted pod — the documented authoritative-empty
	// 404, never a fake quiet over armed entries.
	pendingQuestions   []string
	pendingPermissions []string
}

// NewScriptedHarness boots the fake at the V1 dialect. sessionID is the
// id the message route answers (the platform mints session ids; the
// harness pre-records one session row).
func NewScriptedHarness(sessionID string) *ScriptedHarness {
	h := &ScriptedHarness{session: sessionID}
	h.Server = httptest.NewServer(http.HandlerFunc(h.serve))
	return h
}

// ArmTurns scripts the per-attempt outcome (attempt is 1-based, one
// POST /session/:id/message = one attempt).
func (h *ScriptedHarness) ArmTurns(script func(attempt int) ScriptedTurn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.script = script
}

// ArmPendingAsks scripts the harness's pending-input registry: the
// question and permission lists the production ListPending consults
// (GET /question + GET /permission, the V1 dialect paths). Each entry
// is the wire JSON the Dialect's question/permission request parsers
// consume — an ask carries its own sessionID (the pod's registry is
// global; the consult filters by session). Arming nil/empty clears the
// side's registry: the ask RESOLVED (the answer routed through the
// harness's own ask flow — the callback leg the pending-input coupling
// reads). The endpoints answer 404 only while a side has never been
// armed (the "endpoint not implemented" authoritative empty the adapter
// contract names); once armed, a cleared registry answers an EMPTY list
// — a resolved ask, never a not-implemented pod.
func (h *ScriptedHarness) ArmPendingAsks(questions, permissions []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pendingQuestions = questions
	h.pendingPermissions = permissions
}

// MessageBodies returns every POST /session/:id/message body in order
// (the same-request evidence: a re-issued retry is verbatim identical).
func (h *ScriptedHarness) MessageBodies() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.bodies...)
}

// Adapter wires a production Adapter at the harness (the REAL
// resolution path — the /api/info probe pins the V1 generation; no
// hand-built client). opts ride after the resolver/port/client wiring.
func (h *ScriptedHarness) Adapter(logger *zap.Logger, opts ...AdapterOption) *Adapter {
	hostPort := strings.TrimPrefix(h.URL, "http://")
	host := hostPort
	portStr := ""
	if i := strings.LastIndex(hostPort, ":"); i >= 0 {
		host, portStr = hostPort[:i], hostPort[i+1:]
	}
	port, _ := strconv.Atoi(portStr)
	pw := PasswordResolver(func(_ context.Context, _ string) (string, error) {
		return scriptedHarnessPassword, nil
	})
	ip := &scriptedPodIP{ip: host}
	all := append([]AdapterOption{
		WithAdapterHTTPClient(h.Client()),
		WithAdapterPort(port),
	}, opts...)
	return NewAdapter(pw, ip, logger, all...)
}

// --- The wire ------------------------------------------------------------

func (h *ScriptedHarness) serve(w http.ResponseWriter, r *http.Request) {
	// Basic-auth check — the production surface's gate.
	_, pw, _ := r.BasicAuth()
	if pw != scriptedHarnessPassword {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.URL.Path == "/api/info":
		// 1.18.x: the web-app HTML catch-all — 200 text/html (the
		// generation probe's V1 discriminator).
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html><body>opencode</body></html>"))
	case r.URL.Path == "/mcp":
		writeJSONWire(w, http.StatusOK, `{"llmsafespaces":{"status":"connected"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/session":
		writeJSONWire(w, http.StatusOK, `{"data":{"id":"`+h.session+`","title":"scripted","status":{"type":"idle"}}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/session/"+h.session+"/message":
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, string(body))
		script := h.script
		h.mu.Unlock()
		n := int(h.attempts.Add(1))
		turn := ScriptedTurn{}
		if script != nil {
			turn = script(n)
		}
		writeJSONWire(w, http.StatusOK, h.messageWire(n, turn))
	case r.Method == http.MethodGet && r.URL.Path == "/question":
		h.mu.Lock()
		armed, asks := h.pendingQuestions != nil, h.pendingQuestions
		h.mu.Unlock()
		if !armed {
			writeJSONWire(w, http.StatusNotFound, `{"name":"RouteNotFound","data":{"message":"not found"}}`)
			return
		}
		writeJSONWire(w, http.StatusOK, "["+strings.Join(asks, ",")+"]")
	case r.Method == http.MethodGet && r.URL.Path == "/permission":
		h.mu.Lock()
		armed, asks := h.pendingPermissions != nil, h.pendingPermissions
		h.mu.Unlock()
		if !armed {
			writeJSONWire(w, http.StatusNotFound, `{"name":"RouteNotFound","data":{"message":"not found"}}`)
			return
		}
		writeJSONWire(w, http.StatusOK, "["+strings.Join(asks, ",")+"]")
	case r.Method == http.MethodGet && r.URL.Path == "/session/"+h.session+"/message":
		// The V1 store shape: a BARE array (the sync response message is
		// the same shape the store walks carry).
		h.mu.Lock()
		script := h.script
		attempts := int(h.attempts.Load())
		h.mu.Unlock()
		var msgs []string
		msgs = append(msgs, userStoreWire(h.session))
		for i := 1; i <= attempts; i++ {
			turn := ScriptedTurn{}
			if script != nil {
				turn = script(i)
			}
			msgs = append(msgs, h.messageWire(i, turn))
		}
		writeJSONWire(w, http.StatusOK, "["+strings.Join(msgs, ",")+"]")
	default:
		writeJSONWire(w, http.StatusNotFound, `{"name":"RouteNotFound","data":{"message":"not found"}}`)
	}
}

// messageWire renders one turn as the V1 message-route response body
// (the same shape the store walks carry: info/parts/model/error).
func (h *ScriptedHarness) messageWire(n int, turn ScriptedTurn) string {
	w := `{"info":{"role":"assistant","id":"msg_scripted_` + strconv.Itoa(n) + `","sessionID":"` + h.session + `"},"model":{"modelID":"scripted-model","providerID":"scripted"},`
	switch {
	case turn.ZeroPart:
		w += `"parts":[],`
	case turn.Partial:
		w += `"parts":[{"type":"text","text":"` + jsonEscapeWire(turn.partialText()) + `"}],`
	case turn.Tool != nil:
		w += `"parts":[` + turn.Tool.wirePart(n) + `],`
	case turn.Text != "":
		w += `"parts":[{"type":"text","text":"` + jsonEscapeWire(turn.Text) + `"}],`
	default:
		w += `"parts":[],`
	}
	if turn.Verbatim != "" {
		obj, _ := json.Marshal(map[string]string{"code": "provider_error", "message": turn.Verbatim})
		w += `"error":` + string(obj) + `,`
	}
	return strings.TrimSuffix(w, ",") + `}`
}

// userStoreWire renders the persisted user entry (the V1 store shape).
func userStoreWire(sessionID string) string {
	return `{"id":"msg_user","info":{"role":"user","id":"msg_user","sessionID":"` + sessionID + `"},"parts":[{"type":"text","text":"the golden prompt"}]}`
}

func jsonEscapeWire(s string) string {
	b, _ := json.Marshal(s)
	return strings.Trim(string(b), `"`)
}

func writeJSONWire(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// scriptedPodIP satisfies PodIPResolver at the harness's host.
type scriptedPodIP struct{ ip string }

func (s *scriptedPodIP) GetWorkspacePodIP(_ context.Context, _, _ string) (string, error) {
	return s.ip, nil
}
