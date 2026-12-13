// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// The 2.4.5 message-store tool-part shape (issue #730's part-shape drift
// family — the 2.x pin's history leg).
//
// The pinned binary (runtimes/opencode OPENCODE_VERSION=2.4.5, #2255
// re-advance) serves session history from the V2 store
// (GET /api/session/{id}/message → {data, cursor}). Its tool parts
// renames the file tools' input key: the `write` tool carries
// `{"path": ..., "content": ...}` where the 1.x line carried
// `{"filePath": ..., "content": ...}` — the field the session-view
// renderer keys file-content rendering on. `time` (created/ran/
// completed) rides the PART level, sibling of `state`, not inside it.
//
// The golden fixture testdata/history_2_4_5_store_tool.json is a live
// capture (opencode 2.4.5 serve, mock-driven write round, 2026-12-13;
// session/model identifiers and the written content redacted to
// fixture-scale values — every load-bearing field name and nesting is
// byte-faithful). This test feeds that exact wire through the shared
// Adapter.GetHistory generation dispatch and pins the contract output:
// the tool part must carry the tool INPUT — the written file's content
// — plus name, callId, output, status, and the part-level time anchors.
//
// Born-red legs on the pre-fix code (observed 2026-12-13):
//   - State.StartedAt/State.CompletedAt were never populated: the
//     translator read state.time, which the 2.x store never emits
//     (time is part-level), so every V2-store tool part served
//     times-less.
//
// The input/output legs pin the 2.4.5 shape so a future upstream
// rename (the #730 class) fails HERE, not in the session view.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// serve245History serves the 2.4.5 history fixture behind the shared
// adapter's generation probe: /api/info answers the 2.x info route
// (JSON, version-carrying) so GetHistory dispatches to the V2 store
// arm, and the message route pages the fixture (first page) then the
// empty page (the live-probed end-of-store signal).
func serve245History(t *testing.T, fixture []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/info":
			_, _ = w.Write([]byte(`{"version":"2.4.5","pid":1,"urls":["x"],"paths":{"tmp":"t"},"capabilities":{"persistentPty":true}}`))
		case strings.HasPrefix(r.URL.Path, "/api/session/") && strings.HasSuffix(r.URL.Path, "/message"):
			if r.URL.Query().Get("cursor") != "" {
				_, _ = w.Write([]byte(`{"data":[],"cursor":{"next":null}}`))
				return
			}
			_, _ = w.Write(fixture)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// adapterFor245 wires an Adapter at the test server (the shared
// adapter — the generation dispatch under test, not AdapterV2's
// explicit store choice).
func adapterFor245(t *testing.T, srv *httptest.Server) *Adapter {
	t.Helper()
	hostPort := srv.URL[len("http://"):]
	parts := strings.SplitN(hostPort, ":", 2)
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)
	pw, ip := staticResolver(parts[0], testPassword)
	return NewAdapter(pw, ip, zap.NewNop(),
		WithAdapterHTTPClient(srv.Client()),
		WithAdapterPort(port),
	)
}

// findToolPart returns the first tool part named name in msgs.
func findToolPart(t *testing.T, msgs []session.Message, name string) *session.ToolPart {
	t.Helper()
	for i := range msgs {
		for j := range msgs[i].Parts {
			p := &msgs[i].Parts[j]
			if p.Type == session.PartTool && p.Tool != nil && p.Tool.Name == name {
				return p.Tool
			}
		}
	}
	t.Fatalf("no %q tool part in translated history", name)
	return nil
}

// TestGetHistory_245WriteToolCarriesInput is the born-red pin for the
// 2.4.5 store shape: the history path must surface the tool's INPUT
// (the written file's content), not just the output line the
// session-view fallback renders.
func TestGetHistory_245WriteToolCarriesInput(t *testing.T) {
	fixture := loadFixture(t, "history_2_4_5_store_tool.json")
	srv := serve245History(t, fixture)
	a := adapterFor245(t, srv)

	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_245")
	require.NoError(t, err, "the 2.4.5 store fixture must parse through the V2 history arm")
	require.NotEmpty(t, msgs)

	tool := findToolPart(t, msgs, "write")
	assert.Equal(t, "call_01a26e48206876cc8588aeef9ecdcaa5", tool.CallID, "the 2.x store part id is the call id")

	// THE PIN: the input rides the contract part — the file's path AND
	// content. A future 2.x rename of state.input fails here (the #730
	// class), not as a degraded session view.
	require.NotNil(t, tool.Input, "the write tool part must carry its input (state.input)")
	assert.Contains(t, string(tool.Input), `"path"`, "2.4.5 write input keys the file path as \"path\" (1.x used \"filePath\")")
	assert.Contains(t, string(tool.Input), `"content"`, "the write input must carry the file content")
	assert.Contains(t, string(tool.Input), "cozy-wolfhound", "the written file's content must ride the input verbatim")

	// The output line (what the degraded rendering showed alone).
	require.NotNil(t, tool.Output)
	assert.Contains(t, string(tool.Output), "Created file successfully")

	assert.Equal(t, session.ToolStatusCompleted, tool.State.Status)
}

// TestGetHistory_245ToolPartLevelTime pins the part-level time anchor
// — the 2.x store carries time as a sibling of state, and the
// translator must map ran/completed onto the contract's
// StartedAt/CompletedAt (the live elapsed badge anchors on startedAt).
// Born-red pre-fix: state.time was read instead and never populated.
func TestGetHistory_245ToolPartLevelTime(t *testing.T) {
	fixture := loadFixture(t, "history_2_4_5_store_tool.json")
	srv := serve245History(t, fixture)
	a := adapterFor245(t, srv)

	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_245")
	require.NoError(t, err)

	tool := findToolPart(t, msgs, "write")
	require.NotNil(t, tool.State.StartedAt, "part-level time.ran must populate State.StartedAt (the elapsed badge anchor)")
	assert.Equal(t, int64(1797146552426), tool.State.StartedAt.UnixMilli())
	require.NotNil(t, tool.State.CompletedAt, "part-level time.completed must populate State.CompletedAt")
	assert.Equal(t, int64(1797146552433), tool.State.CompletedAt.UnixMilli())
}

// TestGetHistory_245EditToolStillDiffs guards the edit shape: 2.4.5's
// edit input keeps oldString/newString (only the path key renamed), so
// the diff rendering path must keep receiving them.
func TestGetHistory_245EditToolStillDiffs(t *testing.T) {
	// Inline store page: the real 2.4.5 edit-tool shape (captured live
	// alongside the write fixture; content redacted).
	page := `{"data":[
	  {"id":"msg_e1","time":{"created":1797146800000,"completed":1797146801000},"type":"assistant",
	   "agent":"build","model":{"id":"muse-ember-1.1-free","providerID":"opencode"},
	   "content":[{"type":"text","text":"editing"},
	     {"type":"tool","id":"call_e1","name":"edit","executed":false,
	      "state":{"status":"completed",
	        "input":{"path":"/tmp/oc245rig/ws/plan.md","oldString":"cozy-wolfhound","newString":"bold-marmot"},
	        "content":[{"type":"text","text":"Edited file successfully"}],
	        "metadata":{"truncated":false}},
	      "time":{"created":1797146800010,"ran":1797146800020,"completed":1797146800090}}],
	   "finish":"tool-calls","cost":0,"tokens":{"input":1,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}],
	 "cursor":{"next":null}}`
	srv := serve245History(t, []byte(page))
	a := adapterFor245(t, srv)

	msgs, err := a.GetHistory(context.Background(), "u-1", "ws-1", "ses_245")
	require.NoError(t, err)

	tool := findToolPart(t, msgs, "edit")
	require.NotNil(t, tool.Input)
	assert.Contains(t, string(tool.Input), `"oldString"`, "2.4.5 edit input keeps oldString (the diff render keys on it)")
	assert.Contains(t, string(tool.Input), `"newString"`, "2.4.5 edit input keeps newString")
}
