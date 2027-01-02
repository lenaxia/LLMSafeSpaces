// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- US-69.9: the opencode actor's wire shapes + the boot route probe ---

type recordedRequest struct {
	Method string
	Path   string
	Body   string
}

type stubHarness struct {
	mu       sync.Mutex
	requests []recordedRequest
	// statusByPrefix overrides the response status for a path prefix
	// (absent prefixes serve 200 {}).
	statusByPrefix map[string]int
	// bodyByPrefix overrides the response body for a path prefix
	// (longest prefix wins; absent prefixes serve {}).
	bodyByPrefix map[string]string
}

func (s *stubHarness) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		s.mu.Lock()
		s.requests = append(s.requests, recordedRequest{Method: r.Method, Path: r.URL.Path, Body: string(body)})
		status := 200
		respBody := "{}"
		for prefix, st := range s.statusByPrefix {
			if strings.HasPrefix(r.URL.Path, prefix) {
				status = st
			}
		}
		for prefix, b := range s.bodyByPrefix {
			if strings.HasPrefix(r.URL.Path, prefix) {
				respBody = b
			}
		}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(respBody))
	})
}

func (s *stubHarness) recorded() []recordedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]recordedRequest, len(s.requests))
	copy(out, s.requests)
	return out
}

func withStubHarness(t *testing.T, statusByPrefix map[string]int) *stubHarness {
	t.Helper()
	stub := &stubHarness{statusByPrefix: statusByPrefix}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)
	orig := getAgentAddr()
	t.Cleanup(func() { agentAddrAtomic.Store(orig) })
	agentAddrAtomic.Store(srv.URL)
	return stub
}

// TestProbeActionRoutes_PresentAndAbsent: a typed 400 declares the route
// (and teaches the switchAgent key); a catch-all 204 means absent — the
// 1.18.10 V2-interrupt precedent. #2145: compact left the probe — the
// verb rides the V1 summarize route and is declared unconditionally.
func TestProbeActionRoutes_PresentAndAbsent(t *testing.T) {
	// Route present: 400 with the missing-key pointer.
	withStubHarness(t, map[string]int{"/api/session/": http.StatusBadRequest})
	switchAgent, agentKey := probeActionRoutes(probeClient())
	assert.True(t, switchAgent)
	assert.Equal(t, "agentID", agentKey, "the default key holds when the pointer is absent from the body")

	// Route absent: catch-all 204 (the removed-route shape).
	withStubHarness(t, map[string]int{"/api/session/": http.StatusNoContent})
	switchAgent, _ = probeActionRoutes(probeClient())
	assert.False(t, switchAgent)
}

func sp(s string) *string { return &s }

// probeClient builds the probe client (postHarnessRaw uses
// http.DefaultClient; the OpenCodeClient only gates nil-ness).
func probeClient() *OpenCodeClient {
	return &OpenCodeClient{password: "pw", client: &http.Client{}}
}

// TestOpencodeActor_WireShapes: the raw-post verbs hit the pinned route
// with the pinned body shape (the seam-routed verbs pin in
// sessionstate_wiring_v2_test.go).
func TestOpencodeActor_WireShapes(t *testing.T) {
	stub := withStubHarness(t, nil)
	actor := opencodeActor{password: "pw", agentKey: "agentID"}
	ctx := context.Background()

	// switch_model → V2 model {"model":{"id","providerID"}} (the >=1.18.15 golden, #1293 r1)
	_, err := actor.Act(ctx, "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_SwitchModel{
		SwitchModel: &abiv1.SwitchModelAction{Model: &abiv1.ModelRef{Id: "m1", Provider: "p1"}},
	}})
	require.NoError(t, err)

	// switch_agent → V2 switchAgent with the boot-learned key
	_, err = actor.Act(ctx, "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_SwitchAgent{
		SwitchAgent: &abiv1.SwitchAgentAction{AgentId: "plan"},
	}})
	require.NoError(t, err)

	reqs := stub.recorded()
	require.Len(t, reqs, 2)
	assert.Equal(t, "/api/session/s1/model", reqs[0].Path)
	assert.JSONEq(t, `{"model":{"id":"m1","providerID":"p1"}}`, reqs[0].Body) // providerID: the >=1.18.15 golden (#1293 r1)
	assert.Equal(t, "/api/session/s1/switchAgent", reqs[1].Path)
	assert.JSONEq(t, `{"agentID":"plan"}`, reqs[1].Body)
}

// TestOpencodeActor_AnswerPermissionFallback: a 404 on the form route
// for an UNPREFIXED id (agent-agnostic callers) means the input is a
// permission — the reply shape switches. Prefixed ids never probe
// cross-kind (r6: the harness prefix-validates).
func TestOpencodeActor_AnswerPermissionFallback(t *testing.T) {
	stub := withStubHarness(t, map[string]int{"/api/session/s1/form/": http.StatusNotFound})
	actor := opencodeActor{password: "pw", agentKey: "agentID"}

	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "p1", OptionIds: []string{"always"}},
	}})
	require.NoError(t, err)

	reqs := stub.recorded()
	require.Len(t, reqs, 2)
	assert.Equal(t, "/api/session/s1/form/p1", reqs[0].Path)
	assert.Equal(t, "/api/session/s1/permission/p1/reply", reqs[1].Path)
	assert.JSONEq(t, `{"decision":"always"}`, reqs[1].Body, "the first option rides the permission decision field (once/always/reject)")
}

// TestOpencodeActor_AnswerQuestionIDNeverProbesPermission (r6): a frm_
// id's dead ask surfaces the 404 (absence signal) — a cross-kind
// fallback would strand the record.
func TestOpencodeActor_AnswerQuestionIDNeverProbesPermission(t *testing.T) {
	stub := withStubHarness(t, map[string]int{"/api/session/s1/form/": http.StatusNotFound})
	actor := opencodeActor{password: "pw", agentKey: "agentID"}

	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_dead", OptionIds: []string{"Yes"}},
	}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status 404")

	for _, r := range stub.recorded() {
		assert.NotContains(t, r.Path, "/permission/", "cross-kind posts are forbidden")
	}
}

// TestOpencodeActor_HarnessStatusIsTyped: a harness 4xx surfaces as a
// typed error carrying the status, not a swallowed success.
func TestOpencodeActor_HarnessStatusIsTyped(t *testing.T) {
	withStubHarness(t, map[string]int{"/api/session/": http.StatusBadRequest})
	actor := opencodeActor{password: "pw", agentKey: "agentID"}
	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_Interrupt{}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "400")
}

// TestOpencodeActionSurface_Declaration: the surface declares the pinned
// verbs + the probed switchAgent; absent routes stay undeclared.
func TestOpencodeActionSurface_Declaration(t *testing.T) {
	withStubHarness(t, map[string]int{"/api/session/": http.StatusBadRequest})
	_, actions := opencodeActionSurface(probeClient(), "pw")
	// #1372 + #2145: the unconditional declaration grew from the pinned
	// trio to trio + the four sessions verbs + compact (V1 summarize);
	// the probed switchAgent rides on top.
	require.Len(t, actions, 9)
	assert.Contains(t, actions, abiv1.ActionType_ACTION_TYPE_COMPACT,
		"#2145: compact is declared unconditionally — it rides the V1 summarize route, not the absent V2 endpoint")

	withStubHarness(t, map[string]int{"/api/session/": http.StatusNoContent})
	_, actions = opencodeActionSurface(probeClient(), "pw")
	require.Len(t, actions, 8, "the unconditional verbs survive absent V2 routes (compact included — #2145)")
	assert.Contains(t, actions, abiv1.ActionType_ACTION_TYPE_COMPACT)
}

// TestOpencodeActor_ReplyRoutesDirectlyToPermission (#1310 slice A /
// #1302 contract delta): a set `reply` (permission vocabulary) goes
// straight to the permission reply — no form-first probe, no lossy
// option_ids encoding.
func TestOpencodeActor_ReplyRoutesDirectlyToPermission(t *testing.T) {
	stub := withStubHarness(t, nil)
	actor := opencodeActor{password: "pw", agentKey: "agentID"}

	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "p1", Reply: strPtr("always")},
	}})
	require.NoError(t, err)

	reqs := stub.recorded()
	require.Len(t, reqs, 1, "no form-first probe on the reply form")
	assert.Equal(t, "/api/session/s1/permission/p1/reply", reqs[0].Path)
	assert.JSONEq(t, `{"decision":"always"}`, reqs[0].Body)
}

func strPtr(s string) *string { return &s }

// TestOpencodeActor_ReplyRejectIsTheDismissExit (4a D1 + r6): reply
// ="reject" on a frm_-prefixed id routes to the form CANCEL route ONLY
// (the harness prefix-validates, so no cross-kind fallback exists).
// The 404 from the ask's own kind surfaces as the typed NotFound the
// authority's resolve-by-absence folds (S6).
func TestOpencodeActor_ReplyRejectIsTheDismissExit(t *testing.T) {
	stub := withStubHarness(t, nil)
	actor := opencodeActor{password: "pw", agentKey: "agentID"}

	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_1", Reply: sp("reject")},
	}})
	require.NoError(t, err)

	reqs := stub.recorded()
	require.Len(t, reqs, 1, "reject on a question id must hit exactly the form cancel route")
	assert.Equal(t, http.MethodDelete, reqs[0].Method)
	assert.Equal(t, "/api/session/s1/form/frm_1", reqs[0].Path)
}

// TestOpencodeActor_ReplyRejectDeadQuestionSurfacesNotFound (r6): the
// dead-ask reject on a frm_ id returns the typed NotFound — the absence
// signal for the authority's fold — and NEVER posts cross-kind.
func TestOpencodeActor_ReplyRejectDeadQuestionSurfacesNotFound(t *testing.T) {
	stub := withStubHarness(t, map[string]int{"/api/session/s1/form/": http.StatusNotFound})
	actor := opencodeActor{password: "pw", agentKey: "agentID"}

	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "frm_dead", Reply: sp("reject")},
	}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status 404", "the 404 from the ask's own kind is the absence signal")

	reqs := stub.recorded()
	for _, r := range reqs {
		assert.NotContains(t, r.Path, "/permission/", "cross-kind posts are forbidden (the harness 400s them)")
	}
}

// TestOpencodeActor_ReplyRejectPermissionDirect (r6): a per_-prefixed
// id rejects straight through the permission reply — no form probe.
func TestOpencodeActor_ReplyRejectPermissionDirect(t *testing.T) {
	stub := withStubHarness(t, nil)
	actor := opencodeActor{password: "pw", agentKey: "agentID"}

	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "per_1", Reply: sp("reject")},
	}})
	require.NoError(t, err)

	reqs := stub.recorded()
	require.Len(t, reqs, 1)
	assert.Equal(t, "/api/session/s1/permission/per_1/reply", reqs[0].Path)
	assert.JSONEq(t, `{"decision":"reject"}`, reqs[0].Body)
}

// TestOpencodeActor_PermissionReplyMessageForwarded (4a D2): the deny
// feedback rides the permission reply body verbatim.
func TestOpencodeActor_PermissionReplyMessageForwarded(t *testing.T) {
	stub := withStubHarness(t, nil)
	actor := opencodeActor{password: "pw", agentKey: "agentID"}

	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_AnswerQuestion{
		AnswerQuestion: &abiv1.AnswerInputAction{InputId: "p1", Reply: sp("once"), Message: sp("looks fine")},
	}})
	require.NoError(t, err)

	reqs := stub.recorded()
	require.Len(t, reqs, 1)
	assert.Equal(t, "/api/session/s1/permission/p1/reply", reqs[0].Path)
	assert.JSONEq(t, `{"decision":"once","message":"looks fine"}`, reqs[0].Body, "message preserves the raw passthrough's deny feedback (#1302)")
}

// --- #1372: the sessions-cluster verbs (create/send/delete/rename) ------
//
// The wire shapes pin in sessionstate_wiring_v2_test.go
// (TestOpencodeActor_V2Pins); a delete miss is the idempotent success
// (#2176 rule), pinned on the seam.

// TestOpencodeActionSurface_SessionVerbsDeclared: the sessions verbs are
// declared unconditionally (D3).
func TestOpencodeActionSurface_SessionVerbsDeclared(t *testing.T) {
	withStubHarness(t, map[string]int{"/api/session/": http.StatusNoContent})
	_, actions := opencodeActionSurface(probeClient(), "pw")
	want := map[abiv1.ActionType]bool{
		abiv1.ActionType_ACTION_TYPE_CREATE_SESSION: false,
		abiv1.ActionType_ACTION_TYPE_SEND:           false,
		abiv1.ActionType_ACTION_TYPE_DELETE_SESSION: false,
		abiv1.ActionType_ACTION_TYPE_RENAME_SESSION: false,
	}
	for _, a := range actions {
		if _, listed := want[a]; listed {
			want[a] = true
		}
	}
	for at, seen := range want {
		assert.True(t, seen, "action %s must be declared", at)
	}
}

// --- #2145: the compact action rides the ONE mechanism (compactSession) ---

// TestOpencodeActor_Compact_CompactRoute: the compact action executes
// through compactSession — the same compact route the MCP compact tool
// rides. The compaction is observable on the harness wire: the
// compaction lands with the session's current model.
func TestOpencodeActor_Compact_CompactRoute(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, f.handler(t))
	actor := opencodeActor{password: mcpTestPassword, agentKey: "agentID"}

	res, err := actor.Act(context.Background(), s1, &abiv1.ActionRequest{Action: &abiv1.ActionRequest_Compact{}})
	require.NoError(t, err)
	require.NotNil(t, res.GetCompact())

	summary := f.lastSummary(s1)
	require.NotNil(t, summary, "the compaction must land on the harness wire (POST /api/session/:id/compact)")
	assert.Equal(t, "p", summary["providerID"], "the session's current model is the summarizing model")
	assert.Equal(t, "text", summary["modelID"])
}

// TestOpencodeActor_Compact_BusyScheduled: a busy session compacts at
// the turn boundary — Act returns immediately (the summarize fires
// detached), the MCP tool's run-at-boundary semantics verbatim.
func TestOpencodeActor_Compact_BusyScheduled(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("mine")
	f.busySet[s1] = true
	withAgentServer(t, f.handler(t))
	actor := opencodeActor{password: mcpTestPassword, agentKey: "agentID"}

	start := time.Now()
	res, err := actor.Act(context.Background(), s1, &abiv1.ActionRequest{Action: &abiv1.ActionRequest_Compact{}})
	require.NoError(t, err)
	require.NotNil(t, res.GetCompact())
	assert.Less(t, time.Since(start), time.Second, "a busy target must not block the Act call (run-at-boundary)")

	// Wait for the detached summarize before ending (the goroutine
	// outlives the test otherwise — the withAgentServer cleanup race
	// TestMCPCompact_BusyScheduled documents).
	require.Eventually(t, func() bool { return f.lastSummary(s1) != nil },
		5*time.Second, 50*time.Millisecond, "the detached summarize must fire")
}

// TestOpencodeActor_Compact_NotFoundTyped: a 404 from the compact
// route surfaces as connect NotFound — the same typed pass-through the
// other verbs pin, never a swallowed success.
func TestOpencodeActor_Compact_NotFoundTyped(t *testing.T) {
	f := newFakeAgent()
	s1 := f.newSession("one")
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/compact") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError","message":"session not found"}`))
			return
		}
		f.handler(t)(w, r)
	})
	actor := opencodeActor{password: mcpTestPassword, agentKey: "agentID"}

	_, err := actor.Act(context.Background(), s1, &abiv1.ActionRequest{Action: &abiv1.ActionRequest_Compact{}})
	require.Error(t, err)
	cerr := new(connect.Error)
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, connect.CodeNotFound, cerr.Code())
}

// --- r1 f3: the disk-pressure notice rides the agentd send seams -------
//
// #944's injector moved seams twice and was orphaned twice; the Act
// migration would orphan it a third time (the API-side Wrap decorates the
// ADAPTER, which the authority regime's sends bypass). The authority
// regime's message writes both funnel through agentd — the actor's send
// (sync Act) and the admitter's Admit (outbox Deliver) — so the notice is
// injected there, pod-local (statfs of the workspace volume — fresher
// than the CRD status the API-side reader consumes), fail-open by
// construction, same systemnotices text as the API-side injector.

func withStubbedPodDiskUsage(t *testing.T, used, total uint64, err error) {
	t.Helper()
	orig := podDiskUsage
	t.Cleanup(func() { podDiskUsage = orig })
	podDiskUsage = func() (uint64, uint64, error) { return used, total, err }
}

// TestWithDiskNotice mirrors systemnotices' tiers with the pod-local reader.
func TestWithDiskNotice(t *testing.T) {
	t.Run("warning injects the platform notice", func(t *testing.T) {
		withStubbedPodDiskUsage(t, 92, 100, nil) // 92%: the warning tier (0.90 ≤ r < 0.95)
		got := withDiskNotice("hello")
		assert.Contains(t, got, "hello", "the user text survives")
		assert.NotEqual(t, "hello", got, "the notice is prepended at/above the warning tier")
		assert.True(t, strings.HasPrefix(got, "System notice:"), "platform-authored notice prefix (systemnotices.Notice)")
	})
	t.Run("below threshold is unchanged", func(t *testing.T) {
		withStubbedPodDiskUsage(t, 10, 100, nil)
		assert.Equal(t, "hello", withDiskNotice("hello"))
	})
	t.Run("usage read error fails open", func(t *testing.T) {
		withStubbedPodDiskUsage(t, 0, 0, errors.New("statfs: no such volume"))
		assert.Equal(t, "hello", withDiskNotice("hello"), "a usage read failure must never block the send")
	})
	t.Run("unknown total fails open", func(t *testing.T) {
		withStubbedPodDiskUsage(t, 10, 0, nil)
		assert.Equal(t, "hello", withDiskNotice("hello"))
	})
}

// TestOpencodeActor_Send_InjectsDiskNotice: the sync Act send carries the
// notice on the wire.
func TestOpencodeActor_Send_InjectsDiskNotice(t *testing.T) {
	f := newFake2xAgent(t)
	actor := opencodeActor{password: fake2xPassword, agentKey: "agentID"}
	withStubbedPodDiskUsage(t, 96, 100, nil)

	_, err := actor.Act(context.Background(), "s1", &abiv1.ActionRequest{Action: &abiv1.ActionRequest_Send{
		Send: &abiv1.SendAction{Text: "hello"},
	}})
	require.NoError(t, err)

	require.Equal(t, 1, f.promptCount())
	text, ok := f.promptText(f.promptOrder[0])
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(text, "System notice:"),
		"the disk notice rides the Act send text: %q", text)
	assert.Contains(t, text, "hello")
}

// TestOpencodeAdmitter_Admit_InjectsDiskNotice: the outbox Deliver path
// carries the same notice.
func TestOpencodeAdmitter_Admit_InjectsDiskNotice(t *testing.T) {
	f := newFake2xAgent(t)
	withStubbedPodDiskUsage(t, 96, 100, nil)

	a := opencodeAdmitter{password: fake2xPassword}
	_, err := a.Admit(context.Background(), "ses_1", "msg_ob_1", "hello", "", time.Time{})
	require.NoError(t, err)
	gotText, ok := f.promptText("msg_ob_1")
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(gotText, "System notice:"),
		"the disk notice rides the delivered text: %q", gotText)
	assert.Contains(t, gotText, "hello")
}
