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
// the /api/info generation probe answers 2.x (the only supported
// generation) and Send rides the 2.x inbox: POST /api/session/:id/prompt
// admits the prompt (the inbox item is the turn's anchor), then the
// adapter awaits the turn's terminal records on the message store
// (GET /api/session/:id/message — the declared witness.settle binding:
// the store's terminal assistant record + the idle turn-end record ARE
// the settle evidence).
//
// Wire knowledge stays HERE (the adapter's domain): the route shapes,
// the {data, cursor} store envelope, the assistant/idle record shapes
// (content/finish/error), the ask-list envelopes, the auth. A contract
// suite sees only ScriptedTurn + the Adapter this harness wires.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"

	"go.uber.org/zap"
)

// ScriptedTurn is one scripted prompt outcome in the harness-agnostic
// contract vocabulary (the same fields every in-tree scripted double
// accepts; each adapter translates it into its own wire):
//
//	Text        settled — the assistant's reply text (a text content
//	             item on the terminal assistant record, finish "stop").
//	Verbatim    failed — the verbatim provider error text; the 2.x store
//	             carries it on the assistant record's error object
//	             (finish "error") AND on the failed idle record, the
//	             2.5.1 turn-end shape.
//	ZeroPart    the born-red silence class — the empty-completion shape
//	             (content=[], finish "stop", NO error object, idle
//	             "succeeded" — a clean record): the translation must
//	             repair it into a typed failure.
//	Partial     the partial-stream death — content WAS emitted, then the
//	             stream broke: the assistant record carries the content
//	             with finish "error" (+ the error object when Verbatim is
//	             set) and the content must survive.
//	PartialText the partial arm's emitted content (scriptedPartialText
//	             when empty).
//	Tool        the tool-call arm (the meta-action suite's edit-execution
//	             leg): the turn carries ONE tool content item — IsError
//	             discriminates the apply arm from the typed part-level
//	             failure arm (MA-1, docs/harness-behavior-contract.md
//	             §2.11). The 2.x store shape rides: the tool step is its
//	             OWN assistant record (finish "tool-calls", the tool
//	             item's input/content/error INSIDE state, times at the
//	             part level), followed by the turn's terminal step (the
//	             Text, or scriptedToolFollowupText; finish "stop").
type ScriptedTurn struct {
	Text        string
	Verbatim    string
	ZeroPart    bool
	Partial     bool
	PartialText string
	Tool        *ScriptedToolCall
}

// ScriptedToolCall is one scripted tool call. opencode's 2.x store
// wire: the content item is {"type":"tool","id":…,"name":"<name>",
// "state":{status,input,content:[{type:"text",text}],error},"time":{
// created,ran,completed}} — the shape translateV2Tool decodes (the
// 2.4.5/2.5.1 store pins, testdata/history_2_4_5_store_tool.json +
// testdata/v2_store_keyset_2_5_1.json). IsError renders status "error"
// with the verbatim harness message on state.error.message.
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

// scriptedToolFollowupText is the terminal step's text after a tool
// step when the turn scripts no Text of its own (a 2.x tool step is
// never the turn's last step: the loop runs one more model step).
const scriptedToolFollowupText = "tool call finished"

// scriptedErrorType is the 2.x error-record type the Verbatim classes
// ride (the provider family; the verbatim text is the message).
const scriptedErrorType = "provider.error"

// scriptedTimeBase anchors the store's epoch-millis clock.
const scriptedTimeBase int64 = 1700000000000

func (t ScriptedTurn) partialText() string {
	if t.PartialText != "" {
		return t.PartialText
	}
	return scriptedPartialText
}

// contentItem renders the tool call as one 2.x store tool content item.
// The id is deterministic per attempt so the suite can key its
// assertions.
func (t *ScriptedToolCall) contentItem(n int, at int64) map[string]any {
	args := "{}"
	if t.Args != "" {
		args = t.Args
	}
	state := map[string]any{
		"status": "completed",
		"input":  json.RawMessage(args),
	}
	if t.IsError {
		state["status"] = "error"
		state["error"] = map[string]string{"type": "tool.execution", "message": t.Result}
	} else if t.Result != "" {
		state["content"] = []map[string]string{{"type": "text", "text": t.Result}}
	}
	return map[string]any{
		"type":  "tool",
		"id":    "call_scripted_" + strconv.Itoa(n),
		"name":  t.Name,
		"state": state,
		"time":  map[string]int64{"created": at, "ran": at, "completed": at + 1},
	}
}

// scriptedHarnessPassword is the basic-auth password the harness
// requires and its adapter is wired with.
const scriptedHarnessPassword = "scripted-harness-pw"

// ScriptedHarness is an httptest.Server speaking the opencode 2.x
// HttpApi whose prompt outcomes are scripted per attempt.
type ScriptedHarness struct {
	*httptest.Server

	mu       sync.Mutex
	session  string
	script   func(attempt int) ScriptedTurn
	attempts int
	bodies   []string
	// store is the session's message store, oldest-first (the route
	// serves it newest-first). Each prompt attempt appends its turn's
	// records at admission — the store is the durable record; re-arming
	// the script never rewrites an earlier attempt.
	store []json.RawMessage
	clock int64

	// The scripted ask registry (the pending-input surface): the form
	// and permission-request lists the production ListPending polls
	// (GET /api/form + GET /api/permission/request). A side never armed
	// answers 404 — the documented authoritative-empty "route not
	// implemented", never a fake quiet over armed entries.
	questionsArmed     bool
	permissionsArmed   bool
	pendingQuestions   []string
	pendingPermissions []string
}

// NewScriptedHarness boots the fake at the 2.x generation. sessionID is
// the id the session routes answer (the platform mints session ids;
// the harness pre-records one session row).
func NewScriptedHarness(sessionID string) *ScriptedHarness {
	h := &ScriptedHarness{session: sessionID, clock: scriptedTimeBase}
	h.Server = httptest.NewServer(http.HandlerFunc(h.serve))
	return h
}

// ArmTurns scripts the per-attempt outcome (attempt is 1-based, one
// POST /api/session/:id/prompt = one attempt). The script is consulted
// at admission: each attempt's records are persisted then.
func (h *ScriptedHarness) ArmTurns(script func(attempt int) ScriptedTurn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.script = script
}

// ArmPendingAsks scripts the harness's pending-input registry: the form
// and permission-request lists the production ListPending consults
// (GET /api/form + GET /api/permission/request, the 2.x global lists).
// Each entry is the 2.x item wire JSON the DialectV2 list parsers
// consume — a bare Form.Info ({id, sessionID, title, metadata, fields})
// or Permission.Request ({id, sessionID, action, resources, save,
// source}); an ask carries its own sessionID (the pod's registry is
// global). Arming nil/empty clears the side's registry: the ask
// RESOLVED (the answer routed through the harness's own ask flow — the
// callback leg the pending-input coupling reads). The list routes
// answer 404 only while a side has never been armed (the "route not
// implemented" authoritative empty the adapter contract names); once
// armed, a cleared registry answers an EMPTY list — a resolved ask,
// never a not-implemented pod.
func (h *ScriptedHarness) ArmPendingAsks(questions, permissions []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.questionsArmed, h.permissionsArmed = true, true
	h.pendingQuestions = questions
	h.pendingPermissions = permissions
}

// MessageBodies returns every POST /api/session/:id/prompt body in
// order (the same-request evidence: a re-issued retry is verbatim
// identical). The 2.x body is the flat {"text", "delivery"} object.
func (h *ScriptedHarness) MessageBodies() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.bodies...)
}

// Adapter wires a production Adapter at the harness (the REAL
// resolution path — the /api/info probe gates the 2.x generation; no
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
	sesPath := "/api/session/" + h.session
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/info":
		// 2.x: the JSON info record (the generation probe's
		// discriminator).
		writeJSONWire(w, http.StatusOK, `{"version":"2.5.1","pid":1}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/mcp":
		writeJSONWire(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[{"name":"llmsafespaces","status":{"status":"connected"}}]}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/session":
		writeJSONWire(w, http.StatusOK, `{"data":`+h.sessionRow()+`}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/session":
		writeJSONWire(w, http.StatusOK, `{"data":[`+h.sessionRow()+`],"cursor":{"next":null}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/session/active":
		// Every scripted turn ends at admission: nothing is running.
		writeJSONWire(w, http.StatusOK, `{"data":{}}`)
	case r.Method == http.MethodGet && r.URL.Path == sesPath:
		writeJSONWire(w, http.StatusOK, `{"data":`+h.sessionRow()+`}`)
	case r.Method == http.MethodPost && r.URL.Path == sesPath+"/prompt":
		body, _ := io.ReadAll(r.Body)
		writeJSONWire(w, http.StatusOK, h.admit(string(body)))
	case r.Method == http.MethodGet && r.URL.Path == sesPath+"/message":
		writeJSONWire(w, http.StatusOK, h.storePage())
	case r.Method == http.MethodGet && r.URL.Path == "/api/form":
		h.mu.Lock()
		armed, asks := h.questionsArmed, h.pendingQuestions
		h.mu.Unlock()
		writeAskList(w, armed, asks)
	case r.Method == http.MethodGet && r.URL.Path == "/api/permission/request":
		h.mu.Lock()
		armed, asks := h.permissionsArmed, h.pendingPermissions
		h.mu.Unlock()
		writeAskList(w, armed, asks)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		writeJSONWire(w, http.StatusNotFound, `{"_tag":"RouteNotFound"}`)
	default:
		// The deleted V1 route group as a live 2.x server answers it:
		// POST → 405, everything else → the web-app HTML catch-all.
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html><body>opencode</body></html>"))
	}
}

// sessionRow renders the pre-recorded session's 2.x row (idle: the
// idle marker is newer than any busy marker).
func (h *ScriptedHarness) sessionRow() string {
	return `{"id":"` + h.session + `","title":"scripted","time":{"created":` + strconv.FormatInt(scriptedTimeBase, 10) +
		`,"updated":` + strconv.FormatInt(scriptedTimeBase, 10) + `,"busy":0,"idle":` + strconv.FormatInt(scriptedTimeBase, 10) + `}}`
}

// admit records one prompt attempt: the body, the scripted turn's
// records (user → assistant step(s) → idle) persisted to the store, and
// the inbox item the route answers (its id is the turn's user record —
// the anchor the adapter's await walks to).
func (h *ScriptedHarness) admit(body string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.bodies = append(h.bodies, body)
	h.attempts++
	n := h.attempts
	turn := ScriptedTurn{}
	if h.script != nil {
		turn = h.script(n)
	}
	var prompt struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal([]byte(body), &prompt)
	userID := "msg_user_" + strconv.Itoa(n)
	userAt := h.tick()
	h.persist(map[string]any{
		"id":   userID,
		"type": "user",
		"time": map[string]int64{"created": userAt},
		"text": prompt.Text,
	})
	h.persistTurn(n, turn)
	item, _ := json.Marshal(map[string]any{
		"id":        userID,
		"sessionID": h.session,
		"type":      "user",
		"time":      map[string]int64{"created": userAt},
		"delivery":  "queue",
	})
	return `{"data":` + string(item) + `}`
}

// persistTurn appends one turn's assistant step(s) and its idle
// turn-end record (the 2.5.1 shapes — see ScriptedTurn).
func (h *ScriptedHarness) persistTurn(n int, turn ScriptedTurn) {
	var errRec map[string]string
	if turn.Verbatim != "" {
		errRec = map[string]string{"type": scriptedErrorType, "message": turn.Verbatim}
	}
	attempt := strconv.Itoa(n)
	content := []any{}
	finish := "stop"
	switch {
	case turn.Partial:
		content = append(content, map[string]string{"type": "text", "id": "prt_text_" + attempt, "text": turn.partialText()})
		finish = "error"
	case turn.Tool != nil:
		at := h.tick()
		h.persist(h.assistant("msg_step_"+attempt, at, []any{turn.Tool.contentItem(n, at)}, "tool-calls", nil))
		text := turn.Text
		if text == "" {
			text = scriptedToolFollowupText
		}
		content = append(content, map[string]string{"type": "text", "id": "prt_text_" + attempt, "text": text})
	case turn.ZeroPart:
	case turn.Text != "":
		content = append(content, map[string]string{"type": "text", "id": "prt_text_" + attempt, "text": turn.Text})
	}
	if errRec != nil {
		finish = "error"
	}
	h.persist(h.assistant("msg_asst_"+attempt, h.tick(), content, finish, errRec))
	idle := map[string]any{
		"id":      "msg_idle_" + attempt,
		"type":    "idle",
		"time":    map[string]int64{"created": h.tick()},
		"outcome": "succeeded",
	}
	if finish == "error" {
		idle["outcome"] = "failed"
		if errRec != nil {
			idle["error"] = errRec
		}
	}
	h.persist(idle)
}

func (h *ScriptedHarness) assistant(id string, at int64, content []any, finish string, errRec map[string]string) map[string]any {
	rec := map[string]any{
		"id":      id,
		"type":    "assistant",
		"time":    map[string]int64{"created": at, "completed": at + 1},
		"agent":   "build",
		"model":   map[string]string{"id": "scripted-model", "providerID": "scripted"},
		"content": content,
		"finish":  finish,
		"tokens":  map[string]any{"input": 1, "output": 1, "reasoning": 0, "cache": map[string]int{"read": 0, "write": 0}},
	}
	if errRec != nil {
		rec["error"] = errRec
	}
	return rec
}

func (h *ScriptedHarness) tick() int64 {
	h.clock += 10
	return h.clock
}

func (h *ScriptedHarness) persist(rec map[string]any) {
	raw, _ := json.Marshal(rec)
	h.store = append(h.store, raw)
}

// storePage renders the whole store as ONE 2.x page: newest-first, the
// {data, cursor} envelope with an exhausted cursor.
func (h *ScriptedHarness) storePage() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	recs := make([]string, 0, len(h.store))
	for i := len(h.store) - 1; i >= 0; i-- {
		recs = append(recs, string(h.store[i]))
	}
	return `{"data":[` + strings.Join(recs, ",") + `],"cursor":{"next":null}}`
}

// writeAskList answers one 2.x global ask list: the {location, data}
// envelope over the armed items, or the not-implemented 404 while the
// side was never armed.
func writeAskList(w http.ResponseWriter, armed bool, asks []string) {
	if !armed {
		writeJSONWire(w, http.StatusNotFound, `{"_tag":"RouteNotFound"}`)
		return
	}
	writeJSONWire(w, http.StatusOK, `{"location":{"directory":"/ws"},"data":[`+strings.Join(asks, ",")+`]}`)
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
