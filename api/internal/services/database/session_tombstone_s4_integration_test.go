// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database_test

// Session anti-entropy S4 (tsk-upland-spangle-reviews), criterion 1,
// against real Postgres: after a delete, a late row-creating writer
// never recreates the session's index row — however late it arrives.
//
// "More than 30 minutes after the delete" is modeled the way production
// sees it: the wsstate tombstone (Redis, 30-minute TTL) has expired, so
// the drain's DeletedSessionChecker answers false, and the durable
// tombstone is backdated 31 minutes. The only thing standing between the
// late writer and a resurrected row is the S4 durable tombstone.
//
// The writers are driven through their production seams: the
// RecordMessage drain, the registry Create and Observe (same replica — the LRU held the phrase
// before the delete — and a cold replica), PUT /sessions/:id/seen and
// PUT /title through workspace.Service, the usagestream context-used
// upsert, the count rebuild, and the parent bridge. The board gap sweep
// is pinned in pkg/board (TestPin_IndexSweepNeverRemintsTombstoned).
//
// Born-red: against main (no session_tombstones, the tail hard-deletes
// the row with its deleted_at) every one of these writers re-births the
// row; the RecordMessage and Register legs were reproduced in
// 01-root-cause.md §2 N1 and the TLC counterexample
// NEG_DeleteWithoutTombstone.

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "github.com/lenaxia/llmsafespaces/api/internal/errors"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// wsstateExpired is the drain's tombstone consult after the 30-minute
// Redis TTL: it no longer knows the session was deleted.
func wsstateExpired(context.Context, string, string) bool { return false }

// s4Born is a creator's birth (the harness create response in hand).
var s4Born = types.SessionBirth{Evidence: types.SessionEvidenceCreated, Harness: "opencode"}

func s4RowCount(t *testing.T, h *testharness.Harness, ws string) int {
	t.Helper()
	var n int
	require.NoError(t, h.Pool().QueryRow(context.Background(),
		`SELECT count(*) FROM session_index WHERE workspace_id = $1`, ws).Scan(&n))
	return n
}

func s4AgeTombstones(t *testing.T, h *testharness.Harness, ws string) {
	t.Helper()
	_, err := h.Pool().Exec(context.Background(),
		`UPDATE session_tombstones SET deleted_at = NOW() - interval '31 minutes' WHERE workspace_id = $1`, ws)
	require.NoError(t, err)
}

func s4Cleanup(h *testharness.Harness, ws string) {
	ctx := context.Background()
	_, _ = h.Pool().Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	_, _ = h.Pool().Exec(ctx, `DELETE FROM session_tombstones WHERE workspace_id = $1`, ws)
	_, _ = h.Pool().Exec(ctx, `DELETE FROM session_phrase_ledger WHERE workspace_id = $1`, ws)
}

func TestIntegration_S4_LateWritersNeverRecreateADeletedSession(t *testing.T) {
	h := testharness.New(t)
	defer h.Close()
	ctx := h.NewContext()
	ws := "int-ws-s4-" + h.ID()
	const parent, child, live = "ses_s4_parent", "ses_s4_child", "ses_s4_live"
	defer s4Cleanup(h, ws)

	db := &database.Service{DB: h.SQLDB()}
	idx := sessionindex.New(db, nil)
	idx.SetDeletedSessionChecker(wsstateExpired)
	require.NoError(t, idx.Start())
	defer func() { _ = idx.Stop() }()

	// The session lived: registered (this replica's LRU now holds its
	// phrase), messaged, with a subagent child linked to it.
	phrase, err := idx.Create(ctx, ws, parent, s4Born)
	require.NoError(t, err)
	require.NotEmpty(t, phrase)
	require.NoError(t, db.UpsertSessionMessage(ctx, ws, parent, time.Now().UTC()))
	_, err = idx.Create(ctx, ws, child, types.SessionBirth{Evidence: types.SessionEvidenceProbed, Parent: parent})
	require.NoError(t, err)
	livePhrase, err := idx.Create(ctx, ws, live, s4Born)
	require.NoError(t, err)
	require.NotEmpty(t, livePhrase)
	require.Equal(t, 3, s4RowCount(t, h, ws))

	// The delete's effects tail (PropagateSessionDeleted's index half).
	require.NoError(t, idx.TombstoneSession(ctx, ws, parent))
	require.Equal(t, 1, s4RowCount(t, h, ws), "the tree's rows are gone; the live session stays")
	s4AgeTombstones(t, h, ws)

	// Create, same replica: the LRU was evicted on delete, so the seam
	// reaches the DB and the tombstone refuses — no phrase, no row.
	_, err = idx.Create(ctx, ws, parent, s4Born)
	assert.ErrorIs(t, err, types.ErrSessionTombstoned, "same-replica Create after delete")
	assert.Empty(t, idx.Observe(ctx, ws, parent), "same-replica Observe after delete")
	// Create, another replica (cold LRU).
	other := sessionindex.New(db, nil)
	_, err = other.Create(ctx, ws, parent, s4Born)
	assert.ErrorIs(t, err, types.ErrSessionTombstoned, "cold-replica Create after delete")
	_, err = other.Create(ctx, ws, child, s4Born)
	assert.ErrorIs(t, err, types.ErrSessionTombstoned, "a deleted descendant is refused too")

	// PUT /sessions/:id/seen and PUT /title (workspace.Service: the
	// update-only observations) answer 404 and mint nothing.
	wsSvc := &workspace.Service{}
	wsSvc.SetSessionIndex(idx)
	authed := context.WithValue(ctx, types.ContextKeyWorkspaceMeta, &types.WorkspaceMetadata{ID: ws, UserID: "user-s4"})
	for name, call := range map[string]func() error{
		"seen":   func() error { return wsSvc.MarkSessionSeen(authed, "user-s4", ws, parent) },
		"rename": func() error { return wsSvc.RenameSession(authed, "user-s4", ws, parent, "late rename") },
	} {
		err := call()
		var apiErr *apierrors.APIError
		require.True(t, errors.As(err, &apiErr), "%s: a typed API error, got %v", name, err)
		assert.Equal(t, http.StatusNotFound, apiErr.StatusCode(), "%s: a deleted session is not found", name)
	}

	// The event-driven upserts: usagestream context-used, the count
	// rebuild, the parent bridge (on the deleted child).
	assert.ErrorIs(t, idx.UpsertContextUsed(ctx, ws, parent, 4096), types.ErrSessionTombstoned)
	assert.ErrorIs(t, idx.RebuildMessageCount(ctx, ws, parent, 7), types.ErrSessionTombstoned)
	assert.ErrorIs(t, idx.UpsertParent(ctx, ws, child, parent), types.ErrSessionTombstoned)
	assert.ErrorIs(t, idx.UpsertTitle(ctx, ws, parent, "late title"), types.ErrSessionTombstoned)

	// The late RecordMessage drain (the Dec-26 history-bearing ghost
	// class): flushed by Stop.
	skipped := testutil.ToFloat64(sessionindex.EventOutcomeForTest("drain_skip_tombstoned"))
	idx.RecordMessage(ws, parent, "", time.Now().UTC())
	idx.RecordMessage(ws, child, "", time.Now().UTC())
	require.NoError(t, idx.Stop())
	idx = sessionindex.New(db, nil) // the deferred Stop needs a stoppable instance
	require.NoError(t, idx.Start())
	assert.GreaterOrEqual(t, testutil.ToFloat64(sessionindex.EventOutcomeForTest("drain_skip_tombstoned"))-skipped, 2.0,
		"both late messages were refused by the durable tombstone")

	// Nothing came back, and the quota counts only the live session.
	assert.Equal(t, 1, s4RowCount(t, h, ws), "no late writer recreated a row")
	n, err := db.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	items, err := db.ListSessionIndex(ctx, ws)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, live, items[0].InternalID)

	// The gate refuses only the tombstoned ids: the live session still
	// takes writes.
	require.NoError(t, idx.UpsertTitle(ctx, ws, live, "still writable"))
}

// TestIntegration_S4_PassHardCleansTombstonedRows: a row that slipped
// past the gate (a writer racing the delete's commit) and a pre-S4
// death-marked row whose delete failed are both uncounted and unlisted,
// and the reconcile pass's clean removes them — the legacy row is
// adopted as a tombstone so its id stays refused afterwards.
func TestIntegration_S4_PassHardCleansTombstonedRows(t *testing.T) {
	h := testharness.New(t)
	defer h.Close()
	ctx := h.NewContext()
	ws := "int-ws-s4-clean-" + h.ID()
	defer s4Cleanup(h, ws)
	pool := h.Pool()

	_, err := pool.Exec(ctx, `
		INSERT INTO session_index (workspace_id, session_id, message_count) VALUES
		($1, 'ses_raced', 3), ($1, 'ses_legacy_marked', 5), ($1, 'ses_live', 1)`, ws)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO session_tombstones (workspace_id, session_id) VALUES ($1, 'ses_raced')`, ws)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE session_index SET deleted_at = NOW() WHERE workspace_id = $1 AND session_id = 'ses_legacy_marked'`, ws)
	require.NoError(t, err)

	db := &database.Service{DB: h.SQLDB()}
	n, err := db.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "neither the raced nor the death-marked row is counted")
	items, err := db.ListSessionIndex(ctx, ws)
	require.NoError(t, err)
	require.Len(t, items, 1)

	cleaned, err := db.CleanTombstonedSessionRows(ctx, ws)
	require.NoError(t, err)
	assert.Equal(t, int64(2), cleaned, "both rows hard-cleaned, history notwithstanding")
	assert.Equal(t, 1, s4RowCount(t, h, ws))

	_, err = db.EnsureSessionRegistered(ctx, ws, "ses_legacy_marked", types.SessionBirth{Harness: "opencode"})
	assert.ErrorIs(t, err, types.ErrSessionTombstoned, "the adopted legacy death mark refuses re-registration")
	assert.Equal(t, 1, s4RowCount(t, h, ws))
}
