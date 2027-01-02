// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package dbcred supplies the Postgres password for every NEW database
// connection the API opens.
//
// 2027-01-02 incident: the RDS-managed master secret rotated, ESO synced
// the new value into the chart Secret, but the API had read the password
// from its environment once at startup. Pooled connections survived for
// hours; the first new connection after they aged out failed with
// SQLSTATE 28P01 and /readyz stayed red until a manual rollout restart.
//
// The fix: the chart mounts the password as a file (a Secret volume the
// kubelet refreshes in place), and every connection path reads it through
// a Source:
//
//   - Source.BeforeConnect re-reads the file for each new connection, so
//     a rotated value is used as soon as the kubelet has refreshed it —
//     no restart;
//   - on SQLSTATE 28P01 the connection is retried ONCE after a bounded
//     backoff, re-reading the file first (OpenDB's connector for the
//     *sql.DB pool; PoolBeforeConnect for the pgxpool pools);
//   - the failure is logged at ERROR naming the SQLSTATE and counted in
//     llmsafespaces_db_auth_failures_total. The password itself is never
//     logged, put in a DSN, or returned in an error.
//
// The environment value (LLMSAFESPACES_DATABASE_PASSWORD) stays as the
// fallback for dev/local deployments that have no file, and for the
// moment a configured file is unreadable.
package dbcred

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/services/metrics"
)

// SQLStateInvalidPassword is Postgres' invalid_password error code.
const SQLStateInvalidPassword = "28P01"

const (
	// DefaultRetryBackoff is the pause before the single 28P01 retry.
	DefaultRetryBackoff = 500 * time.Millisecond
	// MaxRetryBackoff bounds the configurable backoff: a connection
	// attempt must never stall a request for longer than this on top of
	// the two connect attempts themselves.
	MaxRetryBackoff = 5 * time.Second
)

// authFailures counts every 28P01 observed process-wide. The readiness
// heartbeat publishes its delta so the auth failure is alertable outside
// the cluster too.
var authFailures atomic.Uint64

// AuthFailures returns the process-wide count of 28P01 connection failures.
func AuthFailures() uint64 { return authFailures.Load() }

// Source resolves the database password for each new connection.
type Source struct {
	file     string
	fallback string
	user     string
	host     string
	pool     string
	log      *logger.Logger
	backoff  time.Duration

	// suspect is set when a connection through this source was refused
	// with 28P01 and cleared by the next successful connection. While it
	// is set, PoolBeforeConnect validates the credential (with the single
	// retry) before pgxpool connects.
	suspect atomic.Bool

	// test seams
	readFile func(string) ([]byte, error)
	sleep    func(context.Context, time.Duration) error
	probe    func(context.Context, *pgx.ConnConfig) error
}

// Option configures a Source.
type Option func(*Source)

// WithRetryBackoff sets the pause before the single 28P01 retry, clamped
// to (0, MaxRetryBackoff].
func WithRetryBackoff(d time.Duration) Option {
	return func(s *Source) {
		switch {
		case d <= 0:
			s.backoff = DefaultRetryBackoff
		case d > MaxRetryBackoff:
			s.backoff = MaxRetryBackoff
		default:
			s.backoff = d
		}
	}
}

// WithPool names the connection pool this source feeds (the
// pool label on llmsafespaces_db_auth_failures_total and the log
// line): "sql" (the *sql.DB behind /readyz, handlers and the trigger
// runner), "secrets", "board".
func WithPool(name string) Option {
	return func(s *Source) { s.pool = name }
}

// New builds a Source. file may be empty (the fallback is then the only
// password); fallback is the startup environment value.
func New(file, fallback string, log *logger.Logger, opts ...Option) *Source {
	s := &Source{
		file:     strings.TrimSpace(file),
		fallback: fallback,
		log:      log,
		backoff:  DefaultRetryBackoff,
		pool:     "api",
		readFile: os.ReadFile,
		sleep:    sleepCtx,
		probe:    probeConnect,
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// FromConfig builds the Source for the API's database settings.
func FromConfig(cfg *config.Config, log *logger.Logger, opts ...Option) *Source {
	s := New(cfg.Database.PasswordFile, cfg.Database.Password, log, opts...)
	s.user = cfg.Database.User
	s.host = cfg.Database.Host
	return s
}

// ConnString is the keyword/value DSN for the API's database settings
// WITHOUT the password: the password is supplied per connection by
// BeforeConnect, so it never sits in a DSN a parse error could echo.
func ConnString(cfg *config.Config) string {
	return fmt.Sprintf("host=%s port=%d user=%s dbname=%s sslmode=%s",
		cfg.Database.Host, cfg.Database.Port, cfg.Database.User,
		cfg.Database.Database, cfg.Database.SSLMode)
}

// File reports the configured password file ("" when env-only).
func (s *Source) File() string { return s.file }

// Password returns the current password: the file's contents (a trailing
// newline trimmed) when a file is configured and readable, else the
// fallback. The file is read on every call — the caller is a connection
// being opened, never a hot path.
func (s *Source) Password() (string, error) {
	if s.file == "" {
		return s.fallback, nil
	}
	b, err := s.readFile(s.file)
	if err == nil {
		if pw := strings.TrimRight(string(b), "\r\n"); pw != "" {
			return pw, nil
		}
		err = errors.New("file is empty")
	}
	if s.fallback != "" {
		s.log.Warn("database password file unreadable; using the startup environment value",
			"password_file", s.file, "reason", err.Error())
		return s.fallback, nil
	}
	return "", fmt.Errorf("read database password file %s: %w", s.file, err)
}

// BeforeConnect sets the current password on a connection about to be
// opened. Fits pgxpool.Config.BeforeConnect and stdlib.OptionBeforeConnect.
func (s *Source) BeforeConnect(_ context.Context, cc *pgx.ConnConfig) error {
	pw, err := s.Password()
	if err != nil {
		return err
	}
	cc.Password = pw
	return nil
}

// PoolBeforeConnect is the pgxpool.Config.BeforeConnect hook. pgxpool has
// no seam to retry its own connect, so once this source has seen a 28P01
// (Tracer marks it) the hook validates the credential first — a probe
// connection with the same single re-read + backoff retry — and then
// hands pgxpool the freshest password. In the healthy state it only
// re-reads the file, like BeforeConnect.
func (s *Source) PoolBeforeConnect(ctx context.Context, cc *pgx.ConnConfig) error {
	if err := s.BeforeConnect(ctx, cc); err != nil {
		return err
	}
	if !s.suspect.Load() {
		return nil
	}
	_, _ = connectWithRetry(ctx, s, func() (struct{}, error) {
		probe := cc.Copy()
		if err := s.BeforeConnect(ctx, probe); err != nil {
			return struct{}{}, err
		}
		err := s.probe(ctx, probe)
		s.Observe(err)
		return struct{}{}, err
	})
	// Whatever the probe found, pgxpool's own connect uses the freshest
	// value and surfaces its own error.
	return s.BeforeConnect(ctx, cc)
}

// Observe records a connection outcome: a 28P01 is logged at ERROR with
// its SQLSTATE, counted, and marks the source suspect; a success clears
// the mark. Other errors are not this package's concern.
func (s *Source) Observe(err error) {
	if err == nil {
		s.suspect.Store(false)
		return
	}
	code, ok := AuthFailureCode(err)
	if !ok {
		return
	}
	s.suspect.Store(true)
	authFailures.Add(1)
	metrics.RecordDBAuthFailure(s.pool, code)
	// The PgError message names the user, never the password; the
	// wrapped connect error is deliberately not logged whole.
	s.log.Error("database authentication failed", nil,
		"sqlstate", code,
		"pool", s.pool,
		"db_user", s.user,
		"db_host", s.host,
		"password_source", s.passwordSource(),
		"pg_message", pgMessage(err))
}

func (s *Source) passwordSource() string {
	if s.file != "" {
		return "file"
	}
	return "env"
}

// AuthFailureCode reports whether err is a Postgres authentication failure
// (SQLSTATE 28P01) and returns the code.
func AuthFailureCode(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == SQLStateInvalidPassword {
		return pgErr.Code, true
	}
	return "", false
}

func pgMessage(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Message
	}
	return ""
}

// connectWithRetry runs connect; on a 28P01 it waits the bounded backoff
// and runs it exactly once more. connect must read the password itself
// (through BeforeConnect), so the retry uses the re-read file.
func connectWithRetry[T any](ctx context.Context, s *Source, connect func() (T, error)) (T, error) {
	v, err := connect()
	if _, ok := AuthFailureCode(err); !ok {
		return v, err
	}
	s.log.Warn("database authentication failed; re-reading the password and retrying once",
		"sqlstate", SQLStateInvalidPassword,
		"backoff", s.backoff.String(),
		"password_source", s.passwordSource())
	if serr := s.sleep(ctx, s.backoff); serr != nil {
		return v, err
	}
	v, err = connect()
	if err == nil {
		s.log.Info("database connection succeeded after re-reading the password",
			"password_source", s.passwordSource())
	}
	return v, err
}

// OpenDB opens the *sql.DB pool over cfg: every new connection reads the
// password through the source, and a 28P01 is retried once after the
// backoff with a re-read password.
func (s *Source) OpenDB(cfg pgx.ConnConfig, opts ...stdlib.OptionOpenDB) *sql.DB {
	cfg.Tracer = s.Tracer(cfg.Tracer)
	opts = append(opts, stdlib.OptionBeforeConnect(s.BeforeConnect))
	return sql.OpenDB(&retryConnector{inner: stdlib.GetConnector(cfg, opts...), src: s})
}

type retryConnector struct {
	inner driver.Connector
	src   *Source
}

func (c *retryConnector) Connect(ctx context.Context) (driver.Conn, error) {
	return connectWithRetry(ctx, c.src, func() (driver.Conn, error) { return c.inner.Connect(ctx) })
}

func (c *retryConnector) Driver() driver.Driver { return c.inner.Driver() }

// Tracer wraps a query tracer with the connect-outcome hook, so every
// connection pgx opens through this source feeds Observe. inner may be nil.
func (s *Source) Tracer(inner pgx.QueryTracer) pgx.QueryTracer {
	return &tracer{inner: inner, src: s}
}

type tracer struct {
	inner pgx.QueryTracer
	src   *Source
}

var (
	_ pgx.QueryTracer   = (*tracer)(nil)
	_ pgx.ConnectTracer = (*tracer)(nil)
)

func (t *tracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if t.inner == nil {
		return ctx
	}
	return t.inner.TraceQueryStart(ctx, conn, data)
}

func (t *tracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if t.inner != nil {
		t.inner.TraceQueryEnd(ctx, conn, data)
	}
}

func (t *tracer) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	if ct, ok := t.inner.(pgx.ConnectTracer); ok {
		return ct.TraceConnectStart(ctx, data)
	}
	return ctx
}

func (t *tracer) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	t.src.Observe(data.Err)
	if ct, ok := t.inner.(pgx.ConnectTracer); ok {
		ct.TraceConnectEnd(ctx, data)
	}
}

func probeConnect(ctx context.Context, cc *pgx.ConnConfig) error {
	conn, err := pgconn.ConnectConfig(ctx, &cc.Config)
	if err != nil {
		return err
	}
	return conn.Close(ctx)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// PoolConfig is the pgxpool config for cfg: no password in the DSN, the
// given query tracer wrapped with the connect-outcome hook, and
// PoolBeforeConnect reading the password for every new connection.
func PoolConfig(cfg *config.Config, log *logger.Logger, queryTracer pgx.QueryTracer, opts ...Option) (*pgxpool.Config, error) {
	pc, err := pgxpool.ParseConfig(ConnString(cfg))
	if err != nil {
		return nil, err
	}
	src := FromConfig(cfg, log, opts...)
	pc.ConnConfig.Tracer = src.Tracer(queryTracer)
	pc.BeforeConnect = src.PoolBeforeConnect
	return pc, nil
}
