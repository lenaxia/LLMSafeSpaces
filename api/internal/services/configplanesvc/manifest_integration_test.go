// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package configplanesvc

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/configplane"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// Story CF1 against the migrated schema (migration 000072): the manifest
// is built from Postgres through the production sources and stored with
// its revision and removed records in workspace_config_manifests.

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("Skipping PG integration test: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Skipf("Skipping PG integration test: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func seedWorkspace(t *testing.T, pool *pgxpool.Pool) (wsID, userID string) {
	t.Helper()
	ctx := context.Background()
	wsID, userID = uuid.NewString(), uuid.NewString()
	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, role, status, active, created_at, updated_at)
		VALUES ($1, $2, $3, 'x', 'user', 'active', true, now(), now())`,
		userID, "cf1-"+userID[:8], "cf1-"+userID[:8]+"@test.com")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO workspaces (id, user_id, name, created_at, updated_at) VALUES ($1, $2, 'cf1-ws', now(), now())`, wsID, userID)
	require.NoError(t, err)
	t.Cleanup(func() {
		c := context.Background()
		_, _ = pool.Exec(c, `DELETE FROM mcp_servers WHERE owner_type = 'user' AND owner_id = $1`, userID)
		_, _ = pool.Exec(c, `DELETE FROM workspaces WHERE id = $1`, wsID)
		_, _ = pool.Exec(c, `DELETE FROM users WHERE id = $1`, userID)
	})
	return wsID, userID
}

// TestIntegration_DeleteAutoApplyRule_LeavesNextManifestAndQuota is CF1
// criterion 1 end to end: an auto-apply rule's server is in the
// workspace's manifest; deleting the rule makes the NEXT manifest carry
// it as a removed record (not present) and drops it from the
// max_mcp_servers_per_workspace count.
func TestIntegration_DeleteAutoApplyRule_LeavesNextManifestAndQuota(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	wsID, userID := seedWorkspace(t, pool)

	store := secrets.NewPgSecretStore(pool)
	mk := func(name string) string {
		id := uuid.NewString()
		require.NoError(t, store.CreateMCPServer(ctx, &secrets.MCPServerRow{
			ID: id, OwnerType: "user", OwnerID: userID, Name: name, Transport: "http",
			URL: "https://" + name + ".example.com", Ciphertext: []byte("x"), KeyVersion: 1,
			Enabled: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}))
		return id
	}
	ruled := mk("ruled")
	explicit := mk("explicit")
	require.NoError(t, store.CreateMCPServerAutoApply(ctx, ruled, "user", &userID))
	require.NoError(t, store.BindMCPServerToWorkspace(ctx, explicit, wsID))

	b := NewBuilder(NewPgStore(pool), 0, SecretsSource{Rows: secrets.NewSecretService(nil, store)})
	ref := WorkspaceRef{WorkspaceID: wsID, OwnerUserID: userID}

	m1, changed, err := b.Build(ctx, ref)
	require.NoError(t, err)
	require.True(t, changed)
	for _, id := range []string{ruled, explicit} {
		e, ok := m1.Lookup(configplane.KindMCP, id)
		require.True(t, ok, id)
		assert.Equal(t, configplane.StatePresent, e.State)
	}
	n, err := store.CountWorkspaceMCPServers(ctx, wsID)
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	require.NoError(t, store.DeleteMCPServerAutoApply(ctx, ruled, "user", &userID))

	m2, changed, err := b.Build(ctx, ref)
	require.NoError(t, err)
	require.True(t, changed)
	assert.Equal(t, m1.Rev+1, m2.Rev)
	rec, ok := m2.Lookup(configplane.KindMCP, ruled)
	require.True(t, ok, "the removed server is carried as a removed record")
	assert.Equal(t, configplane.StateRemoved, rec.State)
	keep, ok := m2.Lookup(configplane.KindMCP, explicit)
	require.True(t, ok)
	assert.Equal(t, configplane.StatePresent, keep.State)
	n, err = store.CountWorkspaceMCPServers(ctx, wsID)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the rule's server no longer counts toward max_mcp_servers_per_workspace")

	// The stored row is what the next build (another replica, a restart)
	// starts from: revision and tombstone survive.
	stored, err := NewPgStore(pool).Load(ctx, wsID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, m2, *stored)
}

func TestIntegration_PgStoreCAS(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	wsID, _ := seedWorkspace(t, pool)
	st := NewPgStore(pool)

	got, err := st.Load(ctx, wsID)
	require.NoError(t, err)
	assert.Nil(t, got)

	m1 := configplane.Manifest{WorkspaceID: wsID, Rev: 1, Entries: []configplane.Entry{{Kind: configplane.KindAllowDir, Key: "/tmp/*", Hash: "h", State: configplane.StatePresent, RestartClass: configplane.RestartReload, Rev: 1}}}
	require.NoError(t, st.Save(ctx, m1, 0))
	assert.ErrorIs(t, st.Save(ctx, m1, 0), ErrConflict, "a second first-build loses the race")

	m2 := m1
	m2.Rev = 2
	assert.ErrorIs(t, st.Save(ctx, m2, 5), ErrConflict, "a stale prevRev loses")
	require.NoError(t, st.Save(ctx, m2, 1))
	got, err = st.Load(ctx, wsID)
	require.NoError(t, err)
	assert.Equal(t, m2, *got)
}
