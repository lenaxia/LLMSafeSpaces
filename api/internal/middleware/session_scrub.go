// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
)

// SessionPhraseObserver maps a harness session id to its phrase within
// one workspace — satisfied by the session registry's update-only
// Observe (session anti-entropy ID1: an existing row's phrase; an
// unknown id is queued for the adopter, which probes the harness and
// Creates the row only for a live session, and answers "").
type SessionPhraseObserver interface {
	Observe(ctx context.Context, workspaceID, sessionID string) string
	// KnownResolver is the lookup-only leg for generic "id" keys (nil =
	// none) — see sessionref.KnownPhraseResolver.
	KnownResolver(ctx context.Context, workspaceID string) sessionref.KnownPhraseResolver
}

// SessionPhraseResolver returns the per-scope (memoized) resolver the
// phrase-only scrub runs with for one workspace. Nil observer or empty
// workspace = every harness id is unknown (the fields are omitted).
func SessionPhraseResolver(ctx context.Context, obs SessionPhraseObserver, workspaceID string) sessionref.PhraseResolver {
	return sessionref.Memo(func(id string) string {
		if obs == nil || workspaceID == "" {
			return ""
		}
		octx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return obs.Observe(octx, workspaceID, id)
	})
}

// SessionIDScrub is the phrase-only OUTPUT rule at the workspace
// route edge (owner decision 2026-12-31: full session ids are retired
// from every user/agent-facing surface). Every JSON response on the
// group is rewritten through sessionref.ScrubJSON before it leaves: a
// session-id field carrying a harness id renders as the session's
// phrase (observed through the registry) or is omitted, the additive
// internal_session_id bridge keys are dropped, and ses_ tokens in free
// text render as phrases. Non-JSON responses (SSE streams, file
// downloads, the terminal/dev-preview tunnels) pass through unbuffered —
// the streams scrub per frame at their own writers.
func SessionIDScrub(obs SessionPhraseObserver) gin.HandlerFunc {
	return sessionIDScrub(obs, false)
}

// SessionIDScrubByRecord is SessionIDScrub for routes NOT scoped to one
// workspace (/me/workflows, /orgs/:id/workflows, /me/triggers — the run
// and fire records carry captured agent outputs): each JSON object that
// names its workspace ("workspaceId"/"workspace_id") is scrubbed with
// that workspace's resolver; anything outside such an object is
// scrubbed with none (session-id fields omitted, ses_ tokens labeled) —
// never emitted raw.
func SessionIDScrubByRecord(obs SessionPhraseObserver) gin.HandlerFunc {
	return sessionIDScrub(obs, true)
}

func sessionIDScrub(obs SessionPhraseObserver, byRecord bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		w := &scrubWriter{ResponseWriter: c.Writer}
		c.Writer = w
		c.Next()
		c.Writer = w.ResponseWriter
		if w.mode != scrubBuffer {
			return
		}
		body := w.buf.Bytes()
		if byRecord {
			if out, changed := scrubByRecord(c.Request.Context(), obs, body); changed {
				body = out
			}
			writeScrubbed(w, body)
			return
		}
		workspaceID := c.Param("id")
		if workspaceID == "" {
			workspaceID = c.Param("workspaceId")
		}
		var known sessionref.KnownPhraseResolver
		if obs != nil {
			known = obs.KnownResolver(c.Request.Context(), workspaceID)
		}
		if out, changed := sessionref.ScrubJSONKnown(body, SessionPhraseResolver(c.Request.Context(), obs, workspaceID), known); changed {
			body = out
		}
		writeScrubbed(w, body)
	}
}

func writeScrubbed(w *scrubWriter, body []byte) {
	if w.Header().Get("Content-Length") != "" {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.ResponseWriter.WriteHeaderNow()
	_, _ = w.ResponseWriter.Write(body)
}

// scrubByRecord walks the decoded body: the first object on each path
// that names its workspace is scrubbed with that workspace's resolver;
// the remainder with an empty one.
func scrubByRecord(ctx context.Context, obs SessionPhraseObserver, raw []byte) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return sessionref.ScrubJSON(raw, func(string) string { return "" })
	}
	none := func(string) string { return "" }
	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case map[string]any:
			ws, _ := t["workspaceId"].(string)
			if ws == "" {
				ws, _ = t["workspace_id"].(string)
			}
			if ws != "" {
				var known sessionref.KnownPhraseResolver
				if obs != nil {
					known = obs.KnownResolver(ctx, ws)
				}
				return sessionref.ScrubDocumentKnown(t, SessionPhraseResolver(ctx, obs, ws), known)
			}
			for k, child := range t {
				if sessionref.IsSessionIDKey(k) {
					continue // scrubbed below with no resolver
				}
				t[k] = walk(child)
			}
			return sessionref.ScrubDocument(t, none)
		case []any:
			for i, child := range t {
				t[i] = walk(child)
			}
			return t
		case string:
			return sessionref.ScrubText(t, none)
		}
		return v
	}
	before, err := json.Marshal(doc)
	if err != nil {
		return raw, false
	}
	after, err := json.Marshal(walk(doc))
	if err != nil || bytes.Equal(before, after) {
		return raw, false
	}
	return after, true
}

const (
	scrubUndecided = iota
	scrubBuffer
	scrubPassthrough
)

// scrubWriter buffers a JSON response body for the scrub and passes
// everything else straight through (decided at the first body write,
// from the Content-Type the handler set).
type scrubWriter struct {
	gin.ResponseWriter
	buf  bytes.Buffer
	mode int
}

func (w *scrubWriter) decide() {
	if w.mode != scrubUndecided {
		return
	}
	if strings.Contains(strings.ToLower(w.Header().Get("Content-Type")), "json") {
		w.mode = scrubBuffer
		return
	}
	w.mode = scrubPassthrough
}

func (w *scrubWriter) Write(b []byte) (int, error) {
	w.decide()
	if w.mode == scrubBuffer {
		return w.buf.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *scrubWriter) WriteString(s string) (int, error) {
	w.decide()
	if w.mode == scrubBuffer {
		return w.buf.WriteString(s)
	}
	return w.ResponseWriter.WriteString(s)
}

func (w *scrubWriter) WriteHeaderNow() {
	w.decide()
	if w.mode == scrubBuffer {
		return
	}
	w.ResponseWriter.WriteHeaderNow()
}

// Flush on a buffered JSON body is a no-op (the scrub writes it whole);
// a streaming response flushes through.
func (w *scrubWriter) Flush() {
	w.decide()
	if w.mode == scrubBuffer {
		return
	}
	w.ResponseWriter.Flush()
}

// Written/Size report the buffered body as written, so downstream
// "already answered?" checks (the error handler) never double-write.
func (w *scrubWriter) Written() bool {
	if w.mode == scrubBuffer {
		return true
	}
	return w.ResponseWriter.Written()
}

func (w *scrubWriter) Size() int {
	if w.mode == scrubBuffer {
		return w.buf.Len()
	}
	return w.ResponseWriter.Size()
}

// Unwrap exposes the underlying writer to http.ResponseController.
func (w *scrubWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
