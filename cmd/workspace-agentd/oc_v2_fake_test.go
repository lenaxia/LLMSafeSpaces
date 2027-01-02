// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
)

// ocV2Fake is a table-driven opencode 2.x double for the statusz compose
// legs: GET /api/info (health + version), /api/provider (connected),
// /api/model (configured count + context windows), /api/session (the
// {data} list), /api/session/{id} (the title-fallback row) and
// /api/session/active (the presence-only live-turn registry). Anything
// else answers 404.
type ocV2Fake struct {
	version   string // "" = no version (2.x unhealthy verdict)
	connected []string
	models    []ocV2FakeModel
	sessions  []ocV2FakeSession
	active    []string
}

type ocV2FakeModel struct {
	providerID string
	modelID    string
	context    int64
}

type ocV2FakeSession struct {
	id    string
	title string // the row's title on the LIST (empty = the title-fallback leg)
	model string // the row's model.id ("" = no model)
	// rowTitle is what GET /api/session/{id} answers for the title.
	rowTitle string
}

func (f ocV2Fake) serve(w http.ResponseWriter, r *http.Request) bool {
	enc := json.NewEncoder(w)
	switch {
	case r.URL.Path == "/api/info":
		_ = enc.Encode(map[string]any{"version": f.version})
	case r.URL.Path == "/api/provider":
		rows := make([]map[string]string, 0, len(f.connected))
		for _, id := range f.connected {
			rows = append(rows, map[string]string{"id": id})
		}
		_ = enc.Encode(map[string]any{"data": rows})
	case r.URL.Path == "/api/model":
		rows := make([]map[string]any, 0, len(f.models))
		for _, m := range f.models {
			rows = append(rows, map[string]any{
				"id": m.providerID + "/" + m.modelID, "modelID": m.modelID, "providerID": m.providerID,
				"limit": map[string]int64{"context": m.context},
			})
		}
		_ = enc.Encode(map[string]any{"data": rows})
	case r.URL.Path == "/api/session":
		rows := make([]map[string]any, 0, len(f.sessions))
		for _, s := range f.sessions {
			row := map[string]any{"id": s.id, "title": s.title}
			if s.model != "" {
				row["model"] = map[string]string{"id": s.model}
			}
			rows = append(rows, row)
		}
		_ = enc.Encode(map[string]any{"data": rows, "cursor": map[string]any{"previous": nil, "next": nil}})
	case r.URL.Path == "/api/session/active":
		active := map[string]any{}
		for _, id := range f.active {
			active[id] = map[string]string{"type": "running"}
		}
		_ = enc.Encode(map[string]any{"data": active})
	case strings.HasPrefix(r.URL.Path, "/api/session/") && strings.Count(r.URL.Path, "/") == 3:
		id := strings.TrimPrefix(r.URL.Path, "/api/session/")
		for _, s := range f.sessions {
			if s.id == id {
				_ = enc.Encode(map[string]any{"data": map[string]string{"id": id, "title": s.rowTitle}})
				return true
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		return false
	}
	return true
}

// handler serves the fake, 404 on every other route.
func (f ocV2Fake) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !f.serve(w, r) {
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// v2TurnStub is the minimal opencode 2.x turn surface for agent-node
// dispatch pins: POST /api/session mints sessionID, POST
// /api/session/{id}/agent accepts the routing, POST
// /api/session/{id}/prompt records the prompt text and mints a
// completed assistant turn answering reply, GET
// /api/session/{id}/message serves the transcript (newest first),
// DELETE /api/session/{id} answers 204. serve reports whether it
// handled the request.
type v2TurnStub struct {
	mu         sync.Mutex
	sessionID  string
	reply      string
	prompts    []string
	transcript map[string][]string
	seq        int
}

func newV2TurnStub(sessionID, reply string) *v2TurnStub {
	return &v2TurnStub{sessionID: sessionID, reply: reply, transcript: map[string][]string{}}
}

func (s *v2TurnStub) promptTexts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...)
}

func (s *v2TurnStub) serve(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sid, action := apiSessionPath(r.URL.Path)
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/session":
		_, _ = fmt.Fprintf(w, `{"data":{"id":%q,"title":"","time":{"created":1}}}`, s.sessionID)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/session/") && (action == "agent" || action == "model"):
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/session/") && action == "prompt":
		var body struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.prompts = append(s.prompts, body.Text)
		s.seq++
		anchor := body.ID
		if anchor == "" {
			anchor = fmt.Sprintf("msg_u_%d", s.seq)
		}
		s.transcript[sid] = append([]string{
			fmt.Sprintf(`{"id":"msg_a_%d","type":"assistant","time":{"created":%d,"completed":%d},"agent":"build","content":[{"type":"text","text":%q}],"finish":"stop"}`, s.seq, s.seq*10+2, s.seq*10+3, s.reply),
			fmt.Sprintf(`{"id":%q,"type":"user","time":{"created":%d},"text":%q}`, anchor, s.seq*10+1, body.Text),
		}, s.transcript[sid]...)
		_, _ = fmt.Fprintf(w, `{"data":{"id":%q,"sessionID":%q,"type":"user","time":{"created":%d}}}`, anchor, sid, s.seq*10+1)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/session/") && action == "message":
		_, _ = fmt.Fprintf(w, `{"data":[%s],"cursor":{"previous":null,"next":null}}`, strings.Join(s.transcript[sid], ","))
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/session/") && action == "":
		w.WriteHeader(http.StatusNoContent)
	default:
		return false
	}
	return true
}
