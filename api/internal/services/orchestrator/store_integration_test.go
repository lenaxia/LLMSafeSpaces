// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package orchestrator_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/services/orchestrator"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

type pgFixture struct {
	h     *testharness.Harness
	ctx   context.Context
	ws    string
	store *orchestrator.Store
}

func newPG(t *testing.T, legacy bool) *pgFixture {
	t.Helper()
	h := testharness.New(t)
	ctx := h.NewContext()
	ws := uuid.New().String()
	user := "orch-user-" + ws[:8]
	_, err := h.Pool().Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $2, $3, 'hash', true, 'user') ON CONFLICT (id) DO NOTHING`, user, user, user+"@example.com")
	require.NoError(t, err)
	_, err = h.Pool().Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, 'orch-ws', 'default', now(), now())`, ws, user)
	require.NoError(t, err)
	if legacy {
		// A workspace created before migration 000074: the column is NULL.
		_, err = h.Pool().Exec(ctx, `UPDATE workspaces SET orchestrator_session_id = NULL WHERE id = $1`, ws)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = h.Pool().Exec(bg, `DELETE FROM session_origins WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(bg, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(bg, `DELETE FROM session_tombstones WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(bg, `DELETE FROM workspace_prompts WHERE workspace_id = $1`, ws)
		_, _ = h.Pool().Exec(bg, `DELETE FROM workspaces WHERE id = $1`, ws)
	})
	return &pgFixture{h: h, ctx: ctx, ws: ws, store: &orchestrator.Store{DB: h.SQLDB()}}
}

func (f *pgFixture) seed(t *testing.T, sid, parent string, archived bool, lastMsg time.Time) {
	t.Helper()
	var p any
	if parent != "" {
		p = parent
	}
	_, err := f.h.Pool().Exec(f.ctx, `
		INSERT INTO session_index (workspace_id, session_id, short_id, title, message_count, archived, parent_session_id, last_message_at, created_at, updated_at)
		VALUES ($1, $2, $3, 't', 3, $4, $5, $6, $6, $6)`, f.ws, sid, "short-"+sid, archived, p, lastMsg)
	require.NoError(t, err)
}

func (f *pgFixture) mark(t *testing.T, sid, origin, kind string) {
	t.Helper()
	_, err := f.h.Pool().Exec(f.ctx, `
		INSERT INTO session_origins (session_id, workspace_id, origin, kind, title, created_at)
		VALUES ($1, $2, $3, $4, 't', now())`, sid, f.ws, origin, kind)
	require.NoError(t, err)
}

func TestIntegration_Orchestrator_NewWorkspaceDefaultsPending(t *testing.T) {
	f := newPG(t, false)
	st, err := f.store.Get(f.ctx, f.ws)
	require.NoError(t, err)
	assert.True(t, st.Pointer.IsPending(), "migration 000074's column default: every new workspace starts pending")
}

func TestIntegration_Orchestrator_CASIsCompareAndSet(t *testing.T) {
	f := newPG(t, true)
	ok, _, err := f.store.CAS(f.ctx, f.ws, orchestrator.Unset, orchestrator.SessionPointer("ses_a"), orchestrator.NoteDesignated)
	require.NoError(t, err)
	require.True(t, ok)

	// A stale expectation loses and reports the current value.
	ok, cur, err := f.store.CAS(f.ctx, f.ws, orchestrator.Unset, orchestrator.SessionPointer("ses_b"), "")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, "ses_a", cur.SessionID())

	st, err := f.store.Get(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, "ses_a", st.Pointer.SessionID())
	assert.Equal(t, orchestrator.NoteDesignated, st.Note)
	assert.NotNil(t, st.ChangedAt)
}

func TestIntegration_Orchestrator_EligibilityAndBackfillCandidate(t *testing.T) {
	f := newPG(t, true)
	now := time.Now().UTC()
	f.seed(t, "ses_old", "", false, now.Add(-2*time.Hour))
	f.seed(t, "ses_recent", "", false, now.Add(-1*time.Hour))
	f.seed(t, "ses_child", "ses_recent", false, now)
	f.seed(t, "ses_worker", "", false, now)
	f.mark(t, "ses_worker", "worker", "session")
	f.seed(t, "ses_routine", "", false, now)
	f.mark(t, "ses_routine", "routine", "session")
	f.seed(t, "ses_archived", "", true, now)
	f.seed(t, "ses_manual", "", false, now.Add(-3*time.Hour))
	f.mark(t, "ses_manual", "manual", "session")
	_, err := f.h.Pool().Exec(f.ctx, `INSERT INTO session_tombstones (workspace_id, session_id) VALUES ($1, 'ses_dead')`, f.ws)
	require.NoError(t, err)

	cand, err := f.store.MostRecentEligible(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, "ses_recent", cand, "the most recently active ELIGIBLE session; child, worker, routine and archived rows never qualify")

	// Among sessions active in the last day, the history-heavy one wins
	// over a fresher, short spawn (the orchestrator vs its create_session
	// helpers).
	_, err = f.h.Pool().Exec(f.ctx, `UPDATE session_index SET message_count = 2950, last_message_at = $3 WHERE workspace_id = $1 AND session_id = $2`,
		f.ws, "ses_old", now.Add(-30*time.Minute))
	require.NoError(t, err)
	cand, err = f.store.MostRecentEligible(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, "ses_old", cand)
	for sid, want := range map[string]string{
		"ses_recent":   "",
		"ses_manual":   "",
		"ses_child":    orchestrator.ReasonChild,
		"ses_worker":   orchestrator.ReasonBoard,
		"ses_routine":  orchestrator.ReasonRoutine,
		"ses_archived": orchestrator.ReasonArchived,
		"ses_dead":     orchestrator.ReasonTombstoned,
		"ses_nope":     orchestrator.ReasonNotFound,
	} {
		got, err := f.store.Ineligible(f.ctx, f.ws, sid)
		require.NoError(t, err)
		assert.Equal(t, want, got, sid)
	}

	id, err := f.store.ResolveSession(f.ctx, f.ws, "short-ses_recent")
	require.NoError(t, err)
	assert.Equal(t, "ses_recent", id)
}

func TestIntegration_Orchestrator_BackfillFallbackIsMostRecentWhenNothingActiveToday(t *testing.T) {
	f := newPG(t, true)
	now := time.Now().UTC()
	f.seed(t, "ses_stale_heavy", "", false, now.Add(-72*time.Hour))
	f.seed(t, "ses_stale_recent", "", false, now.Add(-30*time.Hour))
	_, err := f.h.Pool().Exec(f.ctx, `UPDATE session_index SET message_count = 900 WHERE workspace_id = $1 AND session_id = 'ses_stale_heavy'`, f.ws)
	require.NoError(t, err)
	cand, err := f.store.MostRecentEligible(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, "ses_stale_recent", cand, "with nothing active in 24h, recency decides, not history")
}

func TestIntegration_Orchestrator_TombstonedPointerHealsThroughTheRealStore(t *testing.T) {
	f := newPG(t, true)
	f.seed(t, "ses_orch", "", false, time.Now().UTC())
	ok, _, err := f.store.CAS(f.ctx, f.ws, orchestrator.Unset, orchestrator.SessionPointer("ses_orch"), orchestrator.NoteDesignated)
	require.NoError(t, err)
	require.True(t, ok)

	short, err := f.store.ShortIDOf(f.ctx, f.ws, "ses_orch")
	require.NoError(t, err)
	assert.Equal(t, "short-ses_orch", short)

	tomb, err := f.store.IsTombstoned(f.ctx, f.ws, "ses_orch")
	require.NoError(t, err)
	assert.False(t, tomb)
	provisioned := 0
	svc := orchestrator.New(f.store, func(context.Context, string) (string, error) {
		provisioned++
		return "ses_fresh", nil
	}, nil)
	out, err := svc.Converge(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, orchestrator.OutcomeNoop, out, "a live pointer is left alone")

	// The S4 delete commit point: tombstone the session, remove its row.
	_, err = f.h.Pool().Exec(f.ctx, `INSERT INTO session_tombstones (workspace_id, session_id) VALUES ($1, 'ses_orch')`, f.ws)
	require.NoError(t, err)
	_, err = f.h.Pool().Exec(f.ctx, `DELETE FROM session_index WHERE workspace_id = $1 AND session_id = 'ses_orch'`, f.ws)
	require.NoError(t, err)
	tomb, err = f.store.IsTombstoned(f.ctx, f.ws, "ses_orch")
	require.NoError(t, err)
	assert.True(t, tomb)
	other, err := f.store.IsTombstoned(f.ctx, uuid.New().String(), "ses_orch")
	require.NoError(t, err)
	assert.False(t, other, "the tombstone lookup is workspace-scoped")

	out, err = svc.Converge(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, orchestrator.OutcomeHealing, out)
	assert.Equal(t, 1, provisioned)
	st, err := f.store.Get(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, "ses_fresh", st.Pointer.SessionID())
	assert.Equal(t, orchestrator.NoteHealed, st.Note)

}

func TestIntegration_Orchestrator_BackfillDesignatesUnderOrchestratorRole(t *testing.T) {
	f := newPG(t, true)
	f.seed(t, "ses_orch", "", false, time.Now().UTC())
	var roleID string
	// The built-in role is seeded at API startup; seed it here if absent.
	require.NoError(t, f.h.Pool().QueryRow(f.ctx, `
		WITH ins AS (
		    INSERT INTO agent_roles (scope, name, slug) VALUES ('platform', 'Orchestrator', 'orchestrator')
		    ON CONFLICT DO NOTHING RETURNING id)
		SELECT id::text FROM ins
		UNION ALL SELECT id::text FROM agent_roles WHERE slug = 'orchestrator' AND scope = 'platform'
		LIMIT 1`).Scan(&roleID))
	_, err := f.h.Pool().Exec(f.ctx, `
		INSERT INTO workspace_prompts (workspace_id, agent_role_id) VALUES ($1, $2)
		ON CONFLICT (workspace_id) DO UPDATE SET agent_role_id = EXCLUDED.agent_role_id`, f.ws, roleID)
	require.NoError(t, err)

	provisioned := 0
	svc := orchestrator.New(f.store, func(context.Context, string) (string, error) {
		provisioned++
		return "ses_fresh", nil
	}, nil)
	out, err := svc.Converge(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, orchestrator.OutcomeDesignated, out)
	assert.Zero(t, provisioned, "designating an existing session never creates one")
	cur, err := svc.Current(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, "ses_orch", cur)

	// A second pass is a no-op: one is designated.
	out, err = svc.Converge(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, orchestrator.OutcomeNoop, out)
}

func TestIntegration_Orchestrator_ExemptFromTopLevelCap(t *testing.T) {
	f := newPG(t, true)
	now := time.Now().UTC()
	f.seed(t, "ses_orch", "", false, now)
	f.seed(t, "ses_work_1", "", false, now)
	f.seed(t, "ses_work_2", "", false, now)
	db := &database.Service{DB: f.h.SQLDB()}

	n, err := db.CountTopLevelSessions(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	ok, _, err := f.store.CAS(f.ctx, f.ws, orchestrator.Unset, orchestrator.SessionPointer("ses_orch"), "")
	require.NoError(t, err)
	require.True(t, ok)
	n, err = db.CountTopLevelSessions(f.ctx, f.ws)
	require.NoError(t, err)
	assert.Equal(t, 2, n, "only the pointer session is exempt from the top-level session cap")
}
