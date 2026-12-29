// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// session_orphans_integration_test.go — session anti-entropy S5 at the
// SQL: orphan confirmations, the orphaned_at stamp at the threshold, the
// orphaned listing, the clear, and CountTopLevelSessions excluding
// orphaned rows (and only orphaned rows: a row with fewer than N
// confirmations stays counted).

package database

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

func TestIntegration_SessionOrphans_QuotaExcludesConfirmedRowsOnly(t *testing.T) {
	h := testharness.New(t)
	svc := &Service{DB: h.SQLDB()}
	ctx := h.NewContext()

	ws := "ws-s5-" + h.ID()
	t.Cleanup(func() {
		_, _ = h.Pool().Exec(context.Background(), `DELETE FROM session_index WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(context.Background(), `DELETE FROM session_tombstones WHERE workspace_id = $1`, ws)
	})
	old := time.Now().Add(-48 * time.Hour).UTC()
	insert := func(sid string, count int, parent string) {
		var p any
		if parent != "" {
			p = parent
		}
		_, err := h.Pool().Exec(ctx, `
			INSERT INTO session_index (workspace_id, session_id, parent_session_id, title, message_count, created_at, updated_at)
			VALUES ($1, $2, $3, $2, $4, $5, $5)`, ws, sid, p, count, old)
		require.NoError(t, err)
	}
	// The class-B snapshot: 8 live + 11 history-bearing harness-deleted rows.
	for i := 0; i < 8; i++ {
		insert(fmt.Sprintf("ses_live%02d", i), 5, "")
	}
	var hist []string
	for i := 0; i < 11; i++ {
		id := fmt.Sprintf("ses_dec26sub%02d", i)
		hist = append(hist, id)
		insert(id, 40, "")
	}
	insert("ses_child", 3, "ses_live00")

	n, err := svc.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 19, n)

	// One confirmation each: not orphaned, still counted.
	for _, id := range hist {
		orphaned, err := svc.RecordSessionOrphanConfirmation(ctx, ws, id, 2)
		require.NoError(t, err)
		require.False(t, orphaned)
	}
	n, err = svc.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 19, n, "fewer than N confirmations never leave the quota")
	rows, err := svc.ListOrphanedSessions(ctx, ws)
	require.NoError(t, err)
	require.Empty(t, rows)

	// The second confirmation: orphaned, out of the quota, listed.
	for _, id := range hist {
		orphaned, err := svc.RecordSessionOrphanConfirmation(ctx, ws, id, 2)
		require.NoError(t, err)
		require.True(t, orphaned)
	}
	n, err = svc.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 8, n, "criterion 2: the quota counts 8 after confirmation")

	rows, err = svc.ListOrphanedSessions(ctx, ws)
	require.NoError(t, err)
	got := make([]string, 0, len(rows))
	for _, r := range rows {
		require.NotNil(t, r.OrphanedAt)
		require.Equal(t, 40, r.MessageCount)
		got = append(got, r.InternalID)
	}
	sort.Strings(got)
	require.Equal(t, hist, got, "criterion 1: the 11 rows are the orphaned list")

	st, err := svc.ListSessionOrphanState(ctx, ws)
	require.NoError(t, err)
	require.Len(t, st, 11)
	require.Equal(t, 2, st[hist[0]].Confirmations)

	// A third confirmation keeps the first stamp.
	stamp := *st[hist[0]].OrphanedAt
	_, err = svc.RecordSessionOrphanConfirmation(ctx, ws, hist[0], 2)
	require.NoError(t, err)
	st, err = svc.ListSessionOrphanState(ctx, ws)
	require.NoError(t, err)
	require.True(t, st[hist[0]].OrphanedAt.Equal(stamp))

	// Seen live again: cleared, counted again.
	require.NoError(t, svc.ClearSessionOrphan(ctx, ws, hist[0]))
	n, err = svc.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 9, n)
	st, err = svc.ListSessionOrphanState(ctx, ws)
	require.NoError(t, err)
	require.NotContains(t, st, hist[0])

	// The purge's effects (the S4 durable tombstone + row removal) take
	// the rest to 0.
	for _, id := range hist[1:] {
		_, err := svc.TombstoneSessionTree(ctx, ws, id)
		require.NoError(t, err)
	}
	rows, err = svc.ListOrphanedSessions(ctx, ws)
	require.NoError(t, err)
	require.Empty(t, rows)
	n, err = svc.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 9, n)

	// A missing row is a no-op, never an error.
	orphaned, err := svc.RecordSessionOrphanConfirmation(ctx, ws, "ses_nope", 2)
	require.NoError(t, err)
	require.False(t, orphaned)
}
