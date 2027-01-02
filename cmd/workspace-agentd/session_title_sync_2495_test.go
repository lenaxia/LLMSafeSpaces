// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// session_title_sync_2495_test.go — #2495's born-red pins on the store
// readers (the sync's seam's read half): both generation arms of the
// opencode store read performed the title read and DROPPED it at the
// seed — every reseeded projection record was title-less while the
// harness's own list carried the title (the title-less record shape).
// Both RED on pristine origin/main, GREEN post-fix (the A/B per #2416).

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestPin_2495_OpencodeStoreReader_SeedsTitle_V1Arm: the V1 list arm's
// rows carry the title; the seed must carry it to the projection.
func TestPin_2495_OpencodeStoreReader_SeedsTitle_V1Arm(t *testing.T) {
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			// The REAL 1.18.x shape: the web-app HTML catch-all answers
			// 200 here — only the decoded body discriminates.
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><html><body>opencode</body></html>`))
		case r.Method == http.MethodGet && r.URL.Path == "/session":
			_, _ = w.Write([]byte(`[{"id":"ses_t1","title":"V1 list title","tokens":{"input":1,"output":2}}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/session/status":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && (r.URL.Path == "/question" || r.URL.Path == "/permission"):
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}

	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err)
	require.Contains(t, seeds, "ses_t1")
	require.Equal(t, "V1 list title", seeds["ses_t1"].Title,
		"the title-less record shape: the V1 list's title must ride the seed")
}

// TestPin_2495_OpencodeStoreReader_SeedsTitle_V2Arm: the 2.x list arm
// (GET /api/session, the {data, cursor} envelope) carries the title;
// the seed must carry it to the projection.
func TestPin_2495_OpencodeStoreReader_SeedsTitle_V2Arm(t *testing.T) {
	withAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || pass != mcpTestPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "2.4.5"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/session":
			// The 2.4.5 list envelope: the row is the flat record
			// (id/title/tokens) inside {data, cursor}.
			_, _ = w.Write([]byte(`{"data":[{"id":"ses_t2","title":"V2 list title","tokens":{"input":3,"output":4}}],"cursor":{"next":""}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/active":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{}}`))
		case r.Method == http.MethodGet && (r.URL.Path == "/api/form" || r.URL.Path == "/api/permission/request"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	client := &OpenCodeClient{password: mcpTestPassword, client: &http.Client{Timeout: 5 * time.Second}}
	// The 2.x generation latch (the existing 2.x-arm tests' shape —
	// harness_zombie_sweep_test.go's client.v2Server.Store(true)): the
	// production boot probe pins the arm; the pin tests the READ.
	client.v2Server.Store(true)
	r := opencodeStoreReader{client: client, gen: newOCAskGeneration(client)}

	seeds, err := r.SessionStates(context.Background())
	require.NoError(t, err)
	require.Contains(t, seeds, "ses_t2")
	require.Equal(t, "V2 list title", seeds["ses_t2"].Title,
		"the title-less record shape: the 2.x list's title must ride the seed")
}
