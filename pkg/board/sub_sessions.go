// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// sub_sessions.go — design 0076 §4/§9: the subscriber IDENTITY consult
// at the addressed surfaces. The registry stores the canonical raw
// harness session id (phrases never stored — the #1816 discipline);
// the surfaces that admit an edge resolve the caller-supplied ref (a
// #1756 phrase OR a raw id) through session_index — ONE bounded,
// workspace-scoped consult that carries liveness, the did-you-mean
// posture on a miss, and §4's subtask exclusion (session_index's
// parent_session_id: subtasks return synchronously to their parent
// and never take wake-up turns, 0071 §7 mirrored).

import (
	"context"
	"fmt"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// ResolveSubscriberSession resolves one subscriber ref (a #1756 phrase
// or a raw harness session id) to the canonical raw id within ONE
// workspace — the admission surfaces' single session_index consult:
// liveness (an unknown ref is a loud 404 with did-you-mean suggestions
// from the workspace's own sessions — the #1663 discipline) and the
// subtask exclusion (a row carrying parent_session_id refuses with
// GuardSubscriberSubtask). A death-marked row (deleted_at, #1882) is
// as absent as a miss — a dead session takes no wake-up turns.
func ResolveSubscriberSession(ctx context.Context, q PhraseQueryer, workspaceID, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if workspaceID == "" || ref == "" {
		return "", &GuardError{Code: GuardInput, Detail: "subscriber session ref is required"}
	}
	rows, err := q.Query(ctx, `
		SELECT session_id, (parent_session_id IS NOT NULL)
		FROM session_index
		WHERE workspace_id=$1 AND deleted_at IS NULL
		  AND (session_id=$2 OR lower(short_id)=$3)`,
		workspaceID, ref, shortid.Normalize(ref))
	if err != nil {
		return "", err
	}
	defer rows.Close() //nolint:errcheck // read-only consult
	var raw string
	var subtask bool
	if rows.Next() {
		if err := rows.Scan(&raw, &subtask); err != nil {
			return "", err
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if raw == "" {
		return "", &NotFoundError{
			Item:        "session",
			Identifier:  ref,
			Suggestions: SubscriberSessionSuggestions(ctx, q, workspaceID, ref),
		}
	}
	if subtask {
		return "", &GuardError{Code: GuardSubscriberSubtask, Detail: fmt.Sprintf(
			"cannot subscribe: session %s is a subtask (subagents return to their parent, never take wake-up turns)", emitSubscriberRef(raw, ref))}
	}
	return raw, nil
}

// SubscriberSessionSuggestions renders the did-you-mean set for one
// unknown subscriber ref — the workspace's live short ids scored
// against the requested spelling (suggestTop3's #1663 machinery).
// Consult failures degrade to no suggestions (never break the
// refusal, which is already loud).
func SubscriberSessionSuggestions(ctx context.Context, q PhraseQueryer, workspaceID, ref string) []string {
	rows, err := q.Query(ctx, `
		SELECT short_id FROM session_index
		WHERE workspace_id=$1 AND deleted_at IS NULL AND short_id IS NOT NULL`,
		workspaceID)
	if err != nil {
		return nil
	}
	defer rows.Close() //nolint:errcheck // read-only consult
	var cands []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil
		}
		if sid != "" {
			cands = append(cands, sid)
		}
	}
	if err := rows.Err(); err != nil {
		return nil
	}
	return suggestTop3(strings.TrimSpace(ref), cands)
}

// emitSubscriberRef renders the refusing row's address honestly: the
// phrase when the caller spelled one, the raw id otherwise.
func emitSubscriberRef(raw, requested string) string {
	if shortid.IsShortIDForm(requested) {
		return shortid.Normalize(requested)
	}
	return raw
}

// RenderSubscriberPhrases renders the surfaced rows' subscriber field
// (raw → phrase, degrade raw + flag) — the ONE post-read consult the
// list surfaces run. Returns (phraseByRaw, degradedRawIDs): a session
// the index does not know renders the raw id and joins the degraded
// set (the #1817/#1921 SSE-precedent posture: the frame is readable
// even when the phrase is cold; the flag names the degradation).
func RenderSubscriberPhrases(ctx context.Context, q PhraseQueryer, workspaceID string, raws []string) (map[string]string, []string) {
	out := map[string]string{}
	if workspaceID == "" || len(raws) == 0 {
		return out, raws
	}
	phrases := LookupSessionPhrases(ctx, q, workspaceID, raws)
	degraded := make([]string, 0, len(raws))
	for _, raw := range raws {
		if phrase, ok := phrases[raw]; ok && phrase != "" {
			out[raw] = phrase
		} else {
			out[raw] = raw
			degraded = append(degraded, raw)
		}
	}
	return out, degraded
}
