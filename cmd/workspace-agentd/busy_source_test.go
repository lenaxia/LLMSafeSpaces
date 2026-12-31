// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// busy_source_test.go — tsk-fossil-trinket-cheers: session_list,
// session_metadata and statusz (the controller's drain and idle-suspend
// counts) give ONE busy answer per session, on both harness
// generations, for idle, busy, interrupted and user-blocked sessions.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

const (
	agreeIdle        = "ses_agree_idle"
	agreeBusy        = "ses_agree_busy"
	agreeInterrupted = "ses_agree_interrupted"
	agreeAsking      = "ses_agree_asking"
)

// agreeExpected is the one answer every surface must give.
var agreeExpected = map[string]bool{
	agreeIdle:        false,
	agreeBusy:        true,
	agreeInterrupted: false,
	agreeAsking:      false,
}

// newAgreementHarness serves one generation's wire for the four
// sessions. The harness facts:
//   - idle: the last turn closed (2.x: idle >= busy), not in the registry;
//   - busy: a turn running (2.x: busy > idle), live in the registry;
//   - interrupted: the process died mid-turn — the 2.x row keeps
//     busy > idle forever (#2596), but the registry no longer lists it;
//   - asking: live in the registry, blocked on a user ask.
func newAgreementHarness(t *testing.T, v2 bool) *httptest.Server {
	t.Helper()
	type row struct {
		id         string
		busy, idle int64
	}
	rows := []row{
		{agreeIdle, 1000, 2000},
		{agreeBusy, 3000, 2000},
		{agreeInterrupted, 3000, 2000},
		{agreeAsking, 3000, 2000},
	}
	var parts []string
	for _, r := range rows {
		if v2 {
			parts = append(parts, fmt.Sprintf(`{"id":%q,"title":%q,"cost":0,"time":{"created":500,"updated":3000,"busy":%d,"idle":%d}}`, r.id, r.id, r.busy, r.idle))
		} else {
			parts = append(parts, fmt.Sprintf(`{"id":%q,"title":%q,"time":{"created":500,"updated":3000}}`, r.id, r.id))
		}
	}
	list := "[" + strings.Join(parts, ",") + "]"
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}
	mux := http.NewServeMux()
	if v2 {
		mux.HandleFunc("/api/info", func(w http.ResponseWriter, r *http.Request) { write(w, `{"version":"2.5.1","pid":1}`) })
		mux.HandleFunc("/api/provider", func(w http.ResponseWriter, r *http.Request) {
			write(w, `{"location":{"directory":"/w"},"data":[{"id":"anthropic"}]}`)
		})
		mux.HandleFunc("/api/model", func(w http.ResponseWriter, r *http.Request) {
			write(w, `{"location":{"directory":"/w"},"data":[]}`)
		})
		mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
			write(w, `{"data":`+list+`,"cursor":{"previous":null,"next":null}}`)
		})
		mux.HandleFunc("/api/session/active", func(w http.ResponseWriter, r *http.Request) {
			write(w, fmt.Sprintf(`{"data":{%q:{"type":"running"},%q:{"type":"running"}}}`, agreeBusy, agreeAsking))
		})
	} else {
		mux.HandleFunc("/global/health", func(w http.ResponseWriter, r *http.Request) { write(w, `{"healthy":true,"version":"1.18.35"}`) })
		mux.HandleFunc("/provider", func(w http.ResponseWriter, r *http.Request) { write(w, `{"connected":["anthropic"]}`) })
		mux.HandleFunc("/config/providers", func(w http.ResponseWriter, r *http.Request) {
			write(w, `{"providers":[{"id":"anthropic","models":{}}]}`)
		})
		mux.HandleFunc("/session", func(w http.ResponseWriter, r *http.Request) { write(w, list) })
		mux.HandleFunc("/session/status", func(w http.ResponseWriter, r *http.Request) {
			write(w, fmt.Sprintf(`{%q:{"type":"busy"},%q:{"type":"busy"},%q:{"type":"idle"}}`, agreeBusy, agreeAsking, agreeIdle))
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// agreementTruth is the sessionstate authority's view: it still holds
// the interrupted turn busy (its in-flight parts never closed) and it
// proves the asking session is blocked on the user.
func agreementTruth() map[string]busyVerdict {
	return map[string]busyVerdict{
		agreeIdle:        {Busy: false},
		agreeBusy:        {Busy: true},
		agreeInterrupted: {Busy: true},
		agreeAsking:      {Busy: false, PendingUserAsk: true},
	}
}

func sessionListBusy(t *testing.T) map[string]bool {
	t.Helper()
	out, err := mcpSessionList(context.Background(), mcpTestPassword, true)
	require.NoError(t, err)
	raw := []byte(out)
	if strings.HasPrefix(strings.TrimSpace(out), "{") {
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(raw, &env), out)
		raw = env.Data
	}
	var rows []struct {
		ID   string `json:"id"`
		Busy *bool  `json:"busy"`
	}
	require.NoError(t, json.Unmarshal(raw, &rows), out)
	got := map[string]bool{}
	for _, r := range rows {
		require.NotNil(t, r.Busy, "session_list row %s must carry busy: %s", r.ID, out)
		got[r.ID] = *r.Busy
	}
	return got
}

func sessionMetadataBusy(t *testing.T) map[string]bool {
	t.Helper()
	out, err := mcpSessionMetadata(context.Background(), mcpTestPassword, "", "", true, true)
	require.NoError(t, err)
	var res struct {
		Sessions []struct {
			ID   string `json:"session_id"`
			Busy bool   `json:"busy"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	got := map[string]bool{}
	for _, s := range res.Sessions {
		got[s.ID] = s.Busy
	}
	return got
}

// statuszBusy renders the real statusz handler and reads each session
// the way the controller does (agentd.SessionStatusIsBusy — the drain
// snapshot and the idle-suspend busy count). It also returns the
// response's SessionsActive and the controller-style count.
func statuszBusy(t *testing.T, v2 bool, tracker *sessionStatusTracker) (map[string]bool, int, int) {
	t.Helper()
	client := (&OpenCodeClient{password: "pw", client: &http.Client{Timeout: 5 * time.Second}}).withServerGeneration(v2)
	handler := buildStatuszHandler(client, &providerCache{}, tracker, agreementTruth, newMemoryPressureMonitor(),
		time.Now(), "", sysMetricsSource{}, nil, nil, nil, nil, nil, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/statusz", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var resp agentd.StatuszResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	got := map[string]bool{}
	controllerCount := 0
	for _, s := range resp.Sessions {
		got[s.ID] = agentd.SessionStatusIsBusy(s.Status)
		if got[s.ID] {
			controllerCount++
		}
	}
	return got, resp.SessionsActive, controllerCount
}

func TestBusySource_SessionListMetadataStatuszAgree(t *testing.T) {
	for _, gen := range []struct {
		name string
		v2   bool
	}{{"v1", false}, {"v2", true}} {
		t.Run(gen.name, func(t *testing.T) {
			srv := newAgreementHarness(t, gen.v2)
			pinAgentAddr(t, srv)
			prevGen := agentdServerGeneration.Load()
			agentdServerGeneration.Store(gen.v2)
			t.Cleanup(func() { agentdServerGeneration.Store(prevGen) })
			setLiveBusyTruth(agreementTruth)
			t.Cleanup(func() { setLiveBusyTruth(nil) })
			t.Setenv("WORKSPACE_ID", "ws-agree")

			// The tracker carries the pre-restart marks: the busy turn
			// AND the interrupted one (its end event never came).
			tracker := newSessionStatusTracker()
			tracker.set(agreeBusy, "busy")
			tracker.set(agreeInterrupted, "busy")
			time.Sleep(2 * time.Millisecond) // the marks predate the registry read

			list := sessionListBusy(t)
			meta := sessionMetadataBusy(t)
			statusz, active, controllerCount := statuszBusy(t, gen.v2, tracker)

			for id, want := range agreeExpected {
				assert.Equal(t, want, list[id], "session_list busy for %s", id)
				assert.Equal(t, want, meta[id], "session_metadata busy for %s", id)
				assert.Equal(t, want, statusz[id], "statusz (controller) busy for %s", id)
			}
			assert.Equal(t, 1, active, "statusz SessionsActive counts the one live turn")
			assert.Equal(t, 1, controllerCount, "the controller's busy count is the one live turn")
			assert.Equal(t, "idle", tracker.get(agreeInterrupted),
				"the interrupted session's stale tracker mark is settled by the registry")
		})
	}
}

// TestBusySource_CeilingKeepsATurnNewerThanTheRegistryRead: the cached
// registry must not un-busy a turn the tracker saw start after the read.
func TestBusySource_CeilingKeepsATurnNewerThanTheRegistryRead(t *testing.T) {
	tracker := newSessionStatusTracker()
	readAt := time.Now()
	time.Sleep(2 * time.Millisecond)
	tracker.set("ses_new", "busy")
	sessions := []agentd.SessionInfo{{ID: "ses_new", Status: "busy"}, {ID: "ses_old", Status: "busy"}}
	applyRegistryCeilingLocked(sessions, map[string]string{}, readAt, tracker, nil)
	assert.Equal(t, "busy", sessions[0].Status, "a turn newer than the registry read stays busy")
	assert.Equal(t, "idle", sessions[1].Status, "a busy mark the registry does not back renders idle")

	// An unreadable registry (nil) leaves the composition alone.
	sessions = []agentd.SessionInfo{{ID: "ses_old", Status: "busy"}}
	applyRegistryCeilingLocked(sessions, nil, readAt, tracker, nil)
	assert.Equal(t, "busy", sessions[0].Status)
}

// TestBusySource_SessionListUnknownWhenRegistryUnreadable: a registry
// read failure never fabricates an answer on session_list rows.
func TestBusySource_SessionListUnknownWhenRegistryUnreadable(t *testing.T) {
	body := annotateSessionListBusy([]byte(`[{"id":"ses_a","title":"a&b"},{}]`), nil, nil, false)
	assert.JSONEq(t, `[{"id":"ses_a","title":"a&b","busy_unknown":true},{"busy_unknown":true}]`, string(body))
	assert.Contains(t, string(body), `"a&b"`, "row bytes are kept (no HTML escaping)")

	env := annotateSessionListBusy([]byte(`{"data":[{"id":"ses_a","title":"a&b"}],"cursor":{"next":null}}`),
		map[string]string{"ses_a": "running"}, nil, true)
	assert.JSONEq(t, `{"data":[{"id":"ses_a","title":"a&b","busy":true}],"cursor":{"next":null}}`, string(env))
	assert.Contains(t, string(env), `"a&b"`)

	assert.Equal(t, "not json", string(annotateSessionListBusy([]byte("not json"), nil, nil, true)))
}
