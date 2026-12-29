// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// migration_000072_populated_test.go — settings audit S6: 000072 deletes
// the stored rows of the inert instance settings (credentials.autoProvision,
// workspace.defaultSecurityLevel, workflows.maxNodeOutputBytes, email.*)
// and leaves every other row alone. Pinned on a throwaway database parked
// at 000071 and seeded with both kinds of row. Skips without
// TEST_DATABASE_URL.
package migrations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
)

func TestMigration000072_DeletesInertSettingRowsOnly(t *testing.T) {
	dsn := scratchDB(t)
	m := migrateAt(t, dsn)
	if err := m.Migrate(71); err != nil {
		t.Fatalf("park at 71: %v", err)
	}
	ctx := context.Background()
	pool, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = pool.Close(ctx) }()

	seed := `
	INSERT INTO instance_settings (key, value) VALUES
	  ('credentials.autoProvision', 'true'::jsonb),
	  ('workspace.defaultSecurityLevel', '"high"'::jsonb),
	  ('workflows.maxNodeOutputBytes', '2048'::jsonb),
	  ('email.provider', '"ses"'::jsonb),
	  ('email.sesRegion', '"us-east-1"'::jsonb),
	  ('email.fromAddress', '"a@b.c"'::jsonb),
	  ('email.baseUrl', '"https://x"'::jsonb),
	  ('workflows.maxRunDurationSec', '7200'::jsonb),
	  ('rateLimiting.defaultLimit', '50'::jsonb)
	ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;`
	if _, err := pool.Exec(ctx, seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := m.Migrate(72); err != nil {
		t.Fatalf("up to 72: %v", err)
	}
	rows, err := pool.Query(ctx, `SELECT key FROM instance_settings ORDER BY key`)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	rows.Close()
	assert.Equal(t, []string{"rateLimiting.defaultLimit", "workflows.maxRunDurationSec"}, keys,
		"only the inert rows are deleted; live settings keep their admin values")

	var v string
	if err := pool.QueryRow(ctx, `SELECT value::text FROM instance_settings WHERE key='workflows.maxRunDurationSec'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	assert.Equal(t, "7200", v)

	if err := m.Migrate(71); err != nil {
		t.Fatalf("down to 71: %v", err)
	}
}
