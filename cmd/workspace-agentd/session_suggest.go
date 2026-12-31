// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// --- #1663: near-miss session-id suggestions --------------------------------
//
// Root cause of the incident (evidence in the PR body): the caller's
// model re-typed a live 30-char session id with ONE character dropped,
// in two different variants across attempts. Every platform surface
// carried the full id byte-exactly; the bare "not found" error was the
// only reply — and it gave the caller no signal that a near-identical
// LIVE session existed. An hour was lost diagnosing a "zombie" session
// that was addressable the whole time.
//
// This layer converts that failure into an immediate self-correction:
// when a session id fails by-ID resolution, the workspace's live id
// inventory is consulted ONCE and a did-you-mean clause is appended to
// the error. SUGGEST-ONLY by design — nothing is ever auto-corrected,
// re-addressed, or delivered on a guess (misdelivery risk; destructive
// verbs must never act on a near-match). The clause is advisory: any
// failure to compute it degrades to the legacy bare error.

// suggestMaxEdits bounds how close a live id must be to the requested
// (unresolvable) id to be offered: distance 1 covers the observed
// single-character drops/inserts/substitutions; distance 2 also covers
// an adjacent transposition or a double drop (plain Levenshtein — a
// transposition scores 2, not 1). Three or more edits between 30-char
// mixed-case ids is noise, not a typo.
const suggestMaxEdits = 2

// suggestSessionID returns a did-you-mean clause for a session id that
// failed by-ID resolution, computed against the workspace's live id
// inventory; "" when there is nothing useful to say (no near candidate,
// the id actually resolves, or the inventory is empty). Deterministic:
// a unique closest candidate is named; a tie names all tied candidates
// and never picks one. The inventory is list-based (#1452 caveat): a
// near-match hidden from GET /session cannot be suggested — best-effort
// by design, never a substitute for the exact id.
func suggestSessionID(requested string, ids []string) string {
	if requested == "" {
		return ""
	}
	minDist := suggestMaxEdits + 1
	var atMin []string
	for _, id := range ids {
		if id == "" || id == requested {
			continue
		}
		d := editDistanceBounded(requested, id, suggestMaxEdits)
		if d > suggestMaxEdits {
			continue
		}
		switch {
		case d < minDist:
			minDist, atMin = d, []string{id}
		case d == minDist:
			atMin = append(atMin, id)
		}
	}
	switch len(atMin) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf(" — did you mean %s? (your id differs by %d character%s; re-copy the exact id from session_list / session_metadata)",
			replicaPhraseOrLabel(atMin[0]), minDist, pluralEdits(minDist))
	default:
		sort.Strings(atMin)
		shown := make([]string, 0, len(atMin))
		for _, id := range atMin {
			shown = append(shown, replicaPhraseOrLabel(id))
		}
		return fmt.Sprintf(" — %d workspace sessions are within %d edits of that id (%s); none was used — re-copy the exact id from session_list / session_metadata",
			len(atMin), suggestMaxEdits, strings.Join(shown, ", "))
	}
}

func pluralEdits(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// sessionSuggestClause is the #1667 clause generalized per design
// 0066 §4.6: one bounded GET /session on the failure path, candidates
// = the replica's short ids + the harness ids + the live titles and
// slugs. Best-effort — any error returns "" (the suggestion must
// never fail, delay beyond the one fetch, or mask the original
// error). The output keeps the #1667 text style; suggestSessionID
// (id-only, ids already in hand) remains for the metadata path whose
// clause is pinned separately.
func sessionSuggestClause(ctx context.Context, client agent.SeamClient, requestedID string) string {
	sessions, err := client.SessionList(ctx)
	if err != nil {
		return ""
	}
	return suggestRefClauseFrom(requestedID, sessions)
}

// isSessionNotFoundErr recognizes the typed not-found verdict: a seam
// boundary DECLARED agent.ErrSessionNotFound in the error's wrap
// chain — the opencode arm's agent.SessionNotFoundError carrier
// (session-addressed GET/POST/PATCH routes, the platform-indexed
// archive/delete automation twins, Abort), the pi arm's errPiSessionGone,
// the V2 wire's ErrV2SessionNotFound. #2190 retired the pre-typed
// substring match ("status 404:" / "returned 404:") — the same rot
// class as the 429-signature lesson: string-matched classification
// breaks the day an error shape changes, and it FALSELY classified
// any coincidental 404 text (a list outage is not an id-typo verdict).
// errors.Is walks the chain, so a verdict reshaped by intermediate
// wrapping still classifies; a bare 404 status without the declared
// verdict does not. The suggestion clause is appended ONLY on
// not-found: transport failures and 5xx keep their original text
// (an unreachable server is not a typo, and a suggestion there would
// train callers to ignore real errors).
func isSessionNotFoundErr(err error) bool {
	return errors.Is(err, agent.ErrSessionNotFound)
}

// editDistanceBounded is Levenshtein distance with an early exit: once
// every cell of the current row exceeds bound, the distance cannot come
// back under it, so bound+1 is returned immediately. Ids are capped at
// 128 chars by the seam's validation pattern; the bounded loop keeps
// the failure path O(len·len) worst case and usually far less.
func editDistanceBounded(a, b string, bound int) int {
	la, lb := len(a), len(b)
	if la == 0 {
		if lb <= bound {
			return lb
		}
		return bound + 1
	}
	if lb == 0 {
		if la <= bound {
			return la
		}
		return bound + 1
	}
	if abs(la-lb) > bound {
		return bound + 1
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		rowMin := curr[0]
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min3(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
			if curr[j] < rowMin {
				rowMin = curr[j]
			}
		}
		if rowMin > bound {
			return bound + 1
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

func min3(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
