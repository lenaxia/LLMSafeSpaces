// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// session_id_leak_test.go — the phrase-only OUTPUT rule at the stream
// writers (owner decision 2026-12-31: full session ids — opencode ses_…,
// pi's dashless UUIDs — are retired from every user/agent-facing
// surface). For a REGISTERED session the wire carries its phrase; for an
// unregistered one the session-id field is omitted (or, in free text,
// rendered as the unregistered label). The raw harness id never leaves.
// The REST response-edge twin (middleware.SessionIDScrub through the
// production router) is pinned in api/internal/server.

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/lenaxia/llmsafespaces/api/internal/services/contractstream"
	apitypes "github.com/lenaxia/llmsafespaces/api/internal/types"
	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
)

const (
	leakWS          = "ws-leak"
	leakHarnessOC   = "ses_leakRegistered01"
	leakPhraseOC    = "lucid-otter-sings"
	leakHarnessPi   = "0123456789abcdef0123456789abcdef"
	leakPhrasePi    = "brisk-heron-waits"
	leakParentOC    = "ses_leakParent0001"
	leakParentPhr   = "quiet-parent-rests"
	leakUnregistred = "ses_leakUnknown0001"
)

// leakIndex is the mockSessionIndex with the leak fixture's sessions
// registered (Observe answers their phrases; anything else is unknown).
func leakIndex() *mockSessionIndex {
	si := newMockSessionIndex()
	si.phrases[leakWS+"/"+leakHarnessOC] = leakPhraseOC
	si.phrases[leakWS+"/"+leakHarnessPi] = leakPhrasePi
	si.phrases[leakWS+"/"+leakParentOC] = leakParentPhr
	return si
}

func assertNoHarnessIDs(t *testing.T, wire []byte) {
	t.Helper()
	for _, raw := range []string{leakHarnessOC, leakHarnessPi, leakParentOC, leakUnregistred} {
		assert.False(t, sessionref.ContainsHarnessID(wire, raw), "raw harness id %q leaked: %s", raw, wire)
	}
	assert.NotContains(t, string(wire), "internal_session_id")
	assert.NotContains(t, string(wire), "internalSessionId")
	assert.NotContains(t, string(wire), "session_id_deprecated")
}

// The user/workspace SSE writer (marshalUserSSEEvent — the one seam
// StreamUserEvents, writeSSEEvent and StreamEvents share): every event
// shape the platform publishes renders phrase-only.
func TestMarshalUserSSEEvent_NeverLeaksHarnessIDs(t *testing.T) {
	h := &ProxyHandler{sessionIndex: leakIndex()}

	cases := []struct {
		name    string
		evt     apitypes.WorkspaceSSEEvent
		phrases []string
	}{
		{
			name: "session.status keyed by the harness id with the additive bridge",
			evt: apitypes.WorkspaceSSEEvent{
				Type: "session.status", WorkspaceID: leakWS, SessionID: leakHarnessOC, Status: "busy",
				Data: map[string]any{"internal_session_id": leakHarnessOC, "parentID": leakParentOC},
			},
			phrases: []string{leakPhraseOC, leakParentPhr},
		},
		{
			name: "translated session.status still carrying internal_session_id",
			evt: apitypes.WorkspaceSSEEvent{
				Type: "session.status", WorkspaceID: leakWS, SessionID: leakPhraseOC, Status: "idle",
				Data: map[string]string{"internal_session_id": leakHarnessOC},
			},
			phrases: []string{leakPhraseOC},
		},
		{
			name: "pi session keyed by its dashless UUID",
			evt: apitypes.WorkspaceSSEEvent{
				Type: "session.status", WorkspaceID: leakWS, SessionID: leakHarnessPi, Status: "busy",
			},
			phrases: []string{leakPhrasePi},
		},
		{
			name: "agent.question struct payload",
			evt: apitypes.WorkspaceSSEEvent{
				Type: "agent.question", WorkspaceID: leakWS, SessionID: leakHarnessOC,
				Data: session.InputRequest{
					ID: "que_1", SessionID: leakHarnessOC, RootSessionID: leakParentOC,
					Kind: session.InputQuestion, Question: "continue " + leakHarnessOC + "?",
				},
			},
			phrases: []string{leakPhraseOC, leakParentPhr},
		},
		{
			name: "busy snapshot rows carry the harness id additively in-process",
			evt: apitypes.WorkspaceSSEEvent{
				Type: "session.status.snapshot", WorkspaceID: leakWS,
				Data: busySnapshotPayload{Sessions: []busySnapshotRow{
					{SessionID: leakPhraseOC, InternalSessionID: leakHarnessOC, Status: "busy", DerivedBusy: true},
				}},
			},
			phrases: []string{leakPhraseOC},
		},
		{
			name: "unregistered session: field omitted, free text labeled",
			evt: apitypes.WorkspaceSSEEvent{
				Type: "session.error", WorkspaceID: leakWS, SessionID: leakUnregistred,
				Data: map[string]any{"error": "session " + leakUnregistred + " failed"},
			},
		},
		{
			name: "no workspace on the event: nothing resolves, nothing leaks",
			evt: apitypes.WorkspaceSSEEvent{
				Type: "session.status", SessionID: leakHarnessOC, Status: "busy",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := h.marshalUserSSEEvent(context.Background(), tc.evt)
			require.NoError(t, err)
			assertNoHarnessIDs(t, wire)
			for _, p := range tc.phrases {
				assert.Contains(t, string(wire), p, "a registered session renders as its phrase")
			}
		})
	}
}

// The unregistered free-text case renders the label, never silence or
// the raw id.
func TestMarshalUserSSEEvent_UnregisteredTextIsLabelled(t *testing.T) {
	h := &ProxyHandler{sessionIndex: leakIndex()}
	wire, err := h.marshalUserSSEEvent(context.Background(), apitypes.WorkspaceSSEEvent{
		Type: "session.error", WorkspaceID: leakWS, Data: map[string]any{"error": "session " + leakUnregistred + " failed"},
	})
	require.NoError(t, err)
	var decoded struct {
		Data map[string]string `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wire, &decoded))
	assert.Contains(t, decoded.Data["error"], sessionref.UnregisteredSessionLabel)
	assert.NotContains(t, string(wire), leakUnregistred)
}

// The contract-events SSE edge (raw ABI frames as protojson): every
// frame is scrubbed — sessionId/rootSessionId render as phrases, the
// additive internalSessionId is dropped, an unregistered session's id
// is omitted.
func TestContractEvents_PhraseOnlyWire(t *testing.T) {
	gin.SetMode(gin.TestMode)

	k8sMock := k8smocks.NewMockKubernetesClient()
	llmMock := k8smocks.NewMockLLMSafespacesV1Interface()
	wsMock := k8smocks.NewMockWorkspaceInterface()
	k8sMock.On("LlmsafespacesV1").Return(llmMock, nil)
	llmMock.On("Workspaces", "default").Return(wsMock)
	k8sMock.On("Clientset").Return(k8sfake.NewSimpleClientset())
	handler, err := NewProxyHandler(k8sMock, &testLogger{}, "default", &http.Client{}, newLenientMockAdapter())
	require.NoError(t, err)
	handler.SetAgentdTerminus(true)
	handler.SetSessionIndex(leakIndex())

	src := &fakePodSource{frames: make(chan *abiv1.StreamFrame, 8)}
	handler.SetContractStreamManagerForTest(contractstream.NewManager(
		func(ctx context.Context, ws string) (string, string, error) { return "http://pod", "pw", nil },
		nil,
		func(ctx context.Context, base, pw string) (contractstream.FrameSource, error) { return src, nil },
	))

	router := gin.New()
	router.GET("/api/v1/workspaces/:id/contract-events", handler.ContractEvents)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/workspaces/"+leakWS+"/contract-events", nil)
	require.NoError(t, err)

	lines := make(chan string, 64)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
	}()

	src.frames <- &abiv1.StreamFrame{Frame: &abiv1.StreamFrame_Snapshot{Snapshot: &abiv1.SnapshotFrame{
		AtSeq: 1, Snapshot: &abiv1.PodSnapshot{Sessions: []*abiv1.SessionSnapshot{
			{SessionId: leakHarnessOC, InternalSessionId: leakHarnessOC, Status: abiv1.SessionStatus_SESSION_STATUS_BUSY},
			{SessionId: leakHarnessPi, Status: abiv1.SessionStatus_SESSION_STATUS_IDLE},
			{SessionId: leakUnregistred, Status: abiv1.SessionStatus_SESSION_STATUS_IDLE},
		}},
	}}}
	src.frames <- &abiv1.StreamFrame{Frame: &abiv1.StreamFrame_Event{Event: &abiv1.SequencedEvent{Seq: 2, Event: &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_INPUT_REQUEST, SessionId: leakHarnessOC, InternalSessionId: leakHarnessOC,
		Input: &abiv1.InputRequest{
			Id: "que_leak", SessionId: leakHarnessOC, RootSessionId: leakParentOC,
			Kind: abiv1.InputKind_INPUT_KIND_QUESTION, Question: "ok?",
		},
	}}}}

	snap := nextDataLine(t, lines)
	require.Contains(t, snap, `"snapshot"`)
	assertNoHarnessIDs(t, []byte(snap))
	assert.Contains(t, snap, leakPhraseOC)
	assert.Contains(t, snap, leakPhrasePi)

	evt := nextDataLine(t, lines)
	require.Contains(t, evt, `"event"`)
	assertNoHarnessIDs(t, []byte(evt))
	assert.Contains(t, evt, leakPhraseOC)
	assert.Contains(t, evt, leakParentPhr, "rootSessionId renders as the parent's phrase")
	assert.True(t, strings.Contains(evt, "que_leak"), "the rest of the frame survives the scrub")
}
