// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// decorate_provenance_2309_internal_test.go — the r0 review's
// test-integrity finding: decorateProject's #2309 provenance fallback
// (pause.go) ships with zero coverage. In-package because
// decorateProject is unexported AND the fallback is unreachable through
// the public API: every projectColumns read pre-derives via the LEFT
// JOIN, so the fallback fires only on hand-built (underived) rows —
// exactly the fakes/tests class it exists for. The pin drives the REAL
// service against REAL workspace rows: the underived signature derives
// (live → name+orphaned=false; soft-deleted → name renders + orphaned;
// hard-missing → the impossible-per-FK state renders orphaned=true with
// an empty name), and every already-derived or absent-target row skips
// (the underived signature is the ONLY trigger — an overwrite here
// would clobber rows the JOIN already answered).
package board

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecorateProject_ProvenanceFallback2309(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	defer pool.Close()

	ctx := context.Background()
	const owner = "decorate-2309-user"
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, 'decorate-2309@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`, owner)
	require.NoError(t, err)

	liveWS := uuid.NewString()
	deadWS := uuid.NewString()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1, $2, 'ws-live-2309', 'default', now(), now()),
		       ($3, $2, 'ws-dead-2309', 'default', now(), now())
	`, liveWS, owner, deadWS)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE workspaces SET deleted_at=now() WHERE id=$1`, deadWS)
	require.NoError(t, err, "seed: soft-delete the second workspace (the row SURVIVES)")

	s := NewService(pool, EngineConfig{})

	t.Run("underived_live_workspace_derives_name_and_false", func(t *testing.T) {
		p := &Project{TargetWorkspaceID: liveWS}
		s.decorateProject(ctx, p)
		assert.Equal(t, "ws-live-2309", p.TargetWorkspaceName)
		assert.False(t, p.TargetWorkspaceOrphaned)
	})

	t.Run("underived_soft_deleted_workspace_renders_name_and_orphaned", func(t *testing.T) {
		p := &Project{TargetWorkspaceID: deadWS}
		s.decorateProject(ctx, p)
		assert.Equal(t, "ws-dead-2309", p.TargetWorkspaceName,
			"the workspace row survives soft-delete — the name renders for orphans")
		assert.True(t, p.TargetWorkspaceOrphaned)
	})

	t.Run("underived_hard_missing_row_renders_orphaned_true", func(t *testing.T) {
		p := &Project{TargetWorkspaceID: uuid.NewString()}
		s.decorateProject(ctx, p)
		assert.Empty(t, p.TargetWorkspaceName, "no row to name")
		assert.True(t, p.TargetWorkspaceOrphaned,
			"the impossible-per-FK hard-missing state still renders orphaned (the ErrNoRows arm)")
	})

	t.Run("absent_target_skips_and_stays_zero", func(t *testing.T) {
		p := &Project{}
		s.decorateProject(ctx, p)
		assert.Empty(t, p.TargetWorkspaceName)
		assert.False(t, p.TargetWorkspaceOrphaned)
	})

	t.Run("already_derived_rows_skip", func(t *testing.T) {
		live := &Project{TargetWorkspaceID: liveWS, TargetWorkspaceName: "ws-live-2309"}
		s.decorateProject(ctx, live)
		assert.Equal(t, "ws-live-2309", live.TargetWorkspaceName)
		assert.False(t, live.TargetWorkspaceOrphaned)
		orphan := &Project{TargetWorkspaceID: deadWS, TargetWorkspaceName: "ws-dead-2309", TargetWorkspaceOrphaned: true}
		s.decorateProject(ctx, orphan)
		assert.True(t, orphan.TargetWorkspaceOrphaned)
	})
}
