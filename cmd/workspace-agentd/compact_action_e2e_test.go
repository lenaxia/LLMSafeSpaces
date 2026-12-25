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

	"fmt"

	"connectrpc.com/connect"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// compact_action_e2e_test.go — #2145's full-chain pin. The unimplemented
// symptom lived at the AUTHORITY gate: the boot capability report (built
// by opencodeActionSurface from the route probe) did not declare
// action.compact because the probe measured the absent V2
// /api/session/:id/compact endpoint, so Authority.Act answered
// notSupported (connect.CodeUnimplemented → the API's 501) BEFORE the
// actor ever ran — while the MCP tool compacted the same sessions over
// the V1 summarize route.
//
// This file exercises the whole agentd chain with production wiring:
//
//	newStateAuthority (real opencodeActionSurface probe + capability
//	  report + actor) → Authority.Act (the gate that 501'd) →
//	  opencodeActor → compactSession → POST /session/:id/summarize
//
// against the fakeAgent harness, which serves ONLY the V1 routes — the
// pinned 1.18.15 shape (no /api/session/:id/compact). The legs on either
// side are pinned by their own tests: the frontend's POST {"compact":{}}
// (slashCommands.wiring.test.ts), the API's verbatim union forward
// (proxy_actions_test.go), and the MCP tool's identical mechanism
// (mcp_tools_test.go TestMCPCompact_*).
//
// The 2.4.5 port's dual-generation case lives at the file's tail: the
// SAME compactSession consumer against a 2.x-shaped harness with the
// seam client pinned to the 2.x generation at construction.
// with2145Harness wraps the fakeAgent with the boot legs the production
// wiring performs before any action: the harness health probe, the
// switchAgent V2 route probe, and the authority's ask-generation probe
// (GET /api/info — the pinned 1.18.15 answers the web-app HTML shell
// there, the spike-verified 1.x shape; a 2.x binary answers 200-JSON
// with a version string). The V2 namespace answers 204 (catch-all —
// route absent), encoding the pinned 1.18.15 shape the #2145 symptom
// lived in: no /api/session/:id/compact, so the old probe left
// action.compact undeclared and the typed action 501'd.
func with2145Harness(t *testing.T, f *fakeAgent) {
	t.Helper()
	base := f.handler(t)
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/global/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"healthy": true, "version": "1.18.15"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			// The pinned 1.x generation answer: the HTML catch-all (a
			// 2.x server answers 200-JSON {version} here).
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html><html><body>app</body></html>"))
		case strings.HasPrefix(r.URL.Path, "/api/session/"):
			// The V2 namespace is absent on the pinned harness.
			w.WriteHeader(http.StatusNoContent)
		default:
			base(w, r)
		}
	})
}

func TestAuthorityAct_Compact_EndToEnd(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	with2145Harness(t, f)

	// Production wiring: the real boot probe runs against the fake
	// harness — switchAgent's V2 route is absent here, and (the fix)
	// compact no longer depends on any V2 route.
	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", t.TempDir())
	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, password, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	// The exact request shape the frontend's /compact command produces
	// (the API injects sessionId; the union member is {"compact":{}}).
	res, err := authority.Act(context.Background(), connect.NewRequest(&abiv1.ActionRequest{
		SessionId: s1,
		Action:    &abiv1.ActionRequest_Compact{Compact: &abiv1.CompactAction{}},
	}))

	// The #2145 symptom was here: connect.CodeUnimplemented (the API's
	// 501 not_supported). Now the action executes.
	require.NoError(t, err, "the compact action must not surface unimplemented (#2145)")
	require.NotNil(t, res.Msg.GetCompact())

	// The compaction is observable on the harness wire: the summarize
	// write landed with the session's current model — the SAME
	// mechanism the MCP tool rides.
	summary := f.lastSummary(s1)
	require.NotNil(t, summary, "compaction must land (POST /session/:id/summarize)")
	assert.Equal(t, "p", summary["providerID"])
	assert.Equal(t, "text", summary["modelID"])
}

// TestAuthorityAct_Compact_BusySchedules: a busy session's compaction
// runs at the turn boundary — Authority.Act returns immediately (the
// single-flight lock is held only briefly; the summarize is fired
// detached by compactSession), exactly the MCP tool's semantics.
func TestAuthorityAct_Compact_BusySchedules(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("mine")
	f.busySet[s1] = true
	with2145Harness(t, f)

	t.Setenv("LLMSAFESPACES_PLATFORM_DIR", t.TempDir())
	const password = mcpTestPassword
	client := &OpenCodeClient{password: password, client: &http.Client{Timeout: 5 * time.Second}}
	authority := newStateAuthority(client, password, "")
	require.NotNil(t, authority)
	t.Cleanup(func() { _ = authority.Close() })

	start := time.Now()
	res, err := authority.Act(context.Background(), connect.NewRequest(&abiv1.ActionRequest{
		SessionId: s1,
		Action:    &abiv1.ActionRequest_Compact{Compact: &abiv1.CompactAction{}},
	}))
	require.NoError(t, err)
	require.NotNil(t, res.Msg.GetCompact())
	assert.Less(t, time.Since(start), time.Second, "a busy target schedules at the turn boundary — Act must not block")

	require.Eventually(t, func() bool { return f.lastSummary(s1) != nil },
		5*time.Second, 50*time.Millisecond, "the detached compaction must fire")
}

// incapableSeam wraps the real loopback opencode client with a
// HYPOTHETICAL third arm's compaction verdict: SessionSummarize
// returns the typed ErrSeamUnsupported and the capability probe
// reports false. NO in-tree arm behaves this way anymore — pi's
// SeamBridgeClient drives the real compact command (#2222) and
// opencode answers true — but the claret-persimmon guard must hold
// for any FUTURE arm without a compaction verb, so this fake stands
// in for one. Everything else rides the wrapped client.
type incapableSeam struct {
	*opencode.Client
}

func (incapableSeam) SessionSummarize(ctx context.Context, sessionID, providerID, modelID string) error {
	return fmt.Errorf("harness-x: manual compaction is not a harness-x command: %w", agent.ErrSeamUnsupported)
}

func (incapableSeam) SessionCompactionCapable() bool { return false }

// TestCompactSession_IncapableArm_RefusesEvenWhenBusy pins the
// 2026-12-07 claret-persimmon finding: the MCP compact tool on a busy
// pi session answered {"status":"scheduled"} and the detached
// goroutine swallowed the arm's typed ErrSeamUnsupported into a
// sidecar WARN — the tool promised a boundary compaction that could
// never run, and the turn-end arrived with nothing. An arm with no
// compaction verb must REFUSE at call time, busy or not.
func TestCompactSession_IncapableArm_RefusesEvenWhenBusy(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))
	seam := incapableSeam{opencode.NewLoopbackClient(getAgentAddr(), mcpTestPassword)}

	status, err := compactSession(context.Background(), seam, s1, "p/vision")
	require.Error(t, err, "an incapable arm must refuse, never answer scheduled")
	require.Empty(t, status)
	require.ErrorIs(t, err, agent.ErrSeamUnsupported, "the refusal is the typed seam verdict (the loud-fail contract)")
	assert.Nil(t, f.lastSummary(s1), "no summarize may fire on an incapable arm")
}

// TestCompactSession_ModelLookupResolvesPhrase pins the id-space half
// of the same finding: busy-resolution emits PHRASES (the #1816
// emission closure) while the arm's SessionList speaks harness ids —
// the model fallback answered "has no current model" for a session
// whose model the list DID carry, under the other key space. The
// fallback must translate the phrase through the short-id replica
// before giving up.
func TestCompactSession_ModelLookupResolvesPhrase(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, f.handler(t))

	old := sessionShortIDsAtomic.Swap(&sessionShortIDStore{byShort: map[string]string{"silver-fox-leaps": s1}, bySession: map[string]string{s1: "silver-fox-leaps"}})
	t.Cleanup(func() { sessionShortIDsAtomic.Store(old) })

	status, err := compactSession(context.Background(), seamClientWithPassword(mcpTestPassword), "silver-fox-leaps", "")
	require.NoError(t, err, "the phrase-resolved model fallback must find the harness-keyed row: %v", err)
	require.Equal(t, "compacted", status)
	// The summarize must land under the RESOLVED harness id — the wire
	// speaks harness ids only (POST /session/{id}/summarize 404s on
	// phrases on the real harness); the phrase is caller-facing text.
	summary := f.lastSummary(s1)
	require.NotNil(t, summary, "the summarize fired under the resolved harness id")
	assert.Equal(t, "p", summary["providerID"], "the model resolved through the phrase→harness translation")
	assert.Equal(t, "text", summary["modelID"])
	assert.Nil(t, f.lastSummary("silver-fox-leaps"), "no phrase-keyed summarize may hit the wire")
}

// TestCompactSession_BusyPhraseResolvesToHarnessID pins the r1 review's
// finding: the Act /compact route delivers the platform PHRASE
// verbatim — the busy map is harness-id-keyed (GET /session/status),
// so a phrase-keyed lookup read a BUSY session as idle and the
// synchronous POST /session/{phrase}/summarize would 404 on the real
// harness. A phrase-addressed BUSY target must read busy (scheduled,
// detached) and the detached summarize must land under the resolved
// harness id.
func TestCompactSession_BusyPhraseResolvesToHarnessID(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))

	old := sessionShortIDsAtomic.Swap(&sessionShortIDStore{byShort: map[string]string{"amber-vulture-rises": s1}, bySession: map[string]string{s1: "amber-vulture-rises"}})
	t.Cleanup(func() { sessionShortIDsAtomic.Store(old) })

	start := time.Now()
	status, err := compactSession(context.Background(), seamClientWithPassword(mcpTestPassword), "amber-vulture-rises", "p/vision")
	require.NoError(t, err)
	require.Less(t, time.Since(start), time.Second, "a busy target schedules — the caller must not block")
	require.Equal(t, "scheduled", status, "the phrase must resolve BEFORE the busy verdict — a busy session never reads idle through the id-space gap")

	// The detached fire lands under the resolved harness id.
	require.Eventually(t, func() bool {
		return f.lastSummary(s1) != nil
	}, 5*time.Second, 50*time.Millisecond, "the detached summarize must land under the resolved harness id")
	assert.Equal(t, "p", f.lastSummary(s1)["providerID"])
	assert.Nil(t, f.lastSummary("amber-vulture-rises"), "no phrase-keyed summarize may hit the wire")
}

// --- The dual-generation case (the 2.4.5 port, #2238) --------------------
//
// The V1 dialect of the SAME consumer code is pinned by every test
// above (the fakeAgent harness, the unpinned seam client — unknown
// generation = the 1.x route set, byte-identical; the discrimination
// itself is the seam's contract, pinned in the opencode package). Here
// the 2.x dialect: a 2.x-shaped harness, the seam client pinned to the
// 2.x generation at CONSTRUCTION (opencode.WithServerGeneration — the
// pin the supervisor's binary verification threads through the seam's
// construction point), and compactSession UNCHANGED: the consumer holds
// no route knowledge of its own, the seam's dispatch carries the
// generation.
//
// fakeAgent245 is the 2.x-shaped harness for exactly the routes the
// compact flow's seam legs touch, in the 2.4.5 wire shapes (spike
// fixtures; the portRoutes summarize row):
//
//   - GET /api/session → the cursored {data, cursor} envelope whose rows
//     carry NO model (the SessionSummary "no cheap truthful read"
//     contract — the fact that re-shapes the consumer's model default),
//   - POST /api/session/{id}/model → 204 (body recorded),
//   - POST /api/session/{id}/compact → 200 {data: inbox item type
//     "compaction"}, body {} (calls recorded),
//   - GET /api/session/{id}/message → the terminal page once the
//     compaction landed ([idle, compaction-item] — the anchor walk the
//     seam's V2 arm's turn-await runs),
//   - the busy registry, served on BOTH routes the seam's
//     GetSessionStatuses may read: GET /api/session/active → the 2.x
//     busy truth (presence-only {data: {sesID: {type: "running"}}},
//     spike-verbatim) — the seam method's 2.x wire arm (the
//     busy-vocabulary leg's port, spike §9.4 — the compact gate is that
//     leg's named consumer); GET /session/status → the registry map in
//     the method's committed shape (the five-value word "busy"). The
//     dual serving keeps this CONSUMER pin stable across that leg's
//     landing: whichever route the seam's arm reads, the registry map
//     is the method's generation-stable contract, and the compact gate
//     classifies it through the ONE lane-6 table.
//
// The loud default arm (unexpected route → t.Errorf) is also the
// no-probe pin: the compact consumer must never wire-probe the
// generation per call — a probe route (/api/info, /global/health)
// would fail the test.
type fakeAgent245 struct {
	mu            sync.Mutex
	sessions      []string
	busySet       map[string]bool
	modelBodies   []string
	compactBodies []string
	compactCalls  map[string]int
	msgGets       map[string]int
	ops           []string
}

func newFakeAgent245() *fakeAgent245 {
	return &fakeAgent245{
		busySet:      map[string]bool{},
		compactCalls: map[string]int{},
		msgGets:      map[string]int{},
	}
}

func (f *fakeAgent245) addSession(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = append(f.sessions, id)
}

func (f *fakeAgent245) compactCount(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.compactCalls[id]
}

// state snapshots the recorded wire ops under the lock (the busy-path
// detached goroutine writes them after the test goroutine returns).
func (f *fakeAgent245) state() (models, compacts, ops []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.modelBodies...),
		append([]string{}, f.compactBodies...),
		append([]string{}, f.ops...)
}

func (f *fakeAgent245) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && path == "/api/session":
			rows := make([]map[string]any, 0, len(f.sessions))
			for _, id := range f.sessions {
				// NO model field: the 2.x session rows never carry one.
				rows = append(rows, map[string]any{
					"id": id, "title": "t",
					"time": map[string]int64{"created": 1, "updated": 2},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data":   rows,
				"cursor": map[string]any{"previous": nil, "next": nil},
			})
		case r.Method == http.MethodGet && path == "/api/session/active":
			// The 2.x busy truth, spike-verbatim: presence-only, the
			// running word — the seam's V2 arm renders the registry map
			// from it verbatim.
			out := map[string]map[string]string{}
			for id, busy := range f.busySet {
				if busy {
					out[id] = map[string]string{"type": "running"}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
		case r.Method == http.MethodGet && path == "/session/status":
			// The registry map in the seam method's committed shape —
			// the five-value word the lane-6 table classifies. Served
			// alongside the 2.x route above (see the fake's doc): the
			// busy arm's route is the busy-vocabulary leg's, this test
			// pins the compact consumer against the METHOD contract.
			out := map[string]map[string]string{}
			for id, busy := range f.busySet {
				if busy {
					out[id] = map[string]string{"type": "busy"}
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/model"):
			var body json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.modelBodies = append(f.modelBodies, string(body))
			f.ops = append(f.ops, "model")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/compact"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/session/"), "/compact")
			var body json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.compactBodies = append(f.compactBodies, string(body))
			f.compactCalls[id]++
			f.ops = append(f.ops, "compact:"+id)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"id": "msg_compact_" + id, "sessionID": id,
				"time": map[string]int64{"created": 100}, "type": "compaction",
			}})
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/message"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/session/"), "/message")
			f.msgGets[id]++
			if f.compactCalls[id] == 0 {
				_, _ = w.Write([]byte(`{"data":[],"cursor":{"previous":null,"next":null}}`))
				return
			}
			// The terminal page: idle outcome above the compaction
			// anchor — the seam's V2 turn-await reads it and resolves.
			_, _ = w.Write([]byte(`{"data":[` +
				`{"id":"msg_idle","type":"idle","outcome":"succeeded","time":{"created":150}},` +
				`{"id":"msg_compact_` + id + `","type":"compaction","time":{"created":100}}` +
				`],"cursor":{"previous":null,"next":null}}`))
		case r.Method == http.MethodGet && path == "/api/event":
			// PR #2515 review r1: the compact consumer's event-stream
			// failure watch (compact_watch_v2.go) — the recorded
			// posture AMENDED. The no-probe pin's single-wire-call
			// rationale yields to the failure-visibility charter: the
			// r0 correctness finding (the 2.x false success) is fixed
			// by the reviewer's prescribed vehicle — the await
			// observes session.compaction.failed on the event stream —
			// so the compact path opens a session-scoped SSE
			// subscription beside the messages poll. The stub serves
			// the open stream with NO frames: the watch never fires,
			// the await's verdict stands — every pre-fix assertion
			// here holds unchanged.
			w.Header().Set("Content-Type", "text/event-stream")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		default:
			t.Errorf("fakeAgent245: unexpected %s %s (the compact consumer must not probe the wire)", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// pinnedV2Seam constructs the seam client pinned to the 2.x generation
// — the construction-time dispatch this port rides. The consumer under
// test is the UNCHANGED compactSession.
func pinnedV2Seam() *opencode.Client {
	return opencode.NewClient(getAgentAddr(), mcpTestPassword, nil, opencode.WithServerGeneration(true))
}

// TestCompactSession_V2Generation_DefaultModelCompacts: the natural
// default (model "") against the 2.x dialect — the session list CANNOT
// name the model (rows carry none), and that must not refuse: the empty
// pair is the 2.x resolution itself (the session's model summarizes;
// no model-route write, no providerID/modelID anywhere on the wire).
func TestCompactSession_V2Generation_DefaultModelCompacts(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_v2one"
	f.addSession(s1)
	withAgentServer(t, f.handler(t))

	status, err := compactSession(context.Background(), pinnedV2Seam(), s1, "")
	require.NoError(t, err, "the 2.x dialect of the same consumer code must compact: %v", err)
	require.Equal(t, "compacted", status)

	models, compacts, _ := f.state()
	require.Empty(t, models, "no model-route write on the natural default — the session's model summarizes")
	require.Equal(t, 1, f.compactCount(s1), "exactly one compact request")
	require.Equal(t, "{}", strings.TrimSpace(strings.Join(compacts, ",")), "the 2.x compact body is {}")
}

// TestCompactSession_V2Generation_ExplicitModelSetsSessionModelFirst: a
// caller-passed model against the 2.x dialect — V1's summarize body
// pair is gone; the model rides the SESSION's model route FIRST
// ({id, providerID}), then the empty compact body fires.
func TestCompactSession_V2Generation_ExplicitModelSetsSessionModelFirst(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_v2two"
	f.addSession(s1)
	withAgentServer(t, f.handler(t))

	status, err := compactSession(context.Background(), pinnedV2Seam(), s1, "mock/mockmodel")
	require.NoError(t, err)
	require.Equal(t, "compacted", status)

	models, compacts, ops := f.state()
	require.Equal(t, 1, f.compactCount(s1))
	require.Len(t, models, 1)
	require.JSONEq(t, `{"model":{"id":"mockmodel","providerID":"mock"}}`, models[0],
		"the summarizer model is the session model route's {id, providerID} body")
	require.Equal(t, "model", ops[0], "the model route is written BEFORE the compact fires")
	require.Equal(t, "compact:"+s1, ops[1])
	require.Equal(t, "{}", strings.TrimSpace(compacts[0]), "the 2.x compact body is {}")
}

// TestCompactSession_V2Generation_BusySchedules: a busy 2.x target
// schedules — the caller returns immediately and the detached fire
// lands the compact; the seam's V2 turn-await then reads the terminal
// page and the detached goroutine EXITS (no poll loop outliving the
// test).
//
// The busy registry is pinned through the seam METHOD's contract (a
// table-live status word — the classification domain of the lane-6
// table the consumer MUST follow, v2SeamWithRegistry below): the 2.x
// presence word ("running", served by the fake for the busy arm's own
// legs) reaches this consumer's table through the busy-vocabulary
// leg's §9.4 bridge — the compact gate is that leg's NAMED consumer,
// and its word's table row is that leg's deliverable. This consumer's
// law is pinned here regardless: whatever word the seam's registry
// carries, the branch follows the ONE table — never a surface-local
// literal (the D9 ruling).
func TestCompactSession_V2Generation_BusySchedules(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_v2busy"
	f.addSession(s1)
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))
	seam := v2SeamWithRegistry{Client: pinnedV2Seam(), registry: map[string]string{s1: "busy"}}

	start := time.Now()
	status, err := compactSession(context.Background(), seam, s1, "")
	require.NoError(t, err)
	require.Less(t, time.Since(start), time.Second, "a busy 2.x target schedules — the caller must not block")
	require.Equal(t, "scheduled", status, "a registry word the lane-6 table calls live schedules the detached fire")

	require.Eventually(t, func() bool { return f.compactCount(s1) >= 1 },
		5*time.Second, 50*time.Millisecond, "the detached 2.x compaction must fire")
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.msgGets[s1] >= 1
	}, 5*time.Second, 50*time.Millisecond, "the seam's V2 turn-await must read the terminal page (the detached goroutine exits)")
	models, compacts, _ := f.state()
	require.Empty(t, models, "the busy branch's default model passes the empty pair — no model-route write")
	require.Equal(t, "{}", strings.TrimSpace(strings.Join(compacts, ",")), "the 2.x compact body is {}")
}

// v2SeamWithRegistry is the pinned 2.x seam client with the busy
// registry pinned to a table-live status word — the seam METHOD's
// contract level (id → status word, the lane-6 table's classification
// domain), decoupled from the busy arm's in-flight 2.x wire word. See
// TestCompactSession_V2Generation_BusySchedules's doc for the leg
// boundary: the 2.x presence word's table bridge is the
// busy-vocabulary leg's §9.4 deliverable; the compact consumer's law —
// the branch follows the ONE table, whatever word the registry carries
// — is what this wrapper lets this file pin generation-stably. The
// embedded client carries every other verb (the compact route's V2 arm
// included), so the detached fire below is the real 2.x arm end to end.
type v2SeamWithRegistry struct {
	*opencode.Client
	registry map[string]string
}

// GetSessionStatuses answers the pinned registry — the seam method's
// contract, one table-live word.
func (w v2SeamWithRegistry) GetSessionStatuses(ctx context.Context) (map[string]string, error) {
	return w.registry, nil
}
