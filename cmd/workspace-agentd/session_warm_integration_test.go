// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

// session_warm_integration_test.go — #1817 piece 3's agentd replica warm
// against the REAL control-plane contract over a REAL Postgres. The
// registry endpoint here is a contract mirror (cmd cannot import
// api/internal/handlers — the Go internal rule documented in
// board_manager_e2e_integration_test.go), but it speaks the exact wire
// shape the handler serves and reads the same session_index table.
//
// Everything on the agentd side is real: withShortIDStore (the replica),
// setupPodSessionEnv (the pod identity env), emissionIDTranslator, and
// the single sync.Once warm worker with its per-id backoff. Pinned: a
// UI-created session is unknown at first emission (heal window), the
// worker pulls the registry and later emissions carry the phrase; a
// registry 500 leaves the replica cold and never panics.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	pgxdriver "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/migrations"
	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

var sessionWarmSeq uint64

func sessionWarmDSN() string {
	if v := os.Getenv("TEST_DATABASE_URL"); v != "" {
		return v
	}
	return "postgres://postgres:testpass@localhost:5433/llmsafespaces_test?sslmode=disable"
}

func sessionWarmID() string {
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), atomic.AddUint64(&sessionWarmSeq, 1))
}

func newSessionWarmPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := sessionWarmDSN()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("skipping session-warm integration test: pgx pool: %v", err)
	}
	pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		t.Skipf("skipping session-warm integration test: Postgres unreachable at %s — set TEST_DATABASE_URL: %v", dsn, err)
	}
	t.Cleanup(pool.Close)
	applySessionWarmMigrations(t, dsn)
	return pool
}

func applySessionWarmMigrations(t *testing.T, dsn string) {
	t.Helper()
	src, err := iofs.New(migrations.FS, ".")
	require.NoError(t, err)
	migDB, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	defer func() { _ = migDB.Close() }()
	drv, err := pgxdriver.WithInstance(migDB, &pgxdriver.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", src, "pgx", drv)
	require.NoError(t, err)
	defer func() { _, _ = m.Close() }()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("apply migrations: %v", err)
	}
}

func seedSessionWarmRow(t *testing.T, pool *pgxpool.Pool, workspaceID, harnessID, phrase string) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at)
		 VALUES ($1, $2, $3, 0, NOW())
		 ON CONFLICT (workspace_id, session_id) DO UPDATE SET short_id = EXCLUDED.short_id`,
		workspaceID, harnessID, phrase)
	require.NoError(t, err)
}

func newSessionWarmRegistry(t *testing.T, pool *pgxpool.Pool, pulls *int32, fail bool) *httptest.Server {
	t.Helper()
	return newSessionWarmRegistryFull(t, pool, pulls, fail, nil)
}

// newSessionWarmRegistryFull is the registry mirror plus the REGISTER
// endpoint (POST /internal/v1/session-register) when registers != nil:
// the contract mirror of the API's PodSessionRegistryHandler.Register —
// EnsureSessionRegistered underneath (the single mint owner,
// short_session_ids.go:88): INSERT … ON CONFLICT DO NOTHING, then the
// surviving short id. The #2470 user-session variant's register arm and
// mint-time seams ride this endpoint.
func newSessionWarmRegistryFull(t *testing.T, pool *pgxpool.Pool, pulls *int32, fail bool, registers *int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/session-register" && r.Method == http.MethodPost {
			var req struct {
				WorkspaceID string `json:"workspaceID"`
				SessionID   string `json:"sessionID"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.WorkspaceID == "" || req.SessionID == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if registers != nil {
				atomic.AddInt32(registers, 1)
			}
			// The mint: the same INSERT shape EnsureSessionRegistered
			// runs, with the phrase minted by the same package the
			// platform uses (the 3-word mint — lifetime collisions ≈ 0;
			// the surviving row's read-back arbitrates both outcomes,
			// the real seam's read-back leg: a fresh mint AND an
			// idempotent re-register both return the surviving short id).
			phrase, err := shortid.MintPhrase()
			require.NoError(t, err)
			_, _ = pool.Exec(r.Context(),
				`INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at)
				 VALUES ($1, $2, $3, 0, NOW())
				 ON CONFLICT (workspace_id, session_id) DO NOTHING`,
				req.WorkspaceID, req.SessionID, phrase)
			var existing string
			qerr := pool.QueryRow(r.Context(),
				`SELECT short_id FROM session_index WHERE workspace_id = $1 AND session_id = $2`,
				req.WorkspaceID, req.SessionID).Scan(&existing)
			if qerr != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"shortID": existing})
			return
		}
		if r.URL.Path != "/internal/v1/session-registry" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sa-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		atomic.AddInt32(pulls, 1)
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		rows, err := pool.Query(r.Context(),
			`SELECT session_id, short_id FROM session_index
			 WHERE workspace_id = $1 AND short_id IS NOT NULL`, r.URL.Query().Get("workspaceID"))
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		sessions := make([]map[string]string, 0)
		for rows.Next() {
			var sessionID, shortID string
			if err := rows.Scan(&sessionID, &shortID); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			sessions = append(sessions, map[string]string{"sessionID": sessionID, "shortID": shortID})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": sessions})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func resetSessionWarmGate(t *testing.T) {
	t.Helper()
	shortIDPullMu.Lock()
	shortIDLastPull = time.Time{}
	shortIDPullMu.Unlock()
}

func TestIntegrationEmissionWarm_WarmsReplicaFromRegistry(t *testing.T) {
	pool := newSessionWarmPool(t)
	workspace := "ws-" + sessionWarmID()
	harnessID := "ses_" + sessionWarmID()
	phrase := "amber-falcon-glides"
	seedSessionWarmRow(t, pool, workspace, harnessID, phrase)

	var pulls int32
	srv := newSessionWarmRegistry(t, pool, &pulls, false)
	setupPodSessionEnv(t, srv)
	t.Setenv("WORKSPACE_ID", workspace)

	store := withShortIDStore(t)
	resetSessionWarmGate(t)

	require.Equal(t, "", emissionIDTranslator(harnessID),
		"an unknown session must stay in the heal window on first emission")
	require.Eventually(t, func() bool { return store.shortIDFor(harnessID) == phrase },
		5*time.Second, 20*time.Millisecond, "the warm worker never learned the registry row")
	require.Equal(t, phrase, emissionIDTranslator(harnessID),
		"a warmed replica must translate subsequent emissions to the phrase")
}

func TestIntegrationEmissionWarm_UnhealthyRegistryStaysCold(t *testing.T) {
	pool := newSessionWarmPool(t)
	workspace := "ws-" + sessionWarmID()
	harnessID := "ses_" + sessionWarmID()

	var pulls int32
	srv := newSessionWarmRegistry(t, pool, &pulls, true)
	setupPodSessionEnv(t, srv)
	t.Setenv("WORKSPACE_ID", workspace)

	store := withShortIDStore(t)
	resetSessionWarmGate(t)

	require.Equal(t, "", emissionIDTranslator(harnessID))
	require.Eventually(t, func() bool { return atomic.LoadInt32(&pulls) >= 1 },
		5*time.Second, 20*time.Millisecond, "the warm worker never attempted a pull")
	require.Equal(t, "", store.shortIDFor(harnessID),
		"an unhealthy registry must leave the replica cold")
	require.Equal(t, "", emissionIDTranslator(harnessID),
		"emissions must keep the heal window while the registry is down")
}

// TestIntegrationSessionWarm_UserCreatedSessionConvergesAtFirstObservation
// is the #2470 user-session variant's born-red pin (per #2416): a
// harness-native session — created outside every platform registration
// seam (the chat's session creation riding the harness directly, the
// harness's own subagent spawns), NO session_index row — converges at
// its FIRST OBSERVED EVENT (the tracker's arm enqueueing the warm
// worker's register arm) to a minted 3-word phrase, and the row is born
// WITH its phrase in the platform index (the EnsureSessionRegistered
// mint the register endpoint fronts). The raw-id + deprecated-flag
// shape is pinned as the pre-convergence RED contrast, exactly the
// shape the owner's session gilded-cadet-feels rendered on
// session_metadata's allSessions (verified first-hand Dec 25, workspace
// 22d17882). RED pre-fix: the tracker never enqueued — a session that
// never emitted a contract-stream frame stayed unregistered forever.
func TestIntegrationSessionWarm_UserCreatedSessionConvergesAtFirstObservation(t *testing.T) {
	pool := newSessionWarmPool(t)
	workspace := "ws-" + sessionWarmID()
	harnessID := "ses_" + sessionWarmID()

	var pulls, registers int32
	srv := newSessionWarmRegistryFull(t, pool, &pulls, false, &registers)
	setupPodSessionEnv(t, srv)
	t.Setenv("WORKSPACE_ID", workspace)

	store := withShortIDStore(t)
	withShortIDWarmPullInterval(t, time.Millisecond)
	resetSessionWarmGate(t)

	// RED contrast (the pre-convergence shape the finding verified):
	// the harness-native session renders the RAW id + the deprecation
	// flag on every listing surface — the phrase-keyed joins miss it.
	rawID, rawFlag := emitIDFields(harnessID)
	require.Equal(t, harnessID, rawID, "the unregistered session's raw harness id")
	require.True(t, rawFlag, "the raw id ships flagged — the verified red shape")

	// The pod's first observation of the harness-native session (the
	// tracker's noteActivity arm — any SSE event carrying its id).
	tracker := newSessionStatusTracker()
	tracker.noteActivity(harnessID)

	// GREEN: the warm worker pulls (resolves nothing), the register arm
	// mints the row through the platform seam (EnsureSessionRegistered
	// underneath — born WITH its phrase), the next pull resolves.
	require.Eventually(t, func() bool {
		return atomic.LoadInt32(&registers) >= 1
	}, 10*time.Second, 20*time.Millisecond,
		"the register arm never minted the harness-native session's row")
	require.Eventually(t, func() bool {
		return store.shortIDFor(harnessID) != ""
	}, 10*time.Second, 20*time.Millisecond, "the next pull never resolved the minted phrase")

	phrase, flag := emitIDFields(harnessID)
	require.True(t, shortid.IsShortIDForm(phrase),
		"the converged session resolves to a 3-word phrase, got %q", phrase)
	require.False(t, flag, "the phrase ships unflagged (the green shape)")

	// The platform index holds the row (born WITH its short_id — the
	// #1850 persistence-by-construction shape).
	var shortID string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT short_id FROM session_index WHERE workspace_id = $1 AND session_id = $2`,
		workspace, harnessID).Scan(&shortID))
	require.Equal(t, phrase, shortID, "the index row's phrase matches the replica's")
}
