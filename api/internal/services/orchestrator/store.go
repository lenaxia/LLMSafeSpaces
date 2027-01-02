// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package orchestrator owns the workspace orchestrator pointer
// (tsk-junior-henna-wounds): every workspace has exactly one orchestrator
// session, recorded as workspaces.orchestrator_session_id. The pointer
// is a single column, so "at most one" is structural; every move is a
// compare-and-set. The formal model is spec/tla/WorkspaceOrchestrator.tla.
package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PendingValue is the pointer's "being provisioned" sentinel. No harness
// session id is ever this string.
const PendingValue = "pending"

// Pointer is the raw column value: Valid=false is unset (a workspace
// created before the release, until its backfill pass).
type Pointer struct {
	Value string
	Valid bool
}

// Unset is the NULL pointer.
var Unset = Pointer{}

// PendingPointer is the "being provisioned" pointer.
var PendingPointer = Pointer{Value: PendingValue, Valid: true}

// SessionPointer names a session.
func SessionPointer(id string) Pointer { return Pointer{Value: id, Valid: true} }

// IsPending reports the "being provisioned" state.
func (p Pointer) IsPending() bool { return p.Valid && p.Value == PendingValue }

// SessionID returns the designated session id, or "" when unset/pending.
func (p Pointer) SessionID() string {
	if !p.Valid || p.Value == PendingValue {
		return ""
	}
	return p.Value
}

// State is the pointer plus how it last moved.
type State struct {
	Pointer   Pointer
	Note      string
	ChangedAt *time.Time
}

// Ineligibility reasons (the 422 orchestrator_ineligible body's reason).
const (
	ReasonNotFound   = "session_not_found"
	ReasonTombstoned = "session_deleted"
	ReasonChild      = "child_session"
	ReasonBoard      = "board_owned"
	ReasonRoutine    = "routine_owned"
	ReasonArchived   = "archived"
)

// Store is the SQL half. Every method is a single statement.
type Store struct {
	DB *sql.DB
}

// ErrWorkspaceNotFound reports an absent or soft-deleted workspace row.
var ErrWorkspaceNotFound = errors.New("workspace not found")

// Get reads the pointer.
func (s *Store) Get(ctx context.Context, workspaceID string) (State, error) {
	var st State
	var v, note sql.NullString
	var at sql.NullTime
	err := s.DB.QueryRowContext(ctx,
		`SELECT orchestrator_session_id, orchestrator_note, orchestrator_changed_at
		   FROM workspaces WHERE id::text = $1 AND deleted_at IS NULL`, workspaceID).Scan(&v, &note, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return st, ErrWorkspaceNotFound
	}
	if err != nil {
		return st, err
	}
	st.Pointer = Pointer{Value: v.String, Valid: v.Valid}
	st.Note = note.String
	if at.Valid {
		t := at.Time
		st.ChangedAt = &t
	}
	return st, nil
}

// CAS moves the pointer from expected to next. ok=false means another
// writer moved it first; current then carries the value it holds.
func (s *Store) CAS(ctx context.Context, workspaceID string, expected, next Pointer, note string) (ok bool, current Pointer, err error) {
	var exp, nxt sql.NullString
	if expected.Valid {
		exp = sql.NullString{String: expected.Value, Valid: true}
	}
	if next.Valid {
		nxt = sql.NullString{String: next.Value, Valid: true}
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE workspaces
		    SET orchestrator_session_id = $3,
		        orchestrator_note = NULLIF($4, ''),
		        orchestrator_changed_at = now()
		  WHERE id::text = $1 AND deleted_at IS NULL
		    AND orchestrator_session_id IS NOT DISTINCT FROM $2`,
		workspaceID, exp, nxt, note)
	if err != nil {
		return false, Pointer{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, Pointer{}, err
	}
	if n == 1 {
		return true, next, nil
	}
	st, err := s.Get(ctx, workspaceID)
	if err != nil {
		return false, Pointer{}, err
	}
	return false, st.Pointer, nil
}

// ResolveSession maps a ref (harness id or short id) to the harness id of
// a live index row in THIS workspace. "" when none.
func (s *Store) ResolveSession(ctx context.Context, workspaceID, ref string) (string, error) {
	var id string
	err := s.DB.QueryRowContext(ctx,
		`SELECT session_id FROM session_index
		  WHERE workspace_id = $1 AND (session_id = $2 OR short_id = $2) AND deleted_at IS NULL
		  ORDER BY (session_id = $2) DESC LIMIT 1`, workspaceID, ref).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// Ineligible returns "" when the session may be designated, else the
// reason: it must be in this workspace, top-level, not board-, routine-,
// workflow- or carrier-owned, not archived and not tombstoned.
func (s *Store) Ineligible(ctx context.Context, workspaceID, sessionID string) (string, error) {
	var tomb bool
	if err := s.DB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM session_tombstones WHERE workspace_id = $1 AND session_id = $2)`,
		workspaceID, sessionID).Scan(&tomb); err != nil {
		return "", err
	}
	if tomb {
		return ReasonTombstoned, nil
	}
	var parent, origin, kind sql.NullString
	var archived bool
	err := s.DB.QueryRowContext(ctx,
		`SELECT si.parent_session_id, si.archived, so.origin, so.kind
		   FROM session_index si
		   LEFT JOIN session_origins so
		     ON so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
		  WHERE si.workspace_id = $1 AND si.session_id = $2 AND si.deleted_at IS NULL`,
		workspaceID, sessionID).Scan(&parent, &archived, &origin, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return ReasonNotFound, nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case parent.Valid && parent.String != "":
		return ReasonChild, nil
	case origin.String == "worker":
		return ReasonBoard, nil
	case origin.String == "routine" || origin.String == "workflow" || kind.String == "carrier":
		return ReasonRoutine, nil
	case archived:
		return ReasonArchived, nil
	}
	return "", nil
}

// eligibleWhere is Ineligible's predicate as SQL over session_index si.
const eligibleWhere = `si.workspace_id = $1
	   AND si.deleted_at IS NULL
	   AND (si.parent_session_id IS NULL OR si.parent_session_id = '')
	   AND NOT si.archived
	   AND NOT EXISTS (SELECT 1 FROM session_tombstones st
	                   WHERE st.workspace_id = si.workspace_id AND st.session_id = si.session_id)
	   AND NOT EXISTS (SELECT 1 FROM session_origins so
	                   WHERE so.session_id = si.session_id AND so.workspace_id::text = si.workspace_id
	                     AND (so.origin IN ('worker', 'routine', 'workflow') OR so.kind = 'carrier'))`

// MostRecentEligible is the backfill's candidate ("" when none): among
// the eligible sessions active in the last day, the one with the most
// history; else the most recently active. Plain recency alone would pick
// a top-level session the orchestrator itself spawned with create_session
// (those carry no origin mark), while the session the user has been
// running as the orchestrator is the long-lived, history-heavy one.
func (s *Store) MostRecentEligible(ctx context.Context, workspaceID string) (string, error) {
	var id string
	err := s.DB.QueryRowContext(ctx,
		`SELECT si.session_id FROM session_index si
		  WHERE `+eligibleWhere+`
		  ORDER BY (si.last_message_at >= now() - interval '24 hours') DESC NULLS LAST,
		           CASE WHEN si.last_message_at >= now() - interval '24 hours' THEN si.message_count END DESC NULLS LAST,
		           si.last_message_at DESC NULLS LAST, si.created_at DESC NULLS LAST, si.session_id
		  LIMIT 1`, workspaceID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// WorkspaceRoleSlug is the workspace's agent-role slug ("" when none).
func (s *Store) WorkspaceRoleSlug(ctx context.Context, workspaceID string) (string, error) {
	var slug string
	err := s.DB.QueryRowContext(ctx,
		`SELECT ar.slug FROM workspace_prompts wp JOIN agent_roles ar ON ar.id = wp.agent_role_id
		  WHERE wp.workspace_id::text = $1`, workspaceID).Scan(&slug)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return slug, err
}

// IsTombstoned reports a durable tombstone for the session.
func (s *Store) IsTombstoned(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	var tomb bool
	err := s.DB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM session_tombstones WHERE workspace_id = $1 AND session_id = $2)`,
		workspaceID, sessionID).Scan(&tomb)
	if err != nil {
		return false, fmt.Errorf("orchestrator: tombstone lookup: %w", err)
	}
	return tomb, nil
}

// ShortIDOf returns the session's short id (phrase), "" when unminted.
func (s *Store) ShortIDOf(ctx context.Context, workspaceID, sessionID string) (string, error) {
	var short sql.NullString
	err := s.DB.QueryRowContext(ctx,
		`SELECT short_id FROM session_index WHERE workspace_id = $1 AND session_id = $2 AND deleted_at IS NULL`,
		workspaceID, sessionID).Scan(&short)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return short.String, err
}
