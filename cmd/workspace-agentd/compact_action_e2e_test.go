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
// action.compact, so Authority.Act answered notSupported
// (connect.CodeUnimplemented → the API's 501) BEFORE the actor ever ran.
//
// This file exercises the whole agentd chain with production wiring:
//
//	newStateAuthority (real opencodeActionSurface probe + capability
//	  report + actor) → Authority.Act (the gate that 501'd) →
//	  opencodeActor → compactSession → POST /api/session/:id/compact
//
// against the 2.x-shaped fakeAgent245 harness (below). The legs on
// either side are pinned by their own tests: the frontend's POST
// {"compact":{}} (slashCommands.wiring.test.ts), the API's verbatim
// union forward (proxy_actions_test.go), and the MCP tool's identical
// mechanism (mcp_tools_test.go TestMCPCompact_*).
//
// withAuthorityHarness245 wraps fakeAgent245 with the boot legs the
// production wiring performs before any action (the authority's
// generation/health probe on GET /api/info answers the 2.x ServerInfo;
// every other boot probe route is absent — 404, the graceful
// not-yet-up posture) and delegates the compact flow's routes to the
// fake.
func withAuthorityHarness245(t *testing.T, f *fakeAgent245) {
	t.Helper()
	base := f.handler(t)
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "2.4.5"})
		case f.serves(r):
			base(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestAuthorityAct_Compact_EndToEnd(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_act_one"
	f.addSession(s1)
	withAuthorityHarness245(t, f)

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

	// The compaction is observable on the harness wire: the compact
	// request landed — the SAME mechanism the MCP tool rides — with the
	// session's own model (no model-route write on the default).
	require.Equal(t, 1, f.compactCount(s1), "compaction must land (POST /api/session/:id/compact)")
	models, _, _ := f.state()
	assert.Empty(t, models, "the default compaction summarizes with the session's model")
}

// TestAuthorityAct_Compact_BusySchedules: a busy session's compaction
// runs at the turn boundary — Authority.Act returns immediately (the
// single-flight lock is held only briefly; the compaction is fired
// detached by compactSession), exactly the MCP tool's semantics.
func TestAuthorityAct_Compact_BusySchedules(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_act_mine"
	f.addSession(s1)
	f.busySet[s1] = true
	withAuthorityHarness245(t, f)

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

	require.Eventually(t, func() bool { return f.compactCount(s1) >= 1 },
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
// the model fallback answered "has no current model" for a session the
// list DID carry, under the other key space. The fallback must
// translate the phrase through the short-id replica before giving up.
func TestCompactSession_ModelLookupResolvesPhrase(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_phrase_one"
	f.addSession(s1)
	withAgentServer(t, f.handler(t))

	old := sessionShortIDsAtomic.Swap(&sessionShortIDStore{byShort: map[string]string{"silver-fox-leaps": s1}, bySession: map[string]string{s1: "silver-fox-leaps"}})
	t.Cleanup(func() { sessionShortIDsAtomic.Store(old) })

	status, err := compactSession(context.Background(), seamClientWithPassword(mcpTestPassword), "silver-fox-leaps", "")
	require.NoError(t, err, "the phrase-resolved model fallback must find the harness-keyed row: %v", err)
	require.Equal(t, "compacted", status)
	// The compaction must land under the RESOLVED harness id — the wire
	// speaks harness ids only (POST /api/session/{id}/compact 404s on
	// phrases on the real harness); the phrase is caller-facing text.
	assert.Equal(t, 1, f.compactCount(s1), "the compaction fired under the resolved harness id")
	assert.Zero(t, f.compactCount("silver-fox-leaps"), "no phrase-keyed compaction may hit the wire")
}

// TestCompactSession_BusyPhraseResolvesToHarnessID pins the r1 review's
// finding: the Act /compact route delivers the platform PHRASE
// verbatim — the busy map is harness-id-keyed (GET /api/session/active),
// so a phrase-keyed lookup read a BUSY session as idle and the
// synchronous compaction would run against the phrase on the real
// harness. A phrase-addressed BUSY target must read busy (scheduled,
// detached) and the detached compaction must land under the resolved
// harness id.
func TestCompactSession_BusyPhraseResolvesToHarnessID(t *testing.T) {
	f := newFakeAgent245()
	s1 := "ses_phrase_busy"
	f.addSession(s1)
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
		return f.compactCount(s1) >= 1
	}, 5*time.Second, 50*time.Millisecond, "the detached compaction must land under the resolved harness id")
	models, _, _ := f.state()
	require.NotEmpty(t, models, "the explicit model rides the session model route first")
	assert.JSONEq(t, `{"model":{"id":"vision","providerID":"p"}}`, models[0])
	assert.Zero(t, f.compactCount("amber-vulture-rises"), "no phrase-keyed compaction may hit the wire")
}

// --- The 2.x compact flow (the 2.4.5 port, #2238) ----------------------
//
// compactSession holds no route knowledge of its own — the seam's
// dispatch carries the dialect.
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
//   - the busy registry: GET /api/session/active → the 2.x busy truth
//     (presence-only {data: {sesID: {type: "running"}}}, spike-verbatim)
//     — the seam's GetSessionStatuses renders it verbatim and the
//     compact gate classifies the word through the ONE lane-6 table.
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
		// The /api/event arm MUST NOT take the fake's mutex: the SSE
		// stream holds for the watch's lifetime, and a mutex held across
		// it deadlocks every other request (the await's polls, the
		// compact POST) — the CI full-suite 24m hang on
		// TestCompactSession_V2Generation_DefaultModelCompacts (the PR
		// #2515 review-r1 follow-up's recorded class). The stream serves
		// headers + silence: the watch connects, never fires, the
		// await's verdict stands.
		if r.Method == http.MethodGet && r.URL.Path == "/api/event" {
			w.Header().Set("Content-Type", "text/event-stream")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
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
		default:
			t.Errorf("fakeAgent245: unexpected %s %s (the compact consumer must not probe the wire)", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// serves reports whether the request is one of the compact flow's
// routes (the authority harness wrapper 404s everything else).
func (f *fakeAgent245) serves(r *http.Request) bool {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && (path == "/api/event" || path == "/api/session" || path == "/api/session/active"):
		return true
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/session/") &&
		(strings.HasSuffix(path, "/model") || strings.HasSuffix(path, "/compact")):
		return true
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/session/") && strings.HasSuffix(path, "/message"):
		return true
	}
	return false
}

// pinnedV2Seam constructs the seam client pinned to the 2.x generation
// — the construction-time dispatch this port rides. The consumer under
// test is the UNCHANGED compactSession.
func pinnedV2Seam() *opencode.Client {
	return opencode.NewClient(getAgentAddr(), mcpTestPassword, nil)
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
