// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The loopback seam's V2 dispatch tests: the seam methods (the agent.SeamClient
// surface) pinned to a 2.x server (WithServerGeneration(true)) route to
// their V2 arms. Wire shapes verbatim from the spike captures. The V1
// dispatch contract (unknown generation = V1, byte-identical) is pinned by
// the EXISTING loopback seam tests, which run unchanged on the dual-stack
// code (LEG 3) — TestSeam_V1DispatchUnchanged pins the discrimination
// itself.

func newSeamV2Client(tb testing.TB, pw string) (*Client, *v245TestServer) {
	ts := new245TestServer(tb, pw, true)
	c := NewClient(ts.server.URL, pw, nil, WithServerGeneration(true))
	return c, ts
}

func TestSeam_V1DispatchUnchanged(t *testing.T) {
	// Unknown generation = the V1 route set: the seam method hits the
	// V1 path (and the strict V1 mocks — the existing suite — pin the
	// wire contract). Here: a 2.x-shaped server WITHOUT the pin must
	// still get the V1 route (the caller did not tell the client).
	ts := new245TestServer(t, "pw", true)
	ts.handlers["GET /session"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`)) // V1 list shape
	}
	c := NewClient(ts.server.URL, "pw", nil) // generation UNKNOWN
	raw, err := c.SessionListRaw(context.Background())
	require.NoError(t, err)
	require.Equal(t, "[]", strings.TrimSpace(string(raw)), "unknown generation must take the V1 route set")
}

func TestSeamV2_SessionLifecycle(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ctx := context.Background()

	ts.handlers["POST /api/session"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"ses_seam2","projectID":"p","title":"t","time":{"created":1,"updated":1},"location":{"directory":"/d"}}}`))
	}
	sid, err := c.SessionCreate(ctx, "t")
	require.NoError(t, err)
	require.Equal(t, "ses_seam2", sid)

	ts.handlers["GET /api/session/ses_seam2"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"ses_seam2","title":"t","time":{"created":1,"updated":1}}}`))
	}
	ts.handlers["GET /api/session/ses_missing0"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError","sessionID":"ses_missing0","message":"Session not found"}`))
	}
	exists, err := c.SessionExists(ctx, "ses_seam2")
	require.NoError(t, err)
	require.True(t, exists)
	exists, err = c.SessionExists(ctx, "ses_missing0")
	require.NoError(t, err)
	require.False(t, exists, "the typed 404 must classify absent")

	ts.handlers["PATCH /api/session/ses_seam2"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	require.NoError(t, c.SessionRename(ctx, "ses_seam2", "renamed"))
	require.Contains(t, string(ts.lastBody), "renamed")

	ts.handlers["DELETE /api/session/ses_seam2"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	require.NoError(t, c.SessionDelete(ctx, "ses_seam2"))
	ts.handlers["DELETE /api/session/ses_seam2"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"_tag":"SessionNotFoundError","message":"Session not found"}`))
	}
	require.NoError(t, c.SessionDelete(ctx, "ses_seam2"), "re-delete is idempotent (#2176)")
}

// turnMessages is the message-list page for one completed prompt turn:
// desc order [final assistant, user anchor] — the shapes verbatim from
// the spike captures (finish/tool-calls round elided; the final
// text-round message carries the result).
const turnMessages = `{"data":[
 {"id":"msg_final","type":"assistant","time":{"created":200},"agent":"build","model":{"id":"mockmodel","providerID":"mock"},"content":[{"type":"text","text":"MOCK-REPLY-TEXT"},{"type":"tool","id":"call_1","name":"bash","state":{"status":"completed","input":{"command":"echo"},"content":[{"type":"text","text":"tool output"}]}}],"finish":"stop","cost":0,"tokens":{"input":84,"output":9,"reasoning":0,"cache":{"read":0,"write":0}}},
 {"id":"msg_user","type":"user","time":{"created":100},"text":"run the echo tool"}
],"cursor":{"previous":null,"next":null}}`

func TestSeamV2_SessionSend_FullTurn(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ctx := context.Background()

	promptCalls := 0
	ts.handlers["POST /api/session/ses_s/prompt"] = func(w http.ResponseWriter, r *http.Request) {
		promptCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"msg_user","sessionID":"ses_s","time":{"created":100},"type":"user","payload":{"text":"run the echo tool"},"delivery":"steer"}}`))
	}
	ts.handlers["GET /api/session/ses_s/message"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(turnMessages))
	}

	res, err := c.SessionSend(ctx, "ses_s", "run the echo tool", "", nil)
	require.NoError(t, err)
	require.Equal(t, "msg_final", res.MessageID)
	require.Equal(t, "mockmodel", res.ModelID)
	require.Equal(t, "MOCK-REPLY-TEXT", res.Text)
	require.Equal(t, []string{"text", "tool"}, res.PartTypes)
	require.Equal(t, "tool output", res.NonTextExcerpt, "the tool part's state text is the #1598 excerpt")

	// The 2.x flat body with steer delivery.
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(ts.lastBody, &body))
	require.Equal(t, `"run the echo tool"`, string(body["text"]))
	require.Equal(t, `"steer"`, string(body["delivery"]))
	require.Equal(t, 1, promptCalls)
}

func TestSeamV2_SessionSend_ModelOverrideSetsSessionModel(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ctx := context.Background()
	modelSet := ""
	ts.handlers["POST /api/session/ses_s/model"] = func(w http.ResponseWriter, r *http.Request) {
		modelSet = string(ts.lastBody)
		w.WriteHeader(http.StatusNoContent)
	}
	ts.handlers["POST /api/session/ses_s/prompt"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"msg_user","sessionID":"ses_s","time":{"created":1},"type":"user","payload":{"text":"x"},"delivery":"steer"}}`))
	}
	ts.handlers["GET /api/session/ses_s/message"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(turnMessages))
	}
	_, err := c.SessionSend(ctx, "ses_s", "x", "mock/mockmodel", nil)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":{"id":"mockmodel","providerID":"mock"}}`, modelSet,
		"the 2.x model override is the SESSION model route, {id,providerID} shape")
	// And the prompt body carries NO model field.
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(ts.lastBody, &body))
	_, hasModel := body["model"]
	require.False(t, hasModel, "the 2.x prompt body has no model field")
}

func TestSeamV2_SessionSend_TurnFailed(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ctx := context.Background()
	ts.handlers["POST /api/session/ses_s/prompt"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"msg_user","sessionID":"ses_s","time":{"created":100},"type":"user","payload":{"text":"x"},"delivery":"steer"}}`))
	}
	// The turn died at model-resolve: the idle item, no assistant.
	ts.handlers["GET /api/session/ses_s/message"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"msg_idle","type":"idle","outcome":"failed","time":{"created":150}},{"id":"msg_user","type":"user","time":{"created":100},"text":"x"}],"cursor":{"previous":null,"next":null}}`))
	}
	_, err := c.SessionSend(ctx, "ses_s", "x", "", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed", "the idle outcome is the failure verdict")
}

func TestSeamV2_SessionSendAgent(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ctx := context.Background()
	agentSet := ""
	ts.handlers["POST /api/session/ses_s/agent"] = func(w http.ResponseWriter, r *http.Request) {
		agentSet = string(ts.lastBody)
		w.WriteHeader(http.StatusNoContent)
	}
	ts.handlers["POST /api/session/ses_s/prompt"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"msg_dedupe001","sessionID":"ses_s","time":{"created":100},"type":"user","payload":{"text":"node text"},"delivery":"steer"}}`))
	}
	ts.handlers["GET /api/session/ses_s/message"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(turnMessages))
	}
	turn, err := c.SessionSendAgent(ctx, "ses_s", "node text", "explore", "msg_dedupe001")
	require.NoError(t, err)
	require.Equal(t, "msg_final", turn.MessageID)
	require.Equal(t, "MOCK-REPLY-TEXT", turn.Text)
	require.NotNil(t, turn.Tokens)
	require.Equal(t, 84, turn.Tokens.Input)
	require.Equal(t, 93, turn.Tokens.Total, "input+output — the V1 total's arithmetic (2.x has no total field)")
	require.Len(t, turn.Parts, 2)
	require.Equal(t, "tool", turn.Parts[1].Type)
	require.Equal(t, "tool output", turn.Parts[1].Text)

	// The agent routing + the dedupe key as the prompt's idempotency id.
	require.JSONEq(t, `{"agent":"explore"}`, agentSet)
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(ts.lastBody, &body))
	require.Equal(t, `"msg_dedupe001"`, string(body["id"]), "the #1327 dedupe key maps onto the 2.x prompt id")

	// A non-msg_ dedupe key is rejected BEFORE any wire call.
	_, err = c.SessionSendAgent(ctx, "ses_s", "x", "explore", "not-prefixed")
	require.Error(t, err)
	require.Contains(t, err.Error(), "msg_")
}

func TestSeamV2_SessionSummarize(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ctx := context.Background()
	modelSet := ""
	ts.handlers["POST /api/session/ses_s/model"] = func(w http.ResponseWriter, r *http.Request) {
		modelSet = string(ts.lastBody)
		w.WriteHeader(http.StatusNoContent)
	}
	ts.handlers["POST /api/session/ses_s/compact"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"msg_compact1","sessionID":"ses_s","time":{"created":100},"type":"compaction","payload":{},"delivery":"steer"}}`))
	}
	ts.handlers["GET /api/session/ses_s/message"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"msg_idle2","type":"idle","outcome":"succeeded","time":{"created":150}},{"id":"msg_compact1","type":"compaction","time":{"created":100}}],"cursor":{"previous":null,"next":null}}`))
	}
	require.NoError(t, c.SessionSummarize(ctx, "ses_s", "mock", "mockmodel"))
	require.JSONEq(t, `{"model":{"id":"mockmodel","providerID":"mock"}}`, modelSet, "the summarizer model is set via the session route (V1's body is gone)")
	require.Equal(t, "{}", strings.TrimSpace(string(ts.lastBody)), "the compact body is empty {}")
}

func TestSeamV2_ListsCountsCatalogs(t *testing.T) {
	c, ts := newSeamV2Client(t, "pw")
	ctx := context.Background()

	ts.handlers["GET /api/session"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"ses_1","title":"a","time":{"created":1,"updated":2},"tokens":{"input":5,"output":2}}],"cursor":{"previous":null,"next":null}}`))
	}
	sums, err := c.SessionList(ctx)
	require.NoError(t, err)
	require.Len(t, sums, 1)
	require.Equal(t, "ses_1", sums[0].ID)
	require.Equal(t, int64(5), sums[0].Tokens.Input)
	require.Nil(t, sums[0].Model, "the 2.x rows carry no model — nil per the SessionSummary contract")

	raw, err := c.SessionListRaw(ctx)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"cursor"`)

	// Message count: the page walk (one page here).
	ts.handlers["GET /api/session/ses_1/message"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(turnMessages))
	}
	n, err := c.SessionMessageCount(ctx, "ses_1")
	require.NoError(t, err)
	require.Equal(t, 2, n)

	rawMsgs, next, err := c.SessionMessagesRaw(ctx, "ses_1", 0, "")
	require.NoError(t, err)
	require.Contains(t, string(rawMsgs), `"data"`)
	require.Empty(t, next, "exhausted cursor")

	// Prompt tokens: the newest assistant's occupancy.
	require.Equal(t, int64(84), c.SessionPromptTokens(ctx, "ses_1"))

	// Agent names.
	ts.handlers["GET /api/agent"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"location":{"directory":"/d"},"data":[{"id":"build","name":"Build"},{"id":"explore","name":"Explore"}]}`))
	}
	names, err := c.AgentNames(ctx)
	require.NoError(t, err)
	require.Len(t, names, 2)
	_, hasBuild := names["build"]
	require.True(t, hasBuild)

	// The model catalog (the /config/providers replacement).
	ts.handlers["GET /api/model"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"location":{"directory":"/d"},"data":[{"id":"mock/mockmodel","modelID":"mockmodel","providerID":"mock","limit":{"context":100000,"output":4096},"capabilities":{"tools":true,"input":["text","image"],"output":["text"]}}]}`))
	}
	caps, err := c.ModelCapabilities(ctx)
	require.NoError(t, err)
	mi, ok := caps["mock"]["mockmodel"]
	require.True(t, ok)
	require.Equal(t, int64(100000), mi.ContextLimit)
	require.True(t, mi.ImageInput)
	require.True(t, mi.ImageInputKnown)

	info, err := c.ModelInfo(ctx, "mock", "mockmodel")
	require.NoError(t, err)
	require.True(t, info.ImageInput)
}

// TestSeamV2_GetSessionStatuses_ActiveMap pins the liveness registry's
// V2 dispatch: a 2.x-pinned seam consults GET /api/session/active and
// renders the presence-only map as the id → status-word registry
// (present = the entry's type word, ABSENT = not in the map — never a
// synthesized "idle" entry); the V1 /session/status route is never
// touched. The unknown-generation leg (LEG 3, the V1 dispatch
// contract) rides the same server: an UNPINNED client must take the
// V1 route set, byte-identical.
func TestSeamV2_GetSessionStatuses_ActiveMap(t *testing.T) {
	ts := new245TestServer(t, "pw", true)
	ctx := context.Background()

	activeHits, statusHits := 0, 0
	ts.handlers["GET /api/session/active"] = func(w http.ResponseWriter, r *http.Request) {
		activeHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"ses_run":{"type":"running"}}}`))
	}
	ts.handlers["GET /session/status"] = func(w http.ResponseWriter, r *http.Request) {
		statusHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ses_v1":{"type":"busy"}}`))
	}

	c := NewClient(ts.server.URL, "pw", nil, WithServerGeneration(true))
	got, err := c.GetSessionStatuses(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"ses_run": "running"}, got,
		"the 2.x arm renders the presence map as the status-word registry")
	require.Equal(t, 1, activeHits, "the 2.x-pinned client reads the active map")
	require.Zero(t, statusHits, "the 2.x-pinned client never touches the V1 status route")

	// Unknown generation = the V1 route set (the strict single-wire-
	// call discipline: no probe traffic, the V1 arm runs verbatim).
	v1c := NewClient(ts.server.URL, "pw", nil)
	gotV1, err := v1c.GetSessionStatuses(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"ses_v1": "busy"}, gotV1,
		"unknown generation takes the V1 status route")
	require.Equal(t, 1, statusHits)
	require.Equal(t, 1, activeHits, "the unpinned client never probes the 2.x route")
}
