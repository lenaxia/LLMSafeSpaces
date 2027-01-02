// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// count_session_index_integration_test.go — the top-level quota's count
// source pinned at the QUERY (the owner's 2026-12-21 ruling): TOP-LEVEL
// rows only (the children/workers ride their own caps), archived rows
// COUNT (the archive is a state, not a deletion — archiving never frees
// capacity), and the user's explicit delete is the only "gone".
// Born-RED: a parent-including WHERE double-counts the families (the
// children blowing the charter budget), an archived-excluding WHERE
// silently un-bounds the stock (the archive escape hatch), a
// deleted-including one punishes the operator for cleaning up.

package database

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

func TestIntegration_CountSessionIndex_ArchivedCountDeletedExcluded(t *testing.T) {
	h := testharness.New(t)
	svc := &Service{DB: h.SQLDB()}
	ctx := h.NewContext()

	ws := "11111111-2222-3333-4444-555555555555"
	_, err := h.Pool().Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = h.Pool().Exec(context.Background(), `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	})

	now := time.Now().UTC()
	seed := []struct {
		sid      string
		parent   string
		archived bool
		deleted  bool
	}{
		{"ses-live-1", "", false, false},
		{"ses-live-2", "", false, false},
		{"ses-arch-1", "", true, false},
		{"ses-arch-2", "", true, false},
		{"ses-gone-1", "", false, true},
		{"ses-child-1", "ses-live-1", false, false}, // the child: excluded (its own cap)
	}
	for i, s := range seed {
		deleted := "NULL"
		if s.deleted {
			deleted = fmt.Sprintf("'%s'", now.Add(-time.Hour).UTC().Format(time.RFC3339Nano))
		}
		parent := "NULL"
		if s.parent != "" {
			parent = fmt.Sprintf("'%s'", s.parent)
		}
		_, err = h.Pool().Exec(ctx, fmt.Sprintf(`
			INSERT INTO session_index (workspace_id, session_id, parent_session_id, title, message_count, archived, deleted_at, created_at, updated_at)
			VALUES ('%s', '%s', %s, 't', %d, %t, %s, '%s', '%s')`,
			ws, s.sid, parent, i, s.archived, deleted,
			now.Add(-time.Duration(i)*time.Hour).UTC().Format(time.RFC3339Nano),
			now.UTC().Format(time.RFC3339Nano)))
		require.NoError(t, err)
	}

	n, err := svc.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	// 2 live + 2 archived = 4 top-level rows; the deleted row is GONE
	// (the user's explicit delete is the only "gone") and the CHILD row
	// is excluded (the children/workers ride their own caps — the
	// ruling's other half).
	require.Equal(t, 4, n,
		"top-level rows only: archived count, the deleted gone, the child excluded — the cap's semantics in one assert")
}
