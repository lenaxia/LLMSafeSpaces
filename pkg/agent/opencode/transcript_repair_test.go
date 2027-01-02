// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// transcript_repair_test.go — #1342 owner-triage front 3: the
// transcript-repair path for ALREADY-orphaned running tool parts. The
// 2026-09-11 incident's eternal spinners render from the harness's
// durable store on every session load (GetHistory → DB "running" →
// ToolStatusRunning); when the live session-status registry says the
// session has no running turn, a running tool part in the served page
// is closed as error/"harness restart" at read time — no store write,
// STRICT failure semantics (an unavailable registry never aborts a
// live tool).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

func firstToolPart(t *testing.T, msgs []session.Message) *session.ToolPart {
	t.Helper()
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Tool != nil {
				return p.Tool
			}
		}
	}
	t.Fatal("no tool part in translated history")
	return nil
}

// The store route is `/api/session/:id/message` with the {data:[...]}
// envelope; the live registry is the 2.x presence map
// (GET /api/session/active — absence = idle). A running tool content
// part is closed at read time when the registry says no turn runs,
// untouched when one does.

const v2HistoryWithRunningTool = `{"data":[
	{"id":"msg_1","type":"assistant",
	 "content":[{"type":"tool","id":"tpu_1","name":"bash","state":{"status":"running"}}]}
]}`

func TestGetHistoryV2_OrphanedRunningTool_RepairedWhenIdle(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_a/message", v2HistoryWithRunningTool, 0)
	srv.register("GET", "/api/session/active", `{"data":{}}`, 0)

	a := newTestAdapter(t, srv.Server)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_a")
	require.NoError(t, err)

	tool := firstToolPart(t, msgs)
	assert.Equal(t, session.ToolStatusError, tool.State.Status,
		"the V2 store path must repair an orphaned running part on an idle session (deleting its repair call site must fail this test)")
	assert.Equal(t, session.ToolAbortReasonHarnessRestart, tool.State.Error)
}

func TestGetHistoryV2_RunningTool_LiveBusySessionUntouched(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_a/message", v2HistoryWithRunningTool, 0)
	srv.register("GET", "/api/session/active", `{"data":{"ses_a":{"type":"busy"}}}`, 0)

	a := newTestAdapter(t, srv.Server)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_a")
	require.NoError(t, err)

	tool := firstToolPart(t, msgs)
	assert.Equal(t, session.ToolStatusRunning, tool.State.Status,
		"the V2 store path must never falsely abort a live turn's running part")
	assert.Empty(t, tool.State.Error)
}

func TestGetHistory_RunningTool_RetryAndCompactingAreLive(t *testing.T) {
	for _, typ := range []string{"retry", "compacting"} {
		srv := newFakeOpencode(t)
		srv.register("GET", "/api/session/ses_a/message", v2HistoryWithRunningTool, 0)
		srv.register("GET", "/api/session/active", `{"data":{"ses_a":{"type":"`+typ+`"}}}`, 0)

		a := newTestAdapter(t, srv.Server)
		msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_a")
		require.NoError(t, err)
		assert.Equal(t, session.ToolStatusRunning, firstToolPart(t, msgs).State.Status,
			"status %q is live activity — no repair", typ)
	}
}

func TestGetHistory_RunningTool_SessionAbsentFromStatusRegistry_Repaired(t *testing.T) {
	// The incident's shape after a harness restart: the turn died with
	// the process, so the live registry has no entry for the session.
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_a/message", v2HistoryWithRunningTool, 0)
	srv.register("GET", "/api/session/active", `{"data":{"ses_other":{"type":"busy"}}}`, 0)

	a := newTestAdapter(t, srv.Server)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_a")
	require.NoError(t, err)

	tool := firstToolPart(t, msgs)
	assert.Equal(t, session.ToolStatusError, tool.State.Status)
	assert.Equal(t, session.ToolAbortReasonHarnessRestart, tool.State.Error)
}

func TestGetHistory_RunningTool_StatusFetchFails_NoRepair(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_a/message", v2HistoryWithRunningTool, 0)
	srv.register("GET", "/api/session/active", ``, 500)

	a := newTestAdapter(t, srv.Server)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_a")
	require.NoError(t, err)

	tool := firstToolPart(t, msgs)
	assert.Equal(t, session.ToolStatusRunning, tool.State.Status,
		"STRICT failure semantics: an unavailable status registry must never read as idle and abort a possibly-live tool")
}

func TestGetHistory_RunningTool_ErrorSessionStatus_Repaired(t *testing.T) {
	// A session in error state has no running turn — its running part is
	// fiction left by a dead/failed turn.
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_a/message", v2HistoryWithRunningTool, 0)
	srv.register("GET", "/api/session/active", `{"data":{"ses_a":{"type":"error"}}}`, 0)

	a := newTestAdapter(t, srv.Server)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_a")
	require.NoError(t, err)

	assert.Equal(t, session.ToolStatusError, firstToolPart(t, msgs).State.Status)
}

func TestGetHistory_NoRunningPart_NoStatusFetch(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_a/message", `{"data":[
		{"id":"msg_0","type":"user","time":{"created":1},"text":"hi"}
	]}`, 0)
	// /api/session/active is NOT registered — a fetch would 404 and,
	// more importantly, the request recorder proves it never happened.
	a := newTestAdapter(t, srv.Server)
	_, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_a")
	require.NoError(t, err)

	for _, r := range srv.requests {
		assert.NotContains(t, r, "/api/session/active",
			"pages without running parts must not pay the status-registry call")
	}
}

func TestGetHistory_CompletedTool_NeverTouched(t *testing.T) {
	srv := newFakeOpencode(t)
	srv.register("GET", "/api/session/ses_a/message", `{"data":[
		{"id":"msg_1","type":"assistant",
		 "content":[{"type":"tool","id":"tpu_1","name":"bash","state":{"status":"completed"}}]}
	]}`, 0)
	srv.register("GET", "/api/session/active", `{"data":{"ses_a":{"type":"idle"}}}`, 0)

	a := newTestAdapter(t, srv.Server)
	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_a")
	require.NoError(t, err)

	tool := firstToolPart(t, msgs)
	assert.Equal(t, session.ToolStatusCompleted, tool.State.Status,
		"terminal parts keep their own state — the repair touches running only")
	assert.Empty(t, tool.State.Error)
}
