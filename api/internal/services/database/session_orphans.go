// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lenaxia/llmsafespaces/api/internal/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// Session anti-entropy S5: the kept-for-operator rows. A history-bearing
// session_index row whose session the harness no longer has is never
// auto-deleted (DefaultReapGuard). The reconcile pass records each
// definitive by-ID not-found verdict here; at the threshold the row is
// orphaned: listed, purgeable, and out of CountTopLevelSessions.

var _ interfaces.SessionOrphanStore = (*Service)(nil)

// ListSessionOrphanState returns the orphan bookkeeping of every visible
// row of the workspace that has any (confirmations > 0 or orphaned).
// Visible: not death-marked and not S4-tombstoned (a tombstoned row a
// racing writer re-inserted is the pass's hard-clean, never an orphan).
// Keyed by the harness session id.
func (s *Service) ListSessionOrphanState(ctx context.Context, workspaceID string) (map[string]types.SessionOrphanState, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT session_id, orphan_confirmations, orphaned_at FROM session_index
		 WHERE workspace_id = $1
		   AND deleted_at IS NULL
		   AND (orphan_confirmations > 0 OR orphaned_at IS NOT NULL)
		   AND NOT EXISTS (SELECT 1 FROM session_tombstones st
		                   WHERE st.workspace_id = session_index.workspace_id
		                     AND st.session_id = session_index.session_id)`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]types.SessionOrphanState{}
	for rows.Next() {
		var id string
		var st types.SessionOrphanState
		var at sql.NullTime
		if err := rows.Scan(&id, &st.Confirmations, &at); err != nil {
			return nil, err
		}
		if at.Valid {
			t := at.Time
			st.OrphanedAt = &t
		}
		out[id] = st
	}
	return out, rows.Err()
}

// RecordSessionOrphanConfirmation counts one definitive not-found verdict
// for the row and stamps orphaned_at when the count reaches threshold.
// Reports whether the row is orphaned after the write. A missing or
// death-marked row is a no-op (false).
func (s *Service) RecordSessionOrphanConfirmation(ctx context.Context, workspaceID, sessionID string, threshold int) (bool, error) {
	var orphaned bool
	err := s.DB.QueryRowContext(ctx,
		`UPDATE session_index SET
		   orphan_confirmations = orphan_confirmations + 1,
		   orphaned_at = CASE WHEN orphan_confirmations + 1 >= $3
		                      THEN COALESCE(orphaned_at, NOW()) ELSE orphaned_at END
		 WHERE workspace_id = $1 AND session_id = $2 AND deleted_at IS NULL
		 RETURNING orphaned_at IS NOT NULL`, workspaceID, sessionID, threshold).Scan(&orphaned)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return orphaned, err
}

// ClearSessionOrphan resets the row's orphan bookkeeping: the session
// was seen live (listed by the harness, or alive by ID), so it is
// counted again and no longer listed as orphaned.
func (s *Service) ClearSessionOrphan(ctx context.Context, workspaceID, sessionID string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE session_index SET orphan_confirmations = 0, orphaned_at = NULL
		 WHERE workspace_id = $1 AND session_id = $2
		   AND (orphan_confirmations > 0 OR orphaned_at IS NOT NULL)`, workspaceID, sessionID)
	return err
}

// ListOrphanedSessions returns the workspace's orphaned rows (orphaned_at
// set, not death-marked, not tombstoned), oldest confirmation first. The payload is the
// listing's shape: ID is the phrase when minted, InternalID the harness id.
func (s *Service) ListOrphanedSessions(ctx context.Context, workspaceID string) ([]types.SessionListItem, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT si.session_id, si.title, si.parent_session_id, si.last_message_at, si.message_count,
		        si.archived, si.short_id, si.created_at, si.orphaned_at, parent.short_id
		 FROM session_index si
		 LEFT JOIN session_index parent
		   ON parent.workspace_id = si.workspace_id AND parent.session_id = si.parent_session_id
		 WHERE si.workspace_id = $1
		   AND si.deleted_at IS NULL
		   AND si.orphaned_at IS NOT NULL
		   AND NOT EXISTS (SELECT 1 FROM session_tombstones st
		                   WHERE st.workspace_id = si.workspace_id AND st.session_id = si.session_id)
		 ORDER BY si.orphaned_at ASC, si.session_id ASC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]types.SessionListItem, 0)
	for rows.Next() {
		var item types.SessionListItem
		var title, parentID, shortID, parentShortID sql.NullString
		var lastMsg, createdAt, orphanedAt sql.NullTime
		if err := rows.Scan(&item.InternalID, &title, &parentID, &lastMsg, &item.MessageCount,
			&item.Archived, &shortID, &createdAt, &orphanedAt, &parentShortID); err != nil {
			return nil, err
		}
		item.Title = title.String
		item.ID = item.InternalID
		if shortID.Valid && shortID.String != "" {
			item.ShortID = shortID.String
			item.ID = shortID.String
		}
		if parentID.Valid {
			item.InternalParentID = parentID.String
			item.ParentID = parentID.String
			if parentShortID.Valid && parentShortID.String != "" {
				item.ParentID = parentShortID.String
			}
		}
		if lastMsg.Valid {
			t := lastMsg.Time
			item.LastMessageAt = &t
		}
		if createdAt.Valid {
			t := createdAt.Time
			item.CreatedAt = &t
		}
		if orphanedAt.Valid {
			t := orphanedAt.Time
			item.OrphanedAt = &t
		}
		item.Status = "idle"
		items = append(items, item)
	}
	return items, rows.Err()
}
