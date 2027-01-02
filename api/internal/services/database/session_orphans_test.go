// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

// Session anti-entropy S5: the orphan bookkeeping's SQL shape. The real
// semantics are pinned over Postgres in
// session_orphans_integration_test.go; these pin the predicates and the
// scan paths.

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCountTopLevelSessions_ExcludesOrphanedRows(t *testing.T) {
	svc, mock, cleanup := setupMockDB(t)
	defer cleanup()
	mock.ExpectQuery(`si.parent_session_id IS NULL\s+AND si.deleted_at IS NULL\s+AND si.orphaned_at IS NULL`).
		WithArgs("ws-1").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(8))
	n, err := svc.CountTopLevelSessions(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Equal(t, 8, n)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRecordSessionOrphanConfirmation(t *testing.T) {
	svc, mock, cleanup := setupMockDB(t)
	defer cleanup()
	mock.ExpectQuery(`UPDATE session_index SET\s+orphan_confirmations = orphan_confirmations \+ 1`).
		WithArgs("ws-1", "ses_a", 2).
		WillReturnRows(sqlmock.NewRows([]string{"orphaned"}).AddRow(true))
	mock.ExpectQuery(`UPDATE session_index SET`).
		WithArgs("ws-1", "ses_missing", 2).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`UPDATE session_index SET`).
		WithArgs("ws-1", "ses_err", 2).
		WillReturnError(errors.New("boom"))

	orphaned, err := svc.RecordSessionOrphanConfirmation(context.Background(), "ws-1", "ses_a", 2)
	require.NoError(t, err)
	assert.True(t, orphaned)
	orphaned, err = svc.RecordSessionOrphanConfirmation(context.Background(), "ws-1", "ses_missing", 2)
	require.NoError(t, err, "a missing row is a no-op")
	assert.False(t, orphaned)
	_, err = svc.RecordSessionOrphanConfirmation(context.Background(), "ws-1", "ses_err", 2)
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestClearSessionOrphan(t *testing.T) {
	svc, mock, cleanup := setupMockDB(t)
	defer cleanup()
	mock.ExpectExec(`SET orphan_confirmations = 0, orphaned_at = NULL`).
		WithArgs("ws-1", "ses_a").
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.ClearSessionOrphan(context.Background(), "ws-1", "ses_a"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListSessionOrphanState(t *testing.T) {
	svc, mock, cleanup := setupMockDB(t)
	defer cleanup()
	at := time.Now()
	mock.ExpectQuery(`orphan_confirmations > 0 OR orphaned_at IS NOT NULL`).
		WithArgs("ws-1").
		WillReturnRows(sqlmock.NewRows([]string{"session_id", "orphan_confirmations", "orphaned_at"}).
			AddRow("ses_a", 1, nil).
			AddRow("ses_b", 2, at))
	st, err := svc.ListSessionOrphanState(context.Background(), "ws-1")
	require.NoError(t, err)
	require.Len(t, st, 2)
	assert.Equal(t, 1, st["ses_a"].Confirmations)
	assert.Nil(t, st["ses_a"].OrphanedAt)
	require.NotNil(t, st["ses_b"].OrphanedAt)
	assert.True(t, st["ses_b"].OrphanedAt.Equal(at))

	mock.ExpectQuery(`orphan_confirmations`).WithArgs("ws-2").WillReturnError(errors.New("boom"))
	_, err = svc.ListSessionOrphanState(context.Background(), "ws-2")
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListOrphanedSessions(t *testing.T) {
	svc, mock, cleanup := setupMockDB(t)
	defer cleanup()
	at := time.Now()
	mock.ExpectQuery(`si\.orphaned_at IS NOT NULL`).
		WithArgs("ws-1").
		WillReturnRows(sqlmock.NewRows([]string{"session_id", "title", "parent_session_id", "last_message_at", "message_count", "archived", "short_id", "created_at", "orphaned_at", "parent_short_id"}).
			AddRow("ses_a", "Audit", nil, at, 40, false, "amber-falcon-glides", at, at, nil).
			AddRow("ses_b", nil, "ses_p", nil, 3, true, nil, nil, at, "brisk-otter-sings"))
	items, err := svc.ListOrphanedSessions(context.Background(), "ws-1")
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, "amber-falcon-glides", items[0].ID)
	assert.Equal(t, "ses_a", items[0].InternalID)
	assert.Equal(t, "Audit", items[0].Title)
	assert.Equal(t, 40, items[0].MessageCount)
	require.NotNil(t, items[0].OrphanedAt)
	require.NotNil(t, items[0].LastMessageAt)
	require.NotNil(t, items[0].CreatedAt)
	assert.Equal(t, "ses_b", items[1].ID, "an unminted row degrades to the harness id")
	assert.Equal(t, "brisk-otter-sings", items[1].ParentID)
	assert.Equal(t, "ses_p", items[1].InternalParentID)
	assert.True(t, items[1].Archived)

	mock.ExpectQuery(`orphaned_at`).WithArgs("ws-2").WillReturnError(errors.New("boom"))
	_, err = svc.ListOrphanedSessions(context.Background(), "ws-2")
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}
