// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package handlers

// session_orphans_integration_test.go — session anti-entropy S5 end to
// end over Postgres: the production reconcile pass, the orphaned list
// and the purge, on the REAL session index service and SQL, with the
// probe and the delete answered by the real opencode.Client 2.x seam
// against the recorded 2.5.1 wire (wire2x).

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/services/sessionindex"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

func TestIntegrationS5_ElevenRowSnapshot_PassListQuotaPurge(t *testing.T) {
	th := testharness.New(t)
	ctx := th.NewContext()
	ws := "ws-s5-" + th.ID() // the adapter-test CR fake answers Active for any name
	_, err := th.Pool().Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = th.Pool().Exec(context.Background(), `DELETE FROM session_index WHERE workspace_id = $1`, ws)
		_, _ = th.Pool().Exec(context.Background(), `DELETE FROM session_tombstones WHERE workspace_id = $1`, ws)
	})

	db := &database.Service{DB: th.SQLDB()}
	idx := sessionindex.New(db, nil)

	old := time.Now().Add(-48 * time.Hour).UTC()
	live := map[string]bool{}
	var liveIDs, hist []string
	insert := func(sid string, count int) {
		_, err := th.Pool().Exec(ctx, `
			INSERT INTO session_index (workspace_id, session_id, title, message_count, created_at, updated_at)
			VALUES ($1, $2, $2, $3, $4, $4)`, ws, sid, count, old)
		require.NoError(t, err)
	}
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("ses_live%02d", i)
		live[id] = true
		liveIDs = append(liveIDs, id)
		insert(id, 5)
	}
	for i := 0; i < 11; i++ {
		id := fmt.Sprintf("ses_dec26sub%02d", i)
		hist = append(hist, id)
		insert(id, 40)
	}

	wire := &wire2x{live: map[string]bool{}, probes: map[string]int{}}
	for id := range live {
		wire.live[id] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(wire.serve))
	t.Cleanup(srv.Close)
	cl := opencode.NewLoopbackClient(srv.URL, "pw")

	h, _ := reconcileTestHandler(t, live, nil)
	h.sessionIndex = idx
	ma := h.adapter.(*mockAdapter)
	ma.getSessionFn = func(ctx context.Context, _, _, id string) (*session.Session, error) {
		info, err := cl.SessionGetV2(ctx, id)
		if err != nil {
			return nil, err
		}
		return &session.Session{ID: info.ID}, nil
	}
	ma.deleteSessionFn = func(ctx context.Context, _, _, id string) error { return cl.SessionDeleteV2(ctx, id) }

	count := func() int {
		n, err := idx.CountTopLevelSessions(ctx, ws)
		require.NoError(t, err)
		return n
	}
	require.Equal(t, 19, count())

	runReconcile(t, h, ws)
	runReconcile(t, h, ws)
	require.Equal(t, 19, count(), "one confirmation is not N")
	runReconcile(t, h, ws)

	rows, err := h.ListOrphanedSessions(ctx, ws)
	require.NoError(t, err)
	got := make([]string, 0, len(rows))
	for _, r := range rows {
		got = append(got, r.InternalID)
	}
	sort.Strings(got)
	require.Equal(t, hist, got, "criterion 1: the 11 rows are the orphaned list")
	require.Equal(t, 8, count(), "criterion 2: the quota counts 8 after confirmation")

	resp, err := h.PurgeOrphanedSessions(ctx, ws, nil)
	require.NoError(t, err)
	require.Len(t, resp.Purged, 11)
	require.Empty(t, resp.Skipped)
	require.Equal(t, 0, resp.Remaining, "criterion 1: purges to 0")

	all, err := idx.ListByWorkspace(ctx, ws)
	require.NoError(t, err)
	remaining := make([]string, 0, len(all))
	for _, r := range all {
		remaining = append(remaining, r.InternalID)
	}
	sort.Strings(remaining)
	require.Equal(t, liveIDs, remaining, "only the 8 live rows remain")
	require.Equal(t, 8, count())
}

// Criterion 3 over Postgres: a live list-invisible session is probed
// alive on every pass and never orphaned.
func TestIntegrationS5_LiveListInvisible_NeverOrphaned(t *testing.T) {
	th := testharness.New(t)
	ctx := th.NewContext()
	ws := "ws-s5-" + th.ID()
	_, err := th.Pool().Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = th.Pool().Exec(context.Background(), `DELETE FROM session_index WHERE workspace_id = $1`, ws)
		_, _ = th.Pool().Exec(context.Background(), `DELETE FROM session_tombstones WHERE workspace_id = $1`, ws)
	})
	db := &database.Service{DB: th.SQLDB()}
	idx := sessionindex.New(db, nil)
	_, err = th.Pool().Exec(ctx, `
		INSERT INTO session_index (workspace_id, session_id, title, message_count, created_at, updated_at)
		VALUES ($1, 'ses_invisible', 't', 30, $2, $2)`, ws, time.Now().Add(-48*time.Hour).UTC())
	require.NoError(t, err)

	wire := &wire2x{live: map[string]bool{"ses_invisible": true}, probes: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(wire.serve))
	t.Cleanup(srv.Close)
	cl := opencode.NewLoopbackClient(srv.URL, "pw")
	h, _ := reconcileTestHandler(t, map[string]bool{}, nil) // the LIST omits it
	h.sessionIndex = idx
	h.adapter.(*mockAdapter).getSessionFn = func(ctx context.Context, _, _, id string) (*session.Session, error) {
		info, err := cl.SessionGetV2(ctx, id)
		if err != nil {
			return nil, err
		}
		return &session.Session{ID: info.ID}, nil
	}
	for i := 0; i < 8; i++ {
		runReconcile(t, h, ws)
		rows, err := h.ListOrphanedSessions(ctx, ws)
		require.NoError(t, err)
		require.Empty(t, rows, "pass %d", i)
	}
	require.Positive(t, wire.probeCount("ses_invisible"))
	st, err := idx.ListSessionOrphanState(ctx, ws)
	require.NoError(t, err)
	require.Empty(t, st)
	n, err := idx.CountTopLevelSessions(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}
