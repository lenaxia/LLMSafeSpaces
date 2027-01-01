// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionindex

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/sessionref"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// RefResolver is the read surface the design 0066 §4.4 resolution
// precedence runs against. Production wires the *database.Service
// (which implements it through the DatabaseService interface); nil
// means resolution is disabled and every ref passes through
// byte-identical — the backward-compatibility posture.
type RefResolver interface {
	FindSessionByShortID(ctx context.Context, workspaceID, shortID string) (string, error)
	FindSessionsByAlias(ctx context.Context, workspaceID, alias string) ([]types.SessionListItem, error)
	ListSessionIndex(ctx context.Context, workspaceID string) ([]types.SessionListItem, error)
	ListWorkspaceIDsByOwner(ctx context.Context, userID string) ([]string, error)
	FindRefCandidatesAcrossWorkspaces(ctx context.Context, workspaceIDs []string, ref string) ([]types.SessionListItem, error)
}

// RefMatch names how a ref resolved ("" = passthrough).
type RefMatch string

const (
	// MatchPassthrough: no positive resolution — use the ref as-is. An
	// unresolvable PHRASE passes through so the adapter remains the
	// authority (its 404 carries the suggestions).
	MatchPassthrough RefMatch = ""
	// MatchShortID: precedence 1 — case-insensitive short-id equality.
	MatchShortID RefMatch = "short"
	// MatchAlias: precedence 3 — exactly one current title equals the
	// ref under casefold+trim.
	MatchAlias RefMatch = "alias"
)

// RefResolution is the outcome of one ref resolution.
type RefResolution struct {
	// CanonicalID is the harness session id the caller must use. On
	// passthrough it equals the input ref byte-for-byte. Empty ONLY
	// on MatchPassthrough of an empty input, or on an unresolvable
	// ALIAS-form ref (UnresolvedAlias / AmbiguousAlias) — alias-form
	// refs never pass through: they can only ever have meant a name.
	CanonicalID string
	// MatchedBy is the precedence step that accepted the ref.
	MatchedBy RefMatch
	// ShortID is the session's short id when known (short-id match,
	// or alias match on a row that carries one).
	ShortID string
	// UnresolvedAlias: an alias-form ref that matched nothing.
	UnresolvedAlias bool
	// FormatRetired: the ref carried a RETIRED form — the harness full
	// id or the #1745 hash short id (owner decision 2026-12-31: the
	// #1756 deprecation window is over). Never resolved; the edge
	// answers the typed 400 session_id_format_retired.
	FormatRetired bool
	// DegradedLookup: the resolution PASSED THROUGH only because the
	// alias lookup errored (transient DB failure). Callers that WRITE
	// must refuse seam-invalid refs under this flag (finding B).
	DegradedLookup bool
	// AmbiguousAlias: an alias-form ref matching >1 current title —
	// NEVER auto-resolved (ruling 8); AliasMatches carries the rows
	// for the did-you-mean payload.
	AmbiguousAlias bool
	AliasMatches   []types.SessionListItem
}

// ResolveSessionRef applies design 0066 §4.4's precedence to one ref
// within one workspace:
//
//  1. exact short id, case-insensitive;
//  2. full harness id or #1745 hash short id — RETIRED: never resolved,
//     answered FormatRetired (the typed 400 at the edge);
//  3. alias (current title), workspace-scoped, unambiguous only.
//
// Phrase-shaped refs that match nothing pass through unchanged (the
// adapter's 404 remains the verdict; suggestions attach there).
// Alias-shaped refs that match nothing — or match several — do NOT
// pass through: a name was meant, and the caller gets the structured
// not-found/did-you-mean instead of a silent ghost-row write.
func ResolveSessionRef(ctx context.Context, r RefResolver, workspaceID, ref string) RefResolution {
	if shortid.IsRetiredInputForm(ref) {
		// Retired forms are refused even with no resolver wired.
		return RefResolution{FormatRetired: true}
	}
	if r == nil {
		return RefResolution{CanonicalID: ref, MatchedBy: MatchPassthrough}
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return RefResolution{CanonicalID: ref, MatchedBy: MatchPassthrough}
	}
	if shortid.IsRetiredInputForm(ref) {
		// Precedence 2: the retired forms (full harness id, #1745 hash
		// short id) never resolve — the caller must use the phrase.
		return RefResolution{FormatRetired: true}
	}
	if shortid.IsShortIDForm(ref) {
		id, err := r.FindSessionByShortID(ctx, workspaceID, ref)
		if err == nil && id != "" {
			return RefResolution{CanonicalID: id, MatchedBy: MatchShortID, ShortID: shortid.Normalize(ref)}
		}
		// Miss (or transient error): phrase-shaped → pass through. The
		// adapter stays the authority; its 404-class verdict carries
		// the suggestions.
		return RefResolution{CanonicalID: ref, MatchedBy: MatchPassthrough}
	}
	// Alias-form: must resolve or refuse — EXCEPT on a DB error,
	// which degrades to passthrough exactly like the short-id branch
	// (review r1 finding 5: a 5xx must never masquerade as a miss and
	// answer a 404-with-suggestions). The outcome is FLAGGED so
	// downstream surfaces can refuse writes for refs the seam could
	// never accept as ids (review r2 finding B: a passthrough title
	// must never reach the registration seam and mint a ghost row
	// keyed by title text).
	matches, err := r.FindSessionsByAlias(ctx, workspaceID, ref)
	if err != nil {
		return RefResolution{CanonicalID: ref, MatchedBy: MatchPassthrough, DegradedLookup: true}
	}
	if len(matches) == 0 {
		return RefResolution{UnresolvedAlias: true}
	}
	if len(matches) > 1 {
		return RefResolution{AmbiguousAlias: true, AliasMatches: matches}
	}
	return RefResolution{
		CanonicalID: matches[0].ID,
		MatchedBy:   MatchAlias,
		ShortID:     matches[0].ShortID,
	}
}

// SuggestionsFor computes the §4.6 did-you-mean payload for a failed
// ref: workspace-scoped candidates first (the complete indexed set —
// #1886 removed the listing's row cap, so a suggestion pool can no
// longer be blind to rows past the old 100), then — only when nothing
// scores and the requester is known — an exact-match pass over the
// requester's OTHER authorized workspaces (one bounded query;
// suggestions never reveal a row the caller cannot already list).
// Best-effort by contract: any error path returns fewer or no
// suggestions, never fails the caller.
func SuggestionsFor(ctx context.Context, r RefResolver, userID, workspaceID, ref string) []sessionref.Suggestion {
	if r == nil || strings.TrimSpace(ref) == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var out []sessionref.Suggestion
	if rows, err := r.ListSessionIndex(cctx, workspaceID); err == nil {
		cands := make([]sessionref.Candidate, 0, len(rows))
		for _, row := range rows {
			cands = append(cands, sessionref.Candidate{
				// InternalID (the harness full id): a ranking-only key
				// (sessionref.Suggestion.SessionID is json:"-" — it
				// never reaches the wire); gives degraded (unminted)
				// rows a ranking identifier instead of an empty one.
				SessionID:  row.InternalID,
				ShortID:    row.ShortID,
				Title:      row.Title,
				Workspace:  workspaceID,
				LastActive: LastActiveOf(row),
			})
		}
		out = sessionref.Rank(ref, cands)
	}
	if len(out) > 0 || userID == "" {
		return out
	}
	ids, err := r.ListWorkspaceIDsByOwner(cctx, userID)
	if err != nil || len(ids) == 0 {
		return out
	}
	others := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != workspaceID {
			others = append(others, id)
		}
	}
	if len(others) == 0 {
		return out
	}
	if rows, err := r.FindRefCandidatesAcrossWorkspaces(cctx, others, ref); err == nil && len(rows) > 0 {
		for _, row := range rows {
			s := sessionref.Suggestion{
				Title:     row.Title,
				ShortID:   row.ShortID,
				SessionID: row.ID,
				Workspace: row.Workspace,
			}
			if t := LastActiveOf(row); !t.IsZero() {
				utc := t.UTC()
				s.LastActive = &utc
			}
			out = append(out, s)
		}
	}
	// The cross-workspace tail is exact hits, so its order is
	// last-active DESC (the payload's deterministic tiebreak), then
	// workspace/session id as the final stable key — ALWAYS, not only
	// when the cap engages (review r2 finding A: with 1–3 matches the
	// DB return order is unspecified; this sort is the single source
	// of determinism). Ruling 8's "Top-3, always" then caps the whole
	// payload (review r1 finding 4).
	cross := out
	sort.SliceStable(cross, func(i, j int) bool {
		a, b := cross[i], cross[j]
		if !sameTime(a.LastActive, b.LastActive) {
			return later(a.LastActive, b.LastActive)
		}
		if a.Workspace != b.Workspace {
			return a.Workspace < b.Workspace
		}
		return a.SessionID < b.SessionID
	})
	if len(out) > sessionref.MaxSuggestions {
		out = out[:sessionref.MaxSuggestions]
	}
	return out
}

// sameTime/later compare optional timestamps for the deterministic
// cross-workspace tail sort.
func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func later(a, b *time.Time) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	return a.After(*b)
}

// LastActiveOf picks a row's freshest activity timestamp (never zero
// when either exists) for ranking + payload. Shared with the edge
// middleware so every payload path uses one semantics.
func LastActiveOf(row types.SessionListItem) time.Time {
	switch {
	case row.LastMessageAt != nil && row.LastSeenAt != nil:
		if row.LastMessageAt.After(*row.LastSeenAt) {
			return *row.LastMessageAt
		}
		return *row.LastSeenAt
	case row.LastMessageAt != nil:
		return *row.LastMessageAt
	case row.LastSeenAt != nil:
		return *row.LastSeenAt
	default:
		return time.Time{}
	}
}
