// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// phrase_read.go — #1922: read-time session-phrase translation at the
// Service's PUBLIC-read edge. The stored rows stay canonical forever:
// scanTask keeps copying t.assignee_session verbatim (the bounce
// aborter, the reconciler, the stillborn guard, the halt/resume
// messenger, and the spawn stamp all consume the canonical harness id),
// and board_events.actor stays byte-identical (append-only evidence).
// Translation happens ONLY on the in-memory copies a public read (or a
// write echo, or the SSE projection) hands to a handler — covering the
// REST surface and the manager MCP pass-through in one seam.
//
// The same translation covers implementer_session (owner ruling
// 2026-10-29: the read edges expose the #1959 bounce identity so the
// board card/drawer links to the implementer's session — the same
// phrase machinery, the same degrade flags).
//
// Unknown-session posture (owner decision 2026-12-31, full session ids
// retired): a session the index does not know yet is OBSERVED through
// the session registry (the single writer — an unknown id is queued
// for the adopter, which probes the harness and Creates the row only
// for a live session) and the field is OMITTED from this read. A raw
// harness id never reaches a board response; the next read after the
// adopter lands carries the phrase.

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// PhraseQueryer is the minimal consult surface the bounded lookup needs
// (satisfied by the board pool, pgx pools/txs generally).
type PhraseQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// LookupSessionPhrases resolves raw harness session ids to their minted
// #1756 phrases within ONE workspace — the ruling's bounded lookup
// (session_index keyed on the project's target workspace; no
// cross-workspace fan-out). Sessions the index does not know are simply
// absent from the map; the CALLER owns the unknown posture (omit the
// field). A consult failure logs and returns nil — the read degrades,
// never errors (the translation is a presentation concern).
func LookupSessionPhrases(ctx context.Context, q PhraseQueryer, workspaceID string, sessions []string) map[string]string {
	if workspaceID == "" || len(sessions) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		SELECT session_id, short_id FROM session_index
		WHERE workspace_id=$1 AND short_id IS NOT NULL AND session_id = ANY($2)`,
		workspaceID, sessions)
	if err != nil {
		slog.WarnContext(ctx, "board: phrase lookup failed — unknown session fields are omitted",
			"workspaceID", workspaceID, "err", err.Error())
		return nil
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var sid, phrase string
		if err := rows.Scan(&sid, &phrase); err == nil && phrase != "" {
			out[sid] = phrase
		}
	}
	if err := rows.Err(); err != nil {
		// Truncated consult: what landed is used (safe direction — the
		// missed sessions' fields are omitted), but never silently.
		slog.WarnContext(ctx, "board: phrase lookup truncated — missed session fields are omitted",
			"workspaceID", workspaceID, "err", err.Error())
	}
	return out
}

// LookupSessionIDByPhrase resolves a #1756 phrase to its RAW harness
// session id within one workspace — the reverse of LookupSessionPhrases
// and FindSessionByShortID's exact consult (the same session_index
// registry the SessionRefResolution middleware and the pod-side replica
// read). "" = no live session holds the phrase; consult errors propagate
// (the caller owns the degraded posture). #1959c: the bounce path's
// consumption-side resolution — the engine's raw-keyed turn-evidence
// pre-check and the delivery seam both key on the harness id, while the
// stored implementer identity may be the phrase (durable identity,
// #1850/#1816).
func LookupSessionIDByPhrase(ctx context.Context, q PhraseQueryer, workspaceID, phrase string) (string, error) {
	if workspaceID == "" || phrase == "" {
		return "", nil
	}
	rows, err := q.Query(ctx,
		`SELECT session_id FROM session_index WHERE workspace_id=$1 AND lower(short_id)=$2`,
		workspaceID, shortid.Normalize(phrase))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var raw string
	if rows.Next() {
		if err := rows.Scan(&raw); err != nil {
			return "", err
		}
	}
	return raw, rows.Err()
}

// TranslateActorSessionPhrase rewrites one actor JSON blob's
// session_id to its phrase form at READ time (board_events.actor is
// append-only — the stored row is never rewritten). A session the
// phrase map does not know has its session_id REMOVED from the copy —
// a raw harness id is never emitted (full session ids are retired).
// Blobs without a session_id (user/system actors on session-less
// surfaces) and already-translated phrases return byte-identical (the
// #1817 piece-3 double-translation guard).
func TranslateActorSessionPhrase(raw []byte, phrases map[string]string) []byte {
	if len(raw) == 0 {
		return raw
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return raw
	}
	sid, _ := m["session_id"].(string)
	if sid == "" || shortid.IsShortIDForm(sid) {
		return raw
	}
	if phrase, ok := phrases[sid]; ok && phrase != "" {
		m["session_id"] = phrase
	} else {
		delete(m, "session_id")
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

// PayloadAssigneeIDs extracts the raw harness session ids found under
// assignee_session / implementer_session keys in a board event payload
// (delete/cascade task snapshots embed the full row). Bounded by the
// payload's size; used to key ONE phrase consult at the SSE emission
// edge.
func PayloadAssigneeIDs(payload []byte) []string {
	var root any
	if err := json.Unmarshal(payload, &root); err != nil {
		return nil
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch n := v.(type) {
		case map[string]any:
			for _, key := range payloadSessionKeys {
				if sid, ok := n[key].(string); ok && sid != "" && !shortid.IsShortIDForm(sid) {
					out = append(out, sid)
				}
			}
			for _, child := range n {
				walk(child)
			}
		case []any:
			for _, child := range n {
				walk(child)
			}
		}
	}
	walk(root)
	return out
}

// payloadSessionKeys are the task-snapshot session fields the SSE
// emission edge translates (assignee + the #1959 implementer, exposed
// on reads by the 2026-10-29 ruling).
var payloadSessionKeys = []string{"assignee_session", "implementer_session"}

// TranslatePayloadAssignees rewrites every assignee_session /
// implementer_session value in a board event payload (task snapshots)
// to its phrase form at EMISSION — the in-memory frame copy only; the
// stored payload stays canonical. A session the phrase map does not
// know has its field REMOVED from the copy (a raw harness id is never
// emitted). Payloads without translatable ids return byte-identical.
func TranslatePayloadAssignees(payload []byte, phrases map[string]string) []byte {
	if len(payload) == 0 || len(PayloadAssigneeIDs(payload)) == 0 {
		return payload
	}
	var root any
	if err := json.Unmarshal(payload, &root); err != nil {
		return payload
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch n := v.(type) {
		case map[string]any:
			for _, key := range payloadSessionKeys {
				if sid, ok := n[key].(string); ok && sid != "" && !shortid.IsShortIDForm(sid) {
					if phrase, known := phrases[sid]; known && phrase != "" {
						n[key] = phrase
					} else {
						delete(n, key)
					}
				}
			}
			for k, child := range n {
				n[k] = walk(child)
			}
			return n
		case []any:
			for i, child := range n {
				n[i] = walk(child)
			}
			return n
		}
		return v
	}
	out, err := json.Marshal(walk(root))
	if err != nil {
		return payload
	}
	return out
}

// translateTaskReads rewrites the assignee_session AND
// implementer_session fields of the given in-memory task copies to the
// phrase form, or omits them when the session is unknown (observed for
// adoption — see the file header). One project→workspace query for the
// batch, then one bounded session_index consult per DISTINCT target
// workspace (both fields share the consult — the implementer lives in
// the same workspace as the assignee by construction: it IS a prior
// assignee of the row). Canonical store rows are never touched — only
// these response copies.
func (s *Service) translateTaskReads(ctx context.Context, tasks ...*Task) {
	// The pending_input usability seam (tsk-smooth-myriad-remembers): a
	// flagged row's echo carries the frozen-state exit note — the write
	// echo is the FIRST surface a frozen worker sees (the flag-op's own
	// response, the move/verdict refusals' echo) — populated here so
	// every read edge (echoes included) names the clear paths. Pure and
	// idempotent; see stage.go's decoratePendingInputExit.
	for _, t := range tasks {
		decoratePendingInputExit(t)
	}
	byProject := map[string][]*Task{}
	for _, t := range tasks {
		if t == nil || !taskNeedsPhraseTranslation(t) {
			continue
		}
		byProject[t.ProjectID] = append(byProject[t.ProjectID], t)
	}
	if len(byProject) == 0 {
		return
	}
	projectIDs := make([]string, 0, len(byProject))
	for pid := range byProject {
		projectIDs = append(projectIDs, pid)
	}
	wsByProject := map[string]string{}
	rows, err := s.q().Query(ctx,
		`SELECT id::text, coalesce(target_workspace_id::text,'') FROM projects WHERE id = ANY($1::uuid[])`,
		projectIDs)
	if err != nil {
		slog.WarnContext(ctx, "board: read-edge workspace resolve failed — session fields are omitted", "err", err.Error())
	} else {
		for rows.Next() {
			var pid, ws string
			if err := rows.Scan(&pid, &ws); err == nil {
				wsByProject[pid] = ws
			}
		}
		if err := rows.Err(); err != nil {
			// Truncated project resolve: the missed projects' session
			// fields are omitted (safe direction) — logged, never silent.
			slog.WarnContext(ctx, "board: read-edge workspace resolve truncated — missed tasks' session fields are omitted", "err", err.Error())
		}
		rows.Close()
	}

	// Group the distinct raw ids per workspace, then one bounded consult
	// per workspace. Both session fields ride the SAME consult set.
	pending := map[string]map[string]bool{}
	for pid, ts := range byProject {
		ws := wsByProject[pid]
		if ws == "" {
			continue
		}
		if pending[ws] == nil {
			pending[ws] = map[string]bool{}
		}
		for _, t := range ts {
			for _, sid := range []string{t.AssigneeSession, t.ImplementerSession} {
				if rawSessionField(sid) {
					pending[ws][sid] = true
				}
			}
		}
	}
	phrases := map[string]string{}
	for ws, ids := range pending {
		for sid, phrase := range s.resolveSessionPhrases(ctx, ws, keysOf(ids)) {
			phrases[sid] = phrase
		}
	}

	for _, ts := range byProject {
		for _, t := range ts {
			// Each field translates independently — the implementer's
			// registration window differs from the live assignee's.
			if rawSessionField(t.AssigneeSession) {
				t.assigneeRef = t.AssigneeSession
			}
			t.AssigneeSession = translateSessionField(t.AssigneeSession, phrases)
			t.ImplementerSession = translateSessionField(t.ImplementerSession, phrases)
		}
	}
}

// resolveSessionPhrases is the read edges' one phrase consult for a
// workspace's raw session ids: the bounded session_index lookup, then —
// for the ids it misses — the session registry's Observe (the single
// writer, anti-entropy ID1: it fills an existing row's missing phrase,
// or queues an unknown id for the adopter's probe-then-Create). Ids
// still unresolved are absent from the map; the callers omit them.
func (s *Service) resolveSessionPhrases(ctx context.Context, workspaceID string, sessions []string) map[string]string {
	phrases := LookupSessionPhrases(ctx, s.q(), workspaceID, sessions)
	if phrases == nil {
		phrases = map[string]string{}
	}
	if s.sessionIndex == nil || workspaceID == "" {
		return phrases
	}
	observed := 0
	for _, sid := range sessions {
		if _, ok := phrases[sid]; ok {
			continue
		}
		if observed >= sessionObserveBudget {
			break
		}
		observed++
		if phrase := s.sessionIndex.Observe(ctx, workspaceID, sid); phrase != "" {
			phrases[sid] = phrase
		}
	}
	return phrases
}

// sessionObserveBudget bounds one read's registry observations (each is
// one DB statement; the adopter queue coalesces the unknown ids).
const sessionObserveBudget = 25

func keysOf(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}

// taskNeedsPhraseTranslation reports whether ANY of the task's session
// fields still carry a raw harness id needing the phrase consult.
func taskNeedsPhraseTranslation(t *Task) bool {
	return rawSessionField(t.AssigneeSession) || rawSessionField(t.ImplementerSession)
}

// rawSessionField reports whether the session value is a non-empty raw
// harness id (phrase-form values are already translated).
func rawSessionField(sid string) bool {
	return sid != "" && !shortid.IsShortIDForm(sid)
}

// translateSessionField resolves one session field against the phrase
// map: the phrase when known, else "" — the field is omitted (a raw
// harness id is never emitted). Empty and phrase-form fields pass
// through.
func translateSessionField(sid string, phrases map[string]string) string {
	if !rawSessionField(sid) {
		return sid
	}
	return phrases[sid]
}

// translateHealthLeases rewrites HealthLease response copies the same
// way; wsFor resolves each lease's project to its target workspace
// (the user-scoped health passes its map, the workspace-scoped health
// a constant closure).
func (s *Service) translateHealthLeases(ctx context.Context, leases []HealthLease, wsFor func(projectID string) string) {
	sessionsByWS := map[string]map[string]bool{}
	for i := range leases {
		if !rawSessionField(leases[i].AssigneeSession) {
			continue
		}
		ws := wsFor(leases[i].ProjectID)
		if ws == "" {
			continue
		}
		if sessionsByWS[ws] == nil {
			sessionsByWS[ws] = map[string]bool{}
		}
		sessionsByWS[ws][leases[i].AssigneeSession] = true
	}
	phrases := map[string]string{}
	for ws, ids := range sessionsByWS {
		for sid, phrase := range s.resolveSessionPhrases(ctx, ws, keysOf(ids)) {
			phrases[sid] = phrase
		}
	}
	for i := range leases {
		leases[i].AssigneeSession = translateSessionField(leases[i].AssigneeSession, phrases)
	}
}

// translateEventReads translates the actor blobs AND the payload
// snapshots of an event batch at read time (TaskEvents): the task's
// project resolves the workspace (bounded — one project read + one
// consult), each actor's session_id becomes the phrase or is omitted, and every task-snapshot session field
// (assignee_session/implementer_session — delete/cascade payloads embed
// the full row, 2026-10-29 owner ruling: implementer_session is on the
// wire now, so the same posture covers it here too) translates
// through the SAME consult. The STORED rows are never rewritten.
func (s *Service) translateEventReads(ctx context.Context, projectID string, events []Event) {
	sessions := map[string]bool{}
	for _, ev := range events {
		if len(ev.Actor) > 0 {
			var m map[string]any
			if err := json.Unmarshal(ev.Actor, &m); err == nil && m != nil {
				if sid, _ := m["session_id"].(string); sid != "" && !shortid.IsShortIDForm(sid) {
					sessions[sid] = true
				}
			}
		}
		// Payload snapshots: the delete/cascade legs embed the task row
		// verbatim — both session fields ride one collector.
		for _, sid := range PayloadAssigneeIDs(ev.Payload) {
			sessions[sid] = true
		}
	}
	if len(sessions) == 0 {
		return
	}
	var ws string
	if err := s.q().QueryRow(ctx,
		`SELECT coalesce(target_workspace_id::text,'') FROM projects WHERE id=$1::uuid`, projectID).
		Scan(&ws); err != nil {
		slog.WarnContext(ctx, "board: events workspace resolve failed — unknown session fields are omitted",
			"projectID", projectID, "err", err.Error())
	}
	// ws == "" (workspace-less project): no consult possible — the
	// actors' and snapshots' session fields are omitted through the
	// empty phrase map; not an error condition, nothing to log.
	phrases := s.resolveSessionPhrases(ctx, ws, keysOf(sessions))
	for i := range events {
		events[i].Actor = TranslateActorSessionPhrase(events[i].Actor, phrases)
		events[i].Payload = TranslatePayloadAssignees(events[i].Payload, phrases)
	}
}
