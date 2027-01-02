// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sessionstate_presence_tail_test.go — the opencode/pi tail readers'
// wire pins (tsk-windy-magnet-pearls): ONE request for the NEWEST page
// whatever the history length (corner case 13 — the list order per
// generation), timestamps normalized per harness (3), metadata-only
// decode under a huge tool output (14), the 404 definitive not-found
// (16), and the per-harness open-turn verdicts (8, 11).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// v1Store is a V1 opencode with n messages: GET /session/{id}/message
// ?limit=N answers the NEWEST N ascending (the V1 page contract), older
// pages via &before=. Every request is recorded.
func v1Store(t *testing.T, sid string, n int, baseMs int64, mutate func(i int, m map[string]any)) *[]string {
	t.Helper()
	var mu sync.Mutex
	hits := &[]string{}
	msgs := make([]map[string]any, n)
	for i := 0; i < n; i++ {
		ts := baseMs + int64(i)*1000
		role := "user"
		parts := []any{map[string]any{"type": "text", "text": "q"}}
		info := map[string]any{"id": fmt.Sprintf("msg_%05d", i), "role": role, "time": map[string]any{"created": ts}}
		if i%2 == 1 {
			info["role"] = "assistant"
			info["time"] = map[string]any{"created": ts, "completed": ts + 500}
			info["finish"] = "stop"
			parts = []any{map[string]any{"type": "tool", "tool": "bash", "state": map[string]any{
				"status": "completed", "output": "ok", "time": map[string]any{"start": ts + 100, "end": ts + 400},
			}}}
		}
		m := map[string]any{"info": info, "parts": parts}
		if mutate != nil {
			mutate(i, m)
		}
		msgs[i] = m
	}
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*hits = append(*hits, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Path != "/session/"+sid+"/message" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		end := n
		if b := r.URL.Query().Get("before"); b != "" {
			end, _ = strconv.Atoi(strings.TrimPrefix(b, "c"))
		}
		start := end - limit
		if start < 0 {
			start = 0
		}
		if start > 0 {
			w.Header().Set("X-Next-Cursor", "c"+strconv.Itoa(start))
		}
		_ = json.NewEncoder(w).Encode(msgs[start:end])
	})
	return hits
}

// Corner cases 13 + the headline (V1): a 10,000-message session's tail
// is ONE request for the newest page — no cursor, no walk — and the tail
// is the newest 10, chronological, ms timestamps intact.
func TestPresenceTail_V1_TenThousandMessagesOneNewestPage(t *testing.T) {
	base := time.Now().Add(-48 * time.Hour).UnixMilli()
	hits := v1Store(t, "ses_big", 10_000, base, nil)
	client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
	r := opencodeStoreReader{client: client}

	tail, err := r.SessionPresenceTail(context.Background(), "ses_big", sessionstate.PresenceTailLimit)
	require.NoError(t, err)
	require.Equal(t, []string{"/session/ses_big/message?limit=10"}, *hits, "exactly ONE request — the newest page, never a cursor walk")
	require.Len(t, tail.Messages, 10)
	require.Equal(t, "msg_09990", tail.Messages[0].ID, "the newest 10, oldest of them first")
	require.Equal(t, "msg_09999", tail.Messages[9].ID)
	newest := base + 9_999*1000
	require.Equal(t, newest+500, tail.Messages[9].AtMs, "info.time.completed (epoch ms)")
	require.Equal(t, newest+400, tail.Messages[9].Tools[0].AtMs, "the tool part's state.time.end (epoch ms)")
	require.False(t, tail.Open, "a completed assistant (finish=stop) closes the turn")
}

// Corner case 8 on the V1 wire: the newest message a user message (no
// reply), or an assistant still running a tool, is an OPEN turn; an
// assistant carrying its own error closed it.
func TestPresenceTail_V1_OpenTurnVerdicts(t *testing.T) {
	cases := []struct {
		name   string
		n      int
		mutate func(i int, m map[string]any)
		open   bool
	}{
		{"newest is a user message", 3, nil, true},
		{"newest assistant holds a running tool", 4, func(i int, m map[string]any) {
			if i == 3 {
				info := m["info"].(map[string]any)
				info["time"] = map[string]any{"created": info["time"].(map[string]any)["created"]}
				delete(info, "finish")
				m["parts"] = []any{map[string]any{"type": "tool", "tool": "task", "state": map[string]any{"status": "running"}}}
			}
		}, true},
		{"newest assistant errored", 4, func(i int, m map[string]any) {
			if i == 3 {
				info := m["info"].(map[string]any)
				info["time"] = map[string]any{"created": info["time"].(map[string]any)["created"]}
				info["error"] = map[string]any{"name": "MessageAbortedError"}
			}
		}, false},
		{"newest assistant completed", 4, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v1Store(t, "ses_o", tc.n, time.Now().UnixMilli(), tc.mutate)
			client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
			tail, err := opencodeStoreReader{client: client}.SessionPresenceTail(context.Background(), "ses_o", 10)
			require.NoError(t, err)
			require.Equal(t, tc.open, tail.Open)
		})
	}
}

// Corner case 14: metadata only — a multi-MiB tool output in the newest
// page decodes into the metadata structs (content skipped, never
// retained) within the page cap.
func TestPresenceTail_V1_HugeToolOutputStaysMetadataOnly(t *testing.T) {
	huge := strings.Repeat("x", 4<<20)
	v1Store(t, "ses_huge", 2, time.Now().UnixMilli(), func(i int, m map[string]any) {
		if i == 1 {
			m["parts"].([]any)[0].(map[string]any)["state"].(map[string]any)["output"] = huge
		}
	})
	client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 10 * time.Second}}
	tail, err := opencodeStoreReader{client: client}.SessionPresenceTail(context.Background(), "ses_huge", 10)
	require.NoError(t, err)
	require.Len(t, tail.Messages, 2)
	require.Len(t, tail.Messages[1].Tools, 1, "the tool part's metadata survives; its output is never carried")
}

// Corner case 16: the session vanished between the list and the read —
// the 404 is the definitive not-found sentinel; a 5xx is a plain error
// (corner case 15: indeterminate, never "gone", never idle).
func TestPresenceTail_StatusClassification(t *testing.T) {
	for _, tc := range []struct {
		status int
		gone   bool
	}{{http.StatusNotFound, true}, {http.StatusServiceUnavailable, false}, {http.StatusInternalServerError, false}} {
		withAgentServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status) })
		client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
		_, err := opencodeStoreReader{client: client}.SessionPresenceTail(context.Background(), "ses_x", 10)
		require.Error(t, err, "status %d", tc.status)
		require.Equal(t, tc.gone, errors.Is(err, sessionstate.ErrPresenceSessionGone), "status %d", tc.status)
	}
	// A corrupted 200 body is an error too (never an empty tail → idle).
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"not":"an array"`)) })
	client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
	_, err := opencodeStoreReader{client: client}.SessionPresenceTail(context.Background(), "ses_x", 10)
	require.Error(t, err)
}

// v2TailServer is a 2.x opencode (JSON /api/info) whose message route
// answers the NEWEST N DESCENDING (the {"order":"desc"} cursor) out of n
// records, with a cursor.next for the older remainder.
func v2TailServer(t *testing.T, sid string, records []map[string]any) *[]string {
	t.Helper()
	var mu sync.Mutex
	hits := &[]string{}
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*hits = append(*hits, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/info":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "2.5.1"})
		case "/api/session/" + sid + "/message":
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			var page []map[string]any
			for i := len(records) - 1; i >= 0 && len(page) < limit; i-- {
				page = append(page, records[i])
			}
			next := any(nil)
			if len(records) > limit {
				next = "eyJvcmRlciI6ImRlc2MifQ"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": page, "cursor": map[string]any{"next": next}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return hits
}

// Corner cases 13 + 3 + 11 (2.x): one request, newest-first records
// reversed to chronological, the 2.x clocks (time.created/completed,
// the tool part's sibling time.ran/completed) in ms, the idle record
// closes the turn, a completed compaction newest is activity and opens
// nothing.
func TestPresenceTail_V2_NewestPageDescendingNormalized(t *testing.T) {
	base := time.Now().Add(-time.Hour).UnixMilli()
	var recs []map[string]any
	for i := 0; i < 10_000; i++ {
		ts := base + int64(i)*10
		recs = append(recs, map[string]any{"id": fmt.Sprintf("r%05d", i), "type": "user", "time": map[string]any{"created": ts}})
	}
	last := base + 10_000*10
	recs = append(recs,
		map[string]any{"id": "a1", "type": "assistant", "time": map[string]any{"created": last, "completed": last + 50},
			"content": []any{map[string]any{"type": "tool", "id": "t1", "name": "shell",
				"state": map[string]any{"status": "completed", "content": []any{map[string]any{"type": "text", "text": strings.Repeat("o", 1<<20)}}},
				"time":  map[string]any{"created": last + 1, "ran": last + 2, "completed": last + 40}}}},
		map[string]any{"id": "i1", "type": "idle", "outcome": "succeeded", "time": map[string]any{"created": last + 60}},
		map[string]any{"id": "c1", "type": "compaction", "status": "completed", "summary": "## Objective", "time": map[string]any{"created": last + 70}},
	)
	hits := v2TailServer(t, "ses_v2", recs)
	client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}

	tail, err := r.SessionPresenceTail(context.Background(), "ses_v2", sessionstate.PresenceTailLimit)
	require.NoError(t, err)
	msgPages := 0
	for _, h := range *hits {
		if strings.HasPrefix(h, "/api/session/ses_v2/message") {
			msgPages++
			require.Equal(t, "/api/session/ses_v2/message?limit=10", h, "the newest page, never the cursor")
		}
	}
	require.Equal(t, 1, msgPages, "exactly ONE message request for a 10k-record session")
	require.Len(t, tail.Messages, 10)
	n := len(tail.Messages)
	require.Equal(t, "c1", tail.Messages[n-1].ID, "chronological: the newest (the compaction) last")
	require.Equal(t, "i1", tail.Messages[n-2].ID)
	require.Equal(t, "a1", tail.Messages[n-3].ID)
	require.Equal(t, last+50, tail.Messages[n-3].AtMs)
	require.Equal(t, last+40, tail.Messages[n-3].Tools[0].AtMs, "the tool part's sibling time.completed")
	require.False(t, tail.Open, "the idle record closed the turn; a completed compaction opens nothing")

	// The open verdict: an assistant record newer than the newest idle.
	recs = append(recs, map[string]any{"id": "a2", "type": "assistant", "time": map[string]any{"created": last + 80}})
	v2TailServer(t, "ses_v2", recs)
	client = &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
	tail, err = opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}.SessionPresenceTail(context.Background(), "ses_v2", 10)
	require.NoError(t, err)
	require.True(t, tail.Open, "an assistant record newer than the newest idle is an open turn")
}

// Corner cases 3 + 18 (pi): the translated transcript's parsed times
// (pi's RFC3339 entry stamps) normalize to ms; only the newest limit
// translate; a user message newest is open.
func TestPresenceTail_PiMessagesNormalized(t *testing.T) {
	at := func(s string) *time.Time {
		tm, err := time.Parse(time.RFC3339Nano, s)
		require.NoError(t, err)
		return &tm
	}
	var msgs []session.Message
	for i := 0; i < 30; i++ {
		msgs = append(msgs, session.Message{ID: fmt.Sprintf("e%02d", i), Type: session.MessageAssistant,
			CreatedAt: at(fmt.Sprintf("2026-12-29T10:00:%02d.250Z", i))})
	}
	msgs[29].Parts = []session.Part{{Type: session.PartTool, Tool: &session.ToolPart{Name: "bash",
		State: session.ToolState{Status: session.ToolStatusCompleted, CompletedAt: at("2026-12-29T10:00:29.900Z")}}}}
	tail := presenceTailFromMessages(msgs, 10)
	require.Len(t, tail.Messages, 10)
	require.Equal(t, "e20", tail.Messages[0].ID)
	require.Equal(t, at("2026-12-29T10:00:29.250Z").UnixMilli(), tail.Messages[9].AtMs)
	require.Equal(t, at("2026-12-29T10:00:29.900Z").UnixMilli(), tail.Messages[9].Tools[0].AtMs)
	require.False(t, tail.Open)

	msgs = append(msgs, session.Message{ID: "u", Type: session.MessageUser, CreatedAt: at("2026-12-29T10:01:00Z")})
	require.True(t, presenceTailFromMessages(msgs, 10).Open, "a user message with no reply is an open turn")
}
