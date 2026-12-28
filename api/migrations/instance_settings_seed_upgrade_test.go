// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

// instance_settings_seed_upgrade_test.go — tsk-crimson-tanker-endures:
// the real-Postgres pin for the seed-default upgrade's discriminator.
// settings.Seed upgrades an UNTOUCHED seed row that still holds a
// superseded default (harness.enabled ["opencode"] → ["opencode","pi"]);
// "untouched" is updated_at = created_at, which holds only because
// trg_instance_settings_updated_at stamps every UPDATE — including the
// admin PUT's INSERT … ON CONFLICT DO UPDATE. This proves that premise
// against the migrated schema: a seeded row is upgraded; a row an
// operator wrote (even back to the old default) is not. Skips without
// TEST_DATABASE_URL.
package migrations_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
)

func TestInstanceSettingsSeedUpgrade_OnlyUntouchedRows(t *testing.T) {
	dsn := scratchDB(t)
	m := migrateAt(t, dsn)
	if err := m.Up(); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	const seedSQL = `INSERT INTO instance_settings (key, value) VALUES ($1, $2) ON CONFLICT (key) DO NOTHING`
	const adminPutSQL = `INSERT INTO instance_settings (key, value) VALUES ($1, $2)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`
	old, cur := `["opencode"]`, `["opencode","pi"]`

	// Row A: seeded at first boot, never edited.
	if _, err := conn.Exec(ctx, seedSQL, "t.untouched", old); err != nil {
		t.Fatalf("seed A: %v", err)
	}
	// Row B: seeded, then the operator explicitly wrote the old default
	// back (the "withdraw pi" write).
	if _, err := conn.Exec(ctx, seedSQL, "t.explicit", old); err != nil {
		t.Fatalf("seed B: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := conn.Exec(ctx, adminPutSQL, "t.explicit", old); err != nil {
		t.Fatalf("admin put B: %v", err)
	}

	for key, wantUpgraded := range map[string]bool{"t.untouched": true, "t.explicit": false} {
		tag, err := conn.Exec(ctx, database.UpgradeUntouchedInstanceSettingSQL, key, old, cur)
		if err != nil {
			t.Fatalf("upgrade %s: %v", key, err)
		}
		if got := tag.RowsAffected() == 1; got != wantUpgraded {
			t.Errorf("%s: upgraded=%v, want %v", key, got, wantUpgraded)
		}
		var v string
		if err := conn.QueryRow(ctx, `SELECT value::text FROM instance_settings WHERE key=$1`, key).Scan(&v); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		want := old
		if wantUpgraded {
			want = `["opencode", "pi"]` // jsonb text form
		}
		if v != want {
			t.Errorf("%s: value %s, want %s", key, v, want)
		}
	}
}
