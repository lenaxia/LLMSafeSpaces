// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
)

// sessionIDFormatRetiredBody is the typed 400 a user-facing handler
// answers for a session ref in a retired form (full harness id or
// #1745 hashed short id) — the handler-level twin of the session-ref
// edge's middleware.SessionIDFormatRetiredBody (same code, same
// guidance; the retired value is never echoed).
func sessionIDFormatRetiredBody() gin.H {
	return gin.H{
		"error": "full and hashed session ids are no longer accepted — address the session by its 3-word phrase " +
			"(e.g. amber-falcon-glides; the id field of GET /workspaces/:id/sessions, the session list)",
		"code": "session_id_format_retired",
	}
}

// scrubSessionIDs is the phrase-only output rule for one outgoing
// stream frame or body (owner decision 2026-12-31: full session ids are
// retired from every user/agent-facing surface): session-id fields
// render as the workspace's phrases (the registry's update-only Observe
// — an unknown id is queued for the adopter and its field omitted), the
// additive internal_session_id bridge keys are dropped, and ses_ tokens
// in free text render as phrases. The response-edge twin is
// middleware.SessionIDScrub; both run sessionref.ScrubJSON.
func (h *ProxyHandler) scrubSessionIDs(ctx context.Context, workspaceID string, payload []byte) []byte {
	out, _ := sessionref.ScrubJSONKnown(payload, h.phraseResolver(ctx, workspaceID), h.KnownResolver(ctx, workspaceID))
	return out
}

// knownShortIDer is the session registry's side-effect-free phrase
// lookup (sessionindex.Service.KnownShortID).
type knownShortIDer interface {
	KnownShortID(ctx context.Context, workspaceID, sessionID string) string
}

// KnownResolver is the scrub's lookup-only leg (no adopter enqueue) for
// generic "id" keys holding a pi-shaped id; nil when the wired index
// has no such lookup.
func (h *ProxyHandler) KnownResolver(ctx context.Context, workspaceID string) sessionref.KnownPhraseResolver {
	if h == nil || h.sessionIndex == nil || workspaceID == "" {
		return nil
	}
	k, ok := h.sessionIndex.(knownShortIDer)
	if !ok {
		return nil
	}
	memo := sessionref.Memo(func(id string) string { return k.KnownShortID(ctx, workspaceID, id) })
	return sessionref.KnownPhraseResolver(memo)
}

// phraseResolver is the per-frame (memoized) Observe resolver.
func (h *ProxyHandler) phraseResolver(ctx context.Context, workspaceID string) sessionref.PhraseResolver {
	return sessionref.Memo(func(id string) string {
		if h == nil || h.sessionIndex == nil || workspaceID == "" {
			return ""
		}
		octx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return h.sessionIndex.Observe(octx, workspaceID, id)
	})
}
