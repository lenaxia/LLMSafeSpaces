// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// migration_000077_populated_test.go — #2759: 000077 lowercases every
// mixed-case mcp_servers name that collides with nothing in its scope,
// leaves colliding rows untouched and reports each one in the migration
// output (RAISE WARNING), and tightens mcp_servers_name_check to the
// lowercase validation.ValidateSecretName set. Pinned on a throwaway
// database parked at 000076. Skips without TEST_DATABASE_URL.
package migrations_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	pgxdriver "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/migrations"
)

// noticeLog collects the server notices (RAISE NOTICE/WARNING) the
// migration connection receives — the migration's own output.
type noticeLog struct {
	mu   sync.Mutex
	msgs []string
}

func (l *noticeLog) add(_ *pgconn.PgConn, n *pgconn.Notice) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, n.Severity+": "+n.Message)
}

func (l *noticeLog) with(sub string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, m := range l.msgs {
		if strings.Contains(m, sub) {
			out = append(out, m)
		}
	}
	return out
}

func migrateWithNotices(t *testing.T, dsn string) (*migrate.Migrate, *noticeLog) {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	log := &noticeLog{}
	cfg.OnNotice = log.add
	sqlDB := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = sqlDB.Close() })
	drv, err := pgxdriver.WithInstance(sqlDB, &pgxdriver.Config{})
	require.NoError(t, err)
	src, err := iofs.New(migrations.FS, ".")
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", src, "pgx", drv)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	return m, log
}

type mcpSeed struct{ ownerType, ownerID, name string }

func seedMCPServers(t *testing.T, ctx context.Context, conn *pgx.Conn, rows []mcpSeed) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, r := range rows {
		var id string
		err := conn.QueryRow(ctx, `
			INSERT INTO mcp_servers (owner_type, owner_id, name, transport, url, ciphertext)
			VALUES ($1, $2, $3, 'http', 'https://mcp.example.com', '\x00'::bytea) RETURNING id::text`,
			r.ownerType, r.ownerID, r.name).Scan(&id)
		require.NoError(t, err, "seed %v", r)
		ids[r.ownerType+"/"+r.ownerID+"/"+r.name] = id
	}
	return ids
}

func mcpNameByID(t *testing.T, ctx context.Context, conn *pgx.Conn, id string) string {
	t.Helper()
	var n string
	require.NoError(t, conn.QueryRow(ctx, `SELECT name FROM mcp_servers WHERE id = $1`, id).Scan(&n))
	return n
}

func nameCheck(t *testing.T, ctx context.Context, conn *pgx.Conn) (def string, validated bool) {
	t.Helper()
	require.NoError(t, conn.QueryRow(ctx, `
		SELECT pg_get_constraintdef(oid), convalidated FROM pg_constraint
		 WHERE conname = 'mcp_servers_name_check'`).Scan(&def, &validated))
	return def, validated
}

func TestMigration000077_Backfill(t *testing.T) {
	dsn := scratchDB(t)
	m, notices := migrateWithNotices(t, dsn)
	require.NoError(t, m.Migrate(76), "park at 76")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	ids := seedMCPServers(t, ctx, conn, []mcpSeed{
		{"admin", "_platform", "LiteLLM"}, // no collision → litellm
		{"org", "org-1", "GitHub"},        // collides with org-1/github → left
		{"org", "org-1", "github"},        // already lowercase → untouched
		{"org", "org-2", "GitHub"},        // other scope, no collision → github
		{"user", "u-1", "Wiki"},           // collides with WIKI → left
		{"user", "u-1", "WIKI"},           // collides with Wiki → left
		{"user", "u-1", "lower-ok"},       // untouched
	})

	require.NoError(t, m.Migrate(77), "up to 77")

	assert.Equal(t, "litellm", mcpNameByID(t, ctx, conn, ids["admin/_platform/LiteLLM"]))
	assert.Equal(t, "github", mcpNameByID(t, ctx, conn, ids["org/org-2/GitHub"]))
	assert.Equal(t, "GitHub", mcpNameByID(t, ctx, conn, ids["org/org-1/GitHub"]), "collision left unchanged")
	assert.Equal(t, "github", mcpNameByID(t, ctx, conn, ids["org/org-1/github"]))
	assert.Equal(t, "Wiki", mcpNameByID(t, ctx, conn, ids["user/u-1/Wiki"]), "collision left unchanged")
	assert.Equal(t, "WIKI", mcpNameByID(t, ctx, conn, ids["user/u-1/WIKI"]), "collision left unchanged")
	assert.Equal(t, "lower-ok", mcpNameByID(t, ctx, conn, ids["user/u-1/lower-ok"]))

	collisions := notices.with("mcp_servers name backfill collision")
	require.Len(t, collisions, 3, "one report line per colliding row: %v", notices.msgs)
	for _, key := range []string{"org/org-1/GitHub", "user/u-1/Wiki", "user/u-1/WIKI"} {
		var hit bool
		for _, c := range collisions {
			if strings.Contains(c, "id="+ids[key]) && strings.HasPrefix(c, "WARNING") {
				hit = true
			}
		}
		assert.True(t, hit, "collision for %s (id %s) reported", key, ids[key])
	}
	summary := notices.with("mcp_servers name backfill:")
	require.Len(t, summary, 1)
	assert.Contains(t, summary[0], "2 row(s) lowercased, 3 collision(s)")

	def, validated := nameCheck(t, ctx, conn)
	assert.Contains(t, def, "^[a-z0-9_][a-z0-9._-]{0,62}$")
	assert.False(t, validated, "leftover collisions keep the CHECK NOT VALID")

	// The tightened CHECK binds every new write.
	_, err = conn.Exec(ctx, `INSERT INTO mcp_servers (owner_type, owner_id, name, transport, url, ciphertext)
		VALUES ('admin', '_platform', 'NewUpper', 'http', 'https://x', '\x00'::bytea)`)
	require.Error(t, err, "uppercase rejected by the DB CHECK")
	assert.Contains(t, err.Error(), "mcp_servers_name_check")
	_, err = conn.Exec(ctx, `INSERT INTO mcp_servers (owner_type, owner_id, name, transport, url, ciphertext)
		VALUES ('admin', '_platform', 'my.server_1', 'http', 'https://x', '\x00'::bytea)`)
	require.NoError(t, err, "the ValidateSecretName set is accepted")

	require.NoError(t, m.Migrate(76), "down to 76")
	def, _ = nameCheck(t, ctx, conn)
	assert.Contains(t, def, "^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$", "down restores 000012's CHECK")
}

func TestMigration000077_CleanValidates(t *testing.T) {
	dsn := scratchDB(t)
	m, notices := migrateWithNotices(t, dsn)
	require.NoError(t, m.Migrate(76), "park at 76")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	ids := seedMCPServers(t, ctx, conn, []mcpSeed{
		{"admin", "_platform", "LiteLLM"},
		{"org", "org-1", "wiki"},
	})
	require.NoError(t, m.Migrate(77), "up to 77")

	assert.Equal(t, "litellm", mcpNameByID(t, ctx, conn, ids["admin/_platform/LiteLLM"]))
	assert.Empty(t, notices.with("mcp_servers name backfill collision"))
	_, validated := nameCheck(t, ctx, conn)
	assert.True(t, validated, "no leftovers → the CHECK is VALIDATEd")
}
