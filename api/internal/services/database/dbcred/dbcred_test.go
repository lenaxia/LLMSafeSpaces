// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package dbcred

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/services/metrics"
)

// Test-only placeholder credentials — not secrets.
const (
	oldPW = "test-value-before-rotation"
	newPW = "test-value-after-rotation"
)

// fakePG is a minimal Postgres wire server (cleartext password auth) that
// accepts exactly one password, refusing any other with SQLSTATE 28P01 —
// the RDS-rotation shape. It records every password it was offered.
type fakePG struct {
	mu     sync.Mutex
	accept string
	seen   []string
}

func (f *fakePG) setAccept(pw string) { f.mu.Lock(); f.accept = pw; f.mu.Unlock() }

func (f *fakePG) offered() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func (f *fakePG) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	go f.serve(server)
	return client, nil
}

func (f *fakePG) serve(c net.Conn) {
	defer c.Close()
	be := pgproto3.NewBackend(c, c)
	if _, err := be.ReceiveStartupMessage(); err != nil {
		return
	}
	be.Send(&pgproto3.AuthenticationCleartextPassword{})
	if be.Flush() != nil || be.SetAuthType(pgproto3.AuthTypeCleartextPassword) != nil {
		return
	}
	msg, err := be.Receive()
	if err != nil {
		return
	}
	pm, ok := msg.(*pgproto3.PasswordMessage)
	if !ok {
		return
	}
	f.mu.Lock()
	f.seen = append(f.seen, pm.Password)
	accept := f.accept
	f.mu.Unlock()
	if pm.Password != accept {
		be.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "28P01",
			Message: `password authentication failed for user "tester"`})
		_ = be.Flush()
		return
	}
	be.Send(&pgproto3.AuthenticationOk{})
	be.Send(&pgproto3.BackendKeyData{ProcessID: 1, SecretKey: []byte{0, 0, 0, 1}})
	be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if be.Flush() != nil {
		return
	}
	for {
		msg, err := be.Receive()
		if err != nil {
			return
		}
		switch msg.(type) {
		case *pgproto3.Query:
			be.Send(&pgproto3.EmptyQueryResponse{})
			be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if be.Flush() != nil {
				return
			}
		case *pgproto3.Terminate:
			return
		}
	}
}

func testConfig(file string) *config.Config {
	cfg := &config.Config{}
	cfg.Database.Host = "127.0.0.1"
	cfg.Database.Port = 5432
	cfg.Database.User = "tester"
	cfg.Database.Database = "testdb"
	cfg.Database.SSLMode = "disable"
	cfg.Database.PasswordFile = file
	return cfg
}

func writePW(t *testing.T, path, pw string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(pw+"\n"), 0o600))
}

// assertNoPassword fails when any captured log entry carries either test
// password in its message or any field.
func assertNoPassword(t *testing.T, logs *observer.ObservedLogs) {
	t.Helper()
	for _, e := range logs.All() {
		blob := e.Message + " " + fmt.Sprint(e.ContextMap())
		for _, pw := range []string{oldPW, newPW} {
			assert.NotContains(t, blob, pw, "a log line leaked the password: %q", e.Message)
		}
	}
}

func newSQLDB(t *testing.T, f *fakePG, src *Source) func(context.Context) error {
	t.Helper()
	cc, err := pgx.ParseConfig(ConnString(testConfig(src.File())))
	require.NoError(t, err)
	cc.DialFunc = f.dial
	db := src.OpenDB(*cc)
	db.SetMaxIdleConns(0) // every Ping is a NEW connection
	t.Cleanup(func() { _ = db.Close() })
	return db.PingContext
}

// TestNewConnectionUsesRotatedFile pins AC1: the password file is re-read
// for every new connection — a value rewritten in the file (what the
// kubelet does to a mounted Secret after an ESO sync) is used by the next
// connection of the SAME pool, with no restart.
func TestNewConnectionUsesRotatedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "postgres-password")
	writePW(t, path, oldPW)
	log, logs := logger.NewObserved()
	src := FromConfig(testConfig(path), log)
	f := &fakePG{accept: oldPW}
	ping := newSQLDB(t, f, src)

	require.NoError(t, ping(context.Background()))

	// Rotation: the database moves to the new value, then the file does.
	f.setAccept(newPW)
	writePW(t, path, newPW)
	require.NoError(t, ping(context.Background()), "the next new connection must use the rotated file")
	assert.Equal(t, []string{oldPW, newPW}, f.offered())
	assertNoPassword(t, logs)
}

// TestBeforeConnectReadsFileEachCall pins the hook itself over a real
// pgx.ConnConfig: two calls around a file rewrite set two passwords.
func TestBeforeConnectReadsFileEachCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pw")
	writePW(t, path, oldPW)
	log, _ := logger.NewObserved()
	src := New(path, "", log)
	cc, err := pgx.ParseConfig(ConnString(testConfig(path)))
	require.NoError(t, err)
	assert.Empty(t, cc.Password, "the DSN must carry no password")

	require.NoError(t, src.BeforeConnect(context.Background(), cc))
	assert.Equal(t, oldPW, cc.Password, "trailing newline trimmed")
	writePW(t, path, newPW)
	require.NoError(t, src.BeforeConnect(context.Background(), cc))
	assert.Equal(t, newPW, cc.Password)
}

// TestAuthFailureRereadsAndRetriesOnce pins AC2 on the *sql.DB path
// (/readyz's pool): a 28P01 logs an ERROR naming the SQLSTATE (never the
// password), waits the bounded backoff, re-reads the file and retries
// once — the same Ping succeeds.
func TestAuthFailureRereadsAndRetriesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pw")
	writePW(t, path, oldPW)
	log, logs := logger.NewObserved()
	src := FromConfig(testConfig(path), log, WithRetryBackoff(50*time.Millisecond))
	var slept []time.Duration
	src.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		writePW(t, path, newPW) // the kubelet refresh lands during the backoff
		return nil
	}
	f := &fakePG{accept: newPW}
	before := AuthFailures()

	require.NoError(t, newSQLDB(t, f, src)(context.Background()))

	assert.Equal(t, []string{oldPW, newPW}, f.offered(), "exactly one retry, with the re-read value")
	assert.Equal(t, []time.Duration{50 * time.Millisecond}, slept)
	assert.Equal(t, before+1, AuthFailures())
	errs := logs.FilterMessage("database authentication failed").All()
	require.Len(t, errs, 1)
	assert.Equal(t, "error", errs[0].Level.String())
	assert.Equal(t, "28P01", errs[0].ContextMap()["sqlstate"])
	assert.Equal(t, "file", errs[0].ContextMap()["password_source"])
	assertNoPassword(t, logs)
}

// TestAuthFailureRetriesOnlyOnce: a password that is still wrong after the
// re-read fails after exactly two attempts (bounded — no retry storm).
func TestAuthFailureRetriesOnlyOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pw")
	writePW(t, path, oldPW)
	log, logs := logger.NewObserved()
	src := FromConfig(testConfig(path), log)
	sleeps := 0
	src.sleep = func(context.Context, time.Duration) error { sleeps++; return nil }
	f := &fakePG{accept: newPW}

	err := newSQLDB(t, f, src)(context.Background())
	require.Error(t, err)
	code, ok := AuthFailureCode(err)
	assert.True(t, ok)
	assert.Equal(t, "28P01", code)
	assert.NotContains(t, err.Error(), oldPW)
	// database/sql itself retries a connect on driver.ErrBadConn only; a
	// 28P01 is not that, so the count is ours alone.
	assert.Equal(t, []string{oldPW, oldPW}, f.offered())
	assert.Equal(t, 1, sleeps)
	assert.Len(t, logs.FilterMessage("database authentication failed").All(), 2)
	assertNoPassword(t, logs)
}

// TestNonAuthErrorIsNotRetried: only 28P01 earns the retry.
func TestNonAuthErrorIsNotRetried(t *testing.T) {
	log, _ := logger.NewObserved()
	src := New("", "x", log)
	src.sleep = func(context.Context, time.Duration) error { t.Fatal("no backoff for a non-auth error"); return nil }
	calls := 0
	_, err := connectWithRetry(context.Background(), src, func() (int, error) {
		calls++
		return 0, errors.New("connection refused")
	})
	require.Error(t, err)
	assert.Equal(t, 1, calls)
}

// TestRetryBackoffIsBounded: the configurable backoff is clamped, and a
// canceled context ends the wait with the original error.
func TestRetryBackoffIsBounded(t *testing.T) {
	log, _ := logger.NewObserved()
	assert.Equal(t, MaxRetryBackoff, New("", "", log, WithRetryBackoff(time.Hour)).backoff)
	assert.Equal(t, DefaultRetryBackoff, New("", "", log, WithRetryBackoff(0)).backoff)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, sleepCtx(ctx, time.Hour), context.Canceled)
}

// TestPoolPathRetriesWithinTheAcquire pins AC1+AC2 on the pgxpool path
// (secrets + board pools). The first 28P01 marks the source suspect; the
// next acquire validates the credential with the one re-read retry
// before pgxpool connects, so it succeeds without a restart.
func TestPoolPathRetriesWithinTheAcquire(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pw")
	writePW(t, path, oldPW)
	log, logs := logger.NewObserved()
	cfg := testConfig(path)
	pc, err := PoolConfig(cfg, log, nil)
	require.NoError(t, err)
	f := &fakePG{accept: newPW} // the database has already rotated
	pc.ConnConfig.DialFunc = f.dial
	pc.MinConns = 0
	src := poolSource(t, pc)
	src.sleep = func(context.Context, time.Duration) error { writePW(t, path, newPW); return nil }
	pool, err := pgxpool.NewWithConfig(context.Background(), pc)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	// Acquire 1: pgxpool's own connect with the stale file → 28P01.
	_, err = pool.Acquire(context.Background())
	require.Error(t, err)
	_, isAuth := AuthFailureCode(err)
	require.True(t, isAuth)
	require.True(t, src.suspect.Load())

	// Acquire 2: probe (stale) → 28P01 → backoff (the file rotates) →
	// probe with the re-read value → ok → pgxpool connects.
	conn, err := pool.Acquire(context.Background())
	require.NoError(t, err)
	conn.Release()
	assert.False(t, src.suspect.Load())
	assert.Equal(t, []string{oldPW, oldPW, newPW, newPW}, f.offered())
	assertNoPassword(t, logs)
}

// poolSource recovers the Source PoolConfig installed (the tracer holds it).
func poolSource(t *testing.T, pc *pgxpool.Config) *Source {
	t.Helper()
	tr, ok := pc.ConnConfig.Tracer.(*tracer)
	require.True(t, ok)
	return tr.src
}

// TestEnvFallback: no file → the env value; an unreadable file → the env
// value with a WARN naming the path (not the value); no fallback → error.
func TestEnvFallback(t *testing.T) {
	log, logs := logger.NewObserved()
	pw, err := New("", oldPW, log).Password()
	require.NoError(t, err)
	assert.Equal(t, oldPW, pw)

	missing := filepath.Join(t.TempDir(), "absent")
	pw, err = New(missing, oldPW, log).Password()
	require.NoError(t, err)
	assert.Equal(t, oldPW, pw)
	require.Len(t, logs.FilterMessage("database password file unreadable; using the startup environment value").All(), 1)
	assertNoPassword(t, logs)

	_, err = New(missing, "", log).Password()
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), missing))
}

// TestConnStringHasNoPassword: no DSN the API builds carries the password.
func TestConnStringHasNoPassword(t *testing.T) {
	cfg := testConfig("")
	cfg.Database.Password = oldPW
	assert.NotContains(t, ConnString(cfg), oldPW)
	assert.NotContains(t, ConnString(cfg), "password=")
}

// TestAuthFailureCounterIsAlertable pins the addendum (thread 149, 09:11
// PT): at 03:12 the trigger runner's new connections on the *sql.DB pool
// failed with 28P01 4.5 h before /readyz went red. Every 28P01 — on any
// pool, before any retry outcome — must bump
// llmsafespaces_db_auth_failures_total{pool,sqlstate} (the
// LLMSafeSpacesDBAuthFailures rule) and the process counter the readiness
// heartbeat ships as DbAuthFailures (the CloudWatch owner alarm).
func TestAuthFailureCounterIsAlertable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pw")
	writePW(t, path, oldPW)
	log, logs := logger.NewObserved()
	src := FromConfig(testConfig(path), log, WithPool("sql"))
	src.sleep = func(context.Context, time.Duration) error { return nil }
	f := &fakePG{accept: newPW} // rotated; the file has not caught up
	metric := metrics.DBAuthFailuresCounter().WithLabelValues("sql", "28P01")
	beforeMetric := testutil.ToFloat64(metric)
	beforeProc := AuthFailures()

	require.Error(t, newSQLDB(t, f, src)(context.Background()))

	assert.Equal(t, beforeMetric+2, testutil.ToFloat64(metric), "both attempts (first + the one retry) are counted")
	assert.Equal(t, beforeProc+2, AuthFailures())
	for _, e := range logs.FilterMessage("database authentication failed").All() {
		assert.Equal(t, "sql", e.ContextMap()["pool"])
	}
}
