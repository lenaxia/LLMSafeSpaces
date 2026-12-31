// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"bytes"
	"context"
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
	return func(c *gin.Context) {
		w := &scrubWriter{ResponseWriter: c.Writer}
		c.Writer = w
		c.Next()
		c.Writer = w.ResponseWriter
		if w.mode != scrubBuffer {
			return
		}
		workspaceID := c.Param("id")
		if workspaceID == "" {
			workspaceID = c.Param("workspaceId")
		}
		body := w.buf.Bytes()
		var known sessionref.KnownPhraseResolver
		if obs != nil {
			known = obs.KnownResolver(c.Request.Context(), workspaceID)
		}
		if out, changed := sessionref.ScrubJSONKnown(body, SessionPhraseResolver(c.Request.Context(), obs, workspaceID), known); changed {
			body = out
		}
		if w.Header().Get("Content-Length") != "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
		w.ResponseWriter.WriteHeaderNow()
		_, _ = w.ResponseWriter.Write(body)
	}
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
