// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware_test

// session_retired_test.go — owner decision 2026-12-31: full and hashed
// session ids are retired. Inputs: the session-ref edge refuses them
// with the typed 400 session_id_format_retired (no Deprecation/Sunset
// headers anywhere). Outputs: the SessionIDScrub edge renders every
// session id in a JSON response as the phrase, or omits it.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/middleware"
	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func TestSessionRefResolution_RetiredFormsAre400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		phrase    = "amber-falcon-glides"
		canonical = "ses_retired_canonical_1"
	)
	reached := ""
	router := gin.New()
	g := router.Group("/api/v1/workspaces/:id", middleware.SessionRefResolution(&bridgeResolver{phrase: phrase, canonical: canonical}))
	g.GET("/sessions/:sessionId", func(c *gin.Context) {
		reached = c.Param("sessionId")
		c.Status(http.StatusOK)
	})

	for _, ref := range []string{
		canonical,                          // opencode full id — even a LIVE one
		"0123456789abcdef0123456789abcdef", // pi full id
		"oc-ab12cd34",                      // #1745 hashed short id
	} {
		reached = ""
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/"+ref, nil))
		require.Equal(t, http.StatusBadRequest, w.Code, "ref %s", ref)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, middleware.ErrCodeSessionIDFormatRetired, body["code"])
		assert.Contains(t, body["error"], "3-word phrase", "the refusal says what to use instead")
		assert.NotContains(t, w.Body.String(), ref, "the retired value is never echoed")
		assert.Empty(t, w.Header().Get("Deprecation"), "the deprecation window is over — no Deprecation header")
		assert.Empty(t, w.Header().Get("Sunset"), "no Sunset header")
		assert.Empty(t, reached, "the handler never runs on a retired form")
	}

	// A phrase still resolves; the handler sees the canonical (internal)
	// key and the bridge header carries the phrase.
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/Amber-Falcon-Glides", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, canonical, reached)
	assert.Equal(t, phrase, w.Header().Get(types.HeaderSessionRefResolved))
	assert.Empty(t, w.Header().Get("Deprecation"))
	assert.Empty(t, w.Header().Get("Sunset"))
}

// scrubObserver is the registry stand-in: two registered sessions.
type scrubObserver struct{ phrases map[string]string }

func (o scrubObserver) Observe(_ context.Context, _, id string) string { return o.phrases[id] }

func (o scrubObserver) KnownResolver(_ context.Context, _ string) sessionref.KnownPhraseResolver {
	return func(id string) string { return o.phrases[id] }
}

func TestSessionIDScrub_JSONResponsesArePhraseOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	obs := scrubObserver{phrases: map[string]string{
		"ses_registered_a":                 "amber-falcon-glides",
		"ses_registered_b":                 "brave-osprey-lands",
		"0123456789abcdef0123456789abcdef": "calm-river-sings",
	}}
	router := gin.New()
	g := router.Group("/api/v1/workspaces/:id", middleware.SessionIDScrub(obs))
	g.GET("/json", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"id":                  "0123456789abcdef0123456789abcdef", // a pi Session object's id
			"sessionId":           "ses_registered_a",
			"parentId":            "ses_registered_b",
			"internal_session_id": "ses_registered_a",
			"rows": []gin.H{
				{"session_id": "ses_registered_b", "messageId": "msg_1"},
				{"session_id": "ses_unregistered"},
			},
			"detail": "session ses_registered_a is busy; ses_unregistered too",
			"other":  "msg_parent", // a non-session value under no session key
		})
	})
	g.GET("/stream", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.WriteString("data: raw passthrough ses_registered_a\n\n")
		c.Writer.Flush()
	})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/json", nil))
	require.Equal(t, http.StatusOK, w.Code)
	out := w.Body.String()
	for _, raw := range []string{"ses_registered_a", "ses_registered_b", "ses_unregistered", "0123456789abcdef0123456789abcdef"} {
		assert.NotContains(t, out, raw, "a harness id leaked into the response")
	}
	assert.NotContains(t, out, "internal_session_id")
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "calm-river-sings", body["id"])
	assert.Equal(t, "amber-falcon-glides", body["sessionId"])
	assert.Equal(t, "brave-osprey-lands", body["parentId"])
	rows := body["rows"].([]any)
	assert.Equal(t, "brave-osprey-lands", rows[0].(map[string]any)["session_id"])
	_, present := rows[1].(map[string]any)["session_id"]
	assert.False(t, present, "an unregistered session's id is omitted")
	assert.Equal(t, "session amber-falcon-glides is busy; "+sessionref.UnregisteredSessionLabel+" too", body["detail"])
	assert.Equal(t, "msg_parent", body["other"])

	// Non-JSON (streams) pass through unbuffered — the stream writers
	// scrub per frame themselves.
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/stream", nil))
	assert.True(t, strings.HasPrefix(w.Body.String(), "data: raw passthrough"))
}

// wsObserver answers phrases per workspace (the by-record scrub must use
// each record's own workspace, never a route param).
type wsObserver map[string]map[string]string

func (o wsObserver) Observe(_ context.Context, ws, id string) string { return o[ws][id] }

func (o wsObserver) KnownResolver(_ context.Context, ws string) sessionref.KnownPhraseResolver {
	return func(id string) string { return o[ws][id] }
}

func TestSessionIDScrubByRecord_PerRecordWorkspace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	obs := wsObserver{
		"ws-a": {"ses_run_a": "amber-falcon-glides"},
		"ws-b": {"ses_run_b": "brave-osprey-lands"},
	}
	router := gin.New()
	g := router.Group("/api/v1/orgs/:id/workflows", middleware.SessionIDScrubByRecord(obs))
	g.GET("/runs", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"runs": []gin.H{
				{"workspaceId": "ws-a", "output": gin.H{"sessionId": "ses_run_a", "text": "done in ses_run_a"}},
				{"workspaceId": "ws-b", "output": gin.H{"sessionId": "ses_run_b"}},
				// The org id in the route must never be used as a workspace.
				{"workspaceId": "ws-a", "output": gin.H{"sessionId": "ses_run_b"}},
			},
			"orphan": gin.H{"sessionId": "ses_run_a"},
		})
	})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/orgs/ws-a/workflows/runs", nil))
	require.Equal(t, http.StatusOK, w.Code)
	out := w.Body.String()
	assert.NotContains(t, out, "ses_run_", "no harness id leaves")
	var body struct {
		Runs []struct {
			Output map[string]any `json:"output"`
		} `json:"runs"`
		Orphan map[string]any `json:"orphan"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "amber-falcon-glides", body.Runs[0].Output["sessionId"])
	assert.Equal(t, "done in amber-falcon-glides", body.Runs[0].Output["text"])
	assert.Equal(t, "brave-osprey-lands", body.Runs[1].Output["sessionId"])
	_, present := body.Runs[2].Output["sessionId"]
	assert.False(t, present, "a session of another workspace is omitted (resolved per record workspace)")
	_, present = body.Orphan["sessionId"]
	assert.False(t, present, "outside any workspace record: omitted, never raw")
}

// A nil resolver (no database wired) still refuses the retired forms —
// the 400 is syntactic and never depends on the index.
func TestSessionRefResolution_NilResolverStillRefusesRetiredForms(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reached := false
	router := gin.New()
	router.Group("/api/v1/workspaces/:id", middleware.SessionRefResolution(nil)).
		GET("/sessions/:sessionId", func(c *gin.Context) { reached = true; c.Status(http.StatusOK) })
	for _, ref := range []string{"ses_nil_resolver_1", "0123456789abcdef0123456789abcdef", "oc-ab12cd34"} {
		reached = false
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/"+ref, nil))
		require.Equal(t, http.StatusBadRequest, w.Code, ref)
		assert.Contains(t, w.Body.String(), middleware.ErrCodeSessionIDFormatRetired)
		assert.False(t, reached)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/ws-1/sessions/amber-falcon-glides", nil))
	assert.Equal(t, http.StatusOK, w.Code, "a phrase passes through with no resolver")
}
