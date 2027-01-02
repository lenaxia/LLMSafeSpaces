// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database/dbcred"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
)

// TestIntegrationDBCredentialRotation replays the 2027-01-02 incident
// against a real Postgres: the API's production constructors (the
// *sql.DB behind /readyz, and the pgxpool config the secrets + board
// pools use) are built over a mounted password file; the role's password
// is ALTERed; then the file is rewritten. New connections on the SAME
// pools succeed with no restart.
//
// The born-red leg: between the ALTER and the file rewrite, a new
// connection MUST fail with 28P01 — proving the server really checks the
// password (a trust-auth server would make the rest vacuous) and that the
// old credential was genuinely retired.
func TestIntegrationDBCredentialRotation(t *testing.T) {
	h := testharness.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	base, err := pgx.ParseConfig(h.DSN())
	require.NoError(t, err)

	role := "dbcred_rot_" + strings.ToLower(strings.ReplaceAll(h.ID(), "-", "_"))
	first, second := randomPassword(t), randomPassword(t)
	admin := h.Pool()
	execFormatted(ctx, t, admin, "CREATE ROLE %I LOGIN PASSWORD %L", role, first)
	execFormatted(ctx, t, admin, "GRANT CONNECT ON DATABASE %I TO %I", base.Database, role)

	path := filepath.Join(t.TempDir(), "postgres-password")
	require.NoError(t, os.WriteFile(path, []byte(first), 0o600))

	cfg := &config.Config{}
	cfg.Database.Host = base.Host
	cfg.Database.Port = int(base.Port)
	cfg.Database.User = role
	cfg.Database.Database = base.Database
	cfg.Database.SSLMode = "disable"
	cfg.Database.PasswordFile = path
	cfg.Database.MaxOpenConns = 4
	cfg.Database.MaxIdleConns = 0 // every Ping below is a NEW connection
	// No env fallback: a stale fallback must not be able to mask the file.
	cfg.Database.Password = ""

	log, logs := logger.NewObserved()
	svc, err := New(cfg, log)
	require.NoError(t, err, "database.New over the password file")
	pc, err := dbcred.PoolConfig(cfg, log, NewQueryTracer())
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_ = svc.DB.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		execFormatted(dropCtx, t, admin, "REVOKE CONNECT ON DATABASE %I FROM %I", base.Database, role)
		execFormatted(dropCtx, t, admin, "DROP ROLE IF EXISTS %I", role)
	})
	require.NoError(t, svc.Ping(ctx))
	require.NoError(t, pool.Ping(ctx))

	// RDS rotates the credential. The file (kubelet) has not caught up.
	execFormatted(ctx, t, admin, "ALTER ROLE %I PASSWORD %L", role, second)
	pool.Reset() // pooled connections age out, as they did at 07:41

	err = svc.Ping(ctx)
	require.Error(t, err, "born-red: a new connection with the retired password must fail")
	code, ok := dbcred.AuthFailureCode(err)
	require.True(t, ok, "want SQLSTATE 28P01, got %v", err)
	assert.Equal(t, dbcred.SQLStateInvalidPassword, code)
	err = pool.Ping(ctx)
	require.Error(t, err)
	_, ok = dbcred.AuthFailureCode(err)
	require.True(t, ok, "pgxpool: want SQLSTATE 28P01, got %v", err)

	// The kubelet refreshes the mounted Secret.
	require.NoError(t, os.WriteFile(path, []byte(second), 0o600))

	require.NoError(t, svc.Ping(ctx), "*sql.DB: the next new connection uses the rotated file, no restart")
	require.NoError(t, pool.Ping(ctx), "pgxpool: the next new connection uses the rotated file, no restart")
	var who string
	require.NoError(t, svc.DB.QueryRowContext(ctx, "SELECT current_user").Scan(&who))
	assert.Equal(t, role, who)

	authErrs := logs.FilterMessage("database authentication failed").All()
	require.NotEmpty(t, authErrs, "the 28P01 must be logged")
	for _, e := range authErrs {
		assert.Equal(t, "28P01", e.ContextMap()["sqlstate"])
	}
	for _, e := range logs.All() {
		blob := e.Message + " " + fmt.Sprint(e.ContextMap())
		assert.NotContains(t, blob, first)
		assert.NotContains(t, blob, second)
	}
}

func randomPassword(t *testing.T) string {
	t.Helper()
	b := make([]byte, 24)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return hex.EncodeToString(b)
}

// execFormatted runs DDL built server-side with format(%I/%L), so role
// names and passwords are quoted by Postgres, never by string splicing.
func execFormatted(ctx context.Context, t *testing.T, pool *pgxpool.Pool, format string, args ...any) {
	t.Helper()
	var stmt string
	placeholders := make([]string, len(args))
	for i := range args {
		placeholders[i] = fmt.Sprintf("$%d::text", i+2)
	}
	q := "SELECT format($1::text, " + strings.Join(placeholders, ", ") + ")"
	require.NoError(t, pool.QueryRow(ctx, q, append([]any{format}, args...)...).Scan(&stmt))
	_, err := pool.Exec(ctx, stmt)
	require.NoError(t, err, "exec %s", format)
}
