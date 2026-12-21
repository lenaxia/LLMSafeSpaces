// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// count_session_index_integration_test.go — the hard total cap's count
// source pinned at the QUERY (the owner's 2026-12-21 ruling): archived
// rows COUNT against the workspace's durable session total (the archive
// is a state, not a deletion — archiving never frees capacity), and the
// user's explicit delete is the only "gone". Born-RED: an
// archived-excluding or deleted-including WHERE breaks the cap's
// semantics either direction — the first silently un-bounds the stock
// (the archive escape hatch), the second punishes the operator for
// cleaning up.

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
		archived bool
		deleted  bool
	}{
		{"ses-live-1", false, false},
		{"ses-live-2", false, false},
		{"ses-arch-1", true, false},
		{"ses-arch-2", true, false},
		{"ses-gone-1", false, true},
	}
	for i, s := range seed {
		deleted := "NULL"
		if s.deleted {
			deleted = fmt.Sprintf("'%s'", now.Add(-time.Hour).UTC().Format(time.RFC3339Nano))
		}
		_, err = h.Pool().Exec(ctx, fmt.Sprintf(`
			INSERT INTO session_index (workspace_id, session_id, title, message_count, archived, deleted_at, created_at, updated_at)
			VALUES ('%s', '%s', 't', %d, %t, %s, '%s', '%s')`,
			ws, s.sid, i, s.archived, deleted,
			now.Add(-time.Duration(i)*time.Hour).UTC().Format(time.RFC3339Nano),
			now.UTC().Format(time.RFC3339Nano)))
		require.NoError(t, err)
	}

	n, err := svc.CountSessionIndex(ctx, ws)
	require.NoError(t, err)
	// 2 live + 2 archived = 4; the deleted row is GONE (the user's
	// explicit delete is the only "gone" — the archive never freed
	// capacity under the ruling either way).
	require.Equal(t, 4, n,
		"archived rows count, the deleted row does not — the cap's semantics in one assert")
}
